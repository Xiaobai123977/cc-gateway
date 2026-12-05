package manager

import (
	"context"
	"encoding/json"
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
			{ID: "alpha", Name: "Alpha", Kind: "worker", Description: "First function", Summary: "Returns a value", Anchors: []topology.Anchor{{Path: "a.go", Symbols: []string{"Alpha"}}}},
			{ID: "beta", Name: "Beta", Kind: "worker", Description: "Second function", Summary: "Returns a value", Anchors: []topology.Anchor{{Path: "b.go", Symbols: []string{"Beta"}}}},
		}, Edges: []topology.Edge{{From: "alpha", To: "beta", Direction: "roundtrip"}}}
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

func dispositionsFor(warnings []gate.Warning) []DispositionRequest {
	var requests []DispositionRequest
	for _, w := range warnings {
		if w.Status == "open" {
			requests = append(requests, DispositionRequest{w.ID, "ignore", "Reviewed in the integration test"})
		}
	}
	return requests
}

func mergeAcknowledged(t *testing.T, m *Manager, ctx context.Context, id string, cleanup bool) (ReviewMerge, error) {
	t.Helper()
	diff, err := m.Diff(ctx, id, 0)
	if err != nil {
		return ReviewMerge{}, err
	}
	return m.MergeWithOptions(ctx, id, "", MergeOptions{Cleanup: cleanup, Dispositions: dispositionsFor(diff.Warnings)})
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
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	a := isolated(t, m, ctx, dir, "alpha")
	ra := nextRun(t, ctx, executor)
	if ra.req.Workdir != a.WorktreePath || !strings.Contains(ra.req.SystemPrompt, `"allowed_paths"`) {
		t.Fatalf("runner not bound: %+v", ra.req)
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
		wg.Go(func() { results[i], errs[i] = mergeAcknowledged(t, m, ctx, id, true) })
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

func TestEmptyReasonRejected(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	task := isolated(t, m, ctx, repoFixture(t, true), "alpha")
	doneRound(t, m, ctx, task, nextRun(t, ctx, executor))
	put(t, task.WorktreePath, "b.go", "package example\nfunc Beta() int { return 2 }\n")
	out, err := m.Diff(ctx, task.ID, 0)
	if err != nil || len(out.Warnings) < 2 {
		t.Fatalf("warnings: %+v, %v", out.Warnings, err)
	}
	requests := dispositionsFor(out.Warnings)
	for _, reason := range []string{"", " \n\t "} {
		requests[1].Reason = reason
		if _, err := m.HandleWarnings(ctx, task.ID, requests); err == nil || !strings.Contains(err.Error(), "nonempty reason") {
			t.Fatalf("handle reason %q: %v", reason, err)
		}
		if _, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{Dispositions: requests}); err == nil ||
			!strings.Contains(err.Error(), "nonempty reason") {
			t.Fatalf("merge reason %q: %v", reason, err)
		}
	}
	rechecked, err := m.Diff(ctx, task.ID, 0)
	if err != nil || rechecked.OpenWarningCount != len(out.Warnings) {
		t.Fatalf("invalid batch was partially applied: %+v, %v", rechecked.WarningSummary, err)
	}
}

func TestHandledInvalidatedOnTreeChange(t *testing.T) {
	history := filepath.Join(t.TempDir(), "tasks.jsonl")
	m, executor, ctx := fixture(t, history)
	task, err := m.Start(ctx, StartRequest{Workdir: repoFixture(t, true), Prompt: "Test warning replay", NodeID: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	cleanupManager := m
	t.Cleanup(func() {
		if err := cleanupManager.Cleanup(context.Background(), task.ID, true); err != nil {
			t.Error(err)
		}
		if cleanupManager != m {
			cleanupManager.Close()
		}
	})
	doneRound(t, m, ctx, task, nextRun(t, ctx, executor))
	put(t, task.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 2 }\n")
	out, err := m.Diff(ctx, task.ID, 0)
	if err != nil || out.OpenWarningCount == 0 {
		t.Fatalf("initial warnings: %+v, %v", out.WarningSummary, err)
	}
	handled, err := m.HandleWarnings(ctx, task.ID, dispositionsFor(out.Warnings))
	if err != nil || handled.OpenWarningCount != 0 {
		t.Fatalf("handled: %+v, %v", handled.WarningSummary, err)
	}
	m.Close()
	reopened, err := New(executor, history, "")
	if err != nil {
		t.Fatal(err)
	}
	cleanupManager = reopened
	replay, err := reopened.Diff(ctx, task.ID, 0)
	if err != nil || replay.OpenWarningCount != 0 || replay.Warnings[0].Disposition == nil {
		t.Fatalf("replay: %+v, %v", replay.WarningSummary, err)
	}
	put(t, task.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 3 }\n")
	verified, err := reopened.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || verified.TreeHash == out.Gate.TreeHash || verified.OpenWarningCount != out.OpenWarningCount ||
		verified.Warnings[0].ID != out.Warnings[0].ID || verified.Warnings[0].Status != "open" {
		t.Fatalf("new tree: %+v, %v", verified, err)
	}
	merge, err := reopened.MergeWithOptions(ctx, task.ID, "", MergeOptions{})
	if err != nil || merge.Status != "warnings_open" || len(merge.HandledWarnings) != 0 {
		t.Fatalf("stale dispositions: %+v, %v", merge, err)
	}
}

func TestNativeGitConflictSurfacesCodeAndTopology(t *testing.T) {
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
	first, err := m.Merge(ctx, a.ID, "", true, false)
	if err != nil || first.Status != "merged" {
		t.Fatalf("first: %+v %v", first, err)
	}
	preview, err := m.Diff(ctx, b.ID, 0)
	if err != nil || preview.Conflict == nil || !slices.Equal(preview.Conflict.ConflictingFiles, []string{topology.JSONFile, "a.go"}) ||
		!strings.Contains(preview.Conflict.ConflictSummary, "<<<<<<<") ||
		!strings.Contains(preview.Conflict.ConflictSummary, "Returns eight") ||
		!strings.Contains(preview.Conflict.ConflictSummary, "return 8") {
		t.Fatalf("preview: %+v %v", preview.Conflict, err)
	}
	for _, name := range preview.Conflict.ConflictingFiles {
		if !slices.ContainsFunc(preview.Warnings, func(w gate.Warning) bool { return w.Code == "git_merge_conflict" && w.Target == name }) {
			t.Fatalf("missing conflict warning: %s", name)
		}
	}
	second, err := m.MergeWithOptions(ctx, b.ID, "", MergeOptions{Cleanup: true, Dispositions: dispositionsFor(preview.Warnings)})
	if err != nil || second.Status != "conflict" || !slices.Equal(second.ConflictingFiles, preview.Conflict.ConflictingFiles) ||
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
				put(t, task.WorktreePath, topology.JSONFile, `{"nodes":[`)
			case "anchor":
				put(t, task.WorktreePath, "a.go", "package example\n\n/*\nfunc Alpha() int { return 1 }\n*/\nfunc Renamed() int { return 1 }\n")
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
				if merge.Status != "merged" || merge.Gate == nil || len(merge.Gate.Advisories) == 0 {
					t.Fatalf("signature advisory blocked merge: %+v", merge)
				}
				return
			}
			if merge.Status != "warnings_open" || merge.Gate == nil {
				t.Fatalf("not blocked: %+v", merge)
			}
			switch tc {
			case "signature":
				if !merge.Gate.SignatureDrift || len(merge.HardErrors) != 0 {
					t.Fatalf("signature drift: %+v", merge.Gate)
				}
			case "scope":
				if len(merge.Gate.OutOfBounds) != 1 || merge.Gate.OutOfBounds[0] != "outside.txt" {
					t.Fatalf("scope: %+v", merge.Gate)
				}
			case "schema":
				if len(merge.HardErrors) == 0 {
					t.Fatalf("schema: %+v", merge.Gate)
				}
			case "anchor":
				if len(merge.Gate.AnchorErrors) == 0 {
					t.Fatalf("anchor: %+v", merge.Gate)
				}
			}
		})
	}
}

