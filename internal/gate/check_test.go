package gate

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type fixtureDiff struct {
	worktree.Engine
	diff worktree.Diff
}

func TestRepositoryTopologyAnchors(t *testing.T) {
	root := filepath.Join("..", "..")
	tree, err := topology.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	cmd.Dir = root
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tracked := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	failures, err := checkAnchors(context.Background(), root, tree, tracked)
	if err != nil || len(failures) != 0 {
		t.Fatalf("repository anchors: %v, %v", failures, err)
	}
	_, report, err := ReviewTopology(context.Background(), root, "repository", nil, tracked)
	if err != nil || len(report.HardErrors) != 0 || report.OpenWarningCount != 0 {
		for _, w := range report.Warnings {
			t.Log(w.Target, w.Message)
		}
		t.Fatalf("repository review: %v, %v", report.HardErrors, err)
	}
}

func (f fixtureDiff) Diff(context.Context, worktree.Workspace, int, func(string)) (worktree.Diff, error) {
	return f.diff, nil
}

func TestOrphanCodeWarning(t *testing.T) {
	root := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("feature.go", "package demo\nfunc Exported() {}\nfunc hidden() {}\ntype Feature int\nfunc (Feature) Method() {}\n")
	g := Gate{Git: fixtureDiff{diff: worktree.Diff{
		Files:   []worktree.Change{{Path: "feature.go"}, {Path: topology.JSONFile}, {Path: "gone.go"}, {Path: "test.log"}},
		Tracked: []string{"feature.go", topology.JSONFile, "test.log"},
	}}}
	for _, anchor := range []string{"", `,"code_anchors":[{"path":"feature.go"}]`} {
		write(topology.JSONFile, `{"auxiliary_paths":["*.log"],"nodes":[{"id":"feature","name":"Feature","summary":"Implements feature"`+anchor+`}]}`)
		_, report, err := g.Review(context.Background(), worktree.Workspace{Path: root}, nil, "", 0, false)
		if err != nil || len(report.HardErrors) != 0 {
			t.Fatalf("review: %+v, %v", report, err)
		}
		if anchor != "" {
			if len(report.Warnings) != 0 {
				t.Fatalf("warnings remain after anchoring: %+v", report.Warnings)
			}
			continue
		}
		if len(report.Warnings) != 1 || report.Warnings[0].Code != "orphan_code" || report.Warnings[0].Severity != "high" ||
			!slices.Equal(report.Warnings[0].Evidence, []string{"feature.go", "Exported", "Feature"}) {
			t.Fatalf("orphan warning: %+v", report.Warnings)
		}
	}
}

