package manager

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type IncrementalVerification struct {
	Status        string
	Reason        string
	AffectedNodes []string
	Steps         []gate.StepResult
	LogRun        string
}

type ReusedVerification struct {
	TreeHash string
	Steps    []string
}

type mergePlan struct {
	steps    []topology.VerifyStep
	base     []topology.VerifyStep
	affected []string
	reason   string
}

func (m *Manager) loadMergePlan(ctx context.Context, w worktree.Workspace, ids []string, diff worktree.Diff, skip bool) (mergePlan, error) {
	read := func(ref string) (*topology.Topology, error) {
		tree, err := m.trackedTopology(ctx, w.Repo, ref)
		if !errors.Is(err, topology.ErrMissing) {
			return tree, err
		}
		return nil, nil
	}
	original, err := read(w.BaseCommit)
	if err != nil {
		return mergePlan{}, err
	}
	basePlan, err := original.ResolveTaskVerifyPlan(ids)
	if skip {
		return mergePlan{steps: basePlan, reason: "skip_verify"}, nil
	}
	paths := make([]string, 0, len(diff.Files))
	for _, file := range diff.Files {
		if !topology.IsProbeFile(file.Path) {
			paths = append(paths, file.Path)
		}
	}
	if diff.BaseHead == w.BaseCommit {
		if err != nil {
			return mergePlan{}, err
		}
		owners, _ := topology.PathOwners(paths, original)
		bound := topology.BoundNodes(original, ids)
		cross := slices.DeleteFunc(owners, func(id string) bool { return bound[id] })
		if len(cross) == 0 {
			steps, err := topology.CombineVerifyPlans(basePlan)
			return mergePlan{steps: steps, base: basePlan, reason: "base_unchanged_in_scope"}, err
		}
		delta, err := original.ResolveTaskVerifyPlan(cross)
		if err != nil {
			return mergePlan{}, err
		}
		steps, err := topology.CombineVerifyPlans(basePlan, delta)
		return mergePlan{steps: steps, base: basePlan, affected: cross, reason: "cross_node_delta"}, err
	}

	current, err := read(diff.BaseHead)
	if err != nil {
		return mergePlan{}, err
	}
	upstream, err := m.git.ChangedPaths(ctx, w.Repo, w.BaseCommit, diff.BaseHead)
	if err != nil {
		return mergePlan{}, err
	}
	paths = append(paths, slices.DeleteFunc(upstream, topology.IsProbeFile)...)
	slices.Sort(paths)
	owners, unowned := topology.PathOwners(slices.Compact(paths), original, current)
	affected := topology.DownstreamNodes(slices.Concat(ids, owners), original, current)
	var plans [][]topology.VerifyStep
	for _, id := range affected {
		tree := current
		if _, err := tree.Node(id); err != nil {
			tree = original // Removed nodes still have a plan in the task base.
		}
		steps, err := tree.ResolveVerifyPlan(id)
		if err != nil {
			return mergePlan{}, err
		}
		plans = append(plans, steps)
	}
	if unowned || len(affected) == 0 {
		if current == nil {
			current = original
		}
		plans = append(plans, current.RootVerifyPlan())
	}
	steps, err := topology.CombineVerifyPlans(plans...)
	return mergePlan{steps: steps, affected: affected, reason: "base_advanced"}, err
}

func (m *Manager) mergeVerification(ctx context.Context, t *task, report gate.Report, plan mergePlan, root string, excluded []string) (gate.Report, *ReusedVerification, *IncrementalVerification, error) {
	incremental := &IncrementalVerification{Status: "skipped", Reason: plan.reason, AffectedNodes: plan.affected}
	tree := report.TreeHash
	reused := &ReusedVerification{TreeHash: tree}
	if err := m.checkTree(ctx, root, excluded, tree); err != nil {
		return report, reused, incremental, err
	}
	if plan.reason == "skip_verify" {
		report, err := gate.RunVerification(ctx, report, plan.steps, root, "", nil, false, true, nil)
		report.UpdateVerificationWarnings(t.receipt, plan.steps)
		return report, reused, incremental, err
	}
	environment := gate.VerificationEnvironment()
	known := t.verifiedSteps[tree]
	var legacy *gate.Report
	fullHash := gate.PlanHash(plan.steps)
	baseHash := gate.PlanHash(plan.base)
	legacySteps := make(map[string]bool)
	for _, r := range []*gate.Report{t.receipt, t.submissionReceipt} {
		if r == nil || r.TreeHash != tree || r.VerifyEnv != "" && r.VerifyEnv != environment || r.VerifySkipped {
			continue
		}
		var legacyPlan []topology.VerifyStep
		switch {
		case r.PlanHash == fullHash && legacy == nil:
			legacy = r
			legacyPlan = plan.steps
		case len(plan.base) != 0 && r.PlanHash == baseHash:
			legacyPlan = plan.base
		}
		for i, step := range legacyPlan {
			key := step.CommandKey()
			if _, seen := legacySteps[key]; !seen && i < len(r.VerifySteps) {
				legacySteps[key] = r.VerifySteps[i].Status == "passed"
			}
		}
	}
	var delta []topology.VerifyStep
	for _, step := range plan.steps {
		passed, recorded := known[gate.ExecutionKey(step, environment)]
		if !recorded {
			passed = legacySteps[step.CommandKey()]
		}
		if passed {
			reused.Steps = append(reused.Steps, step.Name)
		} else {
			delta = append(delta, step)
		}
	}
	prior := t.receipt
	report, err := gate.RunVerification(ctx, report, delta, root, filepath.Join(m.verifyLogs, t.ID),
		nil, false, false, m.publishVerification(t))
	report.UpdateVerificationWarnings(prior, delta)
	if err != nil {
		report.VerifyError = runner.Clip(err.Error(), 512)
		return report, reused, incremental, err
	}
	if len(delta) == 0 && len(reused.Steps) != 0 && len(report.HardErrors) == 0 {
		report.Cached, report.VerifyStatus, report.PlanHash = true, "passed", fullHash
		if legacy != nil && legacy.VerifyStatus == "passed" {
			report.VerifySteps, report.LogRun = legacy.VerifySteps, legacy.LogRun
		}
	}
	if len(delta) > 0 {
		incremental.Status, incremental.Steps, incremental.LogRun = report.VerifyStatus, report.VerifySteps, report.LogRun
		if err := m.checkTree(ctx, root, excluded, tree); err != nil {
			incremental.Status = "failed"
			report.HardErrors = append(report.HardErrors, err.Error())
			report.VerifyStatus = "failed"
			return report, reused, incremental, nil
		}
		m.rememberVerification(t, report, delta)
		if plan.reason != "base_unchanged_in_scope" && slices.ContainsFunc(report.VerifySteps,
			func(step gate.StepResult) bool { return step.Status == "warning" }) {
			incremental.Status, report.VerifyStatus = "failed", "failed"
		}
	}
	if plan.reason == "cross_node_delta" && len(delta) == 0 {
		incremental.Reason, incremental.AffectedNodes = "already_covered", nil
	}
	return report, reused, incremental, nil
}

func invalidMergePlan(err error) string {
	return runner.Clip(fmt.Sprintf("Cannot resolve merge verification: %v", err), 512)
}
