package gate

import (
	"context"
	"crypto/sha256"
	"fmt"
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
	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	failures, err := checkAnchors(context.Background(), newSourceScan(dir), tree, tracked)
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
		_, report, err := g.Review(context.Background(), worktree.Workspace{Path: root}, nil, nil, 0, false)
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
	base, err := topology.Load(root)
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
		_, report, err := g.Review(context.Background(), worktree.Workspace{Path: root}, base, []string{"feature"}, 0, false)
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
		if warning.Code != "topology_quality" {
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

func writeFixture(t *testing.T, root, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
