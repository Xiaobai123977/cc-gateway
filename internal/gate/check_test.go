package gate

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func TestRepositoryTopologyZeroDebt(t *testing.T) {
	root := filepath.Join("..", "..")
	tracked, err := new(worktree.Git).TopologyFiles(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := topology.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	probes, err := topology.LoadProbeDocumentStrict(root)
	if err != nil {
		t.Fatal(err)
	}
	if diags := topology.Diagnose(tree); len(diags) != 0 {
		t.Fatalf("repository topology diagnostics: %+v", diags)
	}
	cov := ScanCoverage(t.Context(), tree, probes, tracked)
	if len(cov.Gaps) != 0 || cov.UnownedFiles != 0 {
		for _, gap := range cov.Gaps {
			t.Log(gap.Kind, gap.Target, gap.Message)
		}
		t.Fatalf("repository coverage gaps: total=%d owned=%d unowned=%d gaps=%d", cov.TotalFiles, cov.OwnedFiles, cov.UnownedFiles, len(cov.Gaps))
	}
}

func TestSharedFileAcrossModulesAllowed(t *testing.T) {
	tree := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "mod-a", Name: "Module A", Anchors: []topology.Anchor{{Path: "shared.go"}}},
			{ID: "mod-b", Name: "Module B", Anchors: []topology.Anchor{{Path: "shared.go"}}},
		},
	}
	files := []string{"shared.go"}
	cov := ScanCoverage(t.Context(), tree, topology.ProbeDocument{}, files)
	if cov.TotalFiles != 1 || cov.OwnedFiles != 1 || cov.UnownedFiles != 0 || len(cov.Gaps) != 0 {
		t.Fatalf("shared file should be allowed across modules: %+v", cov)
	}
	report := ReviewDiff(t.Context(), "", "hash", tree, tree, topology.ProbeDocument{}, files, []worktree.Change{{Path: "shared.go"}})
	if !report.Passed || len(report.Findings) != 0 || !slices.Equal(report.TouchedModules, []string{"mod-a", "mod-b"}) {
		t.Fatalf("shared file diff review: %+v", report)
	}
}

func TestReviewDiffResponsibilityChoicePasses(t *testing.T) {
	tree := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "app", Name: "App", Anchors: []topology.Anchor{
				{Path: "main.go"},
				{Path: "gone.go"},
			}},
		},
		Dependencies: []topology.Dependency{
			{ID: "go", Kind: "runtime", Name: "go", Manifest: "go.mod"},
		},
	}
	files := []string{"main.go", "orphan.py"}
	changes := []worktree.Change{{Path: "orphan.py"}, {Path: "gone.go"}, {Path: "go.mod"}}

	// Without passes: all three findings block.
	blocked := ReviewDiff(t.Context(), "", "h1", tree, tree, topology.ProbeDocument{}, files, changes)
	if blocked.Passed || len(blocked.Findings) != 3 || len(blocked.PassedFindings) != 0 {
		t.Fatalf("expected 3 blocking findings: %+v", blocked)
	}

	// With blank pass note: still blocked.
	blankProbes := topology.ProbeDocument{
		Passes: map[string]*topology.PassEntry{
			"orphan.py": {Note: "   "},
		},
	}
	stillBlocked := ReviewDiff(t.Context(), "", "h2", tree, tree, blankProbes, files, changes)
	if stillBlocked.Passed || len(stillBlocked.Findings) != 3 {
		t.Fatalf("blank pass note must not pass: %+v", stillBlocked)
	}

	// With non-empty passes (by path and by target) + checks ledger: passes cleanly.
	probes := topology.ProbeDocument{
		Checks: []topology.CheckEntry{
			{Name: "unit tests", Status: "passed", Note: "go test ./..."},
			{Name: "integration", Status: "untested", Note: "no staging DB"},
		},
		Passes: map[string]*topology.PassEntry{
			"orphan.py":     {Kind: "unowned_file", Note: "One-off migration script"},
			"app:gone.go":   {Kind: "missing_anchor_file", Note: "Generated on build"},
			"go:go.mod":     {Note: "Workspace managed by parent module"},
		},
	}
	passed := ReviewDiff(t.Context(), "", "h3", tree, tree, probes, files, changes)
	if !passed.Passed || len(passed.Findings) != 0 || len(passed.PassedFindings) != 3 || len(passed.Checks) != 2 {
		t.Fatalf("expected responsibility passes to unblock: %+v", passed)
	}
	for _, pf := range passed.PassedFindings {
		if pf.PassNote == "" {
			t.Fatalf("passed finding missing pass_note: %+v", pf)
		}
	}
}

