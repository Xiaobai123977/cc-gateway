package manager

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type commitTopologyKey struct {
	root, oid string
}

type commitTopologyEntry struct {
	key  commitTopologyKey
	tree *topology.Topology
	err  error
}

type commitTopologyCache struct {
	mu      sync.Mutex
	entries []commitTopologyEntry
}

func (m *Manager) trackedTopology(ctx context.Context, repo worktree.Repo, ref string) (*topology.Topology, error) {
	if len(ref) != 40 || strings.Trim(ref, "0123456789abcdef") != "" {
		var err error
		ref, err = m.git.ResolveCommit(ctx, repo, ref)
		if err != nil {
			return nil, err
		}
	}
	key := commitTopologyKey{root: workdirKey(filepath.Clean(repo.Root)), oid: ref}
	cache := &m.committedTrees
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, entry := range cache.entries {
		if entry.key == key {
			copy(cache.entries[1:i+1], cache.entries[:i])
			cache.entries[0] = entry
			return entry.tree, entry.err
		}
	}
	source, err := m.git.ReadTopology(ctx, repo, ref)
	if err != nil {
		return nil, err
	}
	tree, err := topology.ReadSource(source)
	if err == nil || errors.Is(err, topology.ErrMissing) {
		const capacity = 8
		if len(cache.entries) < capacity {
			cache.entries = append(cache.entries, commitTopologyEntry{})
		}
		copy(cache.entries[1:], cache.entries)
		cache.entries[0] = commitTopologyEntry{key: key, tree: tree, err: err}
	}
	return tree, err
}

func (m *Manager) prepareWorkspace(ctx context.Context, t *task, req StartRequest) (err error) {
	if len(req.SymlinkPaths) > 32 {
		return errors.New("symlink_paths accepts at most 32 entries")
	}
	repo, err := m.git.Detect(ctx, t.Workdir, req.BaseBranch)
	if err != nil {
		return err
	}
	t.Isolated, t.RepoRoot, t.BaseBranch = true, repo.Root, repo.BaseBranch
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return errors.New("gateway is shutting down")
	}
	m.workers.Add(1)
	m.mu.Unlock()
	defer func() {
		if err == nil {
			return
		}
		m.workers.Done()
	}()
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
	m.mu.Lock()
	workerEnabled := m.workerURL != ""
	m.mu.Unlock()
	protocol := ""
	if workerEnabled {
		protocol = workerProtocol()
	}
	budget := (16 << 10) - len(t.systemPrompt) - 4
	if protocol != "" {
		budget -= len(protocol) + 2
	}
	if len(t.NodeIDs) != 0 {
		tree, err := m.trackedTopology(ctx, repo, w.BaseCommit)
		if err != nil {
			return err
		}
		contract, prompt, trimmed, err := tree.BuildTaskContext(t.NodeIDs, max(1, budget))
		if err != nil {
			return err
		}
		if len(prompt) > max(0, budget) {
			prompt = "Use worker topology to locate the bound nodes before editing."
		}
		t.ContextTrimmed = trimmed
		t.systemPrompt = strings.TrimSpace(runner.Clip(t.systemPrompt, max(3, (16<<10)-len(prompt)-len(protocol)-4)) + "\n\n" + prompt)
		t.contract = &contract
	}
	if workerEnabled {
		limit := (16 << 10) - len(protocol) - 2
		t.ContextTrimmed = t.ContextTrimmed || len(t.systemPrompt) > limit
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	t.workspace, t.WorktreePath, t.Branch, t.PRStatus = &w, w.Path, w.Branch, "unmerged"
	t.key = workdirKey(w.RunDir)
	return nil
}

