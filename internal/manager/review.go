package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type committedTopologySource struct {
	ctx  context.Context
	git  *worktree.Git
	repo worktree.Repo
	ref  string
}

func (s committedTopologySource) ReadFile(name string) ([]byte, error) {
	return s.git.ReadFile(s.ctx, s.repo, s.ref, name)
}

func (s committedTopologySource) ListDir(prefix string) ([]string, error) {
	return s.git.ListFiles(s.ctx, s.repo, s.ref, prefix)
}

func (m *Manager) trackedTopology(ctx context.Context, repo worktree.Repo, ref string) (*topology.Topology, error) {
	return topology.ReadSource(committedTopologySource{ctx, &m.git, repo, ref})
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
	t.approvedProbes = m.committedProbeWarnings(ctx, repo, w.BaseCommit)
	t.workspace, t.WorktreePath, t.Branch, t.PRStatus = &w, w.Path, w.Branch, "unmerged"
	t.key = workdirKey(w.RunDir)
	return nil
}

type TopologyView struct {
	RepoRoot        string                      `json:"repo_root"`
	RootName        string                      `json:"-"`
	Nodes           []topology.ViewNode         `json:"nodes"`
	Legend          topology.Legend             `json:"legend"`
	AuxiliaryPaths  []string                    `json:"auxiliary_paths,omitempty"`
	RelatedEdges    []topology.Edge             `json:"related_edges,omitempty"`
	Diagnostics     []topology.Diagnostic       `json:"diagnostics,omitempty"`
	Valid           *bool                       `json:"valid,omitempty"`
	Errors          []string                    `json:"validation_errors,omitempty"`
	Layout          string                      `json:"layout,omitempty"`
	Granularity     string                      `json:"granularity,omitempty"`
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
	repo, err := m.git.Detect(ctx, dir, "")
	if err != nil {
		return TopologyView{}, err
	}
	out := TopologyView{RepoRoot: repo.Root}
	index, err := m.topologyIndex.Load(repo.Root)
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
	out.Layout, out.Granularity, out.ShardCount = stats.Layout, stats.Granularity, stats.ShardCount
	out.DepsFile, out.DependencyCount = stats.DepsFile, stats.DependencyCount
	if len(tree.Nodes) == 1 {
		out.RootName = tree.Nodes[0].Name
	}
	occupied := m.topologyOccupancy(repo.Root)
	out.Nodes, out.Node, out.Ancestors, err = index.View(id, depth, func(id string) bool { return occupied[id] })
	if err != nil {
		return out, err
	}
	if id != "" {
		out.Dependencies = index.SubtreeDeps(id)
	}
	out.Legend = index.Legend()
	out.AuxiliaryPaths = tree.AuxiliaryPaths
	out.Diagnostics = index.ViewDiagnostics(repo.Root, id, depth)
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

type DiffResult struct {
	worktree.Diff
	gate.WarningSummary
	Contract  *topology.Contract `json:"contract,omitempty"`
	Gate      gate.Report        `json:"gate_report"`
	LastGate  *gate.Report       `json:"last_gate_report,omitempty"`
	GateStale bool               `json:"gate_stale"`
}

type ReviewMerge struct {
	worktree.MergeResult
	ReusedVerify      *ReusedVerification      `json:"-"`
	IncrementalVerify *IncrementalVerification `json:"-"`
	Gate              *gate.Report             `json:"gate_report,omitempty"`
	Cleaned           bool                     `json:"cleaned_up"`
	CleanupError      string                   `json:"cleanup_error,omitempty"`
	Stage             string                   `json:"stage,omitempty"`
	VerifySkipped     bool                     `json:"verify_skipped,omitempty"`
	HardErrors        []string                 `json:"hard_errors"`
	OpenWarnings      []gate.Warning           `json:"open_warnings"`
	HandledWarnings   []gate.Warning           `json:"handled_warnings"`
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
	original, err := m.trackedTopology(ctx, w.Repo, w.BaseCommit)
	if err != nil && !errors.Is(err, topology.ErrMissing) && len(t.NodeIDs) != 0 {
		return DiffResult{}, err
	}
	diff, report, err := (gate.Gate{Git: &m.git}).ReviewNodes(ctx, w, original, t.NodeIDs, maxBytes, confirmed)
	report.TrustProbeWarnings(t.approvedProbes)
	report.ApplyDispositions(nil)
	return DiffResult{Diff: diff, Contract: t.contract, Gate: report, WarningSummary: report.WarningSummary}, err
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

func (m *Manager) Diff(ctx context.Context, id string, maxBytes int) (DiffResult, error) {
	return m.diffWithDispositions(ctx, id, maxBytes, nil)
}

type DispositionRequest struct {
	WarningID string `json:"warning_id"`
	Action    string `json:"action" jsonschema:"Use ignore to acknowledge the warning"`
	Reason    string `json:"reason" jsonschema:"Non-empty reason for accepting this warning on the current tree"`
}

func (m *Manager) HandleWarnings(ctx context.Context, id string, dispositions []DispositionRequest) (DiffResult, error) {
	if len(dispositions) == 0 {
		return DiffResult{}, errors.New("dispositions must contain at least one warning")
	}
	return m.diffWithDispositions(ctx, id, 0, dispositions)
}

func (m *Manager) diffWithDispositions(ctx context.Context, id string, maxBytes int, dispositions []DispositionRequest) (DiffResult, error) {
	t, err := m.reviewTask(id, false)
	if err != nil {
		return DiffResult{}, err
	}
	defer m.finishReview(t)
	ctx = m.reviewContext(ctx, t)
	out, err := m.review(ctx, t, maxBytes, false)
	if err != nil {
		return out, err
	}
	if prior := t.receipt; prior != nil {
		out.LastGate = prior
		out.GateStale = out.Gate.TreeHash != prior.TreeHash
		if !out.GateStale {
			out.Gate.PlanHash, out.Gate.CheckedAt = prior.PlanHash, prior.CheckedAt
			out.Gate.VerifyStatus, out.Gate.VerifySkipped = prior.VerifyStatus, prior.VerifySkipped
			out.Gate.VerifySteps, out.Gate.LogRun, out.Gate.Cached = prior.VerifySteps, prior.LogRun, prior.Cached
			out.Gate.VerifyError = prior.VerifyError
			out.Gate.CopyVerificationWarnings(prior)
		}
	}
	if err := m.checkTree(ctx, t.workspace.Path, t.workspace.ExcludedPaths(), out.Gate.TreeHash); err != nil {
		return out, err
	}
	t.workerReasons(&out.Gate, nil, false)
	if err := m.applyDispositions(t, &out.Gate, dispositions); err != nil {
		return out, err
	}
	out.WarningSummary = out.Gate.WarningSummary
	if t.PRStatus != "merged" {
		m.saveReview(t, reviewStatus(out.Gate), &out.Gate, out.Conflict)
	}
	return out, nil
}

func reviewStatus(report gate.Report) string {
	if report.Passed {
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

func (m *Manager) Merge(ctx context.Context, id, message string, cleanup, confirmed bool) (ReviewMerge, error) {
	return m.MergeWithOptions(ctx, id, message, MergeOptions{Cleanup: cleanup, Confirmed: confirmed})
}

type MergeOptions struct {
	Cleanup, Confirmed, SkipVerify bool
	Dispositions                   []DispositionRequest
	ApproveWorkerReasons           bool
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
	diff, err := m.review(ctx, t, 0, options.Confirmed)
	report := diff.Gate
	if err != nil {
		m.saveReview(t, reviewStatus(report), &report, nil)
		return ReviewMerge{}, err
	}
	if len(report.HardErrors) != 0 {
		return m.rejectMerge(t, &report, "static", diff.Conflict), nil
	}
	plan, err := m.loadMergePlan(ctx, w, t.NodeIDs, diff.Diff, options.SkipVerify)
	if err != nil {
		report.HardErrors = append(report.HardErrors, invalidMergePlan(err))
		report.ApplyDispositions(t.dispositions)
		return m.rejectMerge(t, &report, "verify", diff.Conflict), nil
	}
	var reused *ReusedVerification
	var incremental *IncrementalVerification
	if diff.BaseHead == w.BaseCommit || options.SkipVerify {
		report, reused, incremental, err = m.mergeVerification(ctx, t, report, plan, w.Path, w.ExcludedPaths())
		if err != nil {
			m.saveReview(t, reviewStatus(report), &report, nil)
			return ReviewMerge{}, err
		}
	} else {
		report.CopyVerificationWarnings(t.receipt)
	}
	if err := m.applyDispositions(t, &report, t.workerReasons(&report, slices.Clone(options.Dispositions), options.ApproveWorkerReasons)); err != nil {
		return ReviewMerge{}, err
	}
	incrementalFailed := incremental != nil && incremental.Status == "failed"
	if !report.Passed || incrementalFailed && plan.reason != "base_unchanged_in_scope" {
		stage := "static"
		if incrementalFailed || len(report.HardErrors) == 0 && slices.ContainsFunc(report.Warnings, func(w gate.Warning) bool {
			return w.Status == "open" && w.Code == "verify_failed"
		}) {
			stage = "verify"
		}
		out := m.rejectMerge(t, &report, stage, diff.Conflict)
		out.ReusedVerify, out.IncrementalVerify = reused, incremental
		return out, nil
	}
	if diff.BaseHead == w.BaseCommit {
		if err := m.syncProbeWarnings(ctx, t, &report, m.reviewTree(ctx, t)); err != nil {
			m.saveReview(t, reviewStatus(report), &report, diff.Conflict)
			return ReviewMerge{}, err
		}
	}
	if err := m.git.CommitSnapshot(ctx, w, message, len(diff.Files) == 0 && len(report.Warnings) > 0); err != nil {
		m.saveReview(t, "gate_passed", &report, nil)
		return ReviewMerge{}, err
	}
	headTree, err := m.git.HeadTree(ctx, w.Path)
	if err != nil || headTree != report.TreeHash {
		m.saveReview(t, "gate_passed", &report, nil)
		return ReviewMerge{}, errors.Join(errors.New("committed tree differs from the reviewed tree; retry merge"), err)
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
	verifyTask := func() error {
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
		if out.BaseHead != diff.BaseHead {
			return errors.New("base branch changed during review; retry merge")
		}
		out.Gate.CopyVerificationWarnings(&report)
		t.workerReasons(&out.Gate, nil, false)
		out.Gate.ApplyDispositions(t.dispositions)
		report.HardErrors, report.Warnings, report.OpenWarningCount, report.Passed = out.Gate.HardErrors, out.Gate.Warnings, out.Gate.OpenWarningCount, out.Gate.Passed
		if !report.Passed {
			return errGate
		}
		return nil
	}
	verifyCandidate := func(ctx context.Context, candidate worktree.MergedTree) error {
		_, topologyErr := gate.ReadTopology(candidate.Dir)
		if topologyErr != nil && !errors.Is(topologyErr, topology.ErrMissing) {
			message := runner.Clip("Merged topology: "+topologyErr.Error(), 512)
			report.TopologyErrors = append(report.TopologyErrors, message)
			report.HardErrors = append(report.HardErrors, message)
			report.ApplyDispositions(t.dispositions)
			report.SetStaticChecks()
			return errGate
		}
		if diff.BaseHead == w.BaseCommit && candidate.Hash != report.TreeHash {
			return errors.New("merge tree differs from the verified task tree")
		}
		if plan.reason == "base_advanced" {
			// The merge candidate has its own receipt namespace and never lends
			// task-tree approvals to new verification failures.
			report.TreeHash = candidate.Hash
			var err error
			report, reused, incremental, err = m.mergeVerification(ctx, t, report, plan, candidate.Dir, w.LinkedPaths)
			if err != nil {
				return err
			}
			if incremental.Status == "failed" {
				report.Passed = false
				report.OpenWarningCount = 0
				for _, warning := range report.Warnings {
					if warning.Status == "open" {
						report.OpenWarningCount++
					}
				}
				return errGate
			}
		}
		return nil
	}
	checks := worktree.MergeChecks{VerifyTask: verifyTask, VerifyCandidate: verifyCandidate}
	if diff.BaseHead != w.BaseCommit {
		checks.PrepareProbe = func(ctx context.Context, candidate worktree.MergedTree) (string, error) {
			return m.prepareMergedProbeWarnings(ctx, t, &report, candidate, diff.BaseHead)
		}
	}
	merged, err := m.git.Merge(ctx, w, message, checks)
	if errors.Is(err, errGate) {
		stage := "static"
		if incremental != nil && incremental.Status == "failed" {
			stage = "verify"
		}
		out := m.rejectMerge(t, &report, stage, diff.Conflict)
		out.ReusedVerify, out.IncrementalVerify = reused, incremental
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
		return mergeReview(merged, &report), nil
	}
	out := mergeReview(merged, &report)
	out.ReusedVerify, out.IncrementalVerify = reused, incremental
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