func TestUnlistedPackageTestsAndProbeSidecars(t *testing.T) {
	root := t.TempDir()
	path := "pkg/feature.go"
	if err := os.Mkdir(filepath.Join(root, "pkg"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		topology.JSONFile:      `{"nodes":[{"id":"feature","name":"Feature","summary":"Implements feature","code_anchors":[{"path":"pkg/feature.go"}]}]}`,
		path:                   "package feature\n",
		topology.ProbeJSONFile: "this sidecar is intentionally malformed",
		topology.ProbeYAMLFile: "irrelevant data",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	base, err := ReadTopology(root)
	if err != nil {
		t.Fatal(err)
	}
	probes := []worktree.Change{{Path: topology.ProbeJSONFile}, {Path: topology.ProbeYAMLFile}}
	for _, test := range []string{"", "pkg/feature_test.go"} {
		files := slices.Clone(probes)
		tracked := []string{path, topology.ProbeJSONFile, topology.ProbeYAMLFile}
		if test != "" {
			if err := os.WriteFile(filepath.Join(root, test), []byte("package feature\n"), 0600); err != nil {
				t.Fatal(err)
			}
			files = append(files, worktree.Change{Path: test})
			tracked = append(tracked, test)
		}
		g := Gate{Git: fixtureDiff{diff: worktree.Diff{Files: files, Tracked: tracked}}}
		_, report, err := g.Review(context.Background(), worktree.Workspace{Path: root}, base, "feature", 0, false)
		if err != nil || len(report.HardErrors) != 0 || len(report.OutOfBounds) != 0 || report.TopologyChanged {
			t.Fatalf("review for %q: %+v, %v", test, report, err)
		}
		for _, warning := range report.Warnings {
			if test == "" || warning.Code != "topology_stale" {
				t.Fatalf("unrelated warning for %q: %+v", test, warning)
			}
		}
	}
}

func TestAtomicWarningIDsPerNodeAnchorAndDiagnostic(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		topology.JSONFile:  `{"nodes":[{"id":"source","name":"Source","summary":"Sends data"},{"id":"group","name":"Group","summary":"Organizes receivers","children":[{"id":"first","name":"First","summary":"Receives data","code_anchors":[{"path":"source.go","symbols":["Missing","Another"]},{"path":"absent.go"}]},{"id":"second","name":"Second","summary":"Receives data","code_anchors":[{"path":"source.go","symbols":["Missing"]}]}]}],"edges":[{"from":"source","to":"first"},{"from":"source","to":"second","direction":"roundtrip"}]}`,
		"source.go":        "package example\n",
		"source_first.go":  "package example\n",
		"source_second.go": "package example\n",
	}
	var tracked []string
	for name, data := range files {
		writeFixture(t, root, name, data)
		tracked = append(tracked, name)
	}
	_, report, err := ReviewTopology(context.Background(), root, "fixture", nil, tracked)
	if err != nil || len(report.HardErrors) != 0 || len(report.AnchorErrors) != 4 {
		t.Fatalf("review: %+v, %v", report, err)
	}
	var targets []string
	ids := make(map[string]bool)
	for _, warning := range report.Warnings {
		if warning.Code != "topology_quality" || !strings.HasPrefix(warning.Fingerprint, "sha256:") || len(warning.Fingerprint) != 71 {
			t.Fatalf("wrong warning: %+v", warning)
		}
		want := sha256.Sum256([]byte(warning.Code + ":" + warning.Target))
		if ids[warning.ID] || warning.ID != fmt.Sprintf("%x", want[:8]) {
			t.Fatalf("unexpected or duplicate ID: %+v", warning)
		}
		ids[warning.ID] = true
		targets = append(targets, warning.Target)
	}
	slices.Sort(targets)
	want := []string{
		"anchor:first:absent.go", "anchor:first:source.go#Another", "anchor:first:source.go#Missing", "anchor:second:source.go#Missing",
		"flow_dead_end:first", "unclaimed_sibling_file:first:source_first.go", "unclaimed_sibling_file:first:source_second.go",
		"unclaimed_sibling_file:second:source_first.go", "unclaimed_sibling_file:second:source_second.go",
	}
	if !slices.Equal(targets, want) || report.OpenWarningCount != len(want) {
		t.Fatalf("targets: %v, want %v", targets, want)
	}
}

func TestMalformedProbeSidecarStillNonBlocking(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, topology.JSONFile, `{"nodes":[{"id":"main","name":"Main","summary":"Fixture","code_anchors":[{"path":"missing.go"}]}]}`)
	for _, data := range []string{"{", strings.Repeat(" ", topology.SizeLimit+1)} {
		writeFixture(t, root, topology.ProbeJSONFile, data)
		_, report, err := ReviewTopology(context.Background(), root, "fixture", nil, nil)
		if err != nil || len(report.HardErrors) != 0 || report.OpenWarningCount != 1 || len(report.Warnings) != 1 ||
			report.Warnings[0].Target != "anchor:main:missing.go" || report.Warnings[0].Status != "open" {
			t.Fatalf("report: %+v, %v", report, err)
		}
	}
}

