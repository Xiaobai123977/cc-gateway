package manager

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/textutil"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type Status string

const Queued Status = "queued"
const Running Status = "running"
const Idle Status = "idle"
const Aborted Status = "aborted"
const Failed Status = "failed"

func (s Status) Active() bool { return s == Queued || s == Running }

type Snapshot struct {
	ID                  string    `json:"task_id"`
	Title               string    `json:"title"`
	Workdir             string    `json:"workdir"`
	Status              Status    `json:"status"`
	Phase               string    `json:"phase"`
	CurrentTool         string    `json:"current_tool"`
	SessionID           string    `json:"session_id,omitempty"`
	Model               string    `json:"model,omitempty"`
	ThoughtLevel        string    `json:"thought_level,omitempty"`
	Mode                string    `json:"mode,omitempty"`
	Concurrent          bool      `json:"concurrent_workdir_warning"`
	ConcurrentNode      bool      `json:"concurrent_node_warning,omitempty"`
	ConcurrentNodeTasks []string  `json:"concurrent_node_task_ids,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	StartedAt           time.Time `json:"started_at,omitzero"`
	FinishedAt          time.Time `json:"finished_at,omitzero"`
	ElapsedSec          int64     `json:"elapsed_sec"`
	TouchedModules      []string  `json:"touched_modules,omitempty"`
	FilesRead           int       `json:"files_read"`
	Revision            uint64    `json:"revision"`
	Round               int       `json:"round"`
	runner.Stats
	Error        string   `json:"error_message,omitempty"`
	FinalResult  string   `json:"final_result"`
	Isolated     bool     `json:"isolated,omitempty"`
	RepoRoot     string   `json:"repo_root,omitempty"`
	WorktreePath string   `json:"worktree_path,omitempty"`
	Branch       string   `json:"branch,omitempty"`
	BaseBranch   string   `json:"base_branch,omitempty"`
	Nodes        []string `json:"nodes,omitempty"`
	Submitted    bool     `json:"submitted,omitempty"`
	PRStatus     string   `json:"pr_status,omitempty"`
	MergeCommit  string   `json:"merge_commit,omitempty"`
	Cleaned      bool     `json:"cleaned_up,omitempty"`
}

type Event struct {
	Sequence uint64      `json:"sequence"`
	Time     time.Time   `json:"time"`
	Round    int         `json:"round"`
	Kind     runner.Kind `json:"kind"`
	Summary  string      `json:"summary"`
	Tool     string      `json:"tool,omitempty"`
	Failed   bool        `json:"failed,omitempty"`
}

type WaitResult struct {
	Snapshot
	RecentActions []string       `json:"recent_actions"`
	TimedOut      bool           `json:"timed_out"`
	IdleSec       int            `json:"idle_sec,omitempty"`
	Completed     []WaitResult   `json:"completed,omitempty"`
	OtherTasks    []WaitTask     `json:"other_tasks,omitempty"`
	Submission    *Submission    `json:"submission,omitempty"`
	Findings      []gate.Finding `json:"findings,omitempty"`
}

type WaitTask struct {
	ID          string `json:"task_id"`
	Status      Status `json:"status"`
	Phase       string `json:"phase"`
	CurrentTool string `json:"current_tool"`
	Turns       int    `json:"turns,omitempty"`
	IdleSec     int    `json:"idle_sec,omitempty"`
}

type Inspection struct {
	Task     Snapshot              `json:"task"`
	Events   []Event               `json:"events"`
	Gate     *gate.Report          `json:"gate_report,omitempty"`
	Conflict *worktree.MergeResult `json:"conflict,omitempty"`
}

type StartRequest struct {
	Workdir      string
	Prompt       string
	Title        string
	Model        string
	ThoughtLevel string
	Mode         string
	MaxTurns     *int
	Isolate      bool
	BaseBranch   string
	Nodes        []string
}

type ContinueRequest struct {
	Prompt       string
	Model        string
	ThoughtLevel string
	Mode         string
	MaxTurns     *int
}

type Executor interface {
	Run(context.Context, runner.Request, func(runner.Event)) error
}

type Prober interface {
	Probe(context.Context, string) (runner.Capabilities, error)
}

const EventLimit = 200

type ring struct {
	items      [EventLimit]Event
	next, size int
}

func (r *ring) add(event Event) {
	r.items[r.next] = event
	r.next = (r.next + 1) % len(r.items)
	r.size = min(r.size+1, len(r.items))
}

func (r *ring) tail(n int) []Event {
	n = min(n, r.size)
	out := make([]Event, n)
	for i := range out {
		out[i] = r.items[(len(r.items)+r.next-n+i)%len(r.items)]
	}
	return out
}

type action struct{ id, label string }

type redirectOptions struct {
	prompt       string
	model        string
	thoughtLevel string
	mode         string
	maxTurns     int
}

type round struct {
	cancel       context.CancelFunc
	done         chan struct{}
	final        WaitResult
	redirect     *redirectOptions
	redirected   *Snapshot
	interrupted  bool
	resultSeen   bool
	resultFailed bool
	finished     uint64
	ctx          context.Context
	workerToken  string
	submitDone   chan struct{}
	readPaths    map[string]struct{}
}

type task struct {
	mu            sync.Mutex
	Snapshot
	model         string
	thoughtLevel  string
	mode          string
	maxTurns      int
	key           string
	current       *round
	events        ring
	actions       []action
	activeTools   []action
	lastEventAt   time.Time
	workspace     *worktree.Workspace
	report        *gate.Report
	reviewCancel  context.CancelFunc
	conflict      *worktree.MergeResult
	submission    *Submission
	submittedTree string
	busy          bool
}

// Lock order (never invert): Manager.mu -> task.mu -> Manager.signalMu.
type Manager struct {
	mu               sync.Mutex
	signalMu         sync.Mutex
	executor         Executor
	tasks            map[string]*task
	workdirs         map[string]map[*task]struct{}
	changed          chan struct{}
	doneChanged      chan struct{}
	historyCh        chan historyRecord
	historyDone      chan struct{}
	historyCloseOnce sync.Once
	closing          bool
	workers          sync.WaitGroup
	git              worktree.Git
	mergeLocks       sync.Map
	completed        uint64
	workerURL        string
	workerBin        string
	topologyIndex    topology.IndexCache
	committedTrees   commitTopologyCache
	topologySources  sourceCache
}

func New(executor Executor, historyPath string) (*Manager, error) {
	m := &Manager{
		executor:    executor,
		tasks:       make(map[string]*task),
		workdirs:    make(map[string]map[*task]struct{}),
		changed:     make(chan struct{}),
		doneChanged: make(chan struct{}),
	}
	if historyPath != "" {
		if err := m.loadHistory(historyPath); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// ConfigureWorktreeDir sets an optional base directory for isolated Git worktrees.
func (m *Manager) ConfigureWorktreeDir(dir string) {
	m.git.WorktreeDir = strings.TrimSpace(dir)
}

func workdirKey(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func turns(value *int) (int, error) {
	if value == nil {
		return 0, nil
	}
	if *value < 0 || *value > 1000 {
		return 0, errors.New("max_turns must be between 0 and 1000")
	}
	return *value, nil
}

func validatePrompt(prompt string) error {
	if strings.TrimSpace(prompt) == "" || len(prompt) > 256<<10 {
		return errors.New("prompt must be non-empty and at most 256 KiB")
	}
	return nil
}

func validateOptionField(name, value string, limit int) (string, error) {
	trimmed := strings.TrimSpace(value)
	if len(trimmed) > limit {
		return "", fmt.Errorf("invalid %s", name)
	}
	return trimmed, nil
}

func (m *Manager) Capabilities(ctx context.Context, workdir string) (runner.Capabilities, error) {
	prober, ok := m.executor.(Prober)
	if !ok {
		return runner.Capabilities{}, errors.New("configured executor does not support capability probing")
	}
	var dir string
	if strings.TrimSpace(workdir) != "" {
		resolved, err := resolveWorkdir(workdir)
		if err != nil {
			return runner.Capabilities{}, err
		}
		dir = resolved
	}
	return prober.Probe(ctx, dir)
}

func (m *Manager) Start(ctx context.Context, req StartRequest) (Snapshot, error) {
	if err := validatePrompt(req.Prompt); err != nil {
		return Snapshot{}, err
	}
	path, err := resolveWorkdir(req.Workdir)
	if err != nil {
		return Snapshot{}, err
	}
	model, err := validateOptionField("model", req.Model, 256)
	if err != nil {
		return Snapshot{}, err
	}
	thoughtLevel, err := validateOptionField("thought_level", req.ThoughtLevel, 64)
	if err != nil {
		return Snapshot{}, err
	}
	sessionMode, err := validateOptionField("mode", req.Mode, 64)
	if err != nil {
		return Snapshot{}, err
	}
	ids, err := topology.NormalizeNodeIDs("", req.Nodes)
	if err != nil {
		return Snapshot{}, err
	}
	maxTurns, err := turns(req.MaxTurns)
	if err != nil {
		return Snapshot{}, err
	}
	if !req.Isolate && req.BaseBranch != "" {
		return Snapshot{}, errors.New("base_branch requires isolate: true")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = filepath.Base(path)
	}
	var token [8]byte
	if _, err := rand.Read(token[:]); err != nil {
		return Snapshot{}, err
	}

	t := &task{
		Snapshot: Snapshot{
			ID: hex.EncodeToString(token[:]), Title: textutil.Clip(title, 120), Workdir: path,
			CreatedAt: time.Now(), Nodes: ids, Model: model, ThoughtLevel: thoughtLevel, Mode: sessionMode,
		},
		key: workdirKey(path), model: model, thoughtLevel: thoughtLevel, mode: sessionMode, maxTurns: maxTurns,
	}
	if req.Isolate {
		if err := m.prepareWorkspace(ctx, t, req); err != nil {
			return Snapshot{}, err
		}
		defer m.workers.Done()
	} else if root, err := m.git.CheckoutRoot(ctx, path); err == nil {
		t.RepoRoot = m.gitRepoRoot(ctx, root)
	}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		if t.workspace != nil {
			cleanErr := m.git.Cleanup(context.WithoutCancel(ctx), *t.workspace, true)
			return Snapshot{}, errors.Join(errors.New("gateway is shutting down"), cleanErr)
		}
		return Snapshot{}, errors.New("gateway is shutting down")
	}
	m.tasks[t.ID] = t
	t.mu.Lock()
	snap := m.beginLocked(t, req.Prompt, Queued)
	t.mu.Unlock()
	m.mu.Unlock()
	return snap, nil
}

func (m *Manager) find(id string) (*task, error) {
	if t := m.tasks[id]; t != nil {
		return t, nil
	}
	return nil, errors.New("task not found")
}

func (m *Manager) Continue(id, prompt string, maxTurns *int) (Snapshot, error) {
	return m.ContinueWithOptions(id, ContinueRequest{Prompt: prompt, MaxTurns: maxTurns})
}

func (m *Manager) ContinueWithOptions(id string, req ContinueRequest) (Snapshot, error) {
	opts, err := validateContinueRequest(req)
	if err != nil {
		return Snapshot{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing {
		return Snapshot{}, errors.New("gateway is shutting down")
	}
	t, err := m.find(id)
	if err != nil {
		return Snapshot{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Status.Active() {
		return Snapshot{}, errors.New("task is still running")
	}
	return m.resumeLocked(t, opts)
}

// Dispatch sends a new prompt to an existing task: if idle/ended it resumes the
// session; if currently active it interrupts the running round and redirects to
// the new prompt automatically.
func (m *Manager) Dispatch(ctx context.Context, id string, req ContinueRequest) (Snapshot, error) {
	opts, err := validateContinueRequest(req)
	if err != nil {
		return Snapshot{}, err
	}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return Snapshot{}, errors.New("gateway is shutting down")
	}
	t, err := m.find(id)
	if err != nil {
		m.mu.Unlock()
		return Snapshot{}, err
	}
	t.mu.Lock()
	if !t.Status.Active() {
		snap, resumeErr := m.resumeLocked(t, opts)
		t.mu.Unlock()
		m.mu.Unlock()
		return snap, resumeErr
	}
	if t.current.interrupted {
		t.mu.Unlock()
		m.mu.Unlock()
		return Snapshot{}, errors.New("task is already being interrupted")
	}
	r := t.current
	r.interrupted = true
	r.redirect = &opts
	m.transitionLocked(t, "interruption requested")
	r.cancel()
	t.mu.Unlock()
	m.mu.Unlock()
	select {
	case <-ctx.Done():
		return Snapshot{}, ctx.Err()
	case <-r.done:
		if r.redirected != nil {
			return r.redirected.clone(), nil
		}
		return r.final.Snapshot.clone(), nil
	}
}

func validateContinueRequest(req ContinueRequest) (redirectOptions, error) {
	if err := validatePrompt(req.Prompt); err != nil {
		return redirectOptions{}, err
	}
	model, err := validateOptionField("model", req.Model, 256)
	if err != nil {
		return redirectOptions{}, err
	}
	thoughtLevel, err := validateOptionField("thought_level", req.ThoughtLevel, 64)
	if err != nil {
		return redirectOptions{}, err
	}
	sessionMode, err := validateOptionField("mode", req.Mode, 64)
	if err != nil {
		return redirectOptions{}, err
	}
	limit, err := turns(req.MaxTurns)
	if err != nil {
		return redirectOptions{}, err
	}
	return redirectOptions{prompt: req.Prompt, model: model, thoughtLevel: thoughtLevel, mode: sessionMode, maxTurns: limit}, nil
}

func (m *Manager) applyOptionsLocked(t *task, opts redirectOptions) {
	if opts.model != "" {
		if !strings.EqualFold(opts.model, t.model) && opts.thoughtLevel == "" {
			t.thoughtLevel, t.ThoughtLevel = "", ""
		}
		t.model, t.Model = opts.model, opts.model
	}
	if opts.thoughtLevel != "" {
		t.thoughtLevel, t.ThoughtLevel = opts.thoughtLevel, opts.thoughtLevel
	}
	if opts.mode != "" {
		t.mode, t.Mode = opts.mode, opts.mode
	}
	t.maxTurns = opts.maxTurns
}

// resumeLocked continues an inactive task. Caller must hold m.mu and t.mu.
func (m *Manager) resumeLocked(t *task, opts redirectOptions) (Snapshot, error) {
	if t.SessionID == "" {
		return Snapshot{}, errors.New("task must be idle, aborted or failed and have a session_id")
	}
	if t.busy || t.Cleaned || t.PRStatus == "merged" {
		return Snapshot{}, errors.New("task worktree is busy, cleaned up, or already merged")
	}
	if t.Isolated {
		t.PRStatus, t.report, t.conflict = "unmerged", nil, nil
	}
	m.applyOptionsLocked(t, opts)
	return m.beginLocked(t, opts.prompt, Running), nil
}

// beginLocked starts a new round for t. Caller must hold m.mu and t.mu.
func (m *Manager) beginLocked(t *task, prompt string, status Status) Snapshot {
	ctx, cancel := context.WithCancel(context.Background())
	r := &round{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	t.current = r
	t.Round++
	t.Status, t.Phase = status, ""
	t.StartedAt, t.FinishedAt = time.Time{}, time.Time{}
	t.CurrentTool, t.Error, t.FinalResult = "", "", ""
	t.Stats = runner.Stats{}
	t.actions, t.activeTools = nil, nil
	t.invalidateSubmission()
	t.FilesRead = 0
	t.ConcurrentNodeTasks = nil
	if len(t.Nodes) != 0 {
		for _, other := range m.tasks {
			if other == t || !sameRepo(other, t) ||
				!slices.ContainsFunc(t.Nodes, func(id string) bool { return slices.Contains(other.Nodes, id) }) {
				continue
			}
			other.mu.Lock()
			active := other.Status.Active()
			other.mu.Unlock()
			if active {
				t.ConcurrentNodeTasks = append(t.ConcurrentNodeTasks, other.ID)
			}
		}
		slices.Sort(t.ConcurrentNodeTasks)
	}
	t.ConcurrentNode = len(t.ConcurrentNodeTasks) != 0
	if status == Running {
		t.Phase, t.StartedAt = "thinking", time.Now()
	}
	peers := m.workdirs[t.key]
	t.Concurrent = len(peers) > 0
	if t.Concurrent {
		for peer := range peers {
			if peer == t {
				continue
			}
			peer.mu.Lock()
			if !peer.Concurrent {
				peer.Concurrent = true
				m.transitionLocked(peer, "Another task is active in this working directory")
			}
			peer.mu.Unlock()
		}
	} else {
		peers = make(map[*task]struct{})
		m.workdirs[t.key] = peers
	}
	peers[t] = struct{}{}
	message := string(status)
	if t.Concurrent {
		message += " (working directory is shared)"
	}
	m.transitionLocked(t, message)
	dir := t.Workdir
	if t.workspace != nil {
		dir = t.workspace.RunDir
	}
	req := runner.Request{
		Workdir: dir, Prompt: prompt, SessionID: t.SessionID,
		PermissionMode: "bypassPermissions", Model: t.model, ThoughtLevel: t.thoughtLevel, Mode: t.mode,
		MaxTurns: t.maxTurns,
	}
	if m.workerURL != "" {
		req.SystemPrompt = workerProtocol(t.workspace != nil)
		r.workerToken = rand.Text()
		req.WorkerURL, req.WorkerID, req.WorkerBin, req.WorkerToken = m.workerURL, t.ID, m.workerBin, r.workerToken
	}
	snap := t.snapshot()
	m.workers.Go(func() { m.execute(ctx, t, r, req) })
	return snap
}

func sameRepo(a, b *task) bool {
	if a.RepoRoot != "" && b.RepoRoot != "" {
		return workdirKey(filepath.Clean(a.RepoRoot)) == workdirKey(filepath.Clean(b.RepoRoot))
	}
	return workdirKey(filepath.Clean(a.Workdir)) == workdirKey(filepath.Clean(b.Workdir))
}

func (m *Manager) execute(ctx context.Context, t *task, r *round, req runner.Request) {
	defer r.cancel()
	t.mu.Lock()
	if t.Status == Queued && !r.interrupted {
		t.Status, t.Phase, t.StartedAt = Running, "thinking", time.Now()
		m.transitionLocked(t, "running")
	}
	nodes := slices.Clone(t.Nodes)
	t.mu.Unlock()

	if ctx.Err() == nil && req.SessionID == "" && req.SystemPrompt != "" && len(nodes) > 0 {
		if card := m.workerNavCard(ctx, t.ID, req.Workdir, nodes); card != "" {
			req.SystemPrompt += "\n\n" + card
		}
	}

	var err error
	if ctx.Err() == nil {
		err = m.executor.Run(ctx, req, func(e runner.Event) { m.onEvent(t, r, e) })
	}
	t.mu.Lock()
	r.cancel()
	r.workerToken = ""
	submitDone := r.submitDone
	t.mu.Unlock()
	if submitDone != nil {
		<-submitDone
	}
	t.mu.Lock()
	submittedTree := t.submittedTree
	needsAutoSubmit := t.workspace != nil && !r.interrupted && !r.resultFailed && err == nil && r.resultSeen
	t.mu.Unlock()
	var stale bool
	if submittedTree != "" {
		checkCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		stale = m.checkReviewTree(checkCtx, m.reviewTree(checkCtx, t), submittedTree) != nil
		stop()
	}
	var autoReport gate.Report
	var autoSub *Submission
	var autoTree string
	var autoRan bool
	var autoErr error
	if needsAutoSubmit && submittedTree == "" {
		autoCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		var hasChanges bool
		autoReport, autoSub, autoTree, hasChanges, autoErr = m.evaluateSubmission(autoCtx, t)
		stop()
		autoRan = autoErr == nil && hasChanges
	}

	m.mu.Lock()
	t.mu.Lock()
	if stale && t.submittedTree == submittedTree {
		t.invalidateSubmission()
	}
	if autoErr != nil {
		t.report = &gate.Report{HardErrors: []string{"auto-submit failed: " + autoErr.Error()}}
		t.PRStatus = "gate_failed"
	} else if autoRan {
		t.report, t.conflict = autoReport.Clone(), nil
		if autoSub != nil {
			t.Submitted, t.submission, t.submittedTree, t.PRStatus = true, autoSub, autoTree, "submitted"
		} else {
			t.PRStatus = "gate_failed"
		}
	}
	t.Status, t.Phase, t.CurrentTool = Idle, "", ""
	t.FinishedAt = time.Now()
	switch {
	case r.interrupted:
		t.Status = Aborted
	case r.resultFailed:
		t.Status, t.Error = Failed, textutil.Clip(t.FinalResult, 2048)
		if t.Error == "" {
			t.Error = "Agent returned an error result"
		}
	case err != nil:
		t.Status, t.Error = Failed, textutil.Clip(err.Error(), 2048)
	case !r.resultSeen:
		t.Status, t.Error = Failed, "Agent exited without a result"
	}
	peers := m.workdirs[t.key]
	delete(peers, t)
	if len(peers) == 0 {
		delete(m.workdirs, t.key)
	}
	message := string(t.Status)
	if t.Error != "" {
		message += ": " + t.Error
	}
	m.transitionLocked(t, message)
	r.final = t.waitResult(false)
	m.completed++
	r.finished = m.completed
	if r.redirect != nil && t.SessionID != "" && !m.closing {
		m.applyOptionsLocked(t, *r.redirect)
		started := m.beginLocked(t, r.redirect.prompt, Running)
		r.redirected = &started
	}
	close(r.done)
	m.broadcastDone()
	t.mu.Unlock()
	m.mu.Unlock()
}

func (m *Manager) onEvent(t *task, r *round, e runner.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e.ReadPath != "" {
		if r.readPaths == nil {
			r.readPaths = make(map[string]struct{})
		}
		path := e.ReadPath
		if !filepath.IsAbs(path) {
			root := t.Workdir
			if t.workspace != nil {
				root = t.workspace.RunDir
			}
			path = filepath.Join(root, path)
		}
		r.readPaths[workdirKey(filepath.Clean(path))] = struct{}{}
		t.FilesRead = len(r.readPaths)
	}
	switch e.Kind {
	case runner.Session:
		t.SessionID = e.SessionID
		if e.Model != "" {
			t.Model = e.Model
		}
		if e.ThoughtLevel != "" {
			t.ThoughtLevel = e.ThoughtLevel
		}
		if e.Mode != "" {
			t.Mode = e.Mode
		}
	case runner.Turn:
		t.Turns = e.Stats.Turns
	case runner.ToolStart:
		item := action{id: e.ToolID, label: e.Tool}
		t.activeTools = append(t.activeTools, item)
		if len(t.actions) == 3 {
			t.actions = t.actions[1:]
		}
		t.actions = append(t.actions, item)
	case runner.ToolUpdate:
		for _, list := range [][]action{t.actions, t.activeTools} {
			for i := range list {
				if list[i].id == e.ToolID {
					list[i].label = e.Tool
				}
			}
		}
	case runner.ToolEnd:
		for i, item := range t.activeTools {
			if item.id == e.ToolID {
				t.activeTools = append(t.activeTools[:i], t.activeTools[i+1:]...)
				break
			}
		}
	case runner.Result:
		r.resultSeen, r.resultFailed = true, e.Failed
		t.Stats = e.Stats
		if r.interrupted {
			e.Summary = "Agent stopped"
		} else {
			t.FinalResult = textutil.Clip(e.Summary, runner.ResultLimit)
		}
	}
	if t.Status == Running {
		t.Phase, t.CurrentTool = "thinking", ""
		if n := len(t.activeTools); n > 0 {
			t.Phase, t.CurrentTool = "tool_use", t.activeTools[n-1].label
		}
	}
	m.recordLocked(t, Event{Kind: e.Kind, Summary: e.Summary, Tool: e.Tool, Failed: e.Failed}, e.Kind == runner.Session || e.Kind == runner.Result)
}

func (m *Manager) transitionLocked(t *task, message string) {
	m.recordLocked(t, Event{Kind: "status", Summary: message}, true)
}

func (m *Manager) recordLocked(t *task, event Event, saveSnapshot bool) {
	t.Revision++
	now := time.Now()
	t.lastEventAt = now
	event.Sequence, event.Round, event.Time = t.Revision, t.Round, now
	t.events.add(event)
	m.persist(t, event, saveSnapshot)
	m.broadcast()
}

func (m *Manager) broadcast() {
	m.signalMu.Lock()
	close(m.changed)
	m.changed = make(chan struct{})
	m.signalMu.Unlock()
}

func (m *Manager) broadcastDone() {
	m.signalMu.Lock()
	close(m.doneChanged)
	m.doneChanged = make(chan struct{})
	m.signalMu.Unlock()
}

func (m *Manager) doneChanges() <-chan struct{} {
	m.signalMu.Lock()
	defer m.signalMu.Unlock()
	return m.doneChanged
}

const WaitTaskLimit = 256

func (m *Manager) Wait(ctx context.Context, ids []string, timeout time.Duration) (WaitResult, error) {
	if len(ids) == 0 || len(ids) > WaitTaskLimit {
		return WaitResult{}, fmt.Errorf("task_ids must contain 1 to %d task IDs", WaitTaskLimit)
	}
	single := len(ids) == 1
	tasks := make([]*task, 0, len(ids))
	seen := make(map[*task]struct{}, len(ids))
	m.mu.Lock()
	for _, id := range ids {
		t, err := m.find(id)
		if err != nil {
			m.mu.Unlock()
			if single {
				return WaitResult{}, err
			}
			return WaitResult{}, fmt.Errorf("task %q: %w", id, err)
		}
		if _, duplicate := seen[t]; duplicate {
			m.mu.Unlock()
			return WaitResult{}, errors.New("task_ids contains a duplicate ID")
		}
		seen[t] = struct{}{}
		tasks = append(tasks, t)
	}
	m.mu.Unlock()

	rounds := make(map[*task]*round, len(tasks))
	for _, t := range tasks {
		t.mu.Lock()
		if single && !t.Status.Active() {
			res := t.waitResult(false)
			t.mu.Unlock()
			return res, nil
		}
		rounds[t] = t.current
		t.mu.Unlock()
	}
	var deadline <-chan time.Time
	timedOut := timeout <= 0
	if !timedOut {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		deadline = timer.C
	}
	type finishedItem struct {
		result   WaitResult
		finished uint64
	}
	for {
		doneCh := m.doneChanges()
		var finishedList []finishedItem
		var active WaitResult
		others := make([]WaitTask, 0, len(tasks))
		for _, t := range tasks {
			t.mu.Lock()
			view := t.waitResult(false)
			var finished uint64
			if r := rounds[t]; r != nil {
				select {
				case <-r.done:
					if single || r != t.current {
						view = r.final
						view.Snapshot = view.Snapshot.clone()
						view.Submission = view.Submission.clone()
						view.RecentActions = slices.Clone(view.RecentActions)
					}
					finished = r.finished
				default:
				}
			}
			if !view.Status.Active() {
				finishedList = append(finishedList, finishedItem{result: view, finished: finished})
			} else if timedOut && active.ID == "" {
				active = view
				active.TimedOut = true
			}
			others = append(others, WaitTask{
				ID: t.ID, Status: view.Status, Phase: view.Phase, CurrentTool: view.CurrentTool,
				Turns: view.Turns, IdleSec: view.IdleSec,
			})
			t.mu.Unlock()
		}
		if len(finishedList) > 0 {
			slices.SortFunc(finishedList, func(a, b finishedItem) int {
				if order := cmp.Compare(a.finished, b.finished); order != 0 {
					return order
				}
				if order := a.result.FinishedAt.Compare(b.result.FinishedAt); order != 0 {
					return order
				}
				return cmp.Compare(a.result.ID, b.result.ID)
			})
			out := finishedList[0].result
			if !single {
				completedIDs := make(map[string]bool, len(finishedList))
				out.Completed = make([]WaitResult, len(finishedList))
				for i, item := range finishedList {
					out.Completed[i] = item.result
					completedIDs[item.result.ID] = true
				}
				out.OtherTasks = slices.DeleteFunc(others, func(task WaitTask) bool { return completedIDs[task.ID] })
			} else {
				out.OtherTasks = slices.DeleteFunc(others, func(task WaitTask) bool { return task.ID == out.ID })
			}
			return out, nil
		}
		if timedOut && active.ID != "" {
			active.OtherTasks = slices.DeleteFunc(others, func(task WaitTask) bool { return task.ID == active.ID })
			return active, nil
		}
		select {
		case <-ctx.Done():
			return WaitResult{}, ctx.Err()
		case <-deadline:
			timedOut = true
		case <-doneCh:
		}
	}
}

func (s Snapshot) clone() Snapshot {
	s.Nodes = slices.Clone(s.Nodes)
	s.ConcurrentNodeTasks = slices.Clone(s.ConcurrentNodeTasks)
	s.TouchedModules = slices.Clone(s.TouchedModules)
	return s
}

func (t *task) snapshot() Snapshot {
	s := t.Snapshot.clone()
	if t.report != nil {
		s.TouchedModules = slices.Clone(t.report.TouchedModules)
	}
	if !s.StartedAt.IsZero() {
		end := s.FinishedAt
		if end.IsZero() {
			end = time.Now()
		}
		s.ElapsedSec = max(0, int64(end.Sub(s.StartedAt)/time.Second))
	}
	return s
}

func (t *task) waitResult(timedOut bool) WaitResult {
	result := WaitResult{Snapshot: t.snapshot(), TimedOut: timedOut, RecentActions: make([]string, 0, len(t.actions)), Submission: t.submission.clone()}
	if t.Status.Active() && !t.lastEventAt.IsZero() {
		result.IdleSec = max(0, int(time.Since(t.lastEventAt).Seconds()))
	}
	for _, item := range t.actions {
		result.RecentActions = append(result.RecentActions, item.label)
	}
	if !t.Submitted && t.report != nil && !t.report.Passed && len(t.report.Findings) > 0 {
		result.Findings = slices.Clone(t.report.Findings)
	}
	return result
}

func (m *Manager) Interrupt(ctx context.Context, id, redirect string) (Snapshot, error) {
	var redirectOpts *redirectOptions
	if redirect != "" {
		if err := validatePrompt(redirect); err != nil {
			return Snapshot{}, err
		}
		redirectOpts = &redirectOptions{prompt: redirect}
	}
	m.mu.Lock()
	t, err := m.find(id)
	if err != nil {
		m.mu.Unlock()
		return Snapshot{}, err
	}
	t.mu.Lock()
	if m.closing || !t.Status.Active() || t.current.interrupted {
		t.mu.Unlock()
		m.mu.Unlock()
		return Snapshot{}, errors.New("task is not available to interrupt")
	}
	r := t.current
	r.interrupted, r.redirect = true, redirectOpts
	m.transitionLocked(t, "interruption requested")
	r.cancel()
	t.mu.Unlock()
	m.mu.Unlock()
	select {
	case <-ctx.Done():
		return Snapshot{}, ctx.Err()
	case <-r.done:
		if r.redirected != nil {
			return r.redirected.clone(), nil
		}
		return r.final.Snapshot.clone(), nil
	}
}

func (m *Manager) List() []Snapshot {
	m.mu.Lock()
	list := make([]*task, 0, len(m.tasks))
	for _, t := range m.tasks {
		list = append(list, t)
	}
	m.mu.Unlock()
	out := make([]Snapshot, 0, len(list))
	for _, t := range list {
		t.mu.Lock()
		out = append(out, t.snapshot())
		t.mu.Unlock()
	}
	slices.SortFunc(out, func(a, b Snapshot) int {
		if order := b.CreatedAt.Compare(a.CreatedAt); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func (m *Manager) Inspect(id string, tail int) (Inspection, error) {
	m.mu.Lock()
	t, err := m.find(id)
	m.mu.Unlock()
	if err != nil {
		return Inspection{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return Inspection{Task: t.snapshot(), Events: t.events.tail(max(0, tail)), Gate: t.report.Clone(), Conflict: t.conflict.Clone()}, nil
}

// Changes returns a broadcast channel closed on the next update. Subscribe
// before reading a snapshot so an update cannot fall between both operations.
func (m *Manager) Changes() <-chan struct{} {
	m.signalMu.Lock()
	defer m.signalMu.Unlock()
	return m.changed
}

func (m *Manager) Close() {
	m.mu.Lock()
	m.closing = true
	for _, t := range m.tasks {
		t.mu.Lock()
		if t.reviewCancel != nil {
			t.reviewCancel()
		}
		if t.Status.Active() {
			t.current.interrupted = true
			t.current.cancel()
		}
		t.mu.Unlock()
	}
	m.mu.Unlock()
	m.workers.Wait()
	m.closeHistory()
}
