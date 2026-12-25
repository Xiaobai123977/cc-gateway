package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
)

func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

func put(t *testing.T, dir, name, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func syncTopology(t *testing.T, dir, summary string) {
	t.Helper()
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tree.Nodes[0].Summary = summary
	data, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.DirJSONFile, string(data)+"\n")
}

func repoFixture(t *testing.T, bound bool) string {
	t.Helper()
	dir := t.TempDir()
	gitTest(t, dir, "init", "-b", "main")
	gitTest(t, dir, "config", "user.name", "Gateway Test")
	gitTest(t, dir, "config", "user.email", "gateway@example.invalid")
	gitTest(t, dir, "config", "core.autocrlf", "false")
	put(t, dir, "a.go", "package example\n\nfunc Alpha() int { return 1 }\n")
	put(t, dir, "b.go", "package example\n\nfunc Beta() int { return 1 }\n")
	if bound {
		tree := topology.Topology{Nodes: []topology.Node{
			{ID: "alpha", Name: "Alpha", Kind: "worker", Summary: "Returns a value", Anchors: []topology.Anchor{{Path: "a.go", Symbols: []string{"Alpha"}}}},
			{ID: "beta", Name: "Beta", Kind: "worker", Summary: "Returns a value", Anchors: []topology.Anchor{{Path: "b.go", Symbols: []string{"Beta"}}}},
		}, Edges: []topology.Edge{{From: "alpha", To: "beta", Direction: "roundtrip"}}}
		data, err := json.MarshalIndent(tree, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		put(t, dir, topology.DirJSONFile, string(data)+"\n")
	}
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-m", "base")
	return dir
}

func isolated(t *testing.T, m *Manager, ctx context.Context, dir, id string) Snapshot {
	t.Helper()
	var nodes []string
	if id != "" {
		nodes = []string{id}
	}
	task, err := m.Start(ctx, StartRequest{Workdir: dir, Prompt: "Bound text", Isolate: true, Nodes: nodes})
	if err != nil {
		t.Fatal(err)
	}
	if !task.Isolated || task.WorktreePath == dir || task.Branch != "cc-task/"+task.ID {
		t.Fatalf("bad worktree: %+v", task)
	}
	t.Cleanup(func() {
		view, err := m.Inspect(task.ID, 0)
		if err == nil && view.Task.Status.Active() {
			_, _ = m.Interrupt(context.Background(), task.ID, "")
		}
		if err := m.Cleanup(context.Background(), task.ID, true); err != nil {
			t.Error(err)
		}
	})
	return task
}

func doneRound(t *testing.T, m *Manager, ctx context.Context, task Snapshot, run *mockRun) {
	t.Helper()
	emitEvents(t, ctx, run, runner.Event{Kind: runner.Session, SessionID: "saved"},
		runner.Event{Kind: runner.Result, Summary: "done"})
	run.exit <- nil
	result, err := m.Wait(ctx, []string{task.ID}, 2*time.Second)
	if err != nil || result.Status != Idle {
		t.Fatalf("wait: %+v %v", result, err)
	}
}

func TestConcurrentSerializedMergeFourTasksZeroRetries(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	dir := t.TempDir()
	gitTest(t, dir, "init", "-b", "main")
	gitTest(t, dir, "config", "user.name", "Gateway Test")
	gitTest(t, dir, "config", "user.email", "gateway@example.invalid")
	gitTest(t, dir, "config", "core.autocrlf", "false")
	const count = 4
	nodes := make([]topology.Node, count)
	for i := range count {
		file := fmt.Sprintf("mod%d.go", i)
		put(t, dir, file, fmt.Sprintf("package example\nfunc Mod%d() int { return 0 }\n", i))
		nodes[i] = topology.Node{
			ID:      fmt.Sprintf("mod-%d", i),
			Name:    fmt.Sprintf("Mod %d", i),
			Anchors: []topology.Anchor{{Path: file}},
		}
	}
	topoBytes, err := json.MarshalIndent(topology.Topology{Nodes: nodes}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.DirJSONFile, string(topoBytes)+"\n")
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-m", "base")

	tasks := make([]Snapshot, count)
	runs := make([]*mockRun, count)
	for i := range count {
		tasks[i] = isolated(t, m, ctx, dir, fmt.Sprintf("mod-%d", i))
		runs[i] = nextRun(t, ctx, executor)
		put(t, tasks[i].WorktreePath, fmt.Sprintf("mod%d.go", i), fmt.Sprintf("package example\nfunc Mod%d() int { return %d }\n", i, i+1))
		doneRound(t, m, ctx, tasks[i], runs[i])
	}

	// Concurrently invoke Merge on all 4 tasks with ZERO retries: per-repo queue + 20ms merge-tree must succeed for ALL 4!
	results := make([]ReviewMerge, count)
	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			results[i], errs[i] = m.Merge(ctx, tasks[i].ID, "", MergeOptions{Cleanup: true})
		})
	}
	wg.Wait()
	for i := range count {
		if errs[i] != nil || results[i].Status != "merged" || !results[i].Cleaned || results[i].Commit == "" {
			t.Fatalf("concurrent merge %d failed without retry: %+v, err=%v", i, results[i], errs[i])
		}
	}
	if got := gitTest(t, dir, "status", "--porcelain"); got != "" {
		t.Fatalf("base dirty: %s", got)
	}
	if got := gitTest(t, dir, "rev-list", "--count", "--merges", "HEAD"); got != fmt.Sprint(count) {
		t.Fatalf("merge count = %s, want %d", got, count)
	}
	for i := range count {
		content := gitTest(t, dir, "show", fmt.Sprintf("HEAD:mod%d.go", i))
		if !strings.Contains(content, fmt.Sprintf("return %d", i+1)) {
			t.Fatalf("mod%d.go lost after concurrent merge: %s", i, content)
		}
	}
}

