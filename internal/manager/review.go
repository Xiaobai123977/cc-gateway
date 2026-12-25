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

type commitTopologyCall struct {
	done chan struct{}
	tree *topology.Topology
	err  error
}

type commitTopologyCache struct {
	mu       sync.Mutex
	entries  []commitTopologyEntry
	inflight map[commitTopologyKey]*commitTopologyCall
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
	var call *commitTopologyCall
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cache.mu.Lock()
		for i, entry := range cache.entries {
			if entry.key == key {
				copy(cache.entries[1:i+1], cache.entries[:i])
				cache.entries[0] = entry
				cache.mu.Unlock()
				return entry.tree, entry.err
			}
		}
		if existing := cache.inflight[key]; existing != nil {
			cache.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-existing.done:
			}
			if existing.err != nil && !errors.Is(existing.err, topology.ErrMissing) &&
				(errors.Is(existing.err, context.Canceled) || errors.Is(existing.err, context.DeadlineExceeded)) {
				continue
			}
			return existing.tree, existing.err
		}
		if cache.inflight == nil {
			cache.inflight = make(map[commitTopologyKey]*commitTopologyCall)
		}
		call = &commitTopologyCall{done: make(chan struct{})}
		cache.inflight[key] = call
		cache.mu.Unlock()
		break
	}

	var tree *topology.Topology
	var err error
	defer func() {
		call.tree, call.err = tree, err
		cache.mu.Lock()
		delete(cache.inflight, key)
		if err == nil || errors.Is(err, topology.ErrMissing) {
			const capacity = 64
			pos := len(cache.entries)
			for i, entry := range cache.entries {
				if entry.key == key {
					pos = i
					break
				}
			}
			if pos == len(cache.entries) && len(cache.entries) < capacity {
				cache.entries = append(cache.entries, commitTopologyEntry{})
			}
			pos = min(pos, len(cache.entries)-1)
			copy(cache.entries[1:pos+1], cache.entries[:pos])
			cache.entries[0] = commitTopologyEntry{key: key, tree: tree, err: err}
		}
		cache.mu.Unlock()
		close(call.done)
	}()

	source, readErr := m.git.ReadTopology(ctx, repo, ref)
	if readErr != nil {
		err = readErr
		return nil, err
	}
	tree, err = topology.ReadSource(source)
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
	budget := systemPromptBudget - len(t.systemPrompt) - 4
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
	t.mu.Lock()
	defer t.mu.Unlock()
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
	t.mu.Lock()
	if t.reviewCancel != nil {
		t.reviewCancel()
		t.reviewCancel = nil
	}
	t.busy = false
	t.mu.Unlock()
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
	t.mu.Lock()
	defer t.mu.Unlock()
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
	m.transitionLocked(t, "local PR: "+status)
}

func reviewStatus(report gate.Report) string {
	if report.Passed {
		return "gate_passed"
	}
	return "gate_failed"
}

type MergeOptions struct {
	Cleanup bool
}

// finalReview checks the exact commit that would land, starting from the
// current base. The task report keeps its initial findings and gains final-tree
// debt statistics, so a combined-tree failure can be sent back to the worker.
func (m *Manager) finalReview(ctx context.Context, w worktree.Workspace, base string, candidate worktree.MergedTree, report *gate.Report) (*topology.Topology, *topology.Topology, []worktree.Change, error) {
	baseTree, err := m.trackedTopology(ctx, w.Repo, base)
	if err != nil && !errors.Is(err, topology.ErrMissing) {
		return nil, nil, nil, err
	}
	finalTree, topologyErr := m.trackedTopology(ctx, w.Repo, candidate.Commit)
	report.CheckFinalTopology(finalTree, baseTree, topologyErr)
	if len(report.HardErrors) != 0 {
		report.UpdateStatus()
		return baseTree, finalTree, nil, nil
	}
	baseDebt, err := m.commitDebt(ctx, w.Repo, base, baseTree)
	if err != nil {
		return nil, nil, nil, err
	}
	finalDebt, err := m.commitDebt(ctx, w.Repo, candidate.Commit, finalTree)
	if err != nil {
		return nil, nil, nil, err
	}
	changes, err := m.git.ChangedFiles(ctx, w.Repo, base, candidate.Hash)
	if err != nil {
		return nil, nil, nil, err
	}
	report.ReviewFinalDebt(baseDebt, finalDebt, changes)
	return baseTree, finalTree, changes, nil
}

func (m *Manager) checkIsolated(ctx context.Context, t *task, message string, committing bool, options VerifyOptions) (worktree.Diff, gate.Report, worktree.MergeCandidate, error) {
	w := *t.workspace
	diff, report, original, candidate, err := m.review(ctx, t)
	var prepared worktree.MergeCandidate
	if err != nil {
		return diff, report, prepared, err
	}
	target := taskTree{root: w.Path, git: true, excluded: w.LinkedPaths}
	changes := diff.Files
	if report.Passed {
		if committing {
			if err = m.git.CommitSnapshot(ctx, w, message); err != nil {
				return diff, report, prepared, err
			}
		}
		prepared, diff.Conflict, err = m.git.PrepareMerge(ctx, w, diff.BaseHead, diff.TreeHash, message, committing)
		if err != nil {
			return diff, report, prepared, err
		}
		report.AddConflict(diff.Conflict)
		if report.Passed {
			target = taskTree{root: prepared.Dir, git: true, excluded: w.LinkedPaths}
			advanced := diff.BaseHead != w.BaseCommit
			if !advanced && prepared.Hash != diff.TreeHash {
				return diff, report, prepared, worktree.ErrMergeChanged
			}
			if advanced {
				report.TreeHash = prepared.Hash
				original, candidate, changes, err = m.finalReview(ctx, w, diff.BaseHead, prepared.MergedTree, &report)
				if err != nil {
					return diff, report, prepared, err
				}
			}
		}
	}
	report, err = m.finishVerification(ctx, t, target, report, original, candidate, diff.BaseHead, changes, options)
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
	diff, report, candidate, err := m.checkIsolated(ctx, t, message, true, VerifyOptions{})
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
	t.mu.Lock()
	t.MergeCommit = merged.Commit
	t.PRStatus, t.report, t.conflict, t.verification = "merged", &report, nil, nil
	t.receipt = report.Receipt(diff.BaseHead)
	m.transitionLocked(t, "local PR: merged")
	t.mu.Unlock()
	if options.Cleanup {
		err := m.git.Cleanup(context.WithoutCancel(ctx), w, true)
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
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Cleaned = true
	m.transitionLocked(t, "local PR: worktree cleaned up")
}

func (m *Manager) Cleanup(ctx context.Context, id string, force bool) error {
	m.mu.Lock()
	t, err := m.find(id)
	m.mu.Unlock()
	already := false
	if err == nil {
		t.mu.Lock()
		already = t.Cleaned
		t.mu.Unlock()
	}
	if already {
		return nil
	}
	t, err = m.reviewTask(id, false)
	if err != nil {
		return err
	}
	defer m.finishReview(t)
	w := *t.workspace
	if err := m.git.Cleanup(ctx, w, force); err != nil {
		return err
	}
	m.markCleaned(t)
	return nil
}
