package manager

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type Status string

const (
	Queued  Status = "queued"
	Running Status = "running"
	Idle    Status = "idle"
	Aborted Status = "aborted"
	Failed  Status = "failed"
)

func (s Status) Active() bool { return s == Queued || s == Running }

type Snapshot struct {
	ID                  string    `json:"task_id"`
	Title               string    `json:"title"`
	Workdir             string    `json:"workdir"`
	Status              Status    `json:"status"`
	Phase               string    `json:"phase"`
	CurrentTool         string    `json:"current_tool"`
	SessionID           string    `json:"session_id,omitempty"`
	Concurrent          bool      `json:"concurrent_workdir_warning"`
	ConcurrentNode      bool      `json:"concurrent_node_warning,omitempty"`
	ConcurrentNodeTasks []string  `json:"concurrent_node_task_ids,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	StartedAt           time.Time `json:"started_at,omitzero"`
	FinishedAt          time.Time `json:"finished_at,omitzero"`
	ElapsedSec          int64     `json:"elapsed_sec"`
	Revision            uint64    `json:"revision"`
	Round               int       `json:"round"`
	runner.Stats
	Error          string   `json:"error_message,omitempty"`
	FinalResult    string   `json:"final_result"`
	Isolated       bool     `json:"isolated,omitempty"`
	RepoRoot       string   `json:"repo_root,omitempty"`
	WorktreePath   string   `json:"worktree_path,omitempty"`
	Branch         string   `json:"branch,omitempty"`
	BaseBranch     string   `json:"base_branch,omitempty"`
	NodeID         string   `json:"node_id,omitempty"`
	NodeIDs        []string `json:"node_ids,omitempty"`
	ContextTrimmed bool     `json:"context_truncated,omitempty"`
	Submitted      bool     `json:"submitted,omitempty"`
	PRStatus       string   `json:"pr_status,omitempty"`
	MergeCommit    string   `json:"merge_commit,omitempty"`
	Cleaned        bool     `json:"cleaned_up,omitempty"`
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
	RecentActions []string    `json:"recent_actions"`
	TimedOut      bool        `json:"timed_out"`
	Hint          string      `json:"hint,omitempty"`
	OtherTasks    []WaitTask  `json:"other_tasks,omitempty"`
	Submission    *Submission `json:"submission,omitempty"`
	workspace     *worktree.Workspace
}

type WaitTask struct {
	ID          string `json:"task_id"`
	Status      Status `json:"status"`
	Phase       string `json:"phase"`
	CurrentTool string `json:"current_tool"`
}

type Inspection struct {
	Task         Snapshot              `json:"task"`
	Events       []Event               `json:"events"`
	Contract     *topology.Contract    `json:"contract,omitempty"`
	Gate         *gate.Report          `json:"gate_report,omitempty"`
	Verification *gate.Report          `json:"verification,omitempty"`
	Conflict     *worktree.MergeResult `json:"conflict,omitempty"`
}

type StartRequest struct {
	Workdir        string
	Prompt         string
	Title          string
	PermissionMode string
	MaxTurns       *int
	SystemPrompt   string
	Isolate        bool
	BaseBranch     string
	SymlinkPaths   []string
	NodeID         string
	NodeIDs        []string
}

type Executor interface {
	Run(context.Context, runner.Request, func(runner.Event)) error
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

type round struct {
	cancel       context.CancelFunc
	done         chan struct{}
	final        WaitResult
	redirect     string
	redirected   *bool
	interrupted  bool
	resultSeen   bool
	resultFailed bool
	finished     uint64
	ctx          context.Context
	workerToken  string
	submitDone   chan struct{}
}

type task struct {
	Snapshot
	permissionMode    string
	systemPrompt      string
	maxTurns          int
	key               string
	current           *round
	events            ring
	actions           []action
	activeTools       []action
	workspace         *worktree.Workspace
	contract          *topology.Contract
	report            *gate.Report
	receipt           *gate.Report
	verification      *gate.Report
	reviewCancel      context.CancelFunc
	conflict          *worktree.MergeResult
	dispositions      map[string]gate.WarningDisposition
	approvedProbes    map[string]topology.ProbeWarning
	explanations      map[string]string
	submission        *Submission
	submissionReceipt *gate.Report
	verifiedSteps     map[string]map[string]bool
	scope             topology.Scope
	busy              bool
}

type Manager struct {
	mu              sync.Mutex
	executor        Executor
	tasks           map[string]*task
	workdirs        map[string]map[*task]struct{}
	changed         chan struct{}
	history         *os.File
	historyErr      error
	closing         bool
	workers         sync.WaitGroup
	git             worktree.Git
	verifyLogs      string
	completed       uint64
	workerURL       string
	workerBin       string
	workerPaths     []workerPathMask
	topologyIndex   topology.IndexCache
	topologySources sourceCache
}

func New(executor Executor, historyPath string) (*Manager, error) {
	return NewWithData(executor, historyPath, filepath.Join(os.TempDir(), "cc-gateway"))
}

func NewWithData(executor Executor, historyPath, dataDir string) (*Manager, error) {
	m := &Manager{executor: executor, tasks: make(map[string]*task),
		workdirs: make(map[string]map[*task]struct{}), changed: make(chan struct{}),
		verifyLogs: filepath.Join(dataDir, "verify-logs")}
	if historyPath != "" {
		if err := m.loadHistory(historyPath); err != nil {
			return nil, err
		}
	}
	return m, nil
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

func (m *Manager) Start(req StartRequest) (Snapshot, error) {
	return m.StartContext(context.Background(), req)
}

func (m *Manager) StartContext(ctx context.Context, req StartRequest) (Snapshot, error) {
	if err := validatePrompt(req.Prompt); err != nil {
		return Snapshot{}, err
	}
	if strings.TrimSpace(req.Workdir) == "" || len(req.Workdir) > 4096 {
		return Snapshot{}, errors.New("workdir must name an existing directory")
	}
	path, err := filepath.Abs(req.Workdir)
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		return Snapshot{}, fmt.Errorf("resolve workdir: %w", err)
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return Snapshot{}, errors.New("workdir must name an existing directory")
	}
	mode := req.PermissionMode
	if mode == "default" {
		return Snapshot{}, errors.New(`headless workers cannot use interactive permission_mode "default"; omit permission_mode to use "auto"`)
	}
	if strings.TrimSpace(mode) != mode || len(mode) > 64 || strings.HasPrefix(mode, "-") || strings.ContainsRune(mode, 0) {
		return Snapshot{}, errors.New("invalid permission_mode")
	}
	if len(req.SystemPrompt) > 16<<10 || strings.ContainsRune(req.SystemPrompt, 0) {
		return Snapshot{}, errors.New("system_prompt must fit in 16 KiB and contain no NUL characters")
	}
	ids, err := topology.NormalizeNodeIDs(req.NodeID, req.NodeIDs)
	if err != nil {
		return Snapshot{}, err
	}
	maxTurns, err := turns(req.MaxTurns)
	if err != nil {
		return Snapshot{}, err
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
		Snapshot: Snapshot{ID: hex.EncodeToString(token[:]), Title: runner.Clip(title, 120), Workdir: path, CreatedAt: time.Now(), NodeIDs: ids},
		key:      workdirKey(path), permissionMode: mode, maxTurns: maxTurns, systemPrompt: req.SystemPrompt,
	}
	if len(ids) != 0 {
		t.NodeID = ids[0]
	}
	if len(ids) == 0 && !req.Isolate && (req.BaseBranch != "" || len(req.SymlinkPaths) > 0) {
		return Snapshot{}, errors.New("base_branch and symlink_paths require an isolated task")
	}
	if req.Isolate || len(ids) != 0 {
		if err := m.prepareWorkspace(ctx, t, req); err != nil {
			return Snapshot{}, err
		}
		defer m.workers.Done()
	} else {
		t.approvedProbes = topology.LoadProbeDocument(m.reviewTree(ctx, t).root).Warnings
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing {
		if t.workspace != nil {
			m.mu.Unlock()
			cleanErr := m.git.Cleanup(context.WithoutCancel(ctx), *t.workspace, true)
			m.mu.Lock()
			return Snapshot{}, errors.Join(errors.New("gateway is shutting down"), cleanErr)
		}
		return Snapshot{}, errors.New("gateway is shutting down")
	}
	m.tasks[t.ID] = t
	m.begin(t, req.Prompt, Queued)
	return t.Snapshot, nil
}

func (m *Manager) find(id string) (*task, error) {
	if t := m.tasks[id]; t != nil {
		return t, nil
	}
	return nil, errors.New("task not found")
}

func (m *Manager) Continue(id, prompt string, maxTurns *int) (Snapshot, error) {
	if err := validatePrompt(prompt); err != nil {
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
	if t.Status.Active() {
		return Snapshot{}, errors.New("task is still running; use interrupt: true to interrupt or redirect it")
	}
	if t.SessionID == "" {
		return Snapshot{}, errors.New("task must be idle, aborted or failed and have a session_id")
	}
	if t.busy || t.Cleaned || t.PRStatus == "merged" {
		return Snapshot{}, errors.New("task worktree is busy, cleaned up, or already merged")
	}
	limit, err := turns(maxTurns)
	if err != nil {
		return Snapshot{}, err
	}
	if t.Isolated {
		t.PRStatus, t.report, t.conflict = "unmerged", nil, nil
	}
	t.maxTurns = limit
	m.begin(t, prompt, Running)
	return t.Snapshot, nil
}

func (m *Manager) begin(t *task, prompt string, status Status) {
	// Older tasks may have persisted the interactive permission mode.
	if t.permissionMode == "" || t.permissionMode == "default" {
		t.permissionMode = "auto"
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &round{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	t.current = r
	t.Round++
	t.Status, t.Phase = status, ""
	t.StartedAt, t.FinishedAt = time.Time{}, time.Time{}
	t.CurrentTool, t.Error, t.FinalResult = "", "", ""
	t.Stats = runner.Stats{}
	t.actions, t.activeTools = nil, nil
	t.Submitted, t.submission = false, nil
	t.ConcurrentNodeTasks = nil
	if t.NodeID != "" {
		for _, other := range m.tasks {
			if other != t && other.Status.Active() && slices.ContainsFunc(t.NodeIDs, func(id string) bool { return slices.Contains(other.NodeIDs, id) }) &&
				workdirKey(other.RepoRoot) == workdirKey(t.RepoRoot) {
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
			if !peer.Concurrent {
				peer.Concurrent = true
				m.transition(peer, "Another task is active in this working directory")
			}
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
	m.transition(t, message)
	dir := t.Workdir
	if t.workspace != nil {
		dir = t.workspace.RunDir
	}
	req := runner.Request{Workdir: dir, Prompt: prompt, SessionID: t.SessionID,
		PermissionMode: t.permissionMode, MaxTurns: t.maxTurns, SystemPrompt: t.systemPrompt}
	if m.workerURL != "" {
		protocol := nonIsolatedWorkerProtocol()
		if t.workspace != nil {
			protocol = workerProtocol()
			if t.workspace.WorkerHook {
				req.SettingsPath = filepath.Join(t.workspace.Path, worktree.WorkerSettingsPath)
			}
		}
		req.SystemPrompt = strings.TrimSpace(runner.Clip(req.SystemPrompt, (16<<10)-len(protocol)-2) + "\n\n" + protocol)
		r.workerToken = rand.Text()
		req.WorkerURL, req.WorkerID, req.WorkerBin, req.WorkerToken = m.workerURL, t.ID, m.workerBin, r.workerToken
	}
	m.workers.Go(func() { m.execute(ctx, t, r, req) })
}

func (m *Manager) execute(ctx context.Context, t *task, r *round, req runner.Request) {
	defer r.cancel()
	m.mu.Lock()
	if t.Status == Queued && !r.interrupted {
		t.Status, t.Phase, t.StartedAt = Running, "thinking", time.Now()
		m.transition(t, "running")
	}
	m.mu.Unlock()

	var err error
	if ctx.Err() == nil {
		if req.WorkerToken != "" && req.SettingsPath == "" {
			req.SettingsPath, err = nonIsolatedSettings()
		}
		if err == nil {
			err = m.executor.Run(ctx, req, func(e runner.Event) { m.onEvent(t, r, e) })
			if req.WorkerToken != "" && (t.workspace == nil || !t.workspace.WorkerHook) {
				if cleanupErr := os.Remove(req.SettingsPath); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
					slog.Warn("failed to remove temporary worker settings", "task_id", t.ID, "error", cleanupErr)
				}
			}
		}
	}
	m.mu.Lock()
	r.cancel()
	r.workerToken = ""
	submitDone := r.submitDone
	m.mu.Unlock()
	if submitDone != nil {
		<-submitDone
	}
	m.mu.Lock()
	var submittedTree string
	if t.submission != nil && t.submission.Submitted {
		submittedTree = t.submission.TreeHash
	}
	m.mu.Unlock()
	var stale bool
	if submittedTree != "" {
		checkCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		stale = m.checkReviewTree(checkCtx, m.reviewTree(checkCtx, t), submittedTree) != nil
		stop()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if stale && t.submission != nil && t.submission.TreeHash == submittedTree {
		t.invalidateSubmission()
	}
	t.Status, t.Phase, t.CurrentTool = Idle, "", ""
	t.FinishedAt = time.Now()
	switch {
	case r.interrupted:
		t.Status = Aborted
	case r.resultFailed:
		t.Status, t.Error = Failed, runner.Clip(t.FinalResult, 512)
		if t.Error == "" {
			t.Error = "Claude returned an error result"
		}
	case err != nil:
		t.Status, t.Error = Failed, runner.Clip(err.Error(), 512)
	case !r.resultSeen:
		t.Status, t.Error = Failed, "Claude exited without a result"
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
	m.transition(t, message)
	r.final = t.waitResult(false)
	m.completed++
	r.finished = m.completed
	close(r.done)
	if r.redirect != "" && t.SessionID != "" && !m.closing {
		t.maxTurns = 0
		m.begin(t, r.redirect, Running)
		warning := t.Concurrent
		r.redirected = &warning
	}
}

func (m *Manager) onEvent(t *task, r *round, e runner.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch e.Kind {
	case runner.Session:
		t.SessionID = e.SessionID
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
			e.Summary = "Claude Code stopped"
		} else {
			t.FinalResult = runner.Clip(e.Summary, runner.ResultLimit)
		}
	}
	if t.Status == Running {
		t.Phase, t.CurrentTool = "thinking", ""
		if n := len(t.activeTools); n > 0 {
			t.Phase, t.CurrentTool = "tool_use", t.activeTools[n-1].label
		}
	}
	m.record(t, Event{Kind: e.Kind, Summary: e.Summary, Tool: e.Tool, Failed: e.Failed}, e.Kind == runner.Session || e.Kind == runner.Result)
}

func (m *Manager) transition(t *task, message string) {
	m.record(t, Event{Kind: "status", Summary: message}, true)
}

func (m *Manager) record(t *task, event Event, saveSnapshot bool) {
	t.Revision++
	event.Sequence, event.Round, event.Time = t.Revision, t.Round, time.Now()
	t.events.add(event)
	m.persist(t, event, saveSnapshot)
	m.broadcast()
}

func (m *Manager) broadcast() {
	close(m.changed)
	m.changed = make(chan struct{})
}

const WaitTaskLimit = 32

func (m *Manager) WaitAny(ctx context.Context, ids []string, timeout time.Duration) (WaitResult, error) {
	if len(ids) == 0 || len(ids) > WaitTaskLimit {
		return WaitResult{}, fmt.Errorf("task_ids must contain 1 to %d task IDs", WaitTaskLimit)
	}
	if len(ids) == 1 {
		return m.Wait(ctx, ids[0], timeout)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tasks := make([]*task, 0, len(ids))
	rounds := make(map[*task]*round, len(ids))
	for _, id := range ids {
		t, err := m.find(id)
		if err != nil {
			return WaitResult{}, fmt.Errorf("task %q: %w", id, err)
		}
		if _, duplicate := rounds[t]; duplicate {
			return WaitResult{}, errors.New("task_ids contains a duplicate ID")
		}
		tasks = append(tasks, t)
		rounds[t] = t.current
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	timedOut := false
	for {
		var completed, active WaitResult
		var first uint64
		others := make([]WaitTask, 0, len(tasks))
		for _, t := range tasks {
			view := t.waitResult(false)
			var finished uint64
			if r := rounds[t]; r != nil {
				select {
				case <-r.done:
					if r != t.current {
						view = r.final
					}
					finished = r.finished
				default:
				}
			}
			switch view.Status {
			case Idle, Failed, Aborted:
				if completed.ID == "" || finished < first ||
					finished == first && view.FinishedAt.Before(completed.FinishedAt) {
					completed, first = view, finished
				}
			default:
				if active.ID == "" {
					active = t.waitResult(true)
				}
			}
			others = append(others, WaitTask{ID: t.ID, Status: view.Status, Phase: view.Phase, CurrentTool: view.CurrentTool})
		}
		out := completed
		if out.ID == "" && timedOut {
			out = active
		}
		if out.ID != "" {
			out.OtherTasks = slices.DeleteFunc(others, func(task WaitTask) bool { return task.ID == out.ID })
			return out, nil
		}
		changed := m.changed
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			m.mu.Lock()
			return WaitResult{}, ctx.Err()
		case <-timer.C:
			timedOut = true
		case <-changed:
		}
		m.mu.Lock()
	}
}

func (t *task) snapshot() Snapshot {
	s := t.Snapshot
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
	result := WaitResult{Snapshot: t.snapshot(), TimedOut: timedOut, RecentActions: make([]string, 0, len(t.actions)), Submission: t.submission}
	for _, item := range t.actions {
		result.RecentActions = append(result.RecentActions, item.label)
	}
	if !timedOut && !t.Cleaned {
		result.workspace = t.workspace
	}
	if timedOut {
		result.Hint = "Call wait again, or use worker with interrupt: true to stop or redirect the task."
	}
	return result
}

func (m *Manager) WaitDiffStat(ctx context.Context, result WaitResult) string {
	if result.workspace == nil || result.TimedOut || result.Status.Active() {
		return ""
	}
	// The optional summary should not delay a completed round if Git is slow.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return m.git.DiffStat(ctx, *result.workspace)
}

func (m *Manager) Wait(ctx context.Context, id string, timeout time.Duration) (WaitResult, error) {
	m.mu.Lock()
	t, err := m.find(id)
	if err != nil {
		m.mu.Unlock()
		return WaitResult{}, err
	}
	if !t.Status.Active() {
		out := t.waitResult(false)
		m.mu.Unlock()
		return out, nil
	}
	r := t.current
	m.mu.Unlock()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return WaitResult{}, ctx.Err()
	case <-r.done:
		return r.final, nil
	case <-timer.C:
		m.mu.Lock()
		defer m.mu.Unlock()
		select {
		case <-r.done:
			return r.final, nil
		default:
			return t.waitResult(true), nil
		}
	}
}

type InterruptResult struct {
	ID         string `json:"task_id"`
	SessionID  string `json:"session_id,omitempty"`
	Status     Status `json:"status"`
	Redirected bool   `json:"redirected"`
	Concurrent bool   `json:"concurrent_workdir_warning"`
	Hint       string `json:"hint,omitempty"`
}

func (m *Manager) Interrupt(ctx context.Context, id, redirect string) (InterruptResult, error) {
	if redirect != "" {
		if err := validatePrompt(redirect); err != nil {
			return InterruptResult{}, err
		}
	}
	m.mu.Lock()
	t, err := m.find(id)
	if err != nil {
		m.mu.Unlock()
		return InterruptResult{}, err
	}
	if m.closing || !t.Status.Active() || t.current.interrupted {
		m.mu.Unlock()
		return InterruptResult{}, errors.New("task is not available to interrupt")
	}
	r := t.current
	r.interrupted, r.redirect = true, redirect
	m.transition(t, "interruption requested")
	r.cancel()
	m.mu.Unlock()
	select {
	case <-ctx.Done():
		return InterruptResult{}, ctx.Err()
	case <-r.done:
		m.mu.Lock()
		defer m.mu.Unlock()
		s := r.final.Snapshot
		out := InterruptResult{ID: s.ID, SessionID: s.SessionID, Status: Aborted, Concurrent: s.Concurrent}
		if r.redirected != nil {
			out.Redirected, out.Status, out.Concurrent = true, Running, *r.redirected
		} else if redirect != "" && s.SessionID == "" {
			out.Hint = "Claude did not emit a session_id, so the task could not be redirected."
		}
		return out, nil
	}
}

func (m *Manager) List(filter string) []Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Snapshot, 0, len(m.tasks))
	for _, t := range m.tasks {
		if filter == "active" && !t.Status.Active() || filter == "idle" && t.Status != Idle {
			continue
		}
		out = append(out, t.snapshot())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

func (m *Manager) Inspect(id string, tail int) (Inspection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.find(id)
	if err != nil {
		return Inspection{}, err
	}
	return Inspection{Task: t.snapshot(), Events: t.events.tail(max(0, tail)), Contract: t.contract, Gate: t.report, Verification: t.verification, Conflict: t.conflict}, nil
}

// Changes returns a broadcast channel closed on the next update. Subscribe
// before reading a snapshot so an update cannot fall between both operations.
func (m *Manager) Changes() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.changed
}

func (m *Manager) Close() {
	m.mu.Lock()
	m.closing = true
	for _, t := range m.tasks {
		if t.reviewCancel != nil {
			t.reviewCancel()
		}
		if t.Status.Active() {
			t.current.interrupted = true
			t.current.cancel()
		}
	}
	m.mu.Unlock()
	m.workers.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.history != nil {
		if err := m.history.Close(); err != nil {
			slog.Error("close history", "error", err)
		}
		m.history = nil
	}
}