func TestMergedTopologyRejectsNewAdvisoryQualityIssues(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first-store", "second-store"} {
		tree.Nodes = append(tree.Nodes, topology.Node{ID: id, Name: id, Kind: "store", Description: "A local store"})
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
	first, err := mergeAcknowledged(t, m, ctx, a.ID, true)
	if err != nil || first.Status != "merged" {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := mergeAcknowledged(t, m, ctx, b.ID, true)
	if err != nil || second.Status != "warnings_open" || second.Stage != "static" || len(second.HardErrors) != 0 ||
		!slices.ContainsFunc(second.OpenWarnings, func(w gate.Warning) bool {
			return w.Code == "topology_quality" && strings.HasPrefix(w.Target, "duplicate_node_id:") && w.Status == "open"
		}) {
		t.Fatalf("second: %+v %v", second, err)
	}
	if status := gitTest(t, dir, "status", "--porcelain"); status != "" {
		t.Fatalf("base dirty: %s", status)
	}
	if head := gitTest(t, dir, "rev-parse", "HEAD"); head != first.Commit {
		t.Fatalf("base moved: %s", head)
	}
}

func TestBroadAnchorAndExactSymbolCanOverlap(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tree.Nodes[0].Anchors = append(tree.Nodes[0].Anchors, topology.Anchor{Path: "*.go"}, tree.Nodes[0].Anchors[0])
	tree.Nodes[1].Kind = "store"
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.JSONFile, string(data))
	gitTest(t, dir, "commit", "-am", "declare store")
	task := isolated(t, m, ctx, dir, "alpha")
	r := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 9 }\n")
	syncTopology(t, task.WorktreePath, "Returns the updated values")
	doneRound(t, m, ctx, task, r)
	merge, err := m.Merge(ctx, task.ID, "", true, true)
	if err != nil || merge.Status != "merged" || merge.Gate == nil ||
		len(merge.Gate.OutOfBounds) != 0 || len(merge.Gate.AnchorErrors) != 0 {
		t.Fatalf("overlapping anchors: %+v %v", merge, err)
	}
}

func TestCommittedTopologyDependencies(t *testing.T) {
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
	source := committedTopologySource{ctx: ctx, git: &m.git, repo: repo, ref: first}
	files, err := source.ListDir(topology.Dir)
	if err != nil || !slices.Contains(files, topology.DirDepsJSONFile) {
		t.Fatalf("committed dependency file was not listed: %v, %v", files, err)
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
	if tree.DepsFile() != topology.DirDepsJSONFile || len(tree.Dependencies) != 1 || tree.Dependencies[0].ID != "go" ||
		!slices.Contains(tree.SourceFiles(), topology.DirDepsJSONFile) {
		t.Fatalf("committed dependencies: %q %+v %v", tree.DepsFile(), tree.Dependencies, tree.SourceFiles())
	}
	// Uncommitted working-tree edits must not leak into a historical read.
	put(t, dir, topology.DirDepsJSONFile, `{"dependencies":[{"id":"go","kind":"runtime","name":"go","version":"1.25.0"},{"id":"git","kind":"cli","name":"git"}]}`)
	if got := read(first); len(got.Dependencies) != 1 {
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
}