type TopologyView struct {
	RepoRoot        string                      `json:"repo_root"`
	Nodes           []topology.ViewNode         `json:"nodes"`
	Legend          topology.Legend             `json:"legend"`
	AuxiliaryPaths  []string                    `json:"auxiliary_paths,omitempty"`
	RelatedEdges    []topology.Edge             `json:"related_edges,omitempty"`
	Diagnostics     []topology.Diagnostic       `json:"diagnostics,omitempty"`
	Valid           *bool                       `json:"valid,omitempty"`
	Errors          []string                    `json:"validation_errors,omitempty"`
	Layout          string                      `json:"layout,omitempty"`
	ShardCount      int                         `json:"shard_count"`
	DepsFile        string                      `json:"deps_file,omitempty"`
	DependencyCount int                         `json:"dependency_count"`
	Dependencies    []topology.Dependency       `json:"dependencies,omitempty"`
	Node            *topology.ViewNode          `json:"node,omitempty"`
	Ancestors       []topology.NodeRef          `json:"ancestors,omitempty"`
	PeerNames       map[string]topology.NodeRef `json:"peer_names,omitempty"`
	RelatedInside   map[string]bool             `json:"related_inside,omitempty"`
	topology.Projection
}

func (m *Manager) TopologyView(ctx context.Context, dir, id string, depth int, validate bool) (TopologyView, error) {
	if strings.TrimSpace(dir) == "" {
		return TopologyView{}, errors.New("workdir is required")
	}
	root, err := m.git.MainRoot(ctx, dir)
	if err != nil {
		return TopologyView{}, err
	}
	out := TopologyView{RepoRoot: root}
	index, err := m.topologyIndex.Load(root)
	if validate {
		valid := err == nil
		out.Valid = &valid
		if err != nil {
			out.Errors = []string{err.Error()}
			return out, nil
		}
	}
	if err != nil {
		return out, err
	}
	tree := index.Tree()
	stats := index.Stats()
	out.Layout, out.ShardCount = stats.Layout, stats.ShardCount
	out.DepsFile, out.DependencyCount = stats.DepsFile, stats.DependencyCount
	occupied := m.topologyOccupancy(root)
	out.Nodes, out.Node, out.Ancestors, err = index.View(id, depth, func(id string) bool { return occupied[id] })
	if err != nil {
		return out, err
	}
	if id != "" {
		out.Dependencies = index.SubtreeDeps(id)
	}
	out.Legend = index.Legend()
	out.AuxiliaryPaths = tree.AuxiliaryPaths
	out.Diagnostics = index.ViewDiagnostics(root, id, depth)
	if id != "" {
		out.RelatedEdges, out.PeerNames, out.RelatedInside = index.ViewEdges(id)
	} else if depth == topology.MaxDepth {
		out.RelatedEdges = tree.Edges
	}
	out.Projection, err = index.WebProjection(id)
	if out.PeerNames == nil {
		out.PeerNames = make(map[string]topology.NodeRef)
	}
	for _, ref := range out.BoundaryNodes {
		out.PeerNames[ref.ID] = ref
	}
	for _, edge := range out.Projection.Edges {
		for _, real := range edge.UnderlyingEdges {
			for _, id := range []string{real.From, real.To} {
				if node := index.ByID[id]; node != nil {
					out.PeerNames[id] = topology.NodeRef{ID: id, Name: node.Name, Kind: node.Kind}
				}
			}
		}
	}
	return out, err
}

type ReusedVerification struct {
	TreeHash string
	Steps    []string
}