func TestConcurrentNodeStartNotBlocked(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	a := isolated(t, m, ctx, dir, "alpha")
	ra := nextRun(t, ctx, executor)
	b := isolated(t, m, ctx, dir, "alpha")
	rb := nextRun(t, ctx, executor)
	if !b.ConcurrentNode || !slices.Equal(b.ConcurrentNodeTasks, []string{a.ID}) || a.WorktreePath == b.WorktreePath {
		t.Fatalf("same-node peers: %+v, %+v", a, b)
	}
	view, err := m.QueryTopology(ctx, topology.QueryOptions{Workdir: dir})
	if err != nil || len(view.Nodes) != 2 || !view.Nodes[0].Occupied || view.Nodes[1].Occupied {
		t.Fatalf("occupancy: %+v %v", view, err)
	}
	doneRound(t, m, ctx, a, ra)
	doneRound(t, m, ctx, b, rb)
}

func TestNativeGitConflictSurfacesCodeAndTopology(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	a := isolated(t, m, ctx, dir, "alpha")
	ra := nextRun(t, ctx, executor)
	b := isolated(t, m, ctx, dir, "alpha")
	rb := nextRun(t, ctx, executor)
	put(t, a.WorktreePath, "a.go", "package example\n\nfunc Alpha() int { return 9 }\n")
	put(t, b.WorktreePath, "a.go", "package example\n\nfunc Alpha() int { return 8 }\n")
	syncTopology(t, a.WorktreePath, "Returns nine")
	syncTopology(t, b.WorktreePath, "Returns eight")
	doneRound(t, m, ctx, a, ra)
	doneRound(t, m, ctx, b, rb)
	first, err := m.Merge(ctx, a.ID, "", MergeOptions{Cleanup: true})
	if err != nil || first.Status != "merged" {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := m.Merge(ctx, b.ID, "", MergeOptions{Cleanup: true})
	if err != nil || second.Status != "conflict" || !slices.Equal(second.ConflictingFiles, []string{topology.DirJSONFile, "a.go"}) ||
		!strings.Contains(second.ConflictSummary, "CONFLICT") {
		t.Fatalf("conflict: %+v %v", second, err)
	}
	if status := gitTest(t, dir, "status", "--porcelain"); status != "" {
		t.Fatalf("base dirty: %s", status)
	}
	if head := gitTest(t, dir, "rev-parse", "HEAD"); head != first.Commit {
		t.Fatalf("base moved: %s", head)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "MERGE_HEAD")); !os.IsNotExist(err) {
		t.Fatalf("merge still in progress: %v", err)
	}
	if err := m.Cleanup(ctx, b.ID, false); err == nil {
		t.Fatal("cleanup silently discarded unmerged changes")
	}
}

