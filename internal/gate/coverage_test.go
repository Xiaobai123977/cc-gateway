package gate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func TestDirectoryCoverageSuggestsUnambiguousShard(t *testing.T) {
	root := t.TempDir()
	const alpha = topology.LeavesDir + "/alpha.json"
	const beta = topology.LeavesDir + "/beta.json"
	fixture := map[string]string{
		topology.DirJSONFile: `{"granularity":"leaf","nodes":[{"id":"alpha","name":"Alpha"},{"id":"beta","name":"Beta"}]}`,
		alpha:                `{"parent":"alpha","nodes":[{"id":"a","name":"Kept","code_anchors":[{"path":"pkg/a.go","symbols":["Kept"]}]}]}`,
		beta:                 `{"parent":"beta","nodes":[{"id":"b","name":"Beta","kind":"file","code_anchors":[{"path":"pkg/b.go"}]}]}`,
		"pkg/a.go":           "package fixture\n\nfunc Kept() {}\n\nfunc Unowned() {}\n",
		"pkg/new.go":         "package fixture\n",
	}
	files := writeCoverageFixture(t, root, fixture)
	tree, err := topology.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	coverage, err := ScanLeafCoverage(context.Background(), root, tree, files)
	if err != nil || len(coverage.Gaps) != 2 {
		t.Fatalf("coverage: %+v %v", coverage, err)
	}
	for _, gap := range coverage.Gaps {
		if gap.SuggestedParent != "alpha" || gap.SuggestedShard != alpha {
			t.Fatalf("missing suggestion: %+v", gap)
		}
	}
	files = append(files, writeCoverageFixture(t, root, map[string]string{"pkg/b.go": "package fixture\n"})...)
	coverage, err = ScanLeafCoverage(context.Background(), root, tree, files)
	if err != nil || len(coverage.Gaps) != 2 {
		t.Fatalf("coverage: %+v %v", coverage, err)
	}
	for _, gap := range coverage.Gaps {
		if gap.Kind == "unowned_file" && (gap.SuggestedParent != "" || gap.SuggestedShard != "") {
			t.Fatalf("ambiguous file suggestion: %+v", gap)
		}
	}
}

