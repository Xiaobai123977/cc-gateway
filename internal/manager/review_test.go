package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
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
			{ID: "alpha", Name: "Alpha", Kind: "worker", Meta: map[string]any{"entry": true}, Description: "First function", Summary: "Returns a value", Anchors: []topology.Anchor{{Path: "a.go", Symbols: []string{"Alpha"}}}},
			{ID: "beta", Name: "Beta", Kind: "worker", Meta: map[string]any{"entry": true}, Description: "Second function", Summary: "Returns a value", Anchors: []topology.Anchor{{Path: "b.go", Symbols: []string{"Beta"}}}},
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
	task, err := m.Start(ctx, StartRequest{Workdir: dir, Prompt: "Bound text", Isolate: id == "", NodeID: id})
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

func TestParallelTopologyBranchesMerge(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	a := isolated(t, m, ctx, dir, "alpha")
	ra := nextRun(t, ctx, executor)
	if ra.req.Workdir != a.WorktreePath || !strings.Contains(ra.req.SystemPrompt, "Work freely within the assigned worktree") ||
		!strings.Contains(ra.req.SystemPrompt, `"path":"a.go"`) {
		t.Fatalf("runner not bound: %+v", ra.req)
	}
	b := isolated(t, m, ctx, dir, "beta")
	rb := nextRun(t, ctx, executor)
	view, err := m.QueryTopology(ctx, topology.QueryOptions{Workdir: dir})
	if err != nil || len(view.Nodes) != 2 || !view.Nodes[0].Occupied || !view.Nodes[1].Occupied {
		t.Fatalf("occupancy: %+v %v", view, err)
	}
	put(t, a.WorktreePath, "a.go", "package example\n\nfunc Alpha() int { return 2 }\n")
	put(t, b.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 3 }\n")
	doneRound(t, m, ctx, a, ra)
	doneRound(t, m, ctx, b, rb)
	var results [2]ReviewMerge
	var errs [2]error
	var wg sync.WaitGroup
	for i, id := range []string{a.ID, b.ID} {
		wg.Go(func() {
			results[i], errs[i] = m.Merge(ctx, id, "", MergeOptions{Cleanup: true})
			if errors.Is(errs[i], worktree.ErrMergeChanged) {
				results[i], errs[i] = m.Merge(ctx, id, "", MergeOptions{Cleanup: true})
			}
		})
	}
	wg.Wait()
	for i, r := range results {
		if errs[i] != nil || r.Status != "merged" || !r.Cleaned || r.Commit == "" {
			t.Fatalf("merge: %+v %v", r, errs[i])
		}
	}
	if got := gitTest(t, dir, "status", "--porcelain"); got != "" {
		t.Fatalf("base dirty: %s", got)
	}
	if got := gitTest(t, dir, "rev-list", "--count", "--merges", "HEAD"); got != "2" {
		t.Fatalf("merge count %s", got)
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
	doneRound(t, m, ctx, a, ra)
	doneRound(t, m, ctx, b, rb)
}

func TestMergeVerificationRunsConcurrentlyAndRejectsStaleCandidate(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	repo := repoFixture(t, true)
	tree, err := topology.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	barriers := [2]string{filepath.Join(t.TempDir(), "alpha"), filepath.Join(t.TempDir(), "beta")}
	for i, node := range tree.Nodes {
		tree.Nodes[i].Verify = &topology.VerifySpec{Steps: []topology.VerifyStep{{
			Name: node.ID, Argv: []string{exe, "-test.run=^TestGateCommand$", "--", "barrier", barriers[i]},
		}}}
	}
	writeStage3Topology(t, repo, tree)
	gitTest(t, repo, "commit", "-am", "declare concurrent checks")
	a := isolated(t, m, ctx, repo, "alpha")
	ra := nextRun(t, ctx, executor)
	b := isolated(t, m, ctx, repo, "beta")
	rb := nextRun(t, ctx, executor)
	put(t, a.WorktreePath, "a.go", "package example\nfunc Alpha() int { return 31 }\n")
	put(t, b.WorktreePath, "b.go", "package example\nfunc Beta() int { return 32 }\n")
	doneRound(t, m, ctx, a, ra)
	doneRound(t, m, ctx, b, rb)
	type result struct {
		out ReviewMerge
		err error
	}
	merge := func(id string) <-chan result {
		done := make(chan result, 1)
		go func() {
			out, err := m.Merge(ctx, id, "", MergeOptions{})
			done <- result{out, err}
		}()
		return done
	}
	waitForStart := func(path string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(path + ".ready"); err == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("verification never reached %s", path)
	}
	receive := func(done <-chan result) result {
		t.Helper()
		select {
		case r := <-done:
			return r
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return result{}
		}
	}
	aDone := merge(a.ID)
	defer func() { _ = os.WriteFile(barriers[0]+".release", nil, 0600) }()
	waitForStart(barriers[0])
	bDone := merge(b.ID)
	defer func() { _ = os.WriteFile(barriers[1]+".release", nil, 0600) }()
	waitForStart(barriers[1])
	put(t, filepath.Dir(barriers[1]), filepath.Base(barriers[1])+".release", "")
	first := receive(bDone)
	if first.err != nil || first.out.Status != "merged" {
		t.Fatalf("B failed while A was testing: %+v", first)
	}
	put(t, filepath.Dir(barriers[0]), filepath.Base(barriers[0])+".release", "")
	stale := receive(aDone)
	if !errors.Is(stale.err, worktree.ErrMergeChanged) || gitTest(t, repo, "rev-parse", "HEAD") != first.out.Commit {
		t.Fatalf("stale A changed base: %+v", stale)
	}
	retried, err := m.Merge(ctx, a.ID, "", MergeOptions{})
	if err != nil || retried.Status != "merged" || retried.Gate.Cached ||
		!strings.Contains(gitTest(t, repo, "show", "HEAD:a.go"), "return 31") ||
		!strings.Contains(gitTest(t, repo, "show", "HEAD:b.go"), "return 32") {
		t.Fatalf("retry: %+v %v", retried, err)
	}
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
	preview, err := m.Verify(ctx, b.ID, VerifyOptions{})
	view, inspectErr := m.Inspect(b.ID, 0)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if err != nil || view.Conflict == nil || !slices.Equal(view.Conflict.ConflictingFiles, []string{topology.DirJSONFile, "a.go"}) ||
		!strings.Contains(view.Conflict.ConflictSummary, "<<<<<<<") ||
		!strings.Contains(view.Conflict.ConflictSummary, "Returns eight") ||
		!strings.Contains(view.Conflict.ConflictSummary, "return 8") {
		t.Fatalf("preview: %+v %v", view.Conflict, err)
	}
	for _, name := range view.Conflict.ConflictingFiles {
		if !slices.ContainsFunc(preview.Warnings, func(w gate.Warning) bool { return w.Code == "git_merge_conflict" && w.Target == name }) {
			t.Fatalf("missing conflict warning: %s", name)
		}
	}
	second, err := m.Merge(ctx, b.ID, "", MergeOptions{Cleanup: true})
	if err != nil || second.Status != "conflict" || !slices.Equal(second.ConflictingFiles, view.Conflict.ConflictingFiles) ||
		!strings.Contains(second.ConflictSummary, "return 8") {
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

func TestAntiDriftWorkflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"scope", "signature", "schema", "anchor", "topology-sync"} {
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
			if staged := gitTest(t, task.WorktreePath, "diff", "--cached", "--name-only"); staged != "" {
				t.Fatalf("preview staged %s", staged)
			}
			merge, err := m.Merge(ctx, task.ID, "", MergeOptions{Cleanup: true})
			if err != nil {
				t.Fatal(err)
			}
			if tc == "topology-sync" || tc == "signature" {
				if merge.Status != "merged" || merge.Gate == nil {
					t.Fatalf("owned change blocked merge: %+v", merge)
				}
				return
			}
			if merge.Status != "gate_failed" || merge.Gate == nil {
				t.Fatalf("not blocked: %+v", merge)
			}
			switch tc {
			case "scope":
				if len(merge.Gate.BlockingDebt) != 1 || merge.Gate.BlockingDebt[0].Path != "outside.txt" {
					t.Fatalf("scope: %+v", merge.Gate)
				}
			case "schema":
				if len(merge.HardErrors) == 0 {
					t.Fatalf("schema: %+v", merge.Gate)
				}
			case "anchor":
				if len(merge.Gate.BlockingDebt) != 1 || merge.Gate.BlockingDebt[0].Kind != "missing_anchor_file" {
					t.Fatalf("anchor: %+v", merge.Gate)
				}
			}
		})
	}
}

func TestBroadAnchorAndExactSymbolCanOverlap(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tree.Nodes[0].Anchors = append(tree.Nodes[0].Anchors, topology.Anchor{Path: "*.go"}, tree.Nodes[0].Anchors[0])
	tree.Nodes[1].Kind = "store"
	tree.Nodes[1].Anchors = nil
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.DirJSONFile, string(data))
	gitTest(t, dir, "commit", "-am", "declare store")
	task := isolated(t, m, ctx, dir, "alpha")
	r := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 9 }\n")
	syncTopology(t, task.WorktreePath, "Returns the updated values")
	doneRound(t, m, ctx, task, r)
	merge, err := m.Merge(ctx, task.ID, "", MergeOptions{Cleanup: true})
	if err != nil || merge.Status != "merged" || merge.Gate == nil ||
		len(merge.Gate.AnchorErrors) != 0 {
		t.Fatalf("overlapping anchors: %+v %v", merge, err)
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
	// Uncommitted working-tree edits must not leak into a historical read.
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
