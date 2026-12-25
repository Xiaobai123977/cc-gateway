package gate

import (
	"context"
	"slices"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func ReviewTopology(ctx context.Context, root, hash string, original *topology.Topology, baseline DebtReport, files []string, changes []worktree.Change, pathErrors []string) (*topology.Topology, Report, error) {
	report := Report{TreeHash: hash}
	report.HardErrors = slices.Clone(pathErrors)
	candidate, err := topology.Load(root)
	report.checkTopology(candidate, original, err)
	if len(report.TopologyErrors) > 0 {
		report.UpdateStatus()
		return candidate, report, nil
	}
	for _, change := range changes {
		report.TopologyChanged = report.TopologyChanged || topology.IsFile(change.Path)
	}
	debt, err := ScanDebt(ctx, root, candidate, files)
	if err != nil {
		return candidate, report, err
	}
	report.applyDebt(baseline, debt, changes)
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
	r.applyDebt(base, candidate, changed)
	r.UpdateStatus()
}

func (r *Report) CheckFinalTopology(candidate, original *topology.Topology, err error) {
	r.checkTopology(candidate, original, err)
}
