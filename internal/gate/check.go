package gate

import (
	"context"
	"slices"
	"time"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func ReviewTopology(ctx context.Context, root, hash string, original *topology.Topology, baseline DebtReport, files []string, changes []worktree.Change, pathErrors []string, ids []string) (*topology.Topology, Report, error) {
	report := Report{TreeHash: hash}
	report.HardErrors = slices.Clone(pathErrors)
	report.SetStaticChecks()
	start := time.Now()
	candidate, err := topology.Load(root)
	report.checkTopology(candidate, original, err)
	elapsed := time.Since(start).Milliseconds()
	report.StaticChecks[1].DurationMS = &elapsed
	if len(report.TopologyErrors) > 0 {
		report.SetStaticChecks()
		report.ApplyDispositions(nil)
		return candidate, report, nil
	}
	scope, err := original.TaskScope(ids)
	if err != nil {
		return candidate, report, err
	}
	for _, change := range changes {
		report.TopologyChanged = report.TopologyChanged || topology.IsFile(change.Path)
		if !scope.Contains(change.Path) {
			report.OutOfBounds = append(report.OutOfBounds, change.Path)
			report.Warn("out_of_scope_edit", "medium", change.Path, "This file is outside the planned scope. Explain why the change belongs in this task.", change.Path)
		}
	}
	start = time.Now()
	debt, err := ScanDebt(ctx, root, candidate, files)
	if err != nil {
		return candidate, report, err
	}
	report.applyDebt(baseline, debt, changes)
	elapsed = time.Since(start).Milliseconds()
	report.StaticChecks[2].DurationMS = &elapsed
	report.SetStaticChecks()
	report.ApplyDispositions(nil)
	return candidate, report, nil
}

func (r *Report) AddConflict(conflict *worktree.MergeResult) {
	if conflict == nil {
		return
	}
	for _, name := range conflict.ConflictingFiles {
		r.HardErrors = append(r.HardErrors, "Git merge conflict: "+name)
		r.Warn("git_merge_conflict", "high", name, "Git found conflicting changes on the base branch.", conflict.ConflictSummary)
	}
	r.ApplyDispositions(nil)
}

func (r *Report) ReviewFinalDebt(base, candidate DebtReport, changed []worktree.Change) {
	r.applyDebt(base, candidate, changed)
	r.SetStaticChecks()
}

func (r *Report) CheckFinalTopology(candidate, original *topology.Topology, err error) {
	r.checkTopology(candidate, original, err)
	r.SetStaticChecks()
}
