package manager

import (
	"context"
	"errors"
	"io/fs"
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
	w, err := m.git.Create(ctx, repo, t.ID)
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
	if err := ctx.Err(); err != nil {
		return err
	}
	t.workspace, t.WorktreePath, t.Branch, t.PRStatus = &w, w.Path, w.Branch, "unmerged"
	t.key = workdirKey(w.RunDir)
	return nil
}

type ReviewMerge struct {
	worktree.MergeResult
	Gate         *gate.Report `json:"gate_report,omitempty"`
	Cleaned      bool         `json:"cleaned_up"`
	CleanupError string       `json:"cleanup_error,omitempty"`
	HardErrors   []string     `json:"hard_errors,omitempty"`
}

func (m *Manager) reviewTask(id string, merge bool) (*task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.find(id)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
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
	t.mu.Lock()
	if t.reviewCancel != nil {
		t.reviewCancel()
		t.reviewCancel = nil
	}
	t.busy = false
	t.mu.Unlock()
	m.workers.Done()
}

func (m *Manager) reviewContext(parent context.Context, t *task) context.Context {
	ctx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	closing := m.closing
	t.mu.Lock()
	if closing {
		cancel()
	}
	t.reviewCancel = cancel
	t.mu.Unlock()
	m.mu.Unlock()
	return ctx
}

func (m *Manager) mergeLock(repo worktree.Repo) func() {
	key := workdirKey(filepath.Clean(repo.Root))
	value, _ := m.mergeLocks.LoadOrStore(key, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

func (m *Manager) saveReview(t *task, status string, report *gate.Report, conflict *worktree.MergeResult) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.submission != nil && report != nil && report.TreeHash != "" &&
		(t.submission.TreeHash != report.TreeHash || status == "gate_failed" || status == "conflict") {
		t.invalidateSubmission()
	}
	if t.Submitted && status == "gate_passed" {
		status = "submitted"
	}
	t.PRStatus, t.report, t.conflict = status, report, conflict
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

// Merge serializes per-repository merges using zero-checkout `git merge-tree --write-tree`
// (~20ms), verifies the merged commit tree against the diff gate and probe.json ledger,
// atomically publishes the ref, and cleans up the temporary worktree outside the lock.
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

	var (
		out      ReviewMerge
		mergedOK bool
	)

	err = func() error {
		unlock := m.mergeLock(w.Repo)
		defer unlock()

		// 1. Commit any pending edits in the task worktree.
		if err := m.git.CommitSnapshot(ctx, w, message); err != nil {
			return err
		}

		// 2. Read latest base branch HEAD and task worktree tree hash.
		base, err := m.git.ResolveCommit(ctx, w.Repo, "refs/heads/"+w.BaseBranch)
		if err != nil {
			return err
		}
		_, taskTree, err := m.git.WorktreeTree(ctx, w)
		if err != nil {
			return err
		}

		// 3. Zero-checkout merge in Git object database (~20ms).
		candidate, conflict, err := m.git.PrepareMerge(ctx, w, base, taskTree, message, true)
		if err != nil {
			return err
		}
		if conflict != nil {
			report := gate.Report{TreeHash: taskTree}
			report.AddConflict(conflict)
			m.saveReview(t, "conflict", &report, conflict)
			out = mergeReview(*conflict, &report)
			return nil
		}

		// 4. Millisecond diff-focused gate check on the merged CommitTree.
		baseTree, err := m.trackedTopology(ctx, w.Repo, base)
		if err != nil && !errors.Is(err, topology.ErrMissing) {
			return err
		}
		finalTree, topoErr := m.trackedTopology(ctx, w.Repo, candidate.Commit)
		if errors.Is(topoErr, topology.ErrMissing) {
			finalTree, topoErr = nil, nil
		}
		commitTree, err := m.git.OpenCommitTree(ctx, w.Repo, candidate.Commit)
		if err != nil {
			return err
		}
		var probes topology.ProbeDocument
		var probeErr error
		if data, readErr := commitTree.ReadFile(topology.DirProbeJSONFile); readErr == nil {
			probes, probeErr = topology.DecodeProbeDocumentStrict(data)
		} else if !errors.Is(readErr, fs.ErrNotExist) {
			probeErr = readErr
		}
		regularFiles := commitTree.RegularFiles()
		if closeErr := commitTree.Close(); closeErr != nil {
			return closeErr
		}
		changes, err := m.git.ChangedFiles(ctx, w.Repo, base, candidate.Hash)
		if err != nil {
			return err
		}
		report := gate.ReviewDiff(ctx, "", candidate.Hash, baseTree, finalTree, probes, regularFiles, changes)
		gate.ApplyChecksDelta(&report, m.trackedProbeDocument(ctx, w.Repo, base))
		if topoErr != nil {
			report.AddTopologyError(topoErr)
		}
		if probeErr != nil {
			report.HardErrors = append(report.HardErrors, probeErr.Error())
			report.UpdateStatus()
		}
		if !report.Passed {
			m.saveReview(t, "gate_failed", &report, nil)
			out = mergeReview(worktree.MergeResult{Status: "gate_failed"}, &report)
			return nil
		}

		// 5. Atomically publish the merge commit to the base branch.
		merged, err := m.git.PublishMerge(ctx, w, candidate)
		if err != nil {
			m.saveReview(t, "gate_passed", &report, nil)
			return err
		}
		t.mu.Lock()
		t.MergeCommit = merged.Commit
		t.PRStatus, t.report, t.conflict = "merged", &report, nil
		m.transitionLocked(t, "local PR: merged")
		t.mu.Unlock()
		out = mergeReview(merged, &report)
		mergedOK = true
		return nil
	}()
	if err != nil || !mergedOK {
		return out, err
	}

	// 6. Clean up temporary worktree and branch OUTSIDE the per-repo merge lock.
	if options.Cleanup {
		if cleanErr := m.git.Cleanup(context.WithoutCancel(ctx), w, true); cleanErr != nil {
			out.CleanupError = cleanErr.Error()
		} else {
			m.markCleaned(t)
			out.Cleaned = true
		}
	}
	return out, nil
}

func mergeReview(result worktree.MergeResult, report *gate.Report) ReviewMerge {
	report = report.Clone()
	return ReviewMerge{MergeResult: *result.Clone(), Gate: report, HardErrors: report.HardErrors}
}

func (m *Manager) trackedProbeDocument(ctx context.Context, repo worktree.Repo, ref string) topology.ProbeDocument {
	if ref == "" {
		return topology.ProbeDocument{}
	}
	tree, err := m.git.OpenCommitTree(ctx, repo, ref)
	if err != nil {
		return topology.ProbeDocument{}
	}
	defer tree.Close()
	data, err := tree.ReadFile(topology.DirProbeJSONFile)
	if err != nil {
		return topology.ProbeDocument{}
	}
	return topology.DecodeProbeDocument(data)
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
