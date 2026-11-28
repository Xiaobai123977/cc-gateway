package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type nodeKey struct{ repo, node string }

func (m *Manager) claimNode(t *task) error {
	if t.NodeID == "" {
		return nil
	}
	key := nodeKey{workdirKey(t.RepoRoot), t.NodeID}
	if holder := m.nodes[key]; holder != "" && holder != t.ID {
		return fmt.Errorf("node %q is occupied by task %s", t.NodeID, holder)
	}
	m.nodes[key] = t.ID
	return nil
}

func (m *Manager) releaseNode(t *task) {
	key := nodeKey{workdirKey(t.RepoRoot), t.NodeID}
	if m.nodes[key] == t.ID {
		delete(m.nodes, key)
	}
}

func (m *Manager) trackedTopology(ctx context.Context, repo worktree.Repo, ref string) (*topology.Topology, error) {
	t, err := topology.Read(func(name string) ([]byte, error) { return m.git.ReadFile(ctx, repo, ref, name) })
	if err == nil {
		err = t.Validate()
	}
	return t, err
}

func (m *Manager) prepareWorkspace(ctx context.Context, t *task, req StartRequest) (err error) {
	if len(req.SymlinkPaths) > 32 {
		return errors.New("symlink_paths accepts at most 32 entries")
	}
	repo, err := m.git.Detect(ctx, t.Workdir, req.BaseBranch)
	if err != nil {
		return err
	}
	t.Isolated, t.RepoRoot, t.BaseBranch, t.NodeID = true, repo.Root, repo.BaseBranch, req.NodeID
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return errors.New("gateway is shutting down")
	}
	if err := m.claimNode(t); err != nil {
		m.mu.Unlock()
		return err
	}
	m.workers.Add(1)
	m.mu.Unlock()
	defer func() {
		if err == nil {
			return
		}
		m.mu.Lock()
		m.releaseNode(t)
		m.mu.Unlock()
		m.workers.Done()
	}()
	unlock := m.git.Lock(repo)
	defer unlock()
	w, err := m.git.Create(ctx, repo, t.ID, req.SymlinkPaths)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, m.git.Cleanup(context.WithoutCancel(ctx), w, true))
		}
	}()
	// Paths inside the primary checkout keep their relative working directory.
	// A request from an existing linked worktree starts at the new Git root.
	w.RunDir = w.Path
	rel, err := filepath.Rel(repo.Root, t.Workdir)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		w.RunDir = filepath.Join(w.Path, rel)
	}
	resolved, err := filepath.EvalSymlinks(w.RunDir)
	if err != nil || workdirKey(resolved) != workdirKey(w.RunDir) {
		return errors.New("task workdir must exist within the selected base worktree")
	}
	if f, err := os.Stat(w.RunDir); err != nil || !f.IsDir() {
		return errors.New("task workdir does not exist as a directory in the selected base worktree")
	}
	if req.NodeID != "" {
		tree, err := m.trackedTopology(ctx, repo, w.BaseCommit)
		if err != nil {
			return err
		}
		contract, prompt, err := tree.BuildNodeContext(req.NodeID)
		if err != nil {
			return err
		}
		if len(t.systemPrompt)+len(prompt)+2 > 16<<10 || strings.ContainsRune(prompt, 0) {
			return errors.New("topology context and system_prompt exceed the 16 KiB prompt budget")
		}
		t.systemPrompt = strings.TrimSpace(t.systemPrompt + "\n\n" + prompt)
		t.contract = &contract
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	t.workspace, t.WorktreePath, t.Branch, t.PRStatus = &w, w.Path, w.Branch, "unmerged"
	t.key = workdirKey(w.RunDir)
	return nil
}

type TopologyView struct {
	RepoRoot string              `json:"repo_root"`
	RootName string              `json:"-"`
	Nodes    []topology.ViewNode `json:"nodes"`
	Valid    *bool               `json:"valid,omitempty"`
	Errors   []string            `json:"validation_errors,omitempty"`
}

func (m *Manager) TopologyView(ctx context.Context, dir, id string, depth int, validate bool) (TopologyView, error) {
	if strings.TrimSpace(dir) == "" {
		return TopologyView{}, errors.New("workdir is required")
	}
	repo, err := m.git.Detect(ctx, dir, "")
	if err != nil {
		return TopologyView{}, err
	}
	out := TopologyView{RepoRoot: repo.Root}
	tree, err := topology.Load(repo.Root)
	if validate {
		valid := err == nil
		if valid {
			err = tree.Validate()
			valid = err == nil
		}
		out.Valid = &valid
		if err != nil {
			out.Errors = []string{err.Error()}
			return out, nil
		}
	}
	if err != nil {
		return out, err
	}
	if len(tree.Nodes) == 1 {
		out.RootName = tree.Nodes[0].Name
	}
	key := workdirKey(repo.Root)
	occupied := make(map[string]bool)
	m.mu.Lock()
	for node := range m.nodes {
		if node.repo == key {
			occupied[node.node] = true
		}
	}
	m.mu.Unlock()
	out.Nodes, err = tree.View(id, depth, func(id string) bool { return occupied[id] })
	return out, err
}

type DiffResult struct {
	worktree.Diff
	Contract *topology.Contract `json:"contract,omitempty"`
	Gate     gate.Report        `json:"gate_report"`
}

