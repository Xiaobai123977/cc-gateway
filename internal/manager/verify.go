package manager

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type VerifyOptions struct {
	ForceRerun    bool
	ExtraCommands []string
	Steps         []topology.VerifyStep
	PatchBytes    int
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
	root, checkRoot := t.Workdir, ""
	var links []string
	var repo worktree.Repo
	ref := "HEAD"
	if w := t.workspace; w != nil {
		root, checkRoot, links, repo, ref = w.Path, w.Path, w.LinkedPaths, w.Repo, w.BaseCommit
	} else if dir, err := m.git.CheckoutRoot(ctx, root); err == nil {
		checkRoot, repo = dir, worktree.Repo{Root: dir}
	}
	var (
		before string
		err    error
		tree   *topology.Topology
		diff   worktree.Diff
	)
	if checkRoot != "" {
		if t.workspace == nil {
			before, err = m.git.SnapshotFingerprint(ctx, checkRoot, links)
			if err != nil {
				return diff, gate.Report{}, err
			}
		}
		tree, err = m.trackedTopology(ctx, repo, ref)
	}
	report := gate.Report{TreeHash: before}
	if t.workspace != nil {
		diff, report, err = (gate.Gate{Git: &m.git}).Review(ctx, *t.workspace, tree, t.NodeID, options.PatchBytes, confirmed)
		if err != nil {
			return diff, report, err
		}
		before = report.TreeHash
	} else {
		rootToCheck := root
		if checkRoot != "" {
			rootToCheck = checkRoot
		}
		candidate, err := gate.ReadTopology(rootToCheck)
		if err == nil {
			report.AddDiagnostics(topology.Diagnose(candidate, rootToCheck))
		} else if !errors.Is(err, topology.ErrMissing) {
			report.TopologyErrors = []string{runner.Clip(err.Error(), 512)}
			report.HardErrors = append(report.HardErrors, report.TopologyErrors...)
		} else if tree != nil {
			report.Warn("topology_quality", "medium", topology.JSONFile, "The candidate removes the repository topology.")
		}
	}
	report.SetStaticChecks()
	plan := options.Steps
	if plan == nil {
		plan, err = tree.ResolveVerifyPlan(t.NodeID)
		if err != nil {
			report.Warn("topology_quality", "medium", "verify", "The declared verification plan needs attention.", err.Error())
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
	if len(report.HardErrors) == 0 && checkRoot != "" {
		if err := m.checkTree(ctx, checkRoot, links, before); err != nil {
			return diff, report, err
		}
	}
	report, err = gate.RunVerification(ctx, report, plan, root, filepath.Join(m.verifyLogs, t.ID),
		t.receipt, options.ForceRerun, skip, func(view gate.Report) {
			m.mu.Lock()
			t.verification = &view
			message := "verification step completed"
			for _, step := range view.VerifySteps {
				if step.Status == "running" {
					message = "verifying: " + step.Name
					break
				}
			}
			m.record(t, Event{Kind: "verify", Summary: message}, false)
			m.mu.Unlock()
		})
	if err != nil {
		report.CopyVerificationWarnings(t.receipt)
		report.ApplyDispositions(t.dispositions)
		report.Passed, report.VerifyStatus = false, "failed"
		report.VerifyError = runner.Clip(err.Error(), 512)
		return diff, report, err
	}
	report.UpdateVerificationWarnings(t.receipt, plan)
	report.ApplyDispositions(t.dispositions)
	if len(report.HardErrors) == 0 && checkRoot != "" {
		if err := m.checkTree(ctx, checkRoot, links, before); err != nil {
			report.VerifyError = runner.Clip(err.Error(), 512)
			return diff, report, err
		}
	}
	return diff, report, nil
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
