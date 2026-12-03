package gate

import (
	"context"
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
	var anchors []topology.Anchor
	for _, node := range tree.Nodes {
		anchors = append(anchors, topology.Anchors(node)...)
	}
	failures, err := checkAnchors(context.Background(), worktree.Workspace{Path: root}, anchors, tracked)
	if err != nil || len(failures) != 0 {
		t.Fatalf("repository anchors: %v, %v", failures, err)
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
