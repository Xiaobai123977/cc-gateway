package manager

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"slices"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func workerProtocol() string {
	bash, ps := runner.WorkerCommands()
	return "Gateway worker protocol. Use the prefix for your shell:\nBash: " + bash + "\nPowerShell: " + ps +
		"\nUse worker topology for shallow navigation, indexed lookups and paginated coverage. Use source_file or suggested_shard to locate topology files." +
		"\nWork in your assigned checkout. Before ending, run worker submit and fix blockers. If the latest base conflicts or the combined tree fails, integrate the base and retry." +
		"\nOnce submission is accepted, stop editing and return a concise summary immediately." +
		"\nReport an approval_required result or a genuine blocker to the main agent. Do not call gateway MCP tools or merge into the base branch." +
		"\nCLI syntax:\n- worker topology --mode shallow|node|lookup|coverage|deps|schema [--node-id ID] [--path P] [--symbol S]\n- worker submit"
}

type Submission struct {
	Submitted         bool     `json:"submitted"`
	VerifyStatus      string   `json:"verify_status"`
	TreeHash          string   `json:"tree_hash,omitempty"`
	TouchedModules    []string `json:"touched_modules,omitempty"`
	DiffStat          string   `json:"diff_stat,omitempty"`
	ProbeUpdated      bool     `json:"probe_updated"`
	ResolvedDebtCount int      `json:"resolved_debt_count"`
}

func (s *Submission) clone() *Submission {
	if s == nil {
		return nil
	}
	out := *s
	out.TouchedModules = slices.Clone(s.TouchedModules)
	return &out
}

// ConfigureWorker sets the private worker endpoint.
func (m *Manager) ConfigureWorker(url, bin string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.workerURL, m.workerBin = url, bin
}

func (m *Manager) workerTask(id, token string) (*task, error) {
	t := m.tasks[id]
	if t == nil || t.current == nil || t.Status != Running || t.current.ctx.Err() != nil || m.closing ||
		token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(t.current.workerToken)) != 1 {
		return nil, ErrWorkerAccess
	}
	return t, nil
}

var ErrWorkerAccess = errors.New("worker credentials are invalid or the round has ended")

func (t *task) invalidateSubmission() {
	t.Submitted, t.submission, t.submittedTree = false, nil, ""
	if t.PRStatus == "submitted" || t.PRStatus == "approval_required" {
		t.PRStatus = "unmerged"
	}
}

func (m *Manager) SubmitWorker(ctx context.Context, id, token string) (gate.Report, *Submission, error) {
	m.mu.Lock()
	t, err := m.workerTask(id, token)
	if err != nil {
		m.mu.Unlock()
		return gate.Report{}, nil, err
	}
	if t.busy {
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
	m.mu.Unlock()
	defer close(done)
	defer m.finishReview(t)
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()

	var diff worktree.Diff
	var report gate.Report
	if t.workspace != nil {
		var candidate worktree.MergeCandidate
		diff, report, candidate, err = m.checkIsolated(ctx, t, "", "", false)
		if closeErr := candidate.Close(); closeErr != nil {
			slog.Warn("remove submission candidate", "error", closeErr)
		}
		if err == nil && !report.Passed && diff.BaseHead != t.workspace.BaseCommit &&
			report.VerifyStatus != "approval_required" {
			report.HardErrors = append(report.HardErrors, "Integrate the latest base branch in this worktree, resolve the findings, then run worker submit again.")
			report.UpdateStatus()
		}
	} else {
		diff, report, _, err = m.runGate(ctx, t, VerifyOptions{})
	}
	submittedTree := report.TreeHash
	if diff.TreeHash != "" {
		submittedTree = diff.TreeHash
	}
	var submission *Submission
	if err == nil && (report.Passed || report.VerifyStatus == "approval_required") {
		err = m.checkReviewTree(ctx, m.reviewTree(ctx, t), submittedTree)
		if err == nil && t.workspace != nil {
			base, baseErr := m.git.ResolveCommit(ctx, t.workspace.Repo, "refs/heads/"+t.workspace.BaseBranch)
			if baseErr != nil {
				err = baseErr
			} else if base != diff.BaseHead {
				err = errors.New("base branch changed during submission; run worker submit again")
			}
		}
	}
	if err == nil && (report.Passed || report.VerifyStatus == "approval_required") {
		submission = &Submission{
			Submitted: report.Passed, VerifyStatus: report.VerifyStatus, TreeHash: report.TreeHash,
			TouchedModules: slices.Clone(report.TouchedModules), ResolvedDebtCount: report.DebtDelta.ResolvedDebtCount,
			ProbeUpdated: slices.ContainsFunc(diff.Files, func(c worktree.Change) bool { return topology.IsProbeFile(c.Path) }),
		}
		if t.workspace != nil {
			diffCtx, stop := context.WithTimeout(ctx, 2*time.Second)
			submission.DiffStat = m.git.DiffStat(diffCtx, *t.workspace)
			stop()
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	t.verification = nil
	if _, access := m.workerTask(id, token); access != nil {
		return report, nil, access
	}
	t.report, t.conflict, t.PRStatus = report.Clone(), diff.Conflict, reviewStatus(report)
	if err != nil || submission == nil {
		t.PRStatus = "gate_failed"
		if t.receipt != nil && t.receipt.TreeHash == report.TreeHash && report.VerifyStatus == "failed" {
			t.receipt = nil
		}
		m.transition(t, "worker submission: "+t.PRStatus)
		return report, nil, err
	}
	t.Submitted, t.submission, t.submittedTree = submission.Submitted, submission, submittedTree
	if t.Submitted {
		t.receipt = report.Receipt(diff.BaseHead)
		t.PRStatus = "submitted"
	}
	m.transition(t, "worker submission: "+t.PRStatus)
	if m.historyErr != nil {
		t.invalidateSubmission()
		t.receipt = nil
		return report, nil, m.historyErr
	}
	return report, submission.clone(), nil
}