func TestLeafGranularityUnownedFileAndLinesWarnings(t *testing.T) {
	root := t.TempDir()
	large := "package example\nfunc Body() {\n" + strings.Repeat("\tprintln(0)\n", 80) + "}\n"
	small := "package example\nfunc Body() {\n" + strings.Repeat("\tprintln(0)\n", 79) + "}\n"
	names := writeCoverageFixture(t, root, map[string]string{
		"pkg/partial.go": `// Package example is a fixture.
package example

import (
	"fmt"
)

func Kept() {}

// A legacy function.
func Unclaimed() {
	fmt.Println(1)

	// A comment in the gap.
	fmt.Println(2)
}

/* A comment between two legacy declarations.
*/
func AlsoUnclaimed() {}

func ClaimedByRange() {}

func ClaimedByParent() {}

func LastGap() {}
`,
		"pkg/a_test.go":               "package example\nfunc TestHelper() {}\n",
		"pkg/container.go":            "package example\nfunc ContainerOnly() {}\n",
		"isolated/standalone_test.go": "package example\nfunc TestStandalone() {}\n",
		"isolated/README.md":          "Test fixtures\n",
		"asset.bin":                   "\x00\x01",
		"coarse.go":                   large,
		"mixed.go":                    large,
		"small.go":                    small,
		"loose.go":                    "package example\nfunc Loose() {}\n",
		"range.go":                    "package example\nfunc Only() {}\n",
		"docs/skip.go":                "package example\nfunc Generated() {}\n",
		"docs/guide.md":               "Auxiliary documentation\n",
		topology.YAMLFile:             "nodes: []\n",
		topology.ProbeJSONFile:        `{"nodes":{}}`,
		topology.ProbeYAMLFile:        `nodes: {}`,
	})
	const graph = `{
		"auxiliary_paths":["docs/"],
		"nodes":[
			{"id":"module","name":"App architecture","code_anchors":[{"path":"pkg/container.go"},{"path":"pkg/partial.go","lines":[[24,24]]}],"children":[
				{"id":"kept","name":"Kept","code_anchors":[{"path":"pkg/partial.go","symbols":["Kept"]}]},
				{"id":"range-block","name":"ClaimedByRange","summary":"Owns the designated block","code_anchors":[{"path":"pkg/partial.go","lines":[[22,22]]}]}
			]},
			{"id":"coarse","name":"Coarse","summary":"Owns the large fixture","code_anchors":[{"path":"coarse.go"}]},
			{"id":"mixed","name":"Mixed","summary":"Owns the mixed fixture","code_anchors":[{"path":"mixed.go"}]},
			{"id":"mixed-part","name":"Mixed part","summary":"Owns the header of the mixed fixture","code_anchors":[{"path":"mixed.go","lines":[[2,2]]}]},
			{"id":"small","name":"Small","summary":"Owns the small fixture","code_anchors":[{"path":"small.go"}]},
			{"id":"range","name":"Range","summary":"Uses explicit and symbol anchors","code_anchors":[{"path":"range.go","symbols":["Only"],"lines":[[1,99]]}]},
			{"id":"docs","name":"Docs","summary":"Owns documentation and auxiliary files","code_anchors":[{"path":"isolated/README.md"},{"path":"docs/skip.go","lines":[[99,99]]}]}
		]
	}`
	want := []string{
		"unowned_file:asset.bin", "coarse_leaf_file:coarse:coarse.go", "unowned_file:isolated/standalone_test.go", "unowned_file:loose.go",
		"unowned_lines:mixed.go:3-82", "unowned_lines:pkg/container.go:2-2", "unowned_lines:pkg/partial.go:11-20", "unowned_lines:pkg/partial.go:26-26",
		"anchor_lines:range:range.go:1-99",
	}
	names = append(names, topology.JSONFile, "loose.go")
	gate := Gate{Git: fixtureDiff{diff: worktree.Diff{
		Files: []worktree.Change{{Path: "loose.go"}, {Path: topology.JSONFile}}, Tracked: names,
	}}}
	for _, granularity := range []string{"leaf", "", "standard"} {
		mode := granularity
		if mode == "" {
			mode = "default"
		}
		t.Run(mode, func(t *testing.T) {
			document := graph
			if granularity != "" {
				document = fmt.Sprintf(`{"granularity":%q,`, granularity) + graph[1:]
			}
			writeFixture(t, root, topology.JSONFile, document)
			tree, err := ReadTopology(root)
			if err != nil {
				t.Fatal(err)
			}
			result, err := ScanLeafCoverage(t.Context(), root, tree, names)
			if err != nil {
				t.Fatal(err)
			}
			_, report, err := gate.Review(t.Context(), worktree.Workspace{Path: root}, nil, "", 0, false)
			if err != nil || len(report.HardErrors) != 0 || len(report.AnchorErrors) != 0 {
				t.Fatalf("review: %+v, %v", report, err)
			}
			var targets []string
			warnings := make(map[string]Warning)
			var orphan bool
			for _, warning := range report.Warnings {
				warnings[warning.Target] = warning
				orphan = orphan || warning.Code == "orphan_code"
				kind, _, _ := strings.Cut(warning.Target, ":")
				switch kind {
				case "unowned_file", "unowned_lines", "coarse_leaf_file", "anchor_lines":
					targets = append(targets, warning.Target)
				}
			}
			if granularity != "leaf" {
				if len(targets) != 0 || len(result.Gaps) != 0 || result.UnownedFiles != 0 || result.UnownedBlocks != 0 || !orphan {
					t.Fatalf("standard coverage changed: %+v, targets %v, orphan %t", result, targets, orphan)
				}
				return
			}
			if !slices.Equal(targets, want) || len(result.Gaps) != len(want) || result.UnownedFiles != 3 || result.UnownedBlocks != 4 || orphan {
				t.Fatalf("leaf coverage: %+v, targets %v, orphan %t", result, targets, orphan)
			}
			if _, present := warnings["vague_summary:kept"]; present || warnings["vague_summary:module"].ID == "" {
				t.Fatalf("nested and shallow summary diagnostics: %+v", report.Diagnostics)
			}
			if report.Passed || report.StaticChecks[2].Status != "warning" {
				t.Fatalf("coverage did not warn at the static gate: %+v", report)
			}
			for index, gap := range result.Gaps {
				warning := warnings[want[index]]
				id := sha256.Sum256([]byte("topology_quality:" + want[index]))
				if gap.target != want[index] || gap.WarningID != fmt.Sprintf("%x", id[:8]) || warning.ID != gap.WarningID ||
					warning.Code != "topology_quality" || warning.Message != gap.Message || !warning.Persistable() ||
					warning.Fingerprint != gap.fingerprint || warning.Status != "open" {
					t.Fatalf("gap/report mismatch: %+v, %+v", gap, warning)
				}
				if gap.target == "unowned_lines:pkg/partial.go:11-20" && (gap.Symbol != "Unclaimed" || !strings.Contains(gap.Message, "func Unclaimed()")) {
					t.Fatalf("missing declaration preview: %+v", gap)
				}
			}
		})
	}
}

