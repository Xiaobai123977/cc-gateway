package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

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
	protocol := ""
	if m.workerURL != "" {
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
		t.scope, err = tree.TaskScope(t.NodeIDs)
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
	if m.workerURL != "" {
		if err = m.git.InstallWorkerHook(ctx, w, []byte(workerHookSettings)); err != nil {
			return err
		}
		w.WorkerHook = true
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
	ReusedVerify    *ReusedVerification `json:"-"`
	Gate            *gate.Report        `json:"gate_report,omitempty"`
	Cleaned         bool                `json:"cleaned_up"`
	CleanupError    string              `json:"cleanup_error,omitempty"`
	Stage           string              `json:"stage,omitempty"`
	VerifySkipped   bool                `json:"verify_skipped,omitempty"`
	HardErrors      []string            `json:"hard_errors"`
	OpenWarnings    []gate.Warning      `json:"open_warnings"`
	HandledWarnings []gate.Warning      `json:"handled_warnings"`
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
	original, err := m.trackedTopology(ctx, w.Repo, w.BaseCommit)
	if err != nil && !errors.Is(err, topology.ErrMissing) {
		return worktree.Diff{}, gate.Report{}, nil, nil, err
	}
	diff, err := m.git.Diff(ctx, w, 0)
	if err != nil {
		return diff, gate.Report{}, original, nil, err
	}
	// Compare the task tree with its own immutable baseline. Merge separately
	// checks the actual candidate against the current base branch.
	baseline, err := m.commitDebt(ctx, w.Repo, w.BaseCommit, original)
	if err != nil {
		return diff, gate.Report{}, original, nil, err
	}
	candidate, report, err := gate.ReviewTopology(ctx, w.Path, diff.TreeHash, original, baseline, diff.Tracked, diff.Files, diff.PathErrors, t.NodeIDs)
	report.VerifyChange = len(report.TopologyErrors) == 0 && topology.VerifyPlansChanged(original, candidate)
	report.AddConflict(diff.Conflict)
	return diff, report, original, candidate, err
}

func (m *Manager) saveReview(t *task, status string, report *gate.Report, conflict *worktree.MergeResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.submission != nil && report != nil && report.TreeHash != "" {
		if t.submission.TreeHash != report.TreeHash || report.VerifyStatus == "failed" || len(report.HardErrors) != 0 {
			t.invalidateSubmission()
		} else if t.Submitted && (status == "gate_passed" || status == "warnings_open") {
			status = "submitted"
		}
	}
	t.PRStatus, t.report, t.conflict = status, report, conflict
	if report != nil && !report.CheckedAt.IsZero() {
		t.receipt = report
		if t.submissionReceipt != nil && report.VerifyStatus == "failed" &&
			t.submissionReceipt.Matches(report.TreeHash, report.PlanHash) {
			t.submissionReceipt = nil
		}
	}
	t.verification = nil
	m.transition(t, "local PR: "+status)
}

type DispositionRequest struct {
	WarningID string `json:"warning_id"`
	Action    string `json:"action" jsonschema:"Use ignore to acknowledge the warning"`
	Reason    string `json:"reason" jsonschema:"Non-empty reason for accepting this warning on the current tree"`
}

func reviewStatus(report gate.Report) string {
	if report.Passed && report.OpenWarningCount == 0 {
		return "gate_passed"
	}
	return "warnings_open"
}

func (m *Manager) applyDispositions(t *task, report *gate.Report, requests []DispositionRequest) error {
	pending := make(map[string]gate.WarningDisposition, len(requests))
	for _, req := range requests {
		reason := strings.TrimSpace(req.Reason)
		if reason == "" || strings.ContainsRune(reason, 0) {
			return errors.New("warning disposition requires a nonempty reason without NUL characters")
		}
		if req.Action != "ignore" {
			return errors.New("warning disposition action must be ignore")
		}
		if report.TreeHash == "" || !slices.ContainsFunc(report.Warnings, func(w gate.Warning) bool { return w.ID == req.WarningID }) {
			return fmt.Errorf("warning %q is not present on the current tree", req.WarningID)
		}
		if _, duplicate := pending[req.WarningID]; duplicate {
			return fmt.Errorf("duplicate disposition for warning %q", req.WarningID)
		}
		pending[req.WarningID] = gate.WarningDisposition{
			Action: req.Action, Reason: reason, Actor: "main_agent", TreeHash: report.TreeHash, HandledAt: time.Now().UTC(),
		}
	}
	if len(pending) > 0 {
		m.mu.Lock()
		defer m.mu.Unlock()
		if err := m.persistDispositions(t, pending); err != nil {
			return err
		}
	}
	report.ApplyDispositions(t.dispositions)
	return nil
}

var errGate = errors.New("merged topology could not be parsed")

type MergeOptions struct {
	Cleanup, Confirmed, SkipVerify bool
	Dispositions                   []DispositionRequest
	ApproveWorkerReasons           bool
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
	unlock := m.git.Lock(w.Repo)
	defer unlock()
	diff, report, original, candidate, err := m.review(ctx, t)
	if err != nil {
		m.saveReview(t, reviewStatus(report), &report, nil)
		return ReviewMerge{}, err
	}
	if len(report.HardErrors) != 0 || len(report.BlockingDebt) != 0 {
		return m.rejectMerge(t, &report, "static", diff.Conflict), nil
	}
	plan, source, err := declaredVerifyPlan(original, candidate, report.VerifyChange, t.NodeIDs)
	report.VerifySource = source
	if err == nil && source == "candidate" {
		prior := t.receipt
		if options.SkipVerify || prior == nil || prior.VerifySource != source || !prior.VerifyApproved ||
			(prior.VerifyStatus != "passed" && !(len(plan) == 0 && prior.VerifyStatus == "skipped")) || prior.VerifySkipped ||
			!prior.Matches(report.TreeHash, gate.PlanHash(plan)) || prior.VerifyEnv != gate.VerificationEnvironment() {
			report.VerifyStatus = "approval_required"
			report.ApplyDispositions(t.dispositions)
			return m.rejectMerge(t, &report, "verify", diff.Conflict), nil
		}
		report.VerifyApproved = true
	}
	if err != nil {
		report.HardErrors = append(report.HardErrors, runner.Clip("Cannot resolve merge verification: "+err.Error(), 512))
		report.ApplyDispositions(t.dispositions)
		return m.rejectMerge(t, &report, "verify", diff.Conflict), nil
	}
	if len(plan) > 0 && !options.SkipVerify {
		if err := m.checkReviewTree(ctx, m.reviewTree(ctx, t), report.TreeHash); err != nil {
			return ReviewMerge{}, err
		}
	}
	report, err = m.runVerification(ctx, t, m.reviewTree(ctx, t), report, plan, false, options.SkipVerify)
	if err != nil {
		m.saveReview(t, reviewStatus(report), &report, nil)
		return ReviewMerge{}, err
	}
	var reused *ReusedVerification
	if report.Cached {
		reused = &ReusedVerification{TreeHash: report.TreeHash}
		for _, step := range report.VerifySteps {
			if step.Status == "passed" {
				reused.Steps = append(reused.Steps, step.Name)
			}
		}
	}
	if err := m.applyDispositions(t, &report, t.workerReasons(&report, slices.Clone(options.Dispositions), options.ApproveWorkerReasons)); err != nil {
		return ReviewMerge{}, err
	}
	if reviewStatus(report) != "gate_passed" {
		stage := "static"
		if slices.ContainsFunc(report.Warnings, func(w gate.Warning) bool { return w.Status == "open" && w.Code == "verify_failed" }) {
			stage = "verify"
		}
		out := m.rejectMerge(t, &report, stage, diff.Conflict)
		out.ReusedVerify = reused
		return out, nil
	}
	if err := m.git.CommitSnapshot(ctx, w, message, len(diff.Files) == 0 && len(report.Warnings) > 0); err != nil {
		m.saveReview(t, "gate_passed", &report, nil)
		return ReviewMerge{}, err
	}
	if message == "" {
		message = "Merge cc-gateway task " + w.ID
	}
	var trailers []string
	for i := range report.Warnings {
		warning := &report.Warnings[i]
		if d := warning.Disposition; d != nil {
			reason := strings.Join(strings.Fields(d.Reason), " ")
			trailers = append(trailers, fmt.Sprintf("Cc-Gateway-Handled-Warning: %s (%s/%s): %s", warning.ID, warning.Code, d.Action, reason))
		}
	}
	if len(trailers) > 0 {
		message = strings.TrimRight(message, "\r\n") + "\n\n" + strings.Join(trailers, "\n")
	}
	verifyCandidate := func(ctx context.Context, candidate worktree.MergedTree) error {
		if diff.BaseHead == w.BaseCommit && candidate.Hash != report.TreeHash {
			return errors.New("merge tree differs from the verified task tree")
		}
		if diff.BaseHead == w.BaseCommit {
			return nil
		}
		baseTree, err := m.trackedTopology(ctx, w.Repo, diff.BaseHead)
		if err != nil && !errors.Is(err, topology.ErrMissing) {
			return err
		}
		finalTree, topologyErr := m.trackedTopology(ctx, w.Repo, candidate.Commit)
		if topologyErr != nil && !errors.Is(topologyErr, topology.ErrMissing) {
			topologyErr = fmt.Errorf("Merged topology: %w", topologyErr)
		}
		report.CheckFinalTopology(finalTree, baseTree, topologyErr)
		if len(report.HardErrors) > 0 {
			return errGate
		}
		if topology.VerifyPlansChanged(baseTree, finalTree) || topology.VerifyPlansChanged(original, baseTree) {
			report.HardErrors = append(report.HardErrors, "Verification policy changed on the combined tree. Update the task from the current base and approve the new task tree.")
			report.ApplyDispositions(t.dispositions)
			return errGate
		}
		baseDebt, err := m.commitDebt(ctx, w.Repo, diff.BaseHead, baseTree)
		if err != nil {
			return err
		}
		finalDebt, err := m.commitDebt(ctx, w.Repo, candidate.Commit, finalTree)
		if err != nil {
			return err
		}
		changes, err := m.git.ChangedFiles(ctx, w.Repo, diff.BaseHead, candidate.Hash)
		if err != nil {
			return err
		}
		report.ReviewFinalDebt(baseDebt, finalDebt, changes)
		report.ApplyDispositions(t.dispositions)
		if len(report.BlockingDebt) > 0 {
			return errGate
		}
		return nil
	}
	checks := worktree.MergeChecks{BaseHead: diff.BaseHead, TreeHash: report.TreeHash, VerifyCandidate: verifyCandidate}
	merged, err := m.git.Merge(ctx, w, message, checks)
	if errors.Is(err, errGate) {
		out := m.rejectMerge(t, &report, "static", diff.Conflict)
		out.ReusedVerify = reused
		return out, nil
	}
	if err != nil {
		m.saveReview(t, "gate_passed", &report, nil)
		return ReviewMerge{}, err
	}
	if merged.Status == "conflict" {
		report.AddConflict(&merged)
		report.ApplyDispositions(t.dispositions)
		m.saveReview(t, merged.Status, &report, &merged)
		out := mergeReview(merged, &report)
		out.ReusedVerify = reused
		return out, nil
	}
	out := mergeReview(merged, &report)
	out.ReusedVerify = reused
	m.mu.Lock()
	t.MergeCommit = merged.Commit
	t.PRStatus, t.report, t.conflict, t.verification = "merged", &report, nil, nil
	t.receipt = &report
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

func (m *Manager) rejectMerge(t *task, report *gate.Report, stage string, conflict *worktree.MergeResult) ReviewMerge {
	m.saveReview(t, "warnings_open", report, conflict)
	result := worktree.MergeResult{Status: "warnings_open"}
	if conflict != nil {
		result.Status = "conflict"
		result.ConflictingFiles, result.ConflictSummary = conflict.ConflictingFiles, conflict.ConflictSummary
	}
	out := mergeReview(result, report)
	out.Stage = stage
	return out
}

func mergeReview(result worktree.MergeResult, report *gate.Report) ReviewMerge {
	out := ReviewMerge{MergeResult: result, Gate: report, VerifySkipped: report.VerifySkipped,
		HardErrors: report.HardErrors, OpenWarnings: []gate.Warning{}, HandledWarnings: []gate.Warning{}}
	for _, w := range report.Warnings {
		if w.Status == "handled" {
			out.HandledWarnings = append(out.HandledWarnings, w)
		} else {
			out.OpenWarnings = append(out.OpenWarnings, w)
		}
	}
	return out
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
