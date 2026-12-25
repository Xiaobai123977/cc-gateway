package manager

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type VerifyOptions struct {
	ForceRerun    bool
	ExtraCommands []string
	Steps         []topology.VerifyStep
}

func (o VerifyOptions) supplemental() bool {
	return o.Steps != nil || len(o.ExtraCommands) != 0
}

func topologyOnlyChanges(changes []worktree.Change) bool {
	return len(changes) != 0 && !slices.ContainsFunc(changes, func(change worktree.Change) bool {
		return !topology.IsTopologyPath(change.Path)
	})
}

func preparePlan(report *gate.Report, original, candidate *topology.Topology, ids []string) []topology.VerifyStep {
	plan, err := original.ResolveTaskVerifyPlan(ids)
	if len(report.TopologyErrors) == 0 {
		next, nextErr := candidate.ResolveTaskVerifyPlan(ids)
		report.VerifyPlanChanged = topology.VerifyPlansChanged(original, candidate) ||
			nextErr == nil && (err != nil || gate.PlanHash(plan) != gate.PlanHash(next))
		if report.VerifyPlanChanged {
			plan, err = next, nextErr
			report.VerifySource = "candidate"
		}
	}
	if err != nil {
		report.HardErrors = append(report.HardErrors, "Invalid verification plan: "+err.Error())
		report.UpdateStatus()
		return nil
	}
	if len(plan) > 0 && !report.VerifyPlanChanged {
		report.VerifySource = "baseline"
	}
	return plan
}

