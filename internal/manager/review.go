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
	RepoRoot       string                `json:"repo_root"`
	RootName       string                `json:"-"`
	Nodes          []topology.ViewNode   `json:"nodes"`
	Legend         topology.Legend       `json:"legend"`
	AuxiliaryPaths []string              `json:"auxiliary_paths,omitempty"`
	RelatedEdges   []topology.Edge       `json:"related_edges,omitempty"`
	Diagnostics    []topology.Diagnostic `json:"diagnostics,omitempty"`
	Valid          *bool                 `json:"valid,omitempty"`
	Errors         []string              `json:"validation_errors,omitempty"`
	topology.Projection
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
	if err != nil {
		return out, err
	}
	out.Legend = tree.EffectiveLegend()
	out.AuxiliaryPaths = tree.AuxiliaryPaths
	out.Diagnostics = topology.Diagnose(tree, repo.Root)
	if id != "" {
		node, _ := tree.Node(id)
		out.RelatedEdges = tree.RelatedEdges(node)
	} else if depth == topology.MaxDepth {
		out.RelatedEdges = tree.Edges
	}
	out.Projection, err = tree.ProjectLevel(id)
	return out, err
}

type DiffResult struct {
	worktree.Diff
	Contract  *topology.Contract `json:"contract,omitempty"`
	Gate      gate.Report        `json:"gate_report"`
	LastGate  *gate.Report       `json:"last_gate_report,omitempty"`
	GateStale bool               `json:"gate_stale"`
}

type ReviewMerge struct {
	worktree.MergeResult
	Gate          *gate.Report `json:"gate_report,omitempty"`
	Cleaned       bool         `json:"cleaned_up"`
	CleanupError  string       `json:"cleanup_error,omitempty"`
	Stage         string       `json:"stage,omitempty"`
	VerifySkipped bool         `json:"verify_skipped,omitempty"`
}

func (m *Manager) reviewTask(id string, merge bool) (*task, error) {
	return m.claimReview(id, merge, false)
}