func TestAntiDriftWorkflowAndResponsibilityPasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"scope", "scope-with-pass", "schema", "anchor", "topology-sync"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			m, executor, ctx := fixture(t, "")
			dir := repoFixture(t, true)
			task := isolated(t, m, ctx, dir, "alpha")
			r := nextRun(t, ctx, executor)
			put(t, task.WorktreePath, "a.go", "package example\n\nfunc Alpha(n int) int { return n }\n")
			switch tc {
			case "scope":
				put(t, task.WorktreePath, "outside.txt", "new untracked content\n")
			case "scope-with-pass":
				put(t, task.WorktreePath, "outside.txt", "new untracked content\n")
				put(t, task.WorktreePath, topology.DirProbeJSONFile, `{"checks":[{"name":"unit","status":"passed","note":"ok"}],"passes":{"outside.txt":{"kind":"unowned_file","note":"Intentional scratch output"}}}`)
			case "schema":
				put(t, task.WorktreePath, topology.DirJSONFile, `{"nodes":[`)
			case "anchor":
				if err := os.Remove(filepath.Join(task.WorktreePath, "a.go")); err != nil {
					t.Fatal(err)
				}
			case "topology-sync":
				data, err := os.ReadFile(filepath.Join(dir, topology.DirJSONFile))
				if err != nil {
					t.Fatal(err)
				}
				put(t, task.WorktreePath, topology.DirJSONFile, strings.Replace(string(data), "Returns a value", "Returns the supplied number", 1))
			}
			doneRound(t, m, ctx, task, r)
			merge, err := m.Merge(ctx, task.ID, "", MergeOptions{Cleanup: true})
			if err != nil {
				t.Fatal(err)
			}
			if tc == "topology-sync" || tc == "scope-with-pass" {
				if merge.Status != "merged" || merge.Gate == nil {
					t.Fatalf("expected merge to succeed: %+v", merge)
				}
				if tc == "scope-with-pass" && (len(merge.Gate.PassedFindings) != 1 || len(merge.Gate.Checks) != 1) {
					t.Fatalf("expected passed finding and check in merge report: %+v", merge.Gate)
				}
				return
			}
			if merge.Status != "gate_failed" || merge.Gate == nil {
				t.Fatalf("not blocked: %+v", merge)
			}
			switch tc {
			case "scope":
				if len(merge.Gate.Findings) != 1 || merge.Gate.Findings[0].Path != "outside.txt" {
					t.Fatalf("scope: %+v", merge.Gate)
				}
			case "schema":
				if len(merge.HardErrors) == 0 {
					t.Fatalf("schema: %+v", merge.Gate)
				}
			case "anchor":
				if len(merge.Gate.Findings) != 1 || merge.Gate.Findings[0].Kind != "missing_anchor_file" {
					t.Fatalf("anchor: %+v", merge.Gate)
				}
			}
		})
	}
}

func TestSharedFileAcrossModulesMergesCleanly(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Both alpha and beta claim b.go — allowed in v2.1.0!
	tree.Nodes[0].Anchors = append(tree.Nodes[0].Anchors, topology.Anchor{Path: "b.go"})
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.DirJSONFile, string(data))
	gitTest(t, dir, "commit", "-am", "shared file ownership")
	task := isolated(t, m, ctx, dir, "alpha")
	r := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 9 }\n")
	doneRound(t, m, ctx, task, r)
	merge, err := m.Merge(ctx, task.ID, "", MergeOptions{Cleanup: true})
	if err != nil || merge.Status != "merged" || merge.Gate == nil || !slices.Equal(merge.Gate.TouchedModules, []string{"alpha", "beta"}) {
		t.Fatalf("shared file merge: %+v %v", merge, err)
	}
}

