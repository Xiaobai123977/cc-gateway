package gate

import (
	"context"
	"fmt"
	"slices"
	"time"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

// ReviewDiff validates topology structure and checks only the current diff
// (plus affected anchors and manifests) purely in memory, applying the
// responsibility-choice ledger in probes.Passes and surfacing probes.Checks.
func ReviewDiff(ctx context.Context, _ string, hash string, original, candidate *topology.Topology, probes topology.ProbeDocument, files []string, changes []worktree.Change) Report {
	report := Report{
		TreeHash:  hash,
		CheckedAt: time.Now(),
	}
	for _, change := range changes {
		if topology.IsFile(change.Path) {
			report.TopologyChanged = true
			break
		}
	}
	report.checkTopology(candidate, original)
	if len(report.TopologyErrors) > 0 {
		report.UpdateStatus()
		return report
	}

	for i, check := range probes.Checks {
		if !check.Valid() {
			report.HardErrors = append(report.HardErrors, fmt.Sprintf("invalid_probe_check: checks[%d] requires a non-empty name and status (passed, failed, or untested)", i))
			continue
		}
		report.Checks = append(report.Checks, check)
	}

	fileSet, clean := normalizeFiles(files)
	candMatcher := buildMatcher(candidate)
	origMatcher := buildMatcher(original)

	changedSet := make(map[string]bool, len(changes))
	modules := make(map[string]bool)
	for _, change := range changes {
		if !topology.ValidateRelative(change.Path) {
			continue
		}
		changedSet[change.Path] = true
		for _, mod := range candMatcher.modulesForPath(candidate, change.Path) {
			modules[mod] = true
		}
		for _, mod := range origMatcher.modulesForPath(original, change.Path) {
			modules[mod] = true
		}
	}
	for mod := range modules {
		report.TouchedModules = append(report.TouchedModules, mod)
	}
	slices.Sort(report.TouchedModules)

	if candidate == nil {
		report.UpdateStatus()
		return report
	}

	findings := make(map[string]Finding)
	addFinding := func(kind, file, target, message string) {
		id := findingID(kind, target)
		findings[id] = Finding{ID: id, Kind: kind, Path: file, Target: target, Message: message}
	}

	// 1. Check only production files touched by this diff for ownership.
	for _, change := range changes {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		name := change.Path
		if !fileSet[name] || !isProductionFile(name) {
			continue
		}
		if !candMatcher.aux.matches(name) && len(candMatcher.bindings.matching(name)) == 0 {
			addFinding("unowned_file", name, name, "Assign this file to an owning module, add it to auxiliary_paths, or explain it in .cc-topology/probe.json passes.")
		}
	}

	// 2. Check missing anchor files affected by this diff (or newly introduced).
	origAnchors := make(map[string]bool, len(origMatcher.anchors))
	for _, anchor := range origMatcher.anchors {
		origAnchors[anchor.node+":"+anchor.path] = true
	}
	for _, anchor := range candMatcher.anchors {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if anchor.matchesAny(fileSet, clean) {
			continue
		}
		target := anchor.node + ":" + anchor.path
		sourceChanged := changedSet[candidate.SourceFile(anchor.node)]
		if original == nil || !origAnchors[target] || sourceChanged || anchor.matchesSet(changedSet) {
			addFinding("missing_anchor_file", anchor.path, target, "Fix the anchor in "+anchor.node+" so it matches an existing file, or explain it in .cc-topology/probe.json passes.")
		}
	}

	// 3. Check missing dependency manifests affected by this diff (or newly introduced).
	origManifests := make(map[string]bool)
	if original != nil {
		for _, dep := range original.Dependencies {
			if dep.Manifest != "" {
				origManifests[dep.ID+":"+dep.Manifest] = true
			}
		}
	}
	depsChanged := changedSet[topology.DirDepsJSONFile]
	for _, dep := range candidate.Dependencies {
		if dep.Manifest == "" || fileSet[dep.Manifest] {
			continue
		}
		target := dep.ID + ":" + dep.Manifest
		if original == nil || !origManifests[target] || depsChanged || changedSet[dep.Manifest] {
			addFinding("missing_dep_manifest", dep.Manifest, target, "Restore manifest "+dep.Manifest+" or update dependency "+dep.ID+", or explain it in .cc-topology/probe.json passes.")
		}
	}

	// 4. Apply responsibility-choice passes from .cc-topology/probe.json.
	for _, f := range findings {
		if note, ok := matchPass(probes, f); ok {
			f.PassNote = note
			report.PassedFindings = append(report.PassedFindings, f)
		} else {
			report.Findings = append(report.Findings, f)
		}
	}
	sortFindings(report.Findings)
	sortFindings(report.PassedFindings)
	report.UpdateStatus()
	return report
}

// ApplyChecksDelta records the total valid check count and keeps only checks
// added or changed relative to baseProbes so wait/merge do not replay old ledger history.
func ApplyChecksDelta(report *Report, baseProbes topology.ProbeDocument) {
	if report == nil {
		return
	}
	report.ChecksTotal = len(report.Checks)
	if len(report.Checks) == 0 || len(baseProbes.Checks) == 0 {
		return
	}
	baseSet := make(map[topology.CheckEntry]bool, len(baseProbes.Checks))
	for _, c := range baseProbes.Checks {
		baseSet[c] = true
	}
	delta := make([]topology.CheckEntry, 0, len(report.Checks))
	for _, c := range report.Checks {
		if !baseSet[c] {
			delta = append(delta, c)
		}
	}
	report.Checks = delta
}
