package gate

import (
	"context"
	"errors"
	"os"
	"slices"
	"time"

	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
)

func ReviewTopology(ctx context.Context, root, hash string, original *topology.Topology, files []string) (*topology.Topology, Report, error) {
	report := Report{TreeHash: hash}
	report.SetStaticChecks()
	candidate, err := inspectTopology(ctx, &report, root, original, nil, files)
	report.SetStaticChecks()
	report.ApplyDispositions(nil)
	return candidate, report, err
}

func inspectTopology(ctx context.Context, report *Report, root string, original *topology.Topology, ids, files []string) (*topology.Topology, error) {
	start := time.Now()
	candidate, err := topology.Load(root)
	if err != nil && !errors.Is(err, topology.ErrMissing) {
		message := runner.Clip(err.Error(), 512)
		report.TopologyErrors = append(report.TopologyErrors, message)
		report.HardErrors = append(report.HardErrors, message)
	} else if candidate == nil && (original != nil || report.TopologyChanged) {
		report.Warn("topology_quality", "medium", "topology_removed", "The candidate removes the repository topology.")
	}
	if candidate != nil {
		for _, id := range ids {
			if _, err := candidate.Node(id); err != nil {
				report.TopologyErrors = append(report.TopologyErrors, err.Error())
				report.Warn("topology_quality", "medium", "task_node_missing:"+id, "The task node is absent from the candidate topology.", err.Error())
			}
		}
	}
	schemaMS := time.Since(start).Milliseconds()
	report.StaticChecks[1].DurationMS = &schemaMS
	if candidate == nil {
		return nil, nil
	}

	report.addDiagnostics(candidate, root)
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	scan := newSourceScan(dir)
	if err := checkDependencyDrift(ctx, report, scan, candidate, files); err != nil {
		return nil, err
	}
	start = time.Now()
	failures, err := checkAnchors(ctx, scan, candidate, files)
	var coverage CoverageResult
	if err == nil && candidate.IsLeafGranularity() {
		coverage, err = scanLeafCoverage(ctx, scan, candidate, files)
	}
	anchorMS := time.Since(start).Milliseconds()
	report.StaticChecks[2].DurationMS = &anchorMS
	if err != nil {
		return nil, err
	}
	for _, failure := range failures {
		report.AnchorErrors = append(report.AnchorErrors, failure.Message)
		report.Warn("topology_quality", "medium", failure.target(), failure.Message, failure.Kind)
	}
	slices.Sort(report.AnchorErrors)
	report.coverageGaps = len(coverage.Gaps) > 0
	for _, gap := range coverage.Gaps {
		report.Warnings = append(report.Warnings, Warning{
			ID: gap.WarningID, Code: topologyQualityCode, Severity: "medium", Target: gap.target,
			Message: gap.Message, Evidence: []string{gap.Kind, gap.Path}, Status: "open",
		})
	}
	return candidate, nil
}

func (r *Report) addDiagnostics(tree *topology.Topology, root string) {
	r.Diagnostics = topology.Diagnose(tree, root)
	for _, diagnostic := range r.Diagnostics {
		if diagnostic.Code == "unmatched_anchor" {
			continue
		}
		base := diagnostic.Target
		if base == "" {
			base = diagnostic.NodeID
		}
		target := diagnostic.Code + ":" + base
		for _, name := range diagnosticPaths(diagnostic) {
			atomicTarget := target
			if name != "" {
				atomicTarget += ":" + name
			}
			evidence := []string{diagnostic.Code}
			if name != "" {
				evidence = append(evidence, name)
			}
			r.Warn("topology_quality", "medium", atomicTarget, diagnostic.Message, evidence...)
		}
	}
}

func diagnosticPaths(diagnostic topology.Diagnostic) []string {
	paths := slices.Clone(diagnostic.Paths)
	if len(paths) == 0 {
		return []string{""}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}
