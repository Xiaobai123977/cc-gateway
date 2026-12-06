package gate

import (
	"context"
	"slices"
	"time"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func ReviewTopology(ctx context.Context, root, hash string, original *topology.Topology, baseline DebtReport, files []string, changes []worktree.Change, pathErrors []string) (*topology.Topology, Report, error) {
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
		report.UpdateStatus()
		return candidate, report, nil
	}
	for _, change := range changes {
		report.TopologyChanged = report.TopologyChanged || topology.IsFile(change.Path)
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
	report.UpdateStatus()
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
	r.UpdateStatus()
}

func (r *Report) ReviewFinalDebt(base, candidate DebtReport, changed []worktree.Change) {
	start := time.Now()
	r.applyDebt(base, candidate, changed)
	r.SetStaticChecks()
	elapsed := time.Since(start).Milliseconds()
	r.StaticChecks[2].DurationMS = &elapsed
	r.SetStaticChecks()
	r.UpdateStatus()
}

func (r *Report) CheckFinalTopology(candidate, original *topology.Topology, err error) {
	start := time.Now()
	r.checkTopology(candidate, original, err)
	r.SetStaticChecks()
	elapsed := time.Since(start).Milliseconds()
	r.StaticChecks[1].DurationMS = &elapsed
}
