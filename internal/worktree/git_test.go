package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
)

func TestReadTopologyReadsImmutableShardsAndRejectsLinks(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := runWithIdentity(ctx, root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return line(out)
	}
	git("init", "-b", "main")
	git("commit", "--allow-empty", "-m", "empty")
	base := git("rev-parse", "HEAD")
	shard := topology.LeavesDir + "/alpha.json"
	if err := os.MkdirAll(filepath.Join(root, topology.LeavesDir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, shard), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, topology.LeavesDir, ".DS_Store"), []byte("mac"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, topology.LeavesDir, "notes.swp"), []byte("swap"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-m", "shard")
	tree := git("rev-parse", "HEAD")
	g := &Git{}
	repo := Repo{Root: root, BaseBranch: "main"}
	empty, err := g.ReadTopology(ctx, repo, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := empty.ListDir(topology.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent: %v", err)
	}
	source, err := g.ReadTopology(ctx, repo, tree)
	if err != nil {
		t.Fatal(err)
	}
	if files, err := source.ListDir(topology.Dir); err != nil || !slices.Equal(files, []string{shard}) {
		t.Fatalf("historical paths: %v %v", files, err)
	}
	if data, err := source.ReadFile(shard); err != nil || string(data) != "{}" {
		t.Fatalf("historical shard: %q %v", data, err)
	}
	object := git("rev-parse", "HEAD:"+shard)
	git("update-index", "--add", "--cacheinfo", "120000,"+object+","+topology.LeavesDir+"/link.json")
	git("commit", "-m", "symlink entry")
	if _, err := g.ReadTopology(ctx, repo, "HEAD"); err == nil || !strings.Contains(err.Error(), "regular tracked files") {
		t.Fatalf("symlink: %v", err)
	}
	git("rm", "--cached", "--", topology.LeavesDir+"/link.json")
	if err := os.Truncate(filepath.Join(root, shard), topology.SizeLimit+1); err != nil {
		t.Fatal(err)
	}
	git("add", "--", shard)
	git("commit", "-m", "oversized shard")
	if _, err := g.ReadTopology(ctx, repo, "HEAD"); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("oversized shard: %v", err)
	}
}

func TestMergeFallbackGitAuthor(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_AUTHOR_NAME", "cc-gateway")
	t.Setenv("GIT_AUTHOR_EMAIL", "cc-gateway@local")
	t.Setenv("GIT_COMMITTER_NAME", "cc-gateway")
	t.Setenv("GIT_COMMITTER_EMAIL", "cc-gateway@local")
	ctx, root := context.Background(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		data, err := run(ctx, root, "", args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	git("init", "-b", "main")
	git("commit", "--allow-empty", "-m", "base")
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	engine := &Git{}
	repo, err := engine.Detect(ctx, root, "")
	if err != nil {
		t.Fatal(err)
	}
	w, err := engine.Create(ctx, repo, "1234567890abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := engine.Cleanup(ctx, w, true); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(filepath.Join(w.Path, "hello.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := engine.CommitSnapshot(ctx, w, "task"); err != nil {
		t.Fatal(err)
	}
	task := git("-C", w.Path, "rev-parse", "HEAD")
	message := "Merge test\n\nCc-Gateway-Handled-Warning: reviewed"
	candidate, conflict, err := engine.PrepareMerge(ctx, w, w.BaseCommit, git("-C", w.Path, "rev-parse", "HEAD^{tree}"), message, true)
	if err != nil || conflict != nil {
		t.Fatalf("fast-path candidate: %+v, %+v, %v", candidate, conflict, err)
	}
	result, err := engine.PublishMerge(ctx, w, candidate)
	if err != nil || result.Status != "merged" {
		t.Fatalf("merge: %+v, %v", result, err)
	}
	if got := strings.Fields(git("log", "-2", "--format=%an <%ae>")); strings.Join(got, " ") !=
		"cc-gateway <cc-gateway@local> cc-gateway <cc-gateway@local>" {
		t.Fatalf("author info: %v", got)
	}
	if _, err := run(ctx, root, "", "config", "--get-regexp", "^user\\."); err == nil {
		t.Fatal("fallback persisted Git configuration")
	}
	if parents := strings.Fields(git("show", "-s", "--format=%P", result.Commit)); !slices.Equal(parents, []string{w.BaseCommit, task}) ||
		git("show", "-s", "--format=%B", result.Commit) != message {
		t.Fatalf("merge parents or message: %v", parents)
	}
}

func TestMergedFilesUsesFirstParentStats(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		data, err := runWithIdentity(ctx, root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return line(data)
	}
	put := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-b", "main")
	put("old name.txt", "renamed contents\n")
	put("changed.txt", "a\nb\nc\n")
	put("deleted.txt", "removed\n")
	git("add", "-A")
	git("commit", "-m", "base")
	base := git("rev-parse", "HEAD")
	git("mv", "old name.txt", "new name.txt")
	git("rm", "deleted.txt")
	put("added.txt", "new\n")
	put("changed.txt", "a\nb\nd\ne\n")
	git("add", "-A")
	git("commit", "-m", "next")
	got, total := mergedFiles(ctx, root, base, git("rev-parse", "HEAD"))
	want := []MergedFile{
		{Path: "added.txt", Added: 1},
		{Path: "changed.txt", Added: 2, Deleted: 1},
		{Path: "deleted.txt", Deleted: 1},
		{Path: "new name.txt", Status: "R"},
	}
	if total != len(want) || !slices.Equal(got, want) {
		t.Fatalf("merge statistics: %+v, %d", got, total)
	}
	if bad, badTotal := mergedFiles(ctx, root, "deadbeef", "HEAD"); len(bad) != 0 || badTotal != 0 {
		t.Fatalf("invalid diff should degrade cleanly: %+v, %d", bad, badTotal)
	}
}

func TestMergeUnoccupiedBranchWithoutCandidateWorktree(t *testing.T) {
	ctx, root := t.Context(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := runWithIdentity(ctx, root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return line(out)
	}
	git("init", "-b", "main")
	git("commit", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	git("branch", "release")
	g := &Git{}
	w, err := g.Create(ctx, Repo{Root: root, BaseBranch: "release"}, "1234567890abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := g.Cleanup(context.Background(), w, true); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(filepath.Join(w.Path, "feature.txt"), []byte("feature"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := g.CommitSnapshot(ctx, w, ""); err != nil {
		t.Fatal(err)
	}
	checkouts := git("worktree", "list", "--porcelain")
	candidate, conflict, err := g.PrepareMerge(ctx, w, base, git("-C", w.Path, "rev-parse", "HEAD^{tree}"), "", true)
	if err != nil || conflict != nil || git("worktree", "list", "--porcelain") != checkouts {
		t.Fatalf("fast-path candidate: %+v, %+v, %v", candidate, conflict, err)
	}
	result, err := g.PublishMerge(ctx, w, candidate)
	if err != nil || result.Status != "merged" || git("rev-parse", "release") != result.Commit ||
		git("rev-parse", "HEAD") != base || git("worktree", "list", "--porcelain") != checkouts {
		t.Fatalf("merge to unoccupied branch: %+v, %v", result, err)
	}
}

func cleanupFixture(t *testing.T, ignore string) (*Git, Workspace) {
	t.Helper()
	root := t.TempDir()
	cleanupGit(t, root, "init", "-b", "main")
	writeCleanupFile(t, root, ".gitignore", ignore)
	writeCleanupFile(t, root, "subdir/base.txt", "base\n")
	cleanupGit(t, root, "add", "-A")
	cleanupGit(t, root, "commit", "-m", "base")
	g := &Git{}
	w, err := g.Create(t.Context(), Repo{Root: root, BaseBranch: "main"}, "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := g.Cleanup(context.Background(), w, true); err != nil {
			t.Error(err)
		}
	})
	w.RunDir = filepath.Join(w.Path, "subdir")
	return g, w
}

func cleanupGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runWithIdentity(t.Context(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return line(out)
}

func writeCleanupFile(t *testing.T, dir, name, contents string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupAfterMergeWithIgnoredBuild(t *testing.T) {
	g, w := cleanupFixture(t, "build/\n")
	writeCleanupFile(t, w.Path, "subdir/base.txt", "merged\n")
	if err := g.CommitSnapshot(t.Context(), w, "task"); err != nil {
		t.Fatal(err)
	}
	candidate, conflict, err := g.PrepareMerge(t.Context(), w, w.BaseCommit, cleanupGit(t, w.Path, "rev-parse", "HEAD^{tree}"), "", true)
	if err != nil || conflict != nil {
		t.Fatalf("prepare: %+v, %v", conflict, err)
	}
	if result, err := g.PublishMerge(t.Context(), w, candidate); err != nil || result.Status != "merged" {
		t.Fatalf("merge: %+v, %v", result, err)
	}
	writeCleanupFile(t, w.Path, "build/output.bin", "generated")
	if err := g.Cleanup(t.Context(), w, false); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{w.RunDir, w.Path, filepath.Dir(w.Path)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("path %q was not reclaimed: %v", path, err)
		}
	}
}

func TestCleanupPreservesLocalFiles(t *testing.T) {
	type testCase struct {
		name, path, ignore string
		stage              bool
	}
	cases := []testCase{
		{"untracked Claude file", ".claude/extra.txt", "", false},
		{"untracked file", "extra.txt", ".claude/\n", false},
		{"tracked edit", "subdir/base.txt", ".claude/\n", false},
		{"staged file", "staged.txt", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, w := cleanupFixture(t, tc.ignore)
			writeCleanupFile(t, w.Path, tc.path, "local content\n")
			if tc.stage {
				cleanupGit(t, w.Path, "add", "-f", "--", tc.path)
			}
			if err := g.Cleanup(t.Context(), w, false); err == nil || !strings.Contains(err.Error(), "local files") {
				t.Fatalf("expected dirty worktree error, got %v", err)
			}
			if data, err := os.ReadFile(filepath.Join(w.Path, tc.path)); err != nil || string(data) != "local content\n" {
				t.Fatalf("local content: %q, %v", data, err)
			}
			if ref := cleanupGit(t, w.Root, "rev-parse", w.Branch); ref != w.BaseCommit {
				t.Fatalf("task branch changed: %s", ref)
			}
		})
	}
}

func TestCleanupPreservesTargetOfIgnoredBuildLink(t *testing.T) {
	g, w := cleanupFixture(t, "/build\n")
	target := t.TempDir()
	writeCleanupFile(t, target, "keep.txt", "outside")
	link := filepath.Join(w.Path, "build")
	makeCleanupDirectoryLink(t, link, target)
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	cleanupErr := g.Cleanup(t.Context(), w, false)
	if data, err := os.ReadFile(filepath.Join(target, "keep.txt")); err != nil || string(data) != "outside" {
		t.Errorf("ignored build link target: %q, %v", data, err)
	}
	if cleanupErr != nil {
		t.Fatal(cleanupErr)
	}
}

func TestCleanupAllowsIgnoredAgentCaches(t *testing.T) {
	g, w := cleanupFixture(t, ".claude/\n.minimax/\n")
	writeCleanupFile(t, w.Path, ".claude/cache.json", "{}")
	writeCleanupFile(t, w.Path, ".minimax/state.json", "{}")
	if err := g.Cleanup(t.Context(), w, false); err != nil {
		t.Fatalf("ignored agent caches blocked cleanup: %v", err)
	}
	if _, err := os.Lstat(filepath.Dir(w.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree parent was not reclaimed: %v", err)
	}
}

func makeCleanupDirectoryLink(t *testing.T, name, target string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
		return
	}
	cmd := exec.CommandContext(t.Context(), "powershell", "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference = 'Stop'; New-Item -ItemType Junction -Path $env:CC_TEST_LINK -Target $env:CC_TEST_TARGET | Out-Null")
	cmd.Env = append(cmd.Environ(), "CC_TEST_LINK="+name, "CC_TEST_TARGET="+target)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create junction: %v\n%s", err, out)
	}
}

func TestCustomWorktreeDirAndEnv(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	cleanupGit(t, root, "init", "-b", "main")
	writeCleanupFile(t, root, "base.txt", "base\n")
	cleanupGit(t, root, "add", "-A")
	cleanupGit(t, root, "commit", "-m", "base")

	t.Run("field", func(t *testing.T) {
		customDir := filepath.Join(t.TempDir(), "nested", "worktrees")
		g := &Git{WorktreeDir: customDir}
		repo, err := g.Detect(ctx, root, "main")
		if err != nil {
			t.Fatal(err)
		}
		w, err := g.Create(ctx, repo, "fedcba9876543210")
		if err != nil {
			t.Fatal(err)
		}
		resolvedBase, err := filepath.EvalSymlinks(customDir)
		if err != nil {
			t.Fatal(err)
		}
		if !within(resolvedBase, w.Path) {
			t.Fatalf("worktree %q not created under custom dir %q", w.Path, resolvedBase)
		}
		if err := g.Cleanup(ctx, w, true); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Dir(w.Path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("custom worktree parent not cleaned: %v", err)
		}
	})

	t.Run("env and zero-checkout merge-tree", func(t *testing.T) {
		envDir := filepath.Join(t.TempDir(), "env-worktrees")
		t.Setenv("CC_GATEWAY_WORKTREE_DIR", envDir)
		g := &Git{}
		repo, err := g.Detect(ctx, root, "main")
		if err != nil {
			t.Fatal(err)
		}
		w, err := g.Create(ctx, repo, "abcdef0123456789")
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := g.Cleanup(context.Background(), w, true); err != nil {
				t.Error(err)
			}
		}()
		resolvedBase, err := filepath.EvalSymlinks(envDir)
		if err != nil {
			t.Fatal(err)
		}
		if !within(resolvedBase, w.Path) {
			t.Fatalf("worktree %q not created under env dir %q", w.Path, resolvedBase)
		}
		// Advance base so PrepareMerge exercises zero-checkout git merge-tree --write-tree.
		writeCleanupFile(t, root, "other.txt", "advance\n")
		cleanupGit(t, root, "add", "-A")
		cleanupGit(t, root, "commit", "-m", "advance")
		base := cleanupGit(t, root, "rev-parse", "HEAD")

		writeCleanupFile(t, w.Path, "task.txt", "task\n")
		if err := g.CommitSnapshot(ctx, w, "task"); err != nil {
			t.Fatal(err)
		}
		checkoutsBefore := cleanupGit(t, root, "worktree", "list", "--porcelain")
		candidate, conflict, err := g.PrepareMerge(ctx, w, base, cleanupGit(t, w.Path, "rev-parse", "HEAD^{tree}"), "merge", true)
		if err != nil || conflict != nil || candidate.Commit == "" || candidate.Hash == "" {
			t.Fatalf("prepare merge: %+v, %+v, %v", candidate, conflict, err)
		}
		if got := cleanupGit(t, root, "worktree", "list", "--porcelain"); got != checkoutsBefore {
			t.Fatalf("PrepareMerge created a temporary worktree on disk:\nbefore: %s\nafter: %s", checkoutsBefore, got)
		}
		res, err := g.PublishMerge(ctx, w, candidate)
		if err != nil || res.Status != "merged" {
			t.Fatalf("publish merge: %+v, %v", res, err)
		}
		if got := cleanupGit(t, root, "show", "HEAD:other.txt"); got != "advance" {
			t.Fatalf("missing base file after merge-tree: %q", got)
		}
		if got := cleanupGit(t, root, "show", "HEAD:task.txt"); got != "task" {
			t.Fatalf("missing task file after merge-tree: %q", got)
		}
	})
}

func TestZeroCheckoutMergeTreeConflict(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	cleanupGit(t, root, "init", "-b", "main")
	writeCleanupFile(t, root, "shared.txt", "original\n")
	cleanupGit(t, root, "add", "-A")
	cleanupGit(t, root, "commit", "-m", "base")

	g := &Git{}
	repo := Repo{Root: root, BaseBranch: "main"}
	w, err := g.Create(ctx, repo, "1122334455667788")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Cleanup(context.Background(), w, true) })

	writeCleanupFile(t, root, "shared.txt", "main change\n")
	cleanupGit(t, root, "commit", "-am", "main edit")
	base := cleanupGit(t, root, "rev-parse", "HEAD")

	writeCleanupFile(t, w.Path, "shared.txt", "task change\n")
	if err := g.CommitSnapshot(ctx, w, "task edit"); err != nil {
		t.Fatal(err)
	}
	checkoutsBefore := cleanupGit(t, root, "worktree", "list", "--porcelain")
	_, conflict, err := g.PrepareMerge(ctx, w, base, cleanupGit(t, w.Path, "rev-parse", "HEAD^{tree}"), "merge", true)
	if err != nil {
		t.Fatalf("unexpected error on conflict: %v", err)
	}
	if conflict == nil || conflict.Status != "conflict" || !slices.Equal(conflict.ConflictingFiles, []string{"shared.txt"}) ||
		!strings.Contains(conflict.ConflictSummary, "CONFLICT") {
		t.Fatalf("unexpected conflict result: %+v", conflict)
	}
	if got := cleanupGit(t, root, "worktree", "list", "--porcelain"); got != checkoutsBefore {
		t.Fatalf("conflict path created a temporary worktree on disk")
	}
}

