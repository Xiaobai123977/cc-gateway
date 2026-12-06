package manager

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/textutil"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type VerifyOptions struct {
	ForceRerun          bool
	ExtraCommands       []string
	Steps               []topology.VerifyStep
	ApproveVerifyChange string
}

func topologyOnlyChanges(changes []worktree.Change) bool {
	return len(changes) != 0 && !slices.ContainsFunc(changes, func(change worktree.Change) bool {
		return !topology.IsTopologyPath(change.Path)
	})
}

func preparePlan(report *gate.Report, original, candidate *topology.Topology, ids []string, approval string) []topology.VerifyStep {
	plan, err := original.ResolveTaskVerifyPlan(ids)
	if len(report.TopologyErrors) == 0 {
		next, nextErr := candidate.ResolveTaskVerifyPlan(ids)
		report.VerifyChange = topology.VerifyPlansChanged(original, candidate) ||
			nextErr == nil && (err != nil || gate.PlanHash(plan) != gate.PlanHash(next))
		if report.VerifyChange {
			plan, err = next, nextErr
			report.VerifySource = "candidate"
		}
	}
	if err != nil {
		report.HardErrors = append(report.HardErrors, textutil.Clip("Invalid verification plan: "+err.Error(), 512))
		report.UpdateStatus()
		return nil
	}
	if len(plan) > 0 && !report.VerifyChange {
		report.VerifySource = "baseline"
	}
	if report.VerifyChange && len(report.HardErrors) == 0 && len(report.BlockingDebt) == 0 {
		if approval == "" || approval != report.TreeHash {
			report.VerifyStatus = "approval_required"
			report.PlanHash = gate.PlanHash(plan)
			for _, step := range plan {
				report.VerifySteps = append(report.VerifySteps, gate.StepResult{Name: step.Name, Status: "pending"})
			}
			report.UpdateStatus()
		} else {
			report.VerifyApproved = true
		}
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
	diff, report, receipt, err := m.runGate(ctx, t, options)
	if report.TreeHash != "" {
		status := reviewStatus(report)
		m.mu.Lock()
		if t.PRStatus == "merged" {
			status = t.PRStatus
		}
		m.mu.Unlock()
		m.saveReview(t, status, &report, diff.Conflict, receipt)
	}
	return *report.Clone(), err
}

func (m *Manager) reviewContext(parent context.Context, t *task) context.Context {
	ctx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing {
		cancel()
	}
	t.reviewCancel = cancel
	return ctx
}

func (m *Manager) runGate(ctx context.Context, t *task, options VerifyOptions) (worktree.Diff, gate.Report, *gate.Receipt, error) {
	target := m.reviewTree(ctx, t)
	var (
		err             error
		tree, candidate *topology.Topology
		diff            worktree.Diff
		report          gate.Report
	)
	if t.workspace != nil {
		diff, report, tree, candidate, err = m.review(ctx, t)
		if err != nil {
			return diff, report, nil, err
		}
	} else {
		var before string
		var files []string
		var original *topology.Topology
		var baseline gate.DebtReport
		var changes []worktree.Change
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
		tree = original
	}
	supplemental := options.Steps != nil || len(options.ExtraCommands) != 0
	approval := options.ApproveVerifyChange
	if supplemental {
		approval = ""
	}
	plan := preparePlan(&report, tree, candidate, t.NodeIDs, approval)
	if report.VerifyStatus == "approval_required" {
		return diff, report, nil, nil
	}
	if options.Steps != nil {
		plan = options.Steps
	}
	plan = slices.Clone(plan)
	for i, command := range options.ExtraCommands {
		plan = append(plan, topology.VerifyStep{Name: fmt.Sprintf("Extra command %d", i+1), Command: command})
	}
	if err := topology.ValidateVerifySteps(plan); err != nil {
		return diff, report, nil, err
	}
	var prior *gate.Receipt
	if report.Passed && !report.VerifyChange && !options.ForceRerun &&
		!supplemental && topologyOnlyChanges(diff.Files) {
		plan = nil
	} else if !options.ForceRerun {
		m.mu.Lock()
		prior = t.receipt
		if supplemental && t.report != nil && t.report.VerifyStatus == "passed" {
			prior = t.report.Receipt(diff.BaseHead)
		}
		m.mu.Unlock()
	}
	report, err = m.runVerification(ctx, t, target, report, plan, diff.BaseHead, prior)
	var receipt *gate.Receipt
	if !supplemental && err == nil {
		receipt = report.Receipt(diff.BaseHead)
	}
	return diff, report, receipt, err
}

func (m *Manager) runVerification(ctx context.Context, t *task, target taskTree, report gate.Report, plan []topology.VerifyStep, base string, prior *gate.Receipt) (gate.Report, error) {
	report.SetStaticChecks()
	if len(plan) > 0 && report.Passed {
		if err := m.checkReviewTree(ctx, target, report.TreeHash); err != nil {
			return report, err
		}
	}
	report, err := gate.RunVerification(ctx, report, plan, target.root, filepath.Join(m.verifyLogs, t.ID),
		base, prior, m.publishVerification(t))
	report.UpdateVerificationWarnings(plan)
	if err == nil && report.LogRun != "" && !report.Cached {
		err = m.checkReviewTree(ctx, target, report.TreeHash)
	}
	if err != nil {
		report.VerifyStatus = "failed"
		report.VerifyError = textutil.Clip(err.Error(), 512)
	}
	report.UpdateStatus()
	return report, err
}

func (m *Manager) publishVerification(t *task) func(gate.Report) {
	return func(view gate.Report) {
		m.mu.Lock()
		defer m.mu.Unlock()
		t.verification = &view
		message := "verification step completed"
		for _, step := range view.VerifySteps {
			if step.Status == "running" {
				message = "verifying: " + step.Name
				break
			}
		}
		m.record(t, Event{Kind: "verify", Summary: message}, false)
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

func (m *Manager) OpenVerifyLog(id, run string, step int) (*os.File, error) {
	m.mu.Lock()
	t, err := m.find(id)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if run == "" {
		if t.verification != nil && t.verification.LogRun != "" {
			run = t.verification.LogRun
		} else if t.report != nil && t.report.LogRun != "" {
			run = t.report.LogRun
		} else if t.receipt != nil {
			run = t.receipt.LogRun
		}
	}
	m.mu.Unlock()
	decoded, err := hex.DecodeString(run)
	if err != nil || len(decoded) != 12 || step < 0 || step >= topology.MaxVerifySteps {
		return nil, os.ErrNotExist
	}
	taskID, err := hex.DecodeString(id)
	if err != nil || len(taskID) != 8 {
		return nil, os.ErrNotExist
	}
	root, err := os.OpenRoot(m.verifyLogs)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(gate.LogPath(filepath.Join(id, run), step))
}

func (m *Manager) VerifyLogPath(id, run string, step int) string {
	if len(id) != 16 || len(run) != 24 || step < 0 || step >= topology.MaxVerifySteps ||
		strings.Trim(id+run, "0123456789abcdef") != "" {
		return ""
	}
	name, _ := filepath.Abs(gate.LogPath(filepath.Join(m.verifyLogs, id, run), step))
	return name
}
