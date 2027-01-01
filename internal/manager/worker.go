package manager

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func workerProtocol(isolated bool) string {
	bash, ps := runner.WorkerCommands()
	handoff := "\nHandoff:\n" +
		"- Work freely in your assigned checkout. Before ending, run worker submit (do not run git commit manually). It checks only your current diff and .cc-topology/probe.json (never blocked by base branch advances).\n" +
		"- Once submission is accepted, stop editing and return a concise summary immediately.\n" +
		"- Do not call gateway MCP tools or merge into the base branch."
	if !isolated {
		handoff = "\nHandoff:\n" +
			"- Work freely in your assigned checkout. If you edited files and need gate validation, run worker submit before ending (do not run git commit manually).\n" +
			"- For pure read-only research/audits with no file changes, skip worker submit and return a concise summary directly.\n" +
			"- Do not call gateway MCP tools or merge into the base branch."
	}
	return "Gateway worker protocol. Use the prefix for your shell:\nBash: " + bash + "\nPowerShell: " + ps +
		"\nReference topology CLI (use this instead of blind grep/read across the repo):\n" +
		"- Find owners/symbols/paths: worker topology --mode lookup --query Q | --symbol S | --path P [--line N]\n" +
		"- Inspect node details (anchors, line spans, edges, deps, probe): worker topology --mode node --node-id ID [--node-ids A,B] [--limit N]\n" +
		"- Architecture skeleton & stats: worker topology --mode shallow [--depth N] [--offset N]\n" +
		"- External runtimes/libs/CLIs/env: worker topology --mode deps [--kind K] [--query Q]\n" +
		"- File-ownership gaps & passes: worker topology --mode coverage [--limit N] [--offset N]\n" +
		"- Authoring schema (works offline): worker topology --mode schema\n" +
		"- Full scenario help: worker topology --help\n" +
		"\nIncremental testing & .cc-topology/probe.json ledger:\n" +
		"- Test only what your change affects; do not blindly re-run unrelated passing suites. If an existing test is stale or hangs, fix the test first.\n" +
		"- Record actual test runs in .cc-topology/probe.json under checks ([{name,status,note}], status: passed|failed|untested).\n" +
		"- For any gate finding, either fix it or document the real reason in .cc-topology/probe.json under passes as an object map (NOT a string array): {\"passes\":{\"<target_or_path>\":{\"note\":\"...\"}}}.\n" +
		handoff
}

func (m *Manager) workerNavCard(ctx context.Context, taskID, dir string, nodes []string) string {
	if len(nodes) == 0 || dir == "" {
		return ""
	}
	root := dir
	if r, err := m.git.CheckoutRoot(ctx, dir); err == nil {
		root = r
	}
	index, err := m.topologyIndex.Load(root)
	if err != nil {
		if !errors.Is(err, topology.ErrMissing) {
			slog.Warn("worker navigation card skipped", "task_id", taskID, "root", root, "err", err)
		}
		return ""
	}
	occupied := m.topologyOccupancyExcept(root, taskID)
	probes := topology.LoadProbeDocument(root)
	return index.NavigationCard(nodes, probes, func(id string) bool { return occupied[id] })
}

type Submission struct {
	Submitted      bool                  `json:"submitted"`
	TreeHash       string                `json:"tree_hash,omitempty"`
	TouchedModules []string              `json:"touched_modules,omitempty"`
	DiffStat       string                `json:"diff_stat,omitempty"`
	Checks         []topology.CheckEntry `json:"checks,omitempty"`
	ChecksTotal    int                   `json:"checks_total,omitempty"`
	PassedFindings []gate.Finding        `json:"passed_findings,omitempty"`
	ProbeUpdated   bool                  `json:"probe_updated"`
}

func (s *Submission) clone() *Submission {
	if s == nil {
		return nil
	}
	out := *s
	out.TouchedModules = slices.Clone(s.TouchedModules)
	out.Checks = slices.Clone(s.Checks)
	out.PassedFindings = slices.Clone(s.PassedFindings)
	return &out
}

// ConfigureWorker sets the private worker endpoint.
func (m *Manager) ConfigureWorker(url, bin string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.workerURL, m.workerBin = url, bin
}

// workerTaskValid checks whether t is running with the matching worker token.
// Caller must hold m.mu and t.mu.
func (m *Manager) workerTaskValid(t *task, token string) bool {
	return t != nil && t.current != nil && t.Status == Running && t.current.ctx.Err() == nil && !m.closing &&
		token != "" && token == t.current.workerToken
}

var ErrWorkerAccess = errors.New("worker credentials are invalid or the round has ended")

func (t *task) invalidateSubmission() {
	t.Submitted, t.submission, t.submittedTree = false, nil, ""
	if t.PRStatus == "submitted" {
		t.PRStatus = "unmerged"
	}
}

func allFilesAsChanges(files []string) []worktree.Change {
	changes := make([]worktree.Change, len(files))
	for i, name := range files {
		changes[i] = worktree.Change{Path: name}
	}
	return changes
}

