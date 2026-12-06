package manager

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type VerifyOptions struct {
	ForceRerun             bool
	ExtraCommands          []string
	Steps                  []topology.VerifyStep
	Dispositions           []DispositionRequest
	ApproveWorkerReasons   bool
	ApproveCandidateVerify string
}

func declaredVerifyPlan(root string, original *topology.Topology, missing bool, ids []string) ([]topology.VerifyStep, string, error) {
	if missing && original == nil && len(ids) == 0 {
		candidate, err := topology.Load(root)
		if err == nil && candidate.Verify != nil && len(candidate.Verify.Steps) > 0 {
			return candidate.Verify.Steps, "candidate", nil
		}
	}
	plan, err := original.ResolveTaskVerifyPlan(ids)
	source := ""
	if len(plan) > 0 {
		source = "baseline"
	}
	return plan, source, err
}

func (m *Manager) Verify(ctx context.Context, id string, options VerifyOptions) (gate.Report, error) {
	t, err := m.claimReview(id, false, true)
	if err != nil {
		return gate.Report{}, err
	}
	defer m.finishReview(t)
	ctx = m.reviewContext(ctx, t)
	diff, report, err := m.runGate(ctx, t, options)
	if err == nil && (len(options.Dispositions) != 0 || options.ApproveWorkerReasons) {
		tree := m.reviewTree(ctx, t)
		repo := worktree.Repo{Root: tree.root}
		if t.workspace != nil {
			repo = t.workspace.Repo
		}
		unlock := m.git.Lock(repo)
		defer unlock()
		if err = m.checkReviewTree(ctx, tree, report.TreeHash); err == nil {
			requests := t.workerReasons(&report, slices.Clone(options.Dispositions), options.ApproveWorkerReasons)
			err = m.applyDispositions(t, &report, requests)
		}
	}
	if !report.CheckedAt.IsZero() {
		status := reviewStatus(report)
		if t.PRStatus == "merged" || t.PRStatus == "conflict" && report.Passed {
			status = t.PRStatus
		}
		m.saveReview(t, status, &report, diff.Conflict)
	}
	return report, err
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

func (m *Manager) runGate(ctx context.Context, t *task, options VerifyOptions) (worktree.Diff, gate.Report, error) {
	target := m.reviewTree(ctx, t)
	var (
		err     error
		tree    *topology.Topology
		diff    worktree.Diff
		report  gate.Report
		missing bool
	)
	if t.workspace != nil {
		diff, report, tree, missing, err = m.review(ctx, t, false)
		if err != nil {
			return diff, report, err
		}
	} else {
		var before string
		var files []string
		var original *topology.Topology
		if target.git {
			before, files, err = m.git.SnapshotFiles(ctx, target.root, nil)
			if err == nil {
				var baselineErr error
				original, baselineErr = m.trackedTopology(ctx, worktree.Repo{Root: target.root}, "HEAD")
				missing = errors.Is(baselineErr, topology.ErrMissing)
			}
		} else {
			var state directoryState
			state, err = scanDirectory(ctx, target.root)
			before, files = state.hash, state.files
		}
		if err != nil {
			return diff, report, err
		}
		_, report, err = gate.ReviewTopology(ctx, target.root, before, original, files)
		if err != nil {
			return diff, report, err
		}
		tree = original
	}
	report.SetStaticChecks()
	plan := options.Steps
	var pending []topology.VerifyStep
	if plan == nil {
		plan, report.VerifySource, err = declaredVerifyPlan(target.root, tree, missing && len(options.ExtraCommands) == 0, t.NodeIDs)
		if report.VerifySource == "candidate" && len(report.HardErrors) == 0 {
			if options.ApproveCandidateVerify != "" {
				if options.ApproveCandidateVerify != report.TreeHash {
					return diff, report, errors.New("candidate approval must match the current tree_hash")
				}
				if err := m.checkReviewTree(ctx, target, report.TreeHash); err != nil {
					return diff, report, err
				}
			} else {
				pending, plan = plan, nil
			}
		}
		if err != nil {
			report.Warn("topology_quality", "medium", "task_verify_plan", "The declared verification plan needs attention.", err.Error())
			valid := make([]topology.VerifyStep, 0, min(len(plan), topology.MaxVerifySteps))
			for _, step := range plan {
				if topology.ValidateVerifySteps([]topology.VerifyStep{step}) == nil && len(valid) < topology.MaxVerifySteps {
					valid = append(valid, step)
				}
			}
			plan = valid
		}
	}
	for i, command := range options.ExtraCommands {
		plan = append(plan, topology.VerifyStep{Name: fmt.Sprintf("Extra command %d", i+1), Command: command})
	}
	if err := topology.ValidateVerifySteps(plan); err != nil {
		return diff, report, err
	}
	report, err = m.runVerification(ctx, t, target, report, plan, options.ForceRerun, false)
	if err == nil && len(pending) > 0 {
		report.VerifyStatus = "approval_required"
		report.PlanHash = gate.PlanHash(pending)
		for _, step := range pending {
			report.VerifySteps = append(report.VerifySteps, gate.StepResult{Name: step.Name, Status: "pending"})
		}
	}
	return diff, report, err
}

func (m *Manager) runVerification(ctx context.Context, t *task, target taskTree, report gate.Report, plan []topology.VerifyStep, force, skip bool) (gate.Report, error) {
	if skip {
		slog.Warn("verification skipped", "task_id", t.ID, "verify_skipped", true)
	}
	prior := t.receipt
	if candidate := t.submissionReceipt; candidate != nil {
		planHash, env := gate.PlanHash(plan), gate.VerificationEnvironment()
		matches := func(r *gate.Report) bool {
			return r != nil && r.VerifyStatus == "passed" && !r.VerifySkipped && r.Matches(report.TreeHash, planHash) && (r.VerifyEnv == "" || r.VerifyEnv == env)
		}
		if matches(candidate) && !matches(prior) {
			prior = candidate
		}
	}
	report, err := gate.RunVerification(ctx, report, plan, target.root, filepath.Join(m.verifyLogs, t.ID),
		prior, force, skip, m.publishVerification(t))
	if err != nil {
		report.CopyVerificationWarnings(t.receipt)
		report.ApplyDispositions(t.dispositions)
		report.Passed, report.VerifyStatus = false, "failed"
		report.VerifyError = runner.Clip(err.Error(), 512)
		return report, err
	}
	report.UpdateVerificationWarnings(t.receipt, plan)
	t.workerReasons(&report, nil, false)
	report.ApplyDispositions(t.dispositions)
	if report.LogRun != "" && !report.Cached {
		if err := m.checkReviewTree(ctx, target, report.TreeHash); err != nil {
			report.Passed, report.VerifyStatus = false, "failed"
			report.VerifyError = runner.Clip(err.Error(), 512)
			return report, err
		}
	}
	return report, nil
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