func (m *Manager) Verify(ctx context.Context, id string, options VerifyOptions) (gate.Report, error) {
	t, err := m.claimReview(id, false, true)
	if err != nil {
		return gate.Report{}, err
	}
	defer m.finishReview(t)
	ctx = m.reviewContext(ctx, t)
	var (
		diff    worktree.Diff
		report  gate.Report
		receipt *gate.Receipt
	)
	if t.workspace != nil {
		var candidate worktree.MergeCandidate
		diff, report, candidate, err = m.checkIsolated(ctx, t, "", false, options)
		if closeErr := candidate.Close(); closeErr != nil {
			slog.Warn("remove verify candidate", "error", closeErr)
		}
		if err == nil && !options.supplemental() {
			receipt = report.Receipt(diff.BaseHead)
		}
	} else {
		diff, report, receipt, err = m.runGate(ctx, t, options)
	}
	if report.TreeHash != "" {
		status := reviewStatus(report)
		t.mu.Lock()
		if t.PRStatus == "merged" {
			status = t.PRStatus
		}
		t.mu.Unlock()
		m.saveReview(t, status, &report, diff.Conflict, receipt)
	}
	return *report.Clone(), err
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

func (m *Manager) runGate(ctx context.Context, t *task, options VerifyOptions) (worktree.Diff, gate.Report, *gate.Receipt, error) {
	target := m.reviewTree(ctx, t)
	var (
		err       error
		before    string
		files     []string
		original  *topology.Topology
		baseline  gate.DebtReport
		changes   []worktree.Change
		diff      worktree.Diff
		report    gate.Report
		candidate *topology.Topology
	)
	if target.git {
		before, files, err = m.git.SnapshotFiles(ctx, target.root, nil)
		if err == nil {
			repo := worktree.Repo{Root: target.root}
			var head string
			head, err = m.git.ResolveCommit(ctx, repo, "HEAD")
			if err == nil {
				diff.BaseHead = head
				original, err = m.trackedTopology(ctx, repo, head)
				if err == nil || errors.Is(err, topology.ErrMissing) {
					baseline, err = m.commitDebt(ctx, repo, head, original)
				}
				if err == nil {
					changes, err = m.git.ChangedFiles(ctx, repo, head, before)
				}
			} else if ctx.Err() == nil {
				// A repository with no commits has an empty baseline.
				err = nil
			}
		}
	} else {
		var state directoryState
		state, err = scanDirectory(ctx, target.root)
		before, files = state.hash, state.files
	}
	if err != nil {
		return diff, report, nil, err
	}
	diff.TreeHash, diff.Files = before, changes
	candidate, report, err = gate.ReviewTopology(ctx, target.root, before, original, baseline, files, changes, nil)
	if err != nil {
		return diff, report, nil, err
	}
	report, err = m.finishVerification(ctx, t, target, report, original, candidate, diff.BaseHead, diff.Files, options)
	var receipt *gate.Receipt
	if !options.supplemental() && err == nil {
		receipt = report.Receipt(diff.BaseHead)
	}
	return diff, report, receipt, err
}

func (m *Manager) finishVerification(ctx context.Context, t *task, target taskTree, report gate.Report, original, candidate *topology.Topology, base string, changes []worktree.Change, options VerifyOptions) (gate.Report, error) {
	supplemental := options.supplemental()
	plan := preparePlan(&report, original, candidate, t.NodeIDs)
	if options.Steps != nil {
		plan = options.Steps
	}
	plan = slices.Clone(plan)
	for i, command := range options.ExtraCommands {
		plan = append(plan, topology.VerifyStep{Name: fmt.Sprintf("Extra command %d", i+1), Command: command})
	}
	if err := topology.ValidateVerifySteps(plan); err != nil {
		return report, err
	}
	var prior *gate.Receipt
	if report.Passed && !report.VerifyPlanChanged && !options.ForceRerun &&
		!supplemental && topologyOnlyChanges(changes) {
		plan = nil
	} else if !options.ForceRerun {
		t.mu.Lock()
		prior = t.receipt
		if supplemental && t.report != nil && t.report.VerifyStatus == "passed" {
			prior = t.report.Receipt(base)
		}
		t.mu.Unlock()
	}
	return m.runVerification(ctx, t, target, report, plan, base, prior)
}

func (m *Manager) runVerification(ctx context.Context, t *task, target taskTree, report gate.Report, plan []topology.VerifyStep, base string, prior *gate.Receipt) (gate.Report, error) {
	report, err := gate.RunVerification(ctx, report, plan, target.root, filepath.Join(m.verifyLogs, t.ID),
		base, prior, m.publishVerification(t))
	report.UpdateVerificationWarnings(plan)
	if err != nil {
		report.VerifyStatus = "failed"
		report.VerifyError = err.Error()
	}
	report.UpdateStatus()
	return report, err
}

func (m *Manager) publishVerification(t *task) func(gate.Report) {
	return func(view gate.Report) {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.verification = &view
		message := "verification step completed"
		for _, step := range view.VerifySteps {
			if step.Status == "running" {
				message = "verifying: " + step.Name
				break
			}
		}
		m.recordLocked(t, Event{Kind: "verify", Summary: message}, false)
	}
}

func (m *Manager) checkTree(ctx context.Context, root string, links []string, want string) error {
	tree, err := m.git.SnapshotFingerprint(ctx, root, links)
	if err != nil {
		return err
	}
	if tree != want {
		return errors.New("worktree changed during verification; rerun checks on the final tree")
	}
	return nil
}

func validHex(s string, n int) bool {
	return len(s) == n && strings.Trim(s, "0123456789abcdef") == ""
}

func (m *Manager) OpenVerifyLog(id, run string, step int) (*os.File, error) {
	m.mu.Lock()
	t, err := m.find(id)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if run == "" {
		t.mu.Lock()
		if t.verification != nil && t.verification.LogRun != "" {
			run = t.verification.LogRun
		} else if t.report != nil && t.report.LogRun != "" {
			run = t.report.LogRun
		} else if t.receipt != nil {
			run = t.receipt.LogRun
		}
		t.mu.Unlock()
	}
	path := m.VerifyLogPath(id, run, step)
	if path == "" {
		return nil, os.ErrNotExist
	}
	return os.Open(path)
}

func (m *Manager) VerifyLogPath(id, run string, step int) string {
	if !validHex(id, 16) || !validHex(run, 24) || step < 0 || step >= topology.MaxVerifySteps {
		return ""
	}
	name, _ := filepath.Abs(gate.LogPath(filepath.Join(m.verifyLogs, id, run), step))
	return name
}
