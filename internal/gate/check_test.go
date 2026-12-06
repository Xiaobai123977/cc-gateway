package gate

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func TestRepositoryTopologyAnchors(t *testing.T) {
	root := filepath.Join("..", "..")
	cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	cmd.Dir = root
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tracked := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	_, report, err := ReviewTopology(t.Context(), root, "repository", nil, DebtReport{}, tracked, nil, nil)
	if err != nil || !report.Passed || report.DebtDelta.CandidateDebtCount != 0 {
		for _, item := range report.BlockingDebt {
			t.Log(item.Kind, item.Path, item.Message)
		}
		for _, warning := range report.Warnings {
			t.Log(warning.Code, warning.Target, warning.Message, warning.Evidence)
		}
		t.Fatalf("repository review: %+v, %v, %v", report.DebtDelta, report.HardErrors, err)
	}
}

func TestDebtIsStableAcrossDiskAndCommit(t *testing.T) {
	root := t.TempDir()
	const config = `{"nodes":[{"id":"app","name":"App","code_anchors":[{"path":"main.go","symbols":["main","missing"]},{"path":"owned.go"},{"path":"absent.go"}]}]}`
	files := map[string]string{
		topology.DirJSONFile:     config,
		topology.DirDepsJSONFile: `{"dependencies":[{"id":"go","kind":"runtime","name":"Go","manifest":"go.mod"}]}`,
		"main.go":                "package main\nfunc main() { helper() }\n",
		"helper.go":              "package main\nfunc helper() {}\n",
		"owned.go":               "package main\nfunc deadOwned() {}\n",
		"loose.go":               "package main\nfunc deadLoose() {}\n",
	}
	var names []string
	for name, data := range files {
		writeFixture(t, root, name, data)
		names = append(names, name)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	git("add", "-A")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "fixture")
	tree, err := topology.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	base, err := ScanDebt(t.Context(), root, tree, names)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := new(worktree.Git).OpenCommitTree(t.Context(), worktree.Repo{Root: root}, git("rev-parse", "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	committed, err := ScanCommitDebt(t.Context(), commit, tree)
	if closeErr := commit.Close(); err != nil || closeErr != nil || !reflect.DeepEqual(base, committed) {
		t.Fatalf("disk and commit differ: %+v %+v %v %v", base, committed, err, closeErr)
	}
	want := map[string]string{"main.go": "healthy", "helper.go": "unowned_active", "owned.go": "dead_owned", "loose.go": "dead_unowned"}
	for _, item := range base.Files {
		if item.Quadrant != want[item.Path] {
			t.Errorf("%s: %s", item.Path, item.Quadrant)
		}
		delete(want, item.Path)
	}
	if len(want) > 0 {
		t.Fatal(want)
	}
	for _, kind := range []string{"unowned_file", "unreachable_file", "missing_anchor_file", "missing_anchor_symbol", "missing_dep_manifest"} {
		if !slices.ContainsFunc(base.Entries, func(item DebtEntry) bool { return item.Kind == kind }) {
			t.Fatalf("missing %s: %v", kind, base.Entries)
		}
	}
	var report Report
	report.applyDebt(base, base, nil)
	if len(report.BlockingDebt) != 0 {
		t.Fatal(report.BlockingDebt)
	}
	report.applyDebt(base, base, []worktree.Change{{Path: "helper.go"}})
	if len(report.BlockingDebt) != 1 || report.BlockingDebt[0].Kind != "unowned_file" {
		t.Fatal(report.BlockingDebt)
	}
	writeFixture(t, root, "main.go", "package main\nfunc main() {}\n")
	candidate, err := ScanDebt(t.Context(), root, tree, names)
	if err != nil {
		t.Fatal(err)
	}
	report.applyDebt(base, candidate, []worktree.Change{{Path: "main.go"}})
	if report.DebtDelta.NewDebtCount != 1 || len(report.BlockingDebt) != 1 ||
		report.BlockingDebt[0].Kind != "missing_anchor_symbol" || report.BlockingDebt[0].Path != "main.go" ||
		len(report.Warnings) != 1 || report.Warnings[0].Target != "helper.go" || report.Warnings[0].Code != "unreachable_file" {
		t.Fatalf("new dead file: %+v", report)
	}
	report.applyDebt(candidate, candidate, []worktree.Change{{Path: "owned.go"}})
	if len(report.BlockingDebt) != 0 || len(report.Warnings) != 1 ||
		report.Warnings[0].Code != "unreachable_file" || report.Warnings[0].Target != "owned.go" {
		t.Fatalf("touched historical reachability finding: %+v", report)
	}
}

func TestRemovedTopologyBlocks(t *testing.T) {
	_, report, err := ReviewTopology(context.Background(), t.TempDir(), "tree", &topology.Topology{}, DebtReport{}, nil, nil, nil)
	if err != nil || len(report.HardErrors) != 1 || !strings.Contains(report.HardErrors[0], "topology_removed") || report.Passed {
		t.Fatalf("%+v %v", report, err)
	}
}

func TestDebtGateRejectsNewDebtOnCleanBaseline(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, topology.DirJSONFile, `{"nodes":[{"id":"app","name":"App","code_anchors":[{"path":"main.go"}]}]}`)
	writeFixture(t, root, "main.go", "package main\nfunc main() {}\n")
	tree, err := topology.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	files := []string{topology.DirJSONFile, "main.go"}
	base, err := ScanDebt(t.Context(), root, tree, files)
	if err != nil || len(base.Entries) != 0 {
		t.Fatalf("clean baseline: %+v, %v", base.Entries, err)
	}

	writeFixture(t, root, "orphan.go", "package main\nfunc unused() {}\n")
	_, report, err := ReviewTopology(t.Context(), root, "candidate", tree, base,
		append(files, "orphan.go"), []worktree.Change{{Path: "orphan.go"}}, nil)
	want := DebtDelta{CandidateDebtCount: 2, NewDebtCount: 2}
	if err != nil || report.Passed || report.DebtDelta != want || len(report.BlockingDebt) != 1 ||
		report.BlockingDebt[0].Kind != "unowned_file" ||
		len(report.Warnings) != 1 || report.Warnings[0].Code != "unreachable_file" {
		t.Fatalf("new debt was not blocked: %+v, %v", report, err)
	}
}

func TestSymbolDebtRequiresParseEvidence(t *testing.T) {
	root := t.TempDir()
	files := []string{"main.go", "mixed/other.go", "mixed/Panel.vue", "bad.go"}
	writeFixture(t, root, files[0], "package main\nfunc main() {}\n")
	writeFixture(t, root, files[1], "package sample\nfunc Other() {}\n")
	writeFixture(t, root, files[2], "<script>function Present() {}</script>")
	writeFixture(t, root, files[3], "package broken\nfunc {")
	tree := &topology.Topology{Nodes: []topology.Node{{
		ID: "app", Name: "App", Anchors: []topology.Anchor{
			{Path: "main.go", Symbols: []string{"main"}},
			{Path: "mixed/*", Symbols: []string{"Present"}},
			{Path: "mixed/Panel.vue", Symbols: []string{"Present"}},
			{Path: "bad.go", Symbols: []string{"Unknown"}},
		},
	}}}
	debt, err := ScanDebt(t.Context(), root, tree, files)
	if err != nil {
		t.Fatal(err)
	}
	var report Report
	report.ReviewFinalDebt(DebtReport{}, debt, nil)
	var symbols []string
	for _, finding := range debt.Entries {
		if finding.Kind == "missing_anchor_symbol" {
			symbols = append(symbols, finding.Path)
		}
	}
	if !report.Passed || !slices.Equal(symbols, []string{"mixed/*"}) ||
		!slices.ContainsFunc(report.Warnings, func(w Warning) bool {
			return w.Code == "missing_anchor_symbol" && w.Target == "mixed/*"
		}) {
		t.Fatalf("symbol findings: %v, report: %+v", symbols, report)
	}
}

func TestDebtGateAllowsLeavingOrReducingUntouchedHistoricalDebt(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, topology.DirJSONFile, `{"nodes":[{"id":"app","name":"App","code_anchors":[{"path":"main.go"}]}]}`)
	var main strings.Builder
	main.WriteString("package main\nfunc main() {\n")
	files := []string{topology.DirJSONFile, "main.go"}
	for i := range 10 {
		name := fmt.Sprintf("legacy%d.go", i)
		writeFixture(t, root, name, fmt.Sprintf("package main\nfunc legacy%d() {}\n", i))
		files = append(files, name)
		if i < 7 {
			fmt.Fprintf(&main, "legacy%d()\n", i)
		}
	}
	main.WriteString("}\n")
	writeFixture(t, root, "main.go", main.String())
	tree, err := topology.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	base, err := ScanDebt(t.Context(), root, tree, files)
	if err != nil || len(base.Entries) != 13 {
		t.Fatalf("legacy baseline: %+v, %v", base.Entries, err)
	}
	quadrants := make(map[string]int)
	for _, file := range base.Files {
		quadrants[file.Quadrant]++
	}
	if quadrants["healthy"] != 1 || quadrants["unowned_active"] != 7 || quadrants["dead_unowned"] != 3 {
		t.Fatalf("legacy quadrant counts: %+v", quadrants)
	}

	t.Run("modifying an owned file", func(t *testing.T) {
		writeFixture(t, root, "main.go", main.String()+"// An unrelated edit.\n")
		_, report, err := ReviewTopology(t.Context(), root, "edit", tree, base, files,
			[]worktree.Change{{Path: "main.go"}}, nil)
		want := DebtDelta{BaselineDebtCount: 13, CandidateDebtCount: 13}
		if err != nil || !report.Passed || report.DebtDelta != want || len(report.BlockingDebt) != 0 {
			t.Fatalf("untouched historical debt blocked an owned edit: %+v, %v", report, err)
		}
	})

	t.Run("deleting a dead file", func(t *testing.T) {
		const removed = "legacy9.go"
		if err := os.Remove(filepath.Join(root, removed)); err != nil {
			t.Fatal(err)
		}
		remaining := slices.DeleteFunc(slices.Clone(files), func(name string) bool { return name == removed })
		_, report, err := ReviewTopology(t.Context(), root, "deletion", tree, base, remaining,
			[]worktree.Change{{Path: removed}}, nil)
		want := DebtDelta{BaselineDebtCount: 13, CandidateDebtCount: 11, ResolvedDebtCount: 2}
		if err != nil || !report.Passed || report.DebtDelta != want || len(report.BlockingDebt) != 0 {
			t.Fatalf("debt-reducing deletion was blocked: %+v, %v", report, err)
		}
	})
}

