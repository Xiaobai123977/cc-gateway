package manager

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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
			{ID: "alpha", Name: "Alpha", Type: "process", Description: "First function", Transform: &topology.Transform{Summary: "Returns a value"}, Anchors: []topology.Anchor{{Path: "a.go", Symbols: []string{"Alpha"}}}},
			{ID: "beta", Name: "Beta", Type: "process", Description: "Second function", Transform: &topology.Transform{Summary: "Returns a value"}, Anchors: []topology.Anchor{{Path: "b.go", Symbols: []string{"Beta"}}}},
		}}
		data, err := json.MarshalIndent(tree, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		put(t, dir, topology.JSONFile, string(data)+"\n")
	}
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-m", "base")
	return dir
}

func isolated(t *testing.T, m *Manager, ctx context.Context, dir, id string) Snapshot {
	t.Helper()
	task, err := m.StartContext(ctx, StartRequest{Workdir: dir, Prompt: "Bound text", Isolate: id == "", NodeID: id})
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
	result, err := m.Wait(ctx, task.ID, 2*time.Second)
	if err != nil || result.Status != Idle {
		t.Fatalf("wait: %+v %v", result, err)
	}
}

func TestParallelTopologyBranchesMerge(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	a := isolated(t, m, ctx, dir, "alpha")
	ra := nextRun(t, ctx, executor)
	if ra.req.Workdir != a.WorktreePath || !strings.Contains(ra.req.SystemPrompt, `"allowed_paths"`) {
		t.Fatalf("runner not bound: %+v", ra.req)
	}
	if _, err := m.StartContext(ctx, StartRequest{Workdir: dir, Prompt: "duplicate", NodeID: "alpha"}); err == nil || !strings.Contains(err.Error(), "occupied") {
		t.Fatalf("duplicate node: %v", err)
	}
	b := isolated(t, m, ctx, dir, "beta")
	rb := nextRun(t, ctx, executor)
	view, err := m.TopologyView(ctx, dir, "", 1, true)
	if err != nil || view.Valid == nil || !*view.Valid || !view.Nodes[0].Occupied || !view.Nodes[1].Occupied {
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
		wg.Go(func() { results[i], errs[i] = m.Merge(ctx, id, "", true, false) })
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

func TestConflictAbortRestoresBase(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, false)
	a := isolated(t, m, ctx, dir, "")
	ra := nextRun(t, ctx, executor)
	b := isolated(t, m, ctx, dir, "")
	rb := nextRun(t, ctx, executor)
	put(t, a.WorktreePath, "a.go", "package example\n\nfunc Alpha() int { return 9 }\n")
	put(t, b.WorktreePath, "a.go", "package example\n\nfunc Alpha() int { return 8 }\n")
	doneRound(t, m, ctx, a, ra)
	doneRound(t, m, ctx, b, rb)
	first, err := m.Merge(ctx, a.ID, "", true, false)
	if err != nil || first.Status != "merged" {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := m.Merge(ctx, b.ID, "", true, false)
	if err != nil || second.Status != "conflict" || len(second.ConflictingFiles) != 1 ||
		second.ConflictingFiles[0] != "a.go" || !strings.Contains(second.ConflictSummary, "return 8") {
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
		t.Fatal("cleanup silently discarded unmerged commit")
	}
}

func TestAntiDriftWorkflow(t *testing.T) {
	for _, tc := range []string{"scope", "signature", "schema", "anchor", "topology-sync"} {
		t.Run(tc, func(t *testing.T) {
			m, executor, ctx := fixture(t, "")
			dir := repoFixture(t, true)
			task := isolated(t, m, ctx, dir, "alpha")
			r := nextRun(t, ctx, executor)
			put(t, task.WorktreePath, "a.go", "package example\n\nfunc Alpha(n int) int { return n }\n")
			switch tc {
			case "scope":
				put(t, task.WorktreePath, "outside.txt", "new untracked content\n")
			case "schema":
				put(t, task.WorktreePath, topology.JSONFile, `{"nodes":[]}`)
			case "anchor":
				put(t, task.WorktreePath, "a.go", "package example\n\nfunc Renamed() int { return 1 }\n")
			case "topology-sync":
				data, err := os.ReadFile(filepath.Join(dir, topology.JSONFile))
				if err != nil {
					t.Fatal(err)
				}
				put(t, task.WorktreePath, topology.JSONFile, strings.Replace(string(data), "Returns a value", "Returns the supplied number", 1))
			}
			doneRound(t, m, ctx, task, r)
			diff, err := m.Diff(ctx, task.ID, 20)
			if err != nil || !diff.PatchTruncated || len(diff.Patch) > 20 || len(diff.Files) == 0 {
				t.Fatalf("diff: %+v %v", diff, err)
			}
			if staged := gitTest(t, task.WorktreePath, "diff", "--cached", "--name-only"); staged != "" {
				t.Fatalf("preview staged %s", staged)
			}
			merge, err := m.Merge(ctx, task.ID, "", true, tc != "signature")
			if err != nil {
				t.Fatal(err)
			}
			if tc == "topology-sync" {
				if merge.Status != "merged" {
					t.Fatalf("topology update failed: %+v", merge)
				}
				return
			}
			if merge.Status != "drift_violation" || merge.Gate == nil {
				t.Fatalf("not blocked: %+v", merge)
			}
			switch tc {
			case "scope":
				if len(merge.Gate.OutOfBounds) != 1 || merge.Gate.OutOfBounds[0] != "outside.txt" {
					t.Fatalf("scope: %+v", merge.Gate)
				}
			case "schema":
				if len(merge.Gate.TopologyErrors) == 0 {
					t.Fatalf("schema: %+v", merge.Gate)
				}
			case "anchor":
				if len(merge.Gate.AnchorErrors) == 0 {
					t.Fatalf("anchor: %+v", merge.Gate)
				}
			case "signature":
				if !merge.Gate.SignatureDrift {
					t.Fatalf("signature: %+v", merge.Gate)
				}
				merge, err = m.Merge(ctx, task.ID, "", true, true)
				if err != nil || merge.Status != "merged" || !merge.Gate.Confirmed {
					t.Fatalf("confirmed: %+v %v", merge, err)
				}
			}
		})
	}
}

func TestMergedTopologyMustStillBeValid(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first-store", "second-store"} {
		tree.Nodes = append(tree.Nodes, topology.Node{ID: id, Name: id, Type: "store", Description: "A local store"})
	}
	data, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.JSONFile, string(data)+"\n")
	gitTest(t, dir, "commit", "-am", "add stores")
	a := isolated(t, m, ctx, dir, "alpha")
	ra := nextRun(t, ctx, executor)
	b := isolated(t, m, ctx, dir, "beta")
	rb := nextRun(t, ctx, executor)
	put(t, a.WorktreePath, topology.JSONFile, strings.Replace(string(data), `"id": "first-store"`, `"id": "renamed-store"`, 1)+"\n")
	put(t, b.WorktreePath, topology.JSONFile, strings.Replace(string(data), `"id": "second-store"`, `"id": "renamed-store"`, 1)+"\n")
	doneRound(t, m, ctx, a, ra)
	doneRound(t, m, ctx, b, rb)
	first, err := m.Merge(ctx, a.ID, "", true, false)
	if err != nil || first.Status != "merged" {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := m.Merge(ctx, b.ID, "", true, false)
	if err != nil || second.Status != "drift_violation" || second.Gate == nil || len(second.Gate.TopologyErrors) == 0 ||
		!strings.Contains(second.Gate.TopologyErrors[0], "duplicate node") {
		t.Fatalf("second: %+v %v", second, err)
	}
	if status := gitTest(t, dir, "status", "--porcelain"); status != "" {
		t.Fatalf("base dirty: %s", status)
	}
	if head := gitTest(t, dir, "rev-parse", "HEAD"); head != first.Commit {
		t.Fatalf("base moved: %s", head)
	}
}

func TestBroadAnchorCannotWriteUndeclaredStore(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tree.Nodes[0].Anchors[0].Path = "*.go"
	tree.Nodes[1].Type = "store"
	tree.Nodes[1].Transform = nil
	tree.AuxiliaryPaths = []string{"*.go", "go.sum"}
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.JSONFile, string(data))
	gitTest(t, dir, "commit", "-am", "declare store")
	task := isolated(t, m, ctx, dir, "alpha")
	r := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 9 }\n")
	put(t, task.WorktreePath, "go.sum", "fixture\n")
	doneRound(t, m, ctx, task, r)
	merge, err := m.Merge(ctx, task.ID, "", true, true)
	if err != nil || merge.Status != "drift_violation" || merge.Gate == nil ||
		len(merge.Gate.OutOfBounds) != 1 || merge.Gate.OutOfBounds[0] != "b.go" {
		t.Fatalf("store write: %+v %v", merge, err)
	}
}

func TestAuxiliaryPermissionsComeFromBase(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	write := func(root string) {
		t.Helper()
		data, err := json.Marshal(tree)
		if err != nil {
			t.Fatal(err)
		}
		put(t, root, topology.JSONFile, string(data))
	}
	tree.AuxiliaryPaths = []string{"go.sum"}
	write(dir)
	gitTest(t, dir, "commit", "-am", "declare auxiliary paths")
	task := isolated(t, m, ctx, dir, "alpha")
	run := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "go.sum", "fixture")
	put(t, task.WorktreePath, "secret.txt", "fixture")
	tree.AuxiliaryPaths = append(tree.AuxiliaryPaths, "secret.txt")
	write(task.WorktreePath)
	doneRound(t, m, ctx, task, run)
	out, err := m.Diff(ctx, task.ID, 0)
	if err != nil || out.Gate.Passed || len(out.Gate.OutOfBounds) != 1 || out.Gate.OutOfBounds[0] != "secret.txt" {
		t.Fatalf("diff: %+v, %v", out, err)
	}
}
