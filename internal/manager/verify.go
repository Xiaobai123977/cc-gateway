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
	ForceRerun           bool
	ExtraCommands        []string
	Steps                []topology.VerifyStep
	PatchBytes           int
	Dispositions         []DispositionRequest
	ApproveWorkerReasons bool
}

func (m *Manager) Verify(ctx context.Context, id string, options VerifyOptions) (gate.Report, error) {
	_, report, err := m.verify(ctx, id, options)
	return report, err
}

type VerifyResult struct {
	gate.Report
	Patch          string `json:"patch,omitempty"`
	PatchTruncated bool   `json:"patch_truncated,omitempty"`
}

func (m *Manager) VerifyWithPatch(ctx context.Context, id string, options VerifyOptions) (VerifyResult, error) {
	diff, report, err := m.verify(ctx, id, options)
	return VerifyResult{Report: report, Patch: diff.Patch, PatchTruncated: diff.PatchTruncated}, err
}

func (m *Manager) verify(ctx context.Context, id string, options VerifyOptions) (worktree.Diff, gate.Report, error) {
	t, err := m.claimReview(id, false, true)
	if err != nil {
		return worktree.Diff{}, gate.Report{}, err
	}
	defer m.finishReview(t)
	ctx = m.reviewContext(ctx, t)
	diff, report, err := m.runGate(ctx, t, options, false, false)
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
			if err = m.applyDispositions(t, &report, requests); err == nil && t.workspace == nil {
				err = m.syncProbeWarnings(ctx, t, &report, tree)
			}
		}
	}
	if !report.CheckedAt.IsZero() {
		status := reviewStatus(report)
		if t.PRStatus == "merged" || t.PRStatus == "conflict" && report.Passed {
			status = t.PRStatus
		}
		m.saveReview(t, status, &report, diff.Conflict)
	}
	return diff, report, err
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

func (m *Manager) runGate(ctx context.Context, t *task, options VerifyOptions, confirmed, skip bool) (worktree.Diff, gate.Report, error) {
	target := m.reviewTree(ctx, t)
	var (
		before string
		err    error
		tree   *topology.Topology
		diff   worktree.Diff
		report gate.Report
	)
	if workspace := t.workspace; workspace != nil {
		review, err := m.review(ctx, t, options.PatchBytes, confirmed)
		if err != nil {
			return review.Diff, review.Gate, err
		}
		diff, report = review.Diff, review.Gate
		before = report.TreeHash
		tree, _ = m.trackedTopology(ctx, workspace.Repo, workspace.BaseCommit)
	} else {
		var files []string
		var original *topology.Topology
		if target.git {
			before, files, err = m.git.SnapshotFiles(ctx, target.root, nil)
			if err == nil {
				original, _ = m.trackedTopology(ctx, worktree.Repo{Root: target.root}, "HEAD")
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
		report.TrustProbeWarnings(t.approvedProbes)
		tree = original
	}
	report.SetStaticChecks()
	plan := options.Steps
	if plan == nil {
		plan, err = tree.ResolveTaskVerifyPlan(t.NodeIDs)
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
	if skip {
		slog.Warn("verification skipped", "task_id", t.ID, "verify_skipped", true)
	}
	report.ApplyDispositions(t.dispositions)
	if len(report.HardErrors) == 0 {
		if err := m.checkReviewTree(ctx, target, before); err != nil {
			return diff, report, err
		}
	}
	prior := t.receipt
	if candidate := t.submissionReceipt; candidate != nil {
		planHash := gate.PlanHash(plan)
		if candidate.Matches(report.TreeHash, planHash) && (prior == nil || !prior.Matches(report.TreeHash, planHash) ||
			prior.VerifyEnv != "" && prior.VerifyEnv != gate.VerificationEnvironment()) {
			prior = candidate
		}
	}
	report, err = gate.RunVerification(ctx, report, plan, target.root, filepath.Join(m.verifyLogs, t.ID),
		prior, options.ForceRerun, skip, m.publishVerification(t))
	if err != nil {
		report.CopyVerificationWarnings(t.receipt)
		report.ApplyDispositions(t.dispositions)
		report.Passed, report.VerifyStatus = false, "failed"
		report.VerifyError = runner.Clip(err.Error(), 512)
		return diff, report, err
	}
	report.UpdateVerificationWarnings(t.receipt, plan)
	t.workerReasons(&report, nil, false)
	report.ApplyDispositions(t.dispositions)
	if len(report.HardErrors) == 0 {
		if err := m.checkReviewTree(ctx, target, before); err != nil {
			report.VerifyError = runner.Clip(err.Error(), 512)
			return diff, report, err
		}
	}
	m.rememberVerification(t, report, plan)
	return diff, report, nil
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

func (m *Manager) rememberVerification(t *task, report gate.Report, plan []topology.VerifyStep) {
	if report.TreeHash == "" || len(plan) == 0 || report.VerifySkipped {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, step := range report.VerifySteps {
		if step.Status != "passed" && step.Status != "failed" && step.Status != "warning" {
			continue
		}
		if t.verifiedSteps == nil {
			t.verifiedSteps = make(map[string]map[string]bool)
		}
		if t.verifiedSteps[report.TreeHash] == nil {
			t.verifiedSteps[report.TreeHash] = make(map[string]bool)
		}
		key := gate.ExecutionKey(plan[i], report.VerifyEnv)
		t.verifiedSteps[report.TreeHash][key] = step.Status == "passed"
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