func TestPrepareMergeAutoMergesProbeJSON(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	cleanupGit(t, root, "init", "-b", "main")
	writeCleanupFile(t, root, ".cc-topology/probe.json", "{\n  \"nodes\": {\"a\": {\"status\": \"probed\", \"note\": \"base\"}},\n  \"checks\": [{\"name\": \"base\", \"status\": \"passed\"}]\n}\n")
	writeCleanupFile(t, root, "a.txt", "base\n")
	cleanupGit(t, root, "add", "-A")
	cleanupGit(t, root, "commit", "-m", "base")

	g := &Git{}
	repo := Repo{Root: root, BaseBranch: "main"}
	w1, err := g.Create(ctx, repo, "aaaa1111bbbb2222")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Cleanup(context.Background(), w1, true) })

	// Advance main with check1 & node b (will textually conflict on probe.json with w1).
	writeCleanupFile(t, root, ".cc-topology/probe.json", "{\n  \"nodes\": {\"a\": {\"status\": \"probed\", \"note\": \"base\"}, \"b\": {\"status\": \"probed\", \"note\": \"main-b\"}},\n  \"checks\": [{\"name\": \"base\", \"status\": \"passed\"}, {\"name\": \"check-main\", \"status\": \"passed\"}]\n}\n")
	writeCleanupFile(t, root, "main.txt", "main\n")
	cleanupGit(t, root, "add", "-A")
	cleanupGit(t, root, "commit", "-m", "main probe update")
	base := cleanupGit(t, root, "rev-parse", "HEAD")

	// Worker w1 appends check-worker & node c at the exact same lines of probe.json.
	writeCleanupFile(t, w1.Path, ".cc-topology/probe.json", "{\n  \"nodes\": {\"a\": {\"status\": \"probed\", \"note\": \"base\"}, \"c\": {\"status\": \"probed\", \"note\": \"worker-c\"}},\n  \"checks\": [{\"name\": \"base\", \"status\": \"passed\"}, {\"name\": \"check-worker\", \"status\": \"passed\"}]\n}\n")
	writeCleanupFile(t, w1.Path, "worker.txt", "worker\n")
	if err := g.CommitSnapshot(ctx, w1, "worker update"); err != nil {
		t.Fatal(err)
	}

	candidate, conflict, err := g.PrepareMerge(ctx, w1, base, cleanupGit(t, w1.Path, "rev-parse", "HEAD^{tree}"), "merge probe", true)
	if err != nil || conflict != nil {
		t.Fatalf("expected probe.json semantic auto-merge, got conflict=%+v err=%v", conflict, err)
	}
	res, err := g.PublishMerge(ctx, w1, candidate)
	if err != nil || res.Status != "merged" {
		t.Fatalf("publish merge: %+v, %v", res, err)
	}
	mergedProbe := cleanupGit(t, root, "show", "HEAD:.cc-topology/probe.json")
	for _, want := range []string{"main-b", "worker-c", "check-main", "check-worker"} {
		if !strings.Contains(mergedProbe, want) {
			t.Fatalf("merged probe.json missing %q:\n%s", want, mergedProbe)
		}
	}

	// Same-key conflicting edit to probe.json must still report a real conflict.
	w2, err := g.Create(ctx, repo, "cccc3333dddd4444")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Cleanup(context.Background(), w2, true) })
	writeCleanupFile(t, root, ".cc-topology/probe.json", "{\n  \"nodes\": {\"a\": {\"status\": \"probed\", \"note\": \"main-conflict\"}}\n}\n")
	cleanupGit(t, root, "commit", "-am", "main conflict")
	base = cleanupGit(t, root, "rev-parse", "HEAD")

	writeCleanupFile(t, w2.Path, ".cc-topology/probe.json", "{\n  \"nodes\": {\"a\": {\"status\": \"probed\", \"note\": \"worker-conflict\"}}\n}\n")
	if err := g.CommitSnapshot(ctx, w2, "worker conflict"); err != nil {
		t.Fatal(err)
	}
	_, conflict, err = g.PrepareMerge(ctx, w2, base, cleanupGit(t, w2.Path, "rev-parse", "HEAD^{tree}"), "merge conflict", true)
	if err != nil || conflict == nil || conflict.Status != "conflict" {
		t.Fatalf("expected real conflict on same-key probe edit, got conflict=%+v err=%v", conflict, err)
	}
}