func TestDebtReportsShardedAndInlineModules(t *testing.T) {
	root := t.TempDir()
	const firstShard = topology.LeavesDir + "/first.json"
	const secondShard = topology.LeavesDir + "/second.json"
	fixtures := map[string]string{
		topology.DirJSONFile: `{"nodes":[{"id":"gateway","name":"Gateway","children":[
			{"id":"access","name":"Access","children":[{"id":"mcp","name":"MCP"},{"id":"worker","name":"Worker"}]},
			{"id":"data","name":"Data","kind":"store","children":[
				{"id":"model-file","name":"Model file","kind":"file","code_anchors":[{"path":"model.txt"}]}]}]}]}`,
		firstShard:   `{"parent":"mcp","nodes":[{"id":"entry","name":"Entry","kind":"file","code_anchors":[{"path":"entry.txt"},{"path":"shared.txt"}]}]}`,
		secondShard:  `{"parent":"mcp","nodes":[{"id":"another","name":"Another leaf","kind":"file","code_anchors":[{"path":"shared.txt"}]}]}`,
		"entry.txt":  "entry\n",
		"model.txt":  "model\n",
		"shared.txt": "shared\n",
	}
	var files []string
	for name, data := range fixtures {
		writeFixture(t, root, name, data)
		files = append(files, name)
	}
	tree, err := topology.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	base, err := ScanDebt(t.Context(), root, tree, files)
	if err != nil || len(base.Entries) != 0 {
		t.Fatalf("anchors under one module must not overlap: %+v, %v", base.Entries, err)
	}

	const workerShard = topology.LeavesDir + "/worker.json"
	writeFixture(t, root, workerShard, `{"parent":"worker","nodes":[{"id":"other","name":"Other leaf","kind":"file","code_anchors":[{"path":"shared.txt"}]}]}`)
	changes := []worktree.Change{{Path: firstShard}, {Path: workerShard}, {Path: "model.txt"}, {Path: "shared.txt"}}
	_, report, err := ReviewTopology(t.Context(), root, "candidate", tree, base, append(files, workerShard), changes, nil)
	if err != nil || report.Passed || !slices.Equal(report.TouchedModules, []string{"data", "mcp", "worker"}) ||
		len(report.BlockingDebt) != 1 || report.BlockingDebt[0].Kind != "overlapping_owner" ||
		report.BlockingDebt[0].Path != "shared.txt" {
		t.Fatalf("module attribution: %+v, %v", report, err)
	}

	_, report, err = ReviewTopology(t.Context(), root, "shard-only", tree, base, append(files, workerShard),
		[]worktree.Change{{Path: workerShard}}, nil)
	if err != nil || !slices.Equal(report.TouchedModules, []string{"worker"}) {
		t.Fatalf("shard-only module attribution: %+v, %v", report, err)
	}
}

