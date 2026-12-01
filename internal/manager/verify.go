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
	Scope         string
	ForceRerun    bool
	ExtraCommands []string
	Steps         []topology.VerifyStep
}

func (m *Manager) Verify(ctx context.Context, id string, options VerifyOptions) (gate.Report, error) {
	scope, err := topology.NormalizeVerifyScope(options.Scope)
	if err != nil {
		return gate.Report{}, err
	}
	options.Scope = scope
	t, err := m.claimReview(id, false, true)
	if err != nil {
		return gate.Report{}, err
	}
	defer m.finishReview(t)
	ctx = m.reviewContext(ctx, t)
	report, err := m.runGate(ctx, t, options, false, false)
	if !report.CheckedAt.IsZero() {
		status := "gate_failed"
		if report.Passed {
			status = "gate_passed"
		}
		if t.PRStatus == "merged" || t.PRStatus == "conflict" && report.Passed {
			status = t.PRStatus
		}
		m.saveReview(t, status, &report, t.conflict)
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

func (m *Manager) runGate(ctx context.Context, t *task, options VerifyOptions, confirmed, skip bool) (gate.Report, error) {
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
	)
	if checkRoot != "" {
		before, err = m.git.SnapshotFingerprint(ctx, checkRoot, links)
		if err != nil {
			return gate.Report{}, err
		}
		tree, err = m.trackedTopology(ctx, repo, ref)
	}
	report := gate.Report{Passed: true, TreeHash: before}
	if err != nil && !errors.Is(err, topology.ErrMissing) {
		report.Passed = false
		report.TopologyErrors = []string{runner.Clip(err.Error(), 512)}
		tree = nil
	} else if t.workspace != nil {
		_, static, err := (gate.Gate{Git: &m.git}).Review(ctx, *t.workspace, tree, t.NodeID, 0, confirmed)
		if err != nil {
			return report, err
		}
		report = static
		report.TreeHash = before
	} else {
		rootToCheck := root
		if checkRoot != "" {
			rootToCheck = checkRoot
		}
		candidate, err := gate.ReadTopology(rootToCheck)
		if err == nil {
			report.LintWarnings = topology.Lint(candidate)
		} else if !errors.Is(err, topology.ErrMissing) || tree != nil {
			report.Passed = false
			report.TopologyErrors = []string{runner.Clip(err.Error(), 512)}
		}
	}
	report.Scope = options.Scope
	report.SetStaticChecks(t.NodeID != "")
	plan := options.Steps
	if plan == nil {
		plan, err = tree.ResolveVerifyPlanForScope(t.NodeID, options.Scope)
		if err != nil && report.Passed {
			return report, err
		}
	}
	for i, command := range options.ExtraCommands {
		plan = append(plan, topology.VerifyStep{Name: fmt.Sprintf("Extra command %d", i+1), Command: command})
	}
	if options.Scope == topology.VerifyLocal && len(plan) == 0 {
		report.VerifyNote = "当前绑定节点没有局部验收步骤。"
	}
	if err := topology.ValidateVerifySteps(plan); err != nil {
		return report, err
	}
	if skip {
		slog.Warn("verification skipped", "task_id", t.ID, "verify_skipped", true)
	}
	if report.Passed && checkRoot != "" {
		if err := m.checkTree(ctx, checkRoot, links, before); err != nil {
			return report, err
		}
	}
	report, err = gate.RunVerification(ctx, report, plan, root, filepath.Join(m.verifyLogs, t.ID),
		t.report, options.ForceRerun, skip, func(view gate.Report) {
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
		report.Passed, report.VerifyStatus = false, "failed"
		report.VerifyError = runner.Clip(err.Error(), 512)
		return report, err
	}
	if report.Passed && checkRoot != "" && report.VerifyStatus == "passed" && !report.Cached {
		if err := m.checkTree(ctx, checkRoot, links, before); err != nil {
			report.Passed, report.VerifyStatus = false, "failed"
			report.VerifyError = runner.Clip(err.Error(), 512)
		}
	}
	return report, nil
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
		} else if t.report != nil {
			run = t.report.LogRun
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