type ReviewMerge struct {
	worktree.MergeResult
	ReusedVerify *ReusedVerification `json:"-"`
	Gate         *gate.Report        `json:"gate_report,omitempty"`
	Cleaned      bool                `json:"cleaned_up"`
	CleanupError string              `json:"cleanup_error,omitempty"`
	HardErrors   []string            `json:"hard_errors"`
	OpenWarnings []gate.Warning      `json:"open_warnings"`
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

func (m *Manager) review(ctx context.Context, t *task) (worktree.Diff, gate.Report, *topology.Topology, *topology.Topology, error) {
	w := *t.workspace
	diff, err := m.git.Diff(ctx, w)
	if err != nil {
		return diff, gate.Report{}, nil, nil, err
	}
	original, err := m.trackedTopology(ctx, w.Repo, diff.Ancestor)
	if err != nil && !errors.Is(err, topology.ErrMissing) {
		return diff, gate.Report{}, nil, nil, err
	}
	// Compare changes with the common ancestor, including tasks that already
	// integrated a newer base. The final gate compares against the live base.
	baseline, err := m.commitDebt(ctx, w.Repo, diff.Ancestor, original)
	if err != nil {
		return diff, gate.Report{}, original, nil, err
	}
	candidate, topologyErr := m.trackedTopology(ctx, w.Repo, diff.TreeHash)
	report := gate.Report{TreeHash: diff.TreeHash}
	report.HardErrors = diff.PathErrors
	report.CheckFinalTopology(candidate, original, topologyErr)
	if len(report.TopologyErrors) == 0 {
		debt, debtErr := m.commitDebt(ctx, w.Repo, diff.TreeHash, candidate)
		if debtErr != nil {
			return diff, report, original, nil, debtErr
		}
		report.ReviewFinalDebt(baseline, debt, diff.Files)
	}
	for _, change := range diff.Files {
		report.TopologyChanged = report.TopologyChanged || topology.IsFile(change.Path)
	}
	report.UpdateStatus()
	report.AddConflict(diff.Conflict)
	return diff, report, original, candidate, nil
}

func (m *Manager) saveReview(t *task, status string, report *gate.Report, conflict *worktree.MergeResult, receipt *gate.Receipt) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if receipt != nil {
		t.receipt = receipt
	} else if t.receipt != nil && report != nil && t.receipt.TreeHash == report.TreeHash &&
		t.receipt.PlanHash == report.PlanHash && report.VerifyStatus == "failed" {
		t.receipt = nil
	}
	if t.submission != nil && report != nil && report.TreeHash != "" &&
		(t.submission.TreeHash != report.TreeHash || status == "gate_failed" || status == "conflict") {
		t.invalidateSubmission()
	}
	if t.Submitted && status == "gate_passed" {
		status = "submitted"
	}
	t.PRStatus, t.report, t.conflict, t.verification = status, report, conflict, nil
	m.transition(t, "local PR: "+status)
}

func reviewStatus(report gate.Report) string {
	if report.Passed {
		return "gate_passed"
	}
	if report.VerifyStatus == "approval_required" {
		return "approval_required"
	}
	return "gate_failed"
}

type MergeOptions struct {
	Cleanup             bool
	ApproveVerifyChange string
}

// finalReview checks the exact commit that would land, starting from the
// current base. The task report keeps its initial findings and gains final-tree
// debt statistics, so a combined-tree failure can be sent back to the worker.
func (m *Manager) finalReview(ctx context.Context, w worktree.Workspace, base string, candidate worktree.MergedTree, report *gate.Report) (*topology.Topology, *topology.Topology, error) {
	findings, err := m.git.CheckCandidatePaths(ctx, candidate)
	if err != nil {
		return nil, nil, err
	}
	report.HardErrors = append(report.HardErrors, findings...)
	baseTree, err := m.trackedTopology(ctx, w.Repo, base)
	if err != nil && !errors.Is(err, topology.ErrMissing) {
		return nil, nil, err
	}
	finalTree, topologyErr := m.trackedTopology(ctx, w.Repo, candidate.Commit)
	report.CheckFinalTopology(finalTree, baseTree, topologyErr)
	if len(report.HardErrors) != 0 {
		report.UpdateStatus()
		return baseTree, finalTree, nil
	}
	baseDebt, err := m.commitDebt(ctx, w.Repo, base, baseTree)
	if err != nil {
		return nil, nil, err
	}
	finalDebt, err := m.commitDebt(ctx, w.Repo, candidate.Commit, finalTree)
	if err != nil {
		return nil, nil, err
	}
	changes, err := m.git.ChangedFiles(ctx, w.Repo, base, candidate.Hash)
	if err != nil {
		return nil, nil, err
	}
	report.ReviewFinalDebt(baseDebt, finalDebt, changes)
	return baseTree, finalTree, nil
}