func TestReportPassedUsesBlockingFindings(t *testing.T) {
	for _, test := range []struct {
		name, status string
		hard         []string
		debt         []DebtEntry
		passed       bool
	}{
		{name: "advisory", status: "passed", passed: true},
		{name: "hard error", status: "skipped", hard: []string{"structural error"}},
		{name: "blocking debt", status: "skipped", debt: []DebtEntry{{Kind: "unowned_file"}}},
		{name: "failed verification", status: "failed"},
		{name: "approval required", status: "approval_required"},
	} {
		t.Run(test.name, func(t *testing.T) {
			report := Report{BlockingDebt: test.debt, VerifyStatus: test.status}
			report.HardErrors = test.hard
			report.Warn("verify_failed", "medium", "example.go", "An optional step failed.")
			report.UpdateStatus()
			if report.Passed != test.passed || report.OpenWarningCount != 1+len(test.debt) {
				t.Fatalf("unexpected report: %+v", report)
			}
		})
	}
}

func writeFixture(t *testing.T, root, name, data string) {
	t.Helper()
	full := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestGoReachabilityFollowsDeclaredPackageAndReceiver(t *testing.T) {
	graph := newReferenceGraph()
	graph.add("go.mod", []byte("module example.test/project\n"))
	sources := map[string]string{
		"cmd/main.go":               "package main\nimport \"example.test/project/net-server/v2\"\nfunc main() { srv := &network.Server[int]{}; srv.Handle() }",
		"net-server/v2/server.go":   "package network\ntype Server[T any] struct{}",
		"net-server/v2/handlers.go": "package network\nfunc (*Server[T]) Handle() {}",
		"net-server/v2/unused.go":   "package network\nfunc unused() {}",
	}
	files := make(map[string]bool)
	for name, code := range sources {
		graph.add(name, []byte(code))
		files[name] = true
	}
	active, err := graph.reachable(t.Context(), files, make(map[string]bool))
	if err != nil || !active["net-server/v2/server.go"] || !active["net-server/v2/handlers.go"] || active["net-server/v2/unused.go"] {
		t.Fatalf("reachable: %v, %v", active, err)
	}
}

func TestDebtExcludesTestScaffoldingButChecksAnchors(t *testing.T) {
	for _, dir := range []string{"test", "tests", "__tests__"} {
		t.Run(dir, func(t *testing.T) {
			root := t.TempDir()
			const testFile = "app_test.go"
			frameworkDir := dir + "/e2e/framework"
			helper := frameworkDir + "/helper.go"
			missing := frameworkDir + "/missing.go"
			writeFixture(t, root, "go.mod", "module example.test/project\n")
			writeFixture(t, root, testFile, fmt.Sprintf("package app\nimport (\"testing\"; %q)\nfunc TestApp(t *testing.T) { framework.Helper() }\n", "example.test/project/"+frameworkDir))
			writeFixture(t, root, helper, "package framework\nfunc Helper() {}\n")
			tree := &topology.Topology{
				AuxiliaryPaths: []string{"go.mod"},
				Nodes: []topology.Node{{
					ID: "e2e", Name: "E2E scaffolding",
					Anchors: []topology.Anchor{
						{Path: helper, Symbols: []string{"Helper", "Missing"}},
						{Path: missing},
					},
				}},
			}
			report, err := ScanDebt(t.Context(), root, tree, []string{"go.mod", testFile, helper})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(report.Files, []FileReachability{{Path: "go.mod", Quadrant: "healthy"}}) {
				t.Fatalf("production files: %+v", report.Files)
			}
			if entries := report.Entries; len(entries) != 2 ||
				entries[0].Path != helper || entries[0].Kind != "missing_anchor_symbol" ||
				entries[1].Path != missing || entries[1].Kind != "missing_anchor_file" {
				t.Fatalf("anchor debt: %+v", entries)
			}
		})
	}
}