func TestLeafCoverageFingerprintsStayLocal(t *testing.T) {
	root := t.TempDir()
	const partial = "package example\nfunc First() {}\n\nfunc Second() {}\n\nfunc Legacy() {}\n"
	names := writeCoverageFixture(t, root, map[string]string{
		"pkg/partial.go": partial, "pkg/loose.go": "package example\n", "other/owned.txt": "Owned\n", "other/loose.md": "Loose\n",
	})
	tree := &topology.Topology{Granularity: "leaf", AuxiliaryPaths: []string{"tmp/", "*.log"}, Nodes: []topology.Node{
		{ID: "pkg", Anchors: []topology.Anchor{{Path: "pkg/partial.go", Lines: [][2]int{{4, 4}, {2, 2}, {2, 2}}}, {Path: "other/owned.txt"}}},
	}}
	const block = "unowned_lines:pkg/partial.go:6-6"
	const loose = "unowned_file:pkg/loose.go"
	const other = "unowned_file:other/loose.md"
	read := func() map[string]CoverageGap {
		t.Helper()
		return coverageGapsByTarget(t, root, tree, names)
	}
	check := func(before, after map[string]CoverageGap, changed ...string) {
		t.Helper()
		for _, target := range []string{block, loose, other} {
			first, second := before[target], after[target]
			if first.WarningID == "" || first.WarningID != second.WarningID || first.fingerprint == "" || second.fingerprint == "" ||
				(first.fingerprint != second.fingerprint) != slices.Contains(changed, target) {
				t.Fatalf("fingerprint for %q: %+v -> %+v; want changes for %v", target, first, second, changed)
			}
		}
	}
	before := read()
	if !slices.Equal(tree.Nodes[0].Anchors[0].Lines, [][2]int{{4, 4}, {2, 2}, {2, 2}}) {
		t.Fatal("normalization mutated the original topology")
	}
	tree.Nodes[0].Anchors[0].Lines = [][2]int{{2, 2}, {4, 4}}
	slices.Reverse(tree.Nodes[0].Anchors)
	slices.Reverse(tree.AuxiliaryPaths)
	slices.Reverse(names)
	check(before, read())
	tree.Nodes[0].Anchors[0].Note = "Changed in the same owning node, but in another directory."
	after := read()
	check(before, after, other)
	writeFixture(t, root, "pkg/partial.go", strings.Replace(partial, "Legacy() {}", "Legacy() { println(1) }", 1))
	before = read()
	check(after, before, block)
	tree.Nodes[0].Anchors[1].Note = "Changed the binding for the file with the gap."
	after = read()
	check(before, after, block, loose)
	tree.AuxiliaryPaths = append(tree.AuxiliaryPaths, "unused/")
	check(after, read(), loose, other)
}