func (m *Manager) claimReview(id string, merge, verify bool) (*task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.find(id)
	if err != nil {
		return nil, err
	}
	if m.closing || (!verify && t.workspace == nil) || t.Cleaned || t.busy || t.Status.Active() {
		return nil, errors.New("task must have an available, inactive worktree")
	}
	if verify && t.Status != Idle && t.Status != Aborted {
		return nil, errors.New("verification requires an idle or aborted task")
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
	if t.reviewCancel != nil {
		t.reviewCancel()
		t.reviewCancel = nil
	}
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
	return DiffResult{Diff: diff, Contract: t.contract, Gate: report}, err
}

func (m *Manager) saveReview(t *task, status string, report *gate.Report, conflict *worktree.MergeResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t.PRStatus, t.report, t.conflict = status, report, conflict
	t.verification = nil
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
	if err != nil {
		return out, err
	}
	if t.report != nil && !t.report.CheckedAt.IsZero() {
		tree, err := m.git.SnapshotFingerprint(ctx, t.workspace.Path, t.workspace.LinkedPaths)
		if err != nil {
			return out, err
		}
		out.LastGate = t.report
		out.GateStale = tree != t.report.TreeHash || !out.Gate.Passed
		if !out.GateStale {
			diagnostics := out.Gate.Diagnostics
			out.Gate = *t.report
			out.Gate.Diagnostics = diagnostics
		}
	}
	if out.LastGate == nil && t.PRStatus != "merged" {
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
	out, err := m.MergeWithOptions(ctx, id, message, MergeOptions{Cleanup: cleanup, Confirmed: confirmed})
	if out.Status == "gate_failed" && out.Stage == "static" {
		out.Status = "drift_violation"
	}
	return out, err
}

type MergeOptions struct {
	Cleanup, Confirmed, ForceRerun, SkipVerify bool
}

func (m *Manager) MergeWithOptions(ctx context.Context, id, message string, options MergeOptions) (ReviewMerge, error) {
	if len(message) > 4096 || strings.ContainsRune(message, 0) {
		return ReviewMerge{}, errors.New("invalid commit_message")
	}
	t, err := m.reviewTask(id, true)
	if err != nil {
		return ReviewMerge{}, err
	}
	defer m.finishReview(t)
	ctx = m.reviewContext(ctx, t)
	w := *t.workspace
	unlock := m.git.Lock(w.Repo)
	defer unlock()
	report, err := m.runGate(ctx, t, VerifyOptions{ForceRerun: options.ForceRerun}, options.Confirmed, options.SkipVerify)
	stage := "static"
	if report.VerifyStatus == "failed" {
		stage = "verify"
	}
	if err != nil {
		m.saveReview(t, "gate_failed", &report, nil)
		return ReviewMerge{}, err
	}
	if !report.Passed {
		return m.rejectMerge(t, &report, stage), nil
	}
	if err := m.git.AutoCommit(ctx, w, message); err != nil {
		m.saveReview(t, "gate_passed", &report, nil)
		return ReviewMerge{}, err
	}
	headTree, err := m.git.HeadTree(ctx, w.Path)
	if err != nil || headTree != report.TreeHash {
		m.saveReview(t, "gate_passed", &report, nil)
		return ReviewMerge{}, errors.Join(errors.New("committed tree differs from the reviewed tree; retry merge"), err)
	}
	merged, err := m.git.Merge(ctx, w, message, func() error {
		tree, err := m.git.HeadTree(ctx, w.Path)
		if tree != report.TreeHash {
			return errors.Join(errors.New("task HEAD changed after verification; retry merge"), err)
		}
		if err != nil {
			return err
		}
		out, err := m.review(ctx, t, 0, options.Confirmed)
		if err != nil {
			return err
		}
		report.Diagnostics = out.Gate.Diagnostics
		if !out.Gate.Passed {
			report.Passed = false
			report.StaticChecks = out.Gate.StaticChecks
			report.OutOfBounds, report.TopologyErrors, report.AnchorErrors = out.Gate.OutOfBounds, out.Gate.TopologyErrors, out.Gate.AnchorErrors
			report.SignatureLines, report.SignatureDrift, report.Confirmed = out.Gate.SignatureLines, out.Gate.SignatureDrift, out.Gate.Confirmed
			report.Advisories = out.Gate.Advisories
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
			report.Diagnostics = topology.Diagnose(tree, mergedDir)
			return nil
		}
		report.Passed = false
		report.TopologyErrors = append(report.TopologyErrors, runner.Clip("Merged topology: "+err.Error(), 512))
		report.SetStaticChecks(t.NodeID != "")
		return errGate
	})
	if errors.Is(err, errGate) {
		return m.rejectMerge(t, &report, "static"), nil
	}
	if err != nil {
		m.saveReview(t, "gate_passed", &report, nil)
		return ReviewMerge{}, err
	}
	out := ReviewMerge{MergeResult: merged, Gate: &report, VerifySkipped: report.VerifySkipped}
	if merged.Status == "conflict" {
		m.saveReview(t, merged.Status, &report, &merged)
		return out, nil
	}
	m.mu.Lock()
	t.MergeCommit = merged.Commit
	t.PRStatus, t.report, t.conflict, t.verification = "merged", &report, nil, nil
	m.transition(t, "local PR: merged")
	m.mu.Unlock()
	if options.Cleanup {
		if err := m.git.Cleanup(context.WithoutCancel(ctx), w, false); err != nil {
			out.CleanupError = err.Error()
		} else {
			m.markCleaned(t)
			out.Cleaned = true
		}
	}
	return out, nil
}

func (m *Manager) rejectMerge(t *task, report *gate.Report, stage string) ReviewMerge {
	status := "gate_failed"
	if stage == "static" {
		status = "drift_violation"
	}
	m.saveReview(t, status, report, nil)
	return ReviewMerge{MergeResult: worktree.MergeResult{Status: "gate_failed"}, Gate: report, Stage: stage, VerifySkipped: report.VerifySkipped}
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