// SubmitWorker validates ONLY the worker's own checkout diff and repository
// ledger (.cc-topology/probe.json). It is completely decoupled from whether
// the base branch has been advanced by concurrent merges.
func (m *Manager) SubmitWorker(ctx context.Context, id, token string) (gate.Report, *Submission, error) {
	m.mu.Lock()
	t := m.tasks[id]
	if t == nil || m.closing {
		m.mu.Unlock()
		return gate.Report{}, nil, ErrWorkerAccess
	}
	t.mu.Lock()
	if !m.workerTaskValid(t, token) {
		t.mu.Unlock()
		m.mu.Unlock()
		return gate.Report{}, nil, ErrWorkerAccess
	}
	if t.busy {
		t.mu.Unlock()
		m.mu.Unlock()
		return gate.Report{}, nil, errors.New("a worker submission is already running")
	}
	t.busy = true
	t.invalidateSubmission()
	m.workers.Add(1)
	r := t.current
	done := make(chan struct{})
	r.submitDone = done
	ctx, cancel := context.WithCancel(ctx)
	t.reviewCancel = cancel
	t.mu.Unlock()
	m.mu.Unlock()
	defer close(done)
	defer m.finishReview(t)
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()

	report, submission, submittedTree, _, err := m.evaluateSubmission(ctx, t)

	m.mu.Lock()
	defer m.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if !m.workerTaskValid(t, token) {
		return report, nil, ErrWorkerAccess
	}
	t.report, t.conflict, t.PRStatus = report.Clone(), nil, reviewStatus(report)
	if err != nil || submission == nil {
		t.PRStatus = "gate_failed"
		m.transitionLocked(t, "worker submission: "+t.PRStatus)
		return report, nil, err
	}
	t.Submitted, t.submission, t.submittedTree = true, submission, submittedTree
	t.PRStatus = "submitted"
	m.transitionLocked(t, "worker submission: "+t.PRStatus)
	return report, submission.clone(), nil
}

func (m *Manager) evaluateSubmission(ctx context.Context, t *task) (gate.Report, *Submission, string, bool, error) {
	var (
		err           error
		root          string
		treeHash      string
		files         []string
		changes       []worktree.Change
		original      *topology.Topology
		candidate     *topology.Topology
		topoErr       error
		probes        topology.ProbeDocument
		baseProbes    topology.ProbeDocument
		probeErr      error
		report        gate.Report
		submittedTree string
	)

	if t.workspace != nil {
		w := *t.workspace
		root = w.Path
		var diff worktree.Diff
		diff, err = m.git.Diff(ctx, w)
		if err == nil {
			treeHash, files, changes = diff.TreeHash, diff.SnapshotFiles, diff.Files
			submittedTree = diff.TreeHash
			original, err = m.trackedTopology(ctx, w.Repo, diff.Ancestor)
			if errors.Is(err, topology.ErrMissing) {
				original, err = nil, nil
			}
			if err == nil {
				baseProbes = m.trackedProbeDocument(ctx, w.Repo, diff.Ancestor)
			}
		}
	} else {
		target := m.reviewTree(ctx, t)
		root = target.root
		if target.git {
			treeHash, files, err = m.git.SnapshotFiles(ctx, target.root)
			if err == nil {
				submittedTree = treeHash
				repo := worktree.Repo{Root: target.root}
				head, headErr := m.git.ResolveCommit(ctx, repo, "HEAD")
				if headErr == nil {
					original, err = m.trackedTopology(ctx, repo, head)
					if errors.Is(err, topology.ErrMissing) {
						original, err = nil, nil
					}
					if err == nil {
						baseProbes = m.trackedProbeDocument(ctx, repo, head)
						changes, err = m.git.ChangedFiles(ctx, repo, head, treeHash)
					}
				} else if ctx.Err() == nil {
					// Repository with no commits yet: treat all files as part of this diff.
					changes = allFilesAsChanges(files)
				} else {
					err = ctx.Err()
				}
			}
		} else {
			var state directoryState
			state, err = scanDirectory(ctx, target.root)
			if err == nil {
				treeHash, files, changes = state.hash, state.files, allFilesAsChanges(state.files)
				submittedTree = state.hash
			}
		}
	}

	if err == nil {
		candidate, topoErr = topology.Load(root)
		if errors.Is(topoErr, topology.ErrMissing) {
			candidate, topoErr = nil, nil
		}
		probes, probeErr = topology.LoadProbeDocumentStrict(root)
		report = gate.ReviewDiff(ctx, root, treeHash, original, candidate, probes, files, changes)
		gate.ApplyChecksDelta(&report, baseProbes)
		if topoErr != nil {
			report.AddTopologyError(topoErr)
		}
		if probeErr != nil {
			report.HardErrors = append(report.HardErrors, probeErr.Error())
			report.UpdateStatus()
		}
	}

	var submission *Submission
	if err == nil && report.Passed {
		submission = &Submission{
			Submitted:      true,
			TreeHash:       report.TreeHash,
			TouchedModules: slices.Clone(report.TouchedModules),
			Checks:         slices.Clone(report.Checks),
			ChecksTotal:    report.ChecksTotal,
			PassedFindings: slices.Clone(report.PassedFindings),
			ProbeUpdated:   slices.ContainsFunc(changes, func(c worktree.Change) bool { return topology.IsProbeFile(c.Path) }),
		}
		if t.workspace != nil {
			diffCtx, stopDiff := context.WithTimeout(ctx, 2*time.Second)
			submission.DiffStat = m.git.DiffStat(diffCtx, *t.workspace)
			stopDiff()
		}
	}
	return report, submission, submittedTree, len(changes) > 0, err
}