type ReviewMerge struct {
	worktree.MergeResult
	Gate         *gate.Report `json:"gate_report,omitempty"`
	Cleaned      bool         `json:"cleaned_up"`
	CleanupError string       `json:"cleanup_error,omitempty"`
}

func (m *Manager) reviewTask(id string, merge bool) (*task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.find(id)
	if err != nil {
		return nil, err
	}
	if m.closing || t.workspace == nil || t.Cleaned || t.busy || t.Status.Active() {
		return nil, errors.New("task must have an available, inactive worktree")
	}
	if merge && (t.Status != Idle || t.PRStatus == "merged") {
		return nil, errors.New("merge requires an idle, unmerged task")
	}
	t.busy = true
	m.workers.Add(1)
	return t, nil
}

func (m *Manager) finishReview(t *task) {
	m.mu.Lock()
	t.busy = false
	m.mu.Unlock()
	m.workers.Done()
}

func (m *Manager) review(ctx context.Context, t *task, maxBytes int, confirmed bool) (DiffResult, error) {
	w := *t.workspace
	var original *topology.Topology
	if t.NodeID != "" {
		var err error
		original, err = m.trackedTopology(ctx, w.Repo, w.BaseCommit)
		if err != nil {
			return DiffResult{}, err
		}
	}
	diff, report, err := (gate.Gate{Git: &m.git}).Review(ctx, w, original, t.NodeID, maxBytes, confirmed)
	return DiffResult{diff, t.contract, report}, err
}

func (m *Manager) saveReview(t *task, status string, report *gate.Report, conflict *worktree.MergeResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t.PRStatus, t.report, t.conflict = status, report, conflict
	m.transition(t, "local PR: "+status)
}

func (m *Manager) Diff(ctx context.Context, id string, maxBytes int) (DiffResult, error) {
	t, err := m.reviewTask(id, false)
	if err != nil {
		return DiffResult{}, err
	}
	defer m.finishReview(t)
	unlock := m.git.Lock(t.workspace.Repo)
	defer unlock()
	out, err := m.review(ctx, t, maxBytes, false)
	if err == nil && t.PRStatus != "merged" {
		status := "gate_passed"
		if !out.Gate.Passed {
			status = "drift_violation"
		} else if t.PRStatus == "conflict" {
			status = "conflict"
		}
		m.saveReview(t, status, &out.Gate, t.conflict)
	}
	return out, err
}

var errGate = errors.New("anti-drift gate rejected merge")

func (m *Manager) Merge(ctx context.Context, id, message string, cleanup, confirmed bool) (ReviewMerge, error) {
	if len(message) > 4096 || strings.ContainsRune(message, 0) {
		return ReviewMerge{}, errors.New("invalid commit_message")
	}
	t, err := m.reviewTask(id, true)
	if err != nil {
		return ReviewMerge{}, err
	}
	defer m.finishReview(t)
	w := *t.workspace
	unlock := m.git.Lock(w.Repo)
	defer unlock()
	if err := m.git.AutoCommit(ctx, w, message); err != nil {
		return ReviewMerge{}, err
	}
	var report *gate.Report
	merged, err := m.git.Merge(ctx, w, message, func() error {
		out, err := m.review(ctx, t, 0, confirmed)
		if err != nil {
			return err
		}
		report = &out.Gate
		if !report.Passed {
			return errGate
		}
		return nil
	}, func(_ context.Context, mergedDir string) error {
		if t.NodeID == "" && !report.TopologyChanged {
			return nil
		}
		tree, err := gate.ReadTopology(mergedDir)
		if err == nil && t.NodeID != "" {
			_, err = tree.Node(t.NodeID)
		}
		if err == nil {
			return nil
		}
		report.Passed = false
		report.TopologyErrors = append(report.TopologyErrors, runner.Clip("Merged topology: "+err.Error(), 512))
		return errGate
	})
	if errors.Is(err, errGate) {
		m.saveReview(t, "drift_violation", report, nil)
		return ReviewMerge{MergeResult: worktree.MergeResult{Status: "drift_violation"}, Gate: report}, nil
	}
	if err != nil {
		return ReviewMerge{}, err
	}
	out := ReviewMerge{MergeResult: merged, Gate: report}
	if merged.Status == "conflict" {
		m.saveReview(t, merged.Status, report, &merged)
		return out, nil
	}
	m.mu.Lock()
	t.MergeCommit = merged.Commit
	t.PRStatus, t.report, t.conflict = "merged", report, nil
	m.transition(t, "local PR: merged")
	m.mu.Unlock()
	if cleanup {
		if err := m.git.Cleanup(context.WithoutCancel(ctx), w, false); err != nil {
			out.CleanupError = err.Error()
		} else {
			m.markCleaned(t)
			out.Cleaned = true
		}
	}
	return out, nil
}

func (m *Manager) markCleaned(t *task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t.Cleaned = true
	m.releaseNode(t)
	m.transition(t, "local PR: worktree cleaned up")
}

func (m *Manager) Cleanup(ctx context.Context, id string, force bool) error {
	m.mu.Lock()
	t, err := m.find(id)
	already := err == nil && t.Cleaned
	m.mu.Unlock()
	if already {
		return nil
	}
	t, err = m.reviewTask(id, false)
	if err != nil {
		return err
	}
	defer m.finishReview(t)
	w := *t.workspace
	unlock := m.git.Lock(w.Repo)
	defer unlock()
	if err := m.git.Cleanup(ctx, w, force); err != nil {
		return err
	}
	m.markCleaned(t)
	return nil
}
