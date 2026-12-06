package gate

import (
	"context"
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
	_, report, err := ReviewTopology(t.Context(), root, "repository", nil, DebtReport{}, tracked, nil, nil, nil)
	if err != nil || !report.Passed {
		for _, item := range report.BlockingDebt {
			t.Log(item.Kind, item.Path, item.Message)
		}
		t.Fatalf("repository review: %v, %v", report.HardErrors, err)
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
	if report.DebtDelta.NewDebtCount != 1 || !slices.ContainsFunc(report.BlockingDebt, func(entry DebtEntry) bool { return entry.Path == "helper.go" && entry.Kind == "unreachable_file" }) {
		t.Fatalf("new dead file: %+v", report)
	}
}

func TestRemovedTopologyBlocks(t *testing.T) {
	_, report, err := ReviewTopology(context.Background(), t.TempDir(), "tree", &topology.Topology{}, DebtReport{}, nil, nil, nil, nil)
	if err != nil || len(report.HardErrors) != 1 || !strings.Contains(report.HardErrors[0], "topology_removed") || report.Passed {
		t.Fatalf("%+v %v", report, err)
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