func TestLeafCoverageInvalidGlobRangesAreAtomic(t *testing.T) {
	root := t.TempDir()
	names := writeCoverageFixture(t, root, map[string]string{
		"doc/a.txt": "a\r\nsecond\r\n", "doc/b.txt": "b\nsecond", "doc/c.txt": "c\nsecond\nthird\n", "doc/empty.md": "",
	})
	tree := &topology.Topology{Granularity: "leaf", Nodes: []topology.Node{{ID: "docs", Anchors: []topology.Anchor{
		{Path: "doc/*.txt", Lines: [][2]int{{1, 2}, {3, 3}, {3, 3}, {4, 2}, {0, 1}}},
		{Path: "doc/*.txt", Lines: [][2]int{{3, 3}}},
		{Path: "doc/empty.md", Lines: [][2]int{{1, 1}}},
	}}}}
	before := coverageGapsByTarget(t, root, tree, names)
	if len(before) != 4 || before["anchor_lines:docs:doc/empty.md:1-1"].WarningID == "" {
		t.Fatalf("expected three grouped invalid ranges plus one in the empty file: %+v", before)
	}
	const target = "anchor_lines:docs:doc/*.txt:3-3"
	group := before[target]
	if group.WarningID != warningID("topology_quality", target) || group.Path != "doc/*.txt" || group.Kind != "invalid_anchor_lines" ||
		!strings.Contains(group.Message, "doc/a.txt (2 physical lines), doc/b.txt (2 physical lines)") || strings.Contains(group.Message, "doc/c.txt") {
		t.Fatalf("expected one canonical warning for the invalid matches: %+v", group)
	}
	writeFixture(t, root, "doc/c.txt", "changed c\nsecond\nthird\n")
	if unchanged := coverageGapsByTarget(t, root, tree, names)[target]; unchanged != group {
		t.Fatalf("editing a valid match changed the group: %+v -> %+v", group, unchanged)
	}
	writeFixture(t, root, "doc/a.txt", "changed a\nsecond\n")
	if changed := coverageGapsByTarget(t, root, tree, names)[target]; changed.WarningID != group.WarningID || changed.fingerprint == group.fingerprint {
		t.Fatalf("editing an invalid match did not refresh the canonical warning: %+v -> %+v", group, changed)
	}
	writeFixture(t, root, "doc/a.txt", "a\nsecond\nthird\n")
	single := coverageGapsByTarget(t, root, tree, names)[target]
	lone := coverageGapsByTarget(t, root, tree, []string{"doc/b.txt"})[target]
	if single.WarningID != group.WarningID || single.fingerprint == group.fingerprint || single.Path != "doc/b.txt" ||
		!strings.Contains(single.Message, "for doc/b.txt (2 physical lines)") || single != lone {
		t.Fatalf("fixing one match did not preserve the canonical ID and single-file detail: %+v -> %+v, lone %+v", group, single, lone)
	}
}