func TestMergeRejectsInvalidCombinedTopology(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, false)
	if err := os.Mkdir(filepath.Join(dir, topology.Dir), 0700); err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.DirJSONFile, `{"auxiliary_paths":["a.go","b.go"],"nodes":[{"id":"alpha","name":"Alpha","summary":"Returns a value"}]}`)
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-m", "add topology skeleton")
	task := isolated(t, m, ctx, dir, "")
	doneRound(t, m, ctx, task, nextRun(t, ctx, executor))

	put(t, task.WorktreePath, topology.DirJSONFile, `{"auxiliary_paths":["a.go","b.go"],"nodes":[]}`)
	put(t, dir, topology.DirDepsJSONFile, `{"dependencies":[{"id":"helper","kind":"cli","name":"helper","consumers":["alpha"]}]}`)
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-m", "declare consumer on base")
	base := gitTest(t, dir, "rev-parse", "HEAD")

	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || merged.Status != "gate_failed" ||
		!slices.ContainsFunc(merged.HardErrors, func(message string) bool {
			return strings.Contains(message, "alpha")
		}) || gitTest(t, dir, "rev-parse", "HEAD") != base {
		t.Fatalf("combined topology was accepted: %+v, %v", merged, err)
	}
}

func TestCommittedTopologyDependencies(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required")
	}
	m, _, ctx := fixture(t, "")
	dir := t.TempDir()
	gitTest(t, dir, "init", "-b", "main")
	gitTest(t, dir, "config", "user.name", "Gateway Test")
	gitTest(t, dir, "config", "user.email", "gateway@example.invalid")
	gitTest(t, dir, "config", "core.autocrlf", "false")
	if err := os.MkdirAll(filepath.Join(dir, topology.Dir), 0700); err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.DirJSONFile, `{"nodes":[{"id":"root","name":"Root","children":[{"id":"leaf","name":"Leaf"}]}]}`)
	put(t, dir, topology.DirDepsJSONFile, `{"dependencies":[{"id":"go","kind":"runtime","name":"go","version":"1.25.0"}]}`)
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-m", "first dependency document")
	first := gitTest(t, dir, "rev-parse", "HEAD")
	repo, err := m.git.Detect(ctx, dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	read := func(ref string) *topology.Topology {
		t.Helper()
		tree, err := m.trackedTopology(ctx, repo, ref)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	tree := read(first)
	if len(tree.Dependencies) != 1 || tree.Dependencies[0].ID != "go" {
		t.Fatalf("committed dependencies: %+v", tree.Dependencies)
	}
	put(t, dir, topology.DirDepsJSONFile, `{"dependencies":[{"id":"go","kind":"runtime","name":"go","version":"1.25.0"},{"id":"git","kind":"cli","name":"git"}]}`)
	if got := read(first); got != tree || len(got.Dependencies) != 1 {
		t.Fatalf("historical read used the working tree: %+v", got.Dependencies)
	}
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-m", "add git dependency")
	second := gitTest(t, dir, "rev-parse", "HEAD")
	tree = read(second)
	if len(tree.Dependencies) != 2 || tree.Dependencies[1].ID != "git" || tree.Dependencies[1].Kind != "cli" ||
		tree.Dependencies[1].Version != "" {
		t.Fatalf("updated committed dependencies: %+v", tree.Dependencies)
	}
	gitTest(t, dir, "checkout", "--detach", "HEAD")
	if view, err := m.QueryTopology(ctx, topology.QueryOptions{Workdir: dir, Mode: "node", NodeID: "root"}); err != nil ||
		view.Node == nil || view.Node.ID != "root" {
		t.Fatalf("detached topology view: %+v, %v", view, err)
	}
}