func TestDiagnosticFingerprintsAreLocal(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "receiver.go", "package example\n")
	writeFixture(t, root, "receiver_os.go", "package example\n")
	const graph = `{"nodes":[{"id":"receiver","name":"Receiver","summary":"Receives","code_anchors":[{"path":"receiver.go"}]},{"id":"other","name":"Other","summary":"Other component"}],"edges":[{"id":"flow","from":"other","to":"receiver","label":"initial"},{"id":"broken","from":"unknown","to":"other","label":"initial"}]}`
	read := func(data string) map[string]Warning {
		t.Helper()
		writeFixture(t, root, topology.JSONFile, data)
		_, report, err := ReviewTopology(context.Background(), root, "fixture", nil, []string{"receiver.go", "receiver_os.go"})
		if err != nil || len(report.HardErrors) != 0 {
			t.Fatalf("review: %+v, %v", report, err)
		}
		warnings := make(map[string]Warning)
		for _, warning := range report.Warnings {
			warnings[warning.Target] = warning
		}
		return warnings
	}
	check := func(before, after map[string]Warning, target string, same bool) {
		t.Helper()
		first, second := before[target], after[target]
		if first.ID == "" || first.ID != second.ID || first.Fingerprint == "" || second.Fingerprint == "" || (first.Fingerprint == second.Fingerprint) != same {
			t.Fatalf("fingerprint for %q: %+v -> %+v, want equal: %t", target, first, second, same)
		}
	}
	const sibling = "unclaimed_sibling_file:receiver:receiver_os.go"
	const deadEnd = "flow_dead_end:receiver"
	const edge = "unknown_edge_endpoint:broken:unknown"
	before := read(graph)
	after := read(strings.ReplaceAll(graph, "Other component", "Another summary"))
	check(before, after, sibling, true)
	check(before, after, deadEnd, true)
	check(before, after, edge, true)
	writeFixture(t, root, topology.ProbeJSONFile, `{"nodes":{}}`)
	check(before, read(graph), sibling, true)
	writeFixture(t, root, "another.go", "package example\n")
	check(before, read(graph), sibling, false)
	changed := read(strings.ReplaceAll(graph, `"label":"initial"`, `"label":"changed"`))
	check(before, changed, deadEnd, false)
	check(before, changed, edge, false)
}

func TestAnchorFingerprintsDependOnlyOnAnchorsAndMatchingFiles(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "feature.go", "package example\nfunc Existing() int { return 1 }\n")
	node := topology.Node{ID: "feature", Name: "Feature", Description: "Original description", Summary: "Original summary",
		Constraints: []string{"Original constraint"}, Anchors: []topology.Anchor{
			{Path: "feature.go", Symbols: []string{"Missing"}},
			{Path: "missing.go"},
		}}
	scan := func(node topology.Node) map[string]string {
		t.Helper()
		failures, err := checkAnchors(t.Context(), root, &topology.Topology{Nodes: []topology.Node{node}}, []string{"feature.go"})
		if err != nil || len(failures) != 2 {
			t.Fatalf("expected one missing path and one missing symbol: %+v, %v", failures, err)
		}
		fingerprints := make(map[string]string)
		for _, failure := range failures {
			if failure.fingerprint == "" {
				t.Fatalf("missing fingerprint for %+v", failure)
			}
			fingerprints[failure.target()] = failure.fingerprint
		}
		return fingerprints
	}
	const missingSymbol = "anchor:feature:feature.go#Missing"
	const missingFile = "anchor:feature:missing.go"
	before := scan(node)
	metadataEdit := node
	metadataEdit.Description, metadataEdit.Summary, metadataEdit.Constraints = "Revised description", "Revised summary", []string{"Revised constraint"}
	if after := scan(metadataEdit); !maps.Equal(before, after) {
		t.Fatalf("metadata edit changed fingerprints: %v -> %v", before, after)
	}
	anchorEdit := node
	anchorEdit.Anchors = slices.Clone(node.Anchors)
	anchorEdit.Anchors[0].Symbols = []string{"Existing", "Missing"}
	if after := scan(anchorEdit); before[missingSymbol] == after[missingSymbol] || before[missingFile] == after[missingFile] {
		t.Fatalf("anchor edit did not change both fingerprints: %v -> %v", before, after)
	}
	writeFixture(t, root, "feature.go", "package example\nfunc Existing() int { return 2 }\n")
	if after := scan(node); before[missingSymbol] == after[missingSymbol] || before[missingFile] != after[missingFile] {
		t.Fatalf("source edit should change only the missing-symbol fingerprint: %v -> %v", before, after)
	}
}

func writeFixture(t *testing.T, root, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