func TestLeafCoverageNonGoSymbolFallbackAndGapJSON(t *testing.T) {
	root := t.TempDir()
	names := writeCoverageFixture(t, root, map[string]string{
		"run.sh":    "run() {\n  echo start\n}\n\nlegacy() {\n  echo pending\n",
		"work.py":   "# comment\ndef handled():\n    print('covered')\n",
		"loose.txt": "Unowned text\n",
	})
	writeFixture(t, root, topology.JSONFile, `{"granularity":"leaf","nodes":[{"id":"scripts","name":"Scripts","summary":"Script entry points","code_anchors":[{"path":"run.sh","symbols":["run","legacy"]},{"path":"work.py","symbols":["handled"]}]}]}`)
	tree, report, err := ReviewTopology(t.Context(), root, "fixture", nil, names)
	if err != nil || len(report.AnchorErrors) != 0 || report.OpenWarningCount != 2 {
		t.Fatalf("expected one source gap and one unowned file: %+v, %v", report, err)
	}
	gaps := coverageGapsByTarget(t, root, tree, names)
	gap := gaps["unowned_lines:run.sh:6-6"]
	if gap.Kind != "unowned_lines" || gap.Symbol != "" || !strings.Contains(gap.Message, "declaration line only") || !strings.Contains(gap.Message, "explicit lines") {
		t.Fatalf("missing explicit-lines cue for an incomplete symbol span: %+v", gap)
	}
	for _, sample := range []struct {
		gap  CoverageGap
		keys []string
	}{
		{gap, []string{"kind", "path", "start", "end", "message", "warning_id"}},
		{gaps["unowned_file:loose.txt"], []string{"kind", "path", "message", "warning_id"}},
	} {
		data, err := json.Marshal(sample.gap)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil || len(fields) != len(sample.keys) {
			t.Fatalf("unexpected coverage gap JSON: %s, %v", data, err)
		}
		for _, key := range sample.keys {
			if _, ok := fields[key]; !ok {
				t.Fatalf("missing %q in %s", key, data)
			}
		}
	}
	for index := range tree.Nodes[0].Anchors {
		if tree.Nodes[0].Anchors[index].Path == "run.sh" {
			tree.Nodes[0].Anchors[index].Lines = [][2]int{{6, 6}}
		}
	}
	if after := coverageGapsByTarget(t, root, tree, names); len(after) != 1 || after["unowned_file:loose.txt"].WarningID == "" {
		t.Fatalf("explicit lines failed to fill the heuristic gap: %+v", after)
	}
}

func TestLeafCoverageSkipsNonRegularFiles(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeFixture(t, outside, "outside.go", "package example\nfunc Outside() {}\n")
	writeFixture(t, root, "loose.go", "package example\nfunc Loose() {}\n")
	if err := os.Symlink(filepath.Join(outside, "outside.go"), filepath.Join(root, "linked.go")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("cannot create directory symlink: %v", err)
	}
	tree := &topology.Topology{Granularity: "leaf"}
	names := []string{"linked.go", "escape", "escape/outside.go", "missing.go", "loose.go"}
	result := coverageGapsByTarget(t, root, tree, names)
	if len(result) != 1 || result["unowned_file:loose.go"].WarningID == "" {
		t.Fatalf("coverage included a non-regular or out-of-root path: %+v", result)
	}
}

func TestLeafCoverageHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := ScanLeafCoverage(ctx, t.TempDir(), &topology.Topology{Granularity: "leaf"}, []string{"unused.go"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("scan did not honor cancellation: %v", err)
	}
}

func writeCoverageFixture(t *testing.T, root string, files map[string]string) []string {
	t.Helper()
	names := make([]string, 0, len(files))
	for name, contents := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0700); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, root, name, contents)
		names = append(names, name)
	}
	return names
}

func coverageGapsByTarget(t *testing.T, root string, tree *topology.Topology, names []string) map[string]CoverageGap {
	t.Helper()
	result, err := ScanLeafCoverage(t.Context(), root, tree, names)
	if err != nil {
		t.Fatal(err)
	}
	if reversed := slices.Clone(names); len(reversed) > 1 {
		slices.Reverse(reversed)
		other, err := ScanLeafCoverage(t.Context(), root, tree, reversed)
		if err != nil || !reflect.DeepEqual(result, other) {
			t.Fatalf("coverage order or fingerprints changed with input order: %+v, %+v, %v", result, other, err)
		}
	}
	gaps := make(map[string]CoverageGap, len(result.Gaps))
	for _, gap := range result.Gaps {
		if _, dup := gaps[gap.target]; dup {
			t.Fatalf("duplicate coverage target: %+v", gap)
		}
		gaps[gap.target] = gap
	}
	return gaps
}