func (m *Manager) checkIsolated(ctx context.Context, t *task, message, approval string, committing bool) (worktree.Diff, gate.Report, worktree.MergeCandidate, error) {
	w := *t.workspace
	diff, report, original, candidate, err := m.review(ctx, t)
	var prepared worktree.MergeCandidate
	if err != nil || !report.Passed {
		return diff, report, prepared, err
	}
	if committing {
		if err = m.checkReviewTree(ctx, m.reviewTree(ctx, t), diff.TreeHash); err == nil {
			err = m.git.CommitSnapshot(ctx, w, message)
		}
		if err != nil {
			return diff, report, prepared, err
		}
	}
	prepared, diff.Conflict, err = m.git.PrepareMerge(ctx, w, diff.BaseHead, diff.TreeHash, message, committing)
	if err != nil {
		return diff, report, prepared, err
	}
	report.AddConflict(diff.Conflict)
	if !report.Passed {
		return diff, report, prepared, nil
	}
	target := taskTree{root: prepared.Dir, git: true, excluded: w.LinkedPaths}
	advanced := diff.BaseHead != w.BaseCommit
	if !advanced && prepared.Hash != diff.TreeHash {
		return diff, report, prepared, worktree.ErrMergeChanged
	}
	if advanced {
		report.TreeHash = prepared.Hash
		original, candidate, err = m.finalReview(ctx, w, diff.BaseHead, prepared.MergedTree, &report)
		if err != nil || !report.Passed {
			return diff, report, prepared, err
		}
	}
	m.mu.Lock()
	prior := t.receipt
	m.mu.Unlock()
	plan := preparePlan(&report, original, candidate, t.NodeIDs, approval)
	if !report.Passed {
		return diff, report, prepared, nil
	}
	report, err = m.runVerification(ctx, t, target, report, plan, diff.BaseHead, prior)
	return diff, report, prepared, err
}

func (m *Manager) Merge(ctx context.Context, id, message string, options MergeOptions) (ReviewMerge, error) {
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
	diff, report, candidate, err := m.checkIsolated(ctx, t, message, options.ApproveVerifyChange, true)
	defer func() {
		if closeErr := candidate.Close(); closeErr != nil {
			slog.Warn("remove merge candidate", "error", closeErr)
		}
	}()
	if err != nil || !report.Passed {
		if err != nil {
			report.Passed = false
		}
		status := reviewStatus(report)
		out := worktree.MergeResult{Status: status}
		if diff.Conflict != nil {
			out, status = *diff.Conflict, "conflict"
		}
		m.saveReview(t, status, &report, diff.Conflict, nil)
		return mergeReview(out, &report), err
	}
	merged, err := m.git.PublishMerge(ctx, w, candidate)
	if err != nil {
		m.saveReview(t, "gate_passed", &report, nil, report.Receipt(diff.BaseHead))
		return ReviewMerge{}, err
	}
	out := mergeReview(merged, &report)
	if report.Cached {
		out.ReusedVerify = &ReusedVerification{TreeHash: report.TreeHash}
		for _, step := range report.VerifySteps {
			if step.Status == "passed" {
				out.ReusedVerify.Steps = append(out.ReusedVerify.Steps, step.Name)
			}
		}
	}
	m.mu.Lock()
	t.MergeCommit = merged.Commit
	t.PRStatus, t.report, t.conflict, t.verification = "merged", &report, nil, nil
	t.receipt = report.Receipt(diff.BaseHead)
	m.transition(t, "local PR: merged")
	m.mu.Unlock()
	if options.Cleanup {
		unlock := m.git.Lock(w.Repo)
		err := m.git.Cleanup(context.WithoutCancel(ctx), w, false)
		unlock()
		if err != nil {
			out.CleanupError = err.Error()
		} else {
			m.markCleaned(t)
			out.Cleaned = true
		}
	}
	return out, nil
}

func mergeReview(result worktree.MergeResult, report *gate.Report) ReviewMerge {
	report = report.Clone()
	return ReviewMerge{MergeResult: *result.Clone(), Gate: report, HardErrors: report.HardErrors, OpenWarnings: report.Warnings}
}

func (m *Manager) markCleaned(t *task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t.Cleaned = true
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