func TestReviewDiffFocusesOnlyOnCurrentDiff(t *testing.T) {
	tree := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "app", Name: "App", Anchors: []topology.Anchor{
				{Path: "main.go"},
				{Path: "preexisting_missing.go"},
			}},
		},
	}
	// Repository has pre-existing unowned legacy files and a pre-existing broken anchor.
	files := []string{"main.go", "legacy1.go", "legacy2.go"}
	// Current diff only touches main.go.
	report := ReviewDiff(t.Context(), "", "h", tree, tree, topology.ProbeDocument{}, files, []worktree.Change{{Path: "main.go"}})
	if !report.Passed || len(report.Findings) != 0 {
		t.Fatalf("untouched historical debt should not block diff: %+v", report)
	}

	// Deleting main.go without updating its anchor is caught.
	report = ReviewDiff(t.Context(), "", "h2", tree, tree, topology.ProbeDocument{}, []string{"legacy1.go", "legacy2.go"}, []worktree.Change{{Path: "main.go"}})
	if report.Passed || len(report.Findings) != 1 || report.Findings[0].Kind != "missing_anchor_file" || report.Findings[0].Path != "main.go" {
		t.Fatalf("deleted anchored file not caught: %+v", report)
	}

	// Full coverage scan reports everything for legacy topology reconstruction.
	cov := ScanCoverage(t.Context(), tree, topology.ProbeDocument{}, files)
	if cov.TotalFiles != 3 || cov.OwnedFiles != 1 || cov.UnownedFiles != 2 || len(cov.Unowned) != 2 || len(cov.Gaps) != 3 {
		t.Fatalf("unexpected coverage scan: %+v", cov)
	}
}

func TestRemovedTopologyBlocks(t *testing.T) {
	report := ReviewDiff(context.Background(), "", "tree", &topology.Topology{}, nil, topology.ProbeDocument{}, nil, nil)
	if len(report.HardErrors) != 1 || !strings.Contains(report.HardErrors[0], "topology_removed") || report.Passed {
		t.Fatalf("%+v", report)
	}
}

func TestInvalidProbeCheckBlocks(t *testing.T) {
	tree := &topology.Topology{Nodes: []topology.Node{{ID: "app", Name: "App", Anchors: []topology.Anchor{{Path: "main.go"}}}}}
	probes := topology.ProbeDocument{Checks: []topology.CheckEntry{{Name: "tests", Status: "invalid"}}}
	report := ReviewDiff(t.Context(), "", "h", tree, tree, probes, []string{"main.go"}, []worktree.Change{{Path: "main.go"}})
	if report.Passed || len(report.HardErrors) != 1 || !strings.Contains(report.HardErrors[0], "invalid_probe_check") {
		t.Fatalf("expected invalid check error: %+v", report)
	}
}

func TestLanguageAgnosticNoSymbolGate(t *testing.T) {
	// Even with symbols declared on anchors, gate does not parse Go/JS/Python ASTs or block on symbol names.
	tree := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "app", Name: "App", Anchors: []topology.Anchor{{Path: "main.go", Symbols: []string{"NonExistentSymbol"}}}},
		},
	}
	report := ReviewDiff(t.Context(), "", "h", tree, tree, topology.ProbeDocument{}, []string{"main.go"}, []worktree.Change{{Path: "main.go"}})
	if !report.Passed || len(report.Findings) != 0 {
		t.Fatalf("gate must be language-agnostic and not block on symbols: %+v", report)
	}
}

func TestApplyChecksDelta(t *testing.T) {
	base := topology.ProbeDocument{Checks: []topology.CheckEntry{
		{Name: "old-1", Status: "passed", Note: "done"},
		{Name: "old-2", Status: "passed", Note: "done"},
	}}
	report := Report{Checks: []topology.CheckEntry{
		{Name: "old-1", Status: "passed", Note: "done"},
		{Name: "old-2", Status: "passed", Note: "done"},
		{Name: "new-check", Status: "passed", Note: "added"},
	}}
	ApplyChecksDelta(&report, base)
	if report.ChecksTotal != 3 || len(report.Checks) != 1 || report.Checks[0].Name != "new-check" {
		t.Fatalf("unexpected delta: total=%d checks=%+v", report.ChecksTotal, report.Checks)
	}
}
