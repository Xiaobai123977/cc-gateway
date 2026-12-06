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

func TestLinkStaysWithinChecksDanglingAncestors(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "inside"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"safe": filepath.Join(root, "inside"), "outside": outside} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("directory symlinks unavailable: %v", err)
		}
	}
	if !linkStaysWithin(root, filepath.Join(root, "safe", "missing"), 0) {
		t.Fatal("rejected a dangling path within the checkout")
	}
	if linkStaysWithin(root, filepath.Join(root, "outside", "missing"), 0) {
		t.Fatal("accepted a dangling path through an outside directory")
	}
}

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
	for _, name := range []string{topology.Dir, shard, topology.DirProbeJSONFile} {
		if err := link(Workspace{Repo: repo, Path: t.TempDir()}, name); err == nil {
			t.Fatalf("allowed topology link: %s", name)
		}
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
	w, err := engine.Create(ctx, repo, "1234567890abcdef", nil)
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
	if err := engine.CommitSnapshot(ctx, w, "task", false); err != nil {
		t.Fatal(err)
	}
	task := git("-C", w.Path, "rev-parse", "HEAD")
	message := "Merge test\n\nCc-Gateway-Handled-Warning: reviewed"
	result, err := engine.Merge(ctx, w, message, MergeChecks{VerifyCandidate: func(_ context.Context, candidate MergedTree) error {
		if !samePath(candidate.Dir, w.Path) || candidate.Hash != git("-C", w.Path, "rev-parse", "HEAD^{tree}") {
			t.Fatalf("fast-path candidate: %+v", candidate)
		}
		return nil
	}})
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
	got, total, err := mergedFiles(ctx, root, base, git("rev-parse", "HEAD"))
	want := []MergedFile{
		{Path: "added.txt", Status: "A", Added: 1},
		{Path: "changed.txt", Status: "M", Added: 2, Deleted: 1},
		{Path: "deleted.txt", Status: "D", Deleted: 1},
		{Path: "new name.txt", Status: "R"},
	}
	if err != nil || total != len(want) || !slices.Equal(got, want) {
		t.Fatalf("merge statistics: %+v, %d, %v", got, total, err)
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
	w, err := g.Create(ctx, Repo{Root: root, BaseBranch: "release"}, "1234567890abcdef", nil)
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
	if err := g.CommitSnapshot(ctx, w, "", false); err != nil {
		t.Fatal(err)
	}
	checkouts := git("worktree", "list", "--porcelain")
	result, err := g.Merge(ctx, w, "", MergeChecks{BaseHead: base, VerifyCandidate: func(_ context.Context, candidate MergedTree) error {
		if !samePath(candidate.Dir, w.Path) || git("worktree", "list", "--porcelain") != checkouts {
			t.Fatal("fast path created a temporary worktree")
		}
		return nil
	}})
	if err != nil || result.Status != "merged" || git("rev-parse", "release") != result.Commit ||
		git("rev-parse", "HEAD") != base || git("worktree", "list", "--porcelain") != checkouts {
		t.Fatalf("merge to unoccupied branch: %+v, %v", result, err)
	}
}

func cleanupFixture(t *testing.T, ignore string, hook bool) (*Git, Workspace) {
	t.Helper()
	root := t.TempDir()
	cleanupGit(t, root, "init", "-b", "main")
	writeCleanupFile(t, root, ".gitignore", ignore)
	writeCleanupFile(t, root, "subdir/base.txt", "base\n")
	cleanupGit(t, root, "add", "-A")
	cleanupGit(t, root, "commit", "-m", "base")
	g := &Git{}
	w, err := g.Create(t.Context(), Repo{Root: root, BaseBranch: "main"}, "0123456789abcdef", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := g.Cleanup(context.Background(), w, true); err != nil {
			t.Error(err)
		}
	})
	w.RunDir = filepath.Join(w.Path, "subdir")
	if hook {
		if err := g.InstallWorkerHook(t.Context(), w, []byte("{}")); err != nil {
			t.Fatal(err)
		}
		w.WorkerHook = true
	}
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

func TestCleanupAfterMergeWithIgnoredWorkerHook(t *testing.T) {
	for _, tc := range []struct{ name, ignore string }{
		{"ignored settings directory", ".claude/\nbuild/\n"},
		{"re-included settings file", "!" + WorkerSettingsPath + "\nbuild/\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, w := cleanupFixture(t, tc.ignore, true)
			writeCleanupFile(t, w.Path, "subdir/base.txt", "merged\n")
			writeCleanupFile(t, w.Path, ".claude/committed.txt", "committed\n")
			cleanupGit(t, w.Path, "add", "-f", "--", ".claude/committed.txt")
			if err := g.CommitSnapshot(t.Context(), w, "task", false); err != nil {
				t.Fatal(err)
			}
			if result, err := g.Merge(t.Context(), w, "", MergeChecks{}); err != nil || result.Status != "merged" {
				t.Fatalf("merge: %+v, %v", result, err)
			}
			writeCleanupFile(t, w.Path, "build/output.bin", "generated")
			if err := g.Cleanup(t.Context(), w, false); err != nil {
				t.Fatal(err)
			}
			if list := cleanupGit(t, w.Root, "worktree", "list", "--porcelain"); strings.Contains(list, "refs/heads/"+w.Branch) {
				t.Fatalf("task worktree is still registered: %s", list)
			}
			if ref := cleanupGit(t, w.Root, "branch", "--list", w.Branch); ref != "" {
				t.Fatalf("task branch still exists: %s", ref)
			}
			for _, path := range []string{w.RunDir, w.Path, filepath.Dir(w.Path)} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("path %q was not reclaimed: %v", path, err)
				}
			}
		})
	}
}

func TestCleanupPreservesLocalFiles(t *testing.T) {
	type testCase struct {
		name, path, ignore string
		hook, stage        bool
	}
	cases := []testCase{
		{"ignored Claude file", ".claude/nested/extra.txt", ".claude/\n", true, false},
		{"untracked Claude file", ".claude/extra.txt", "", true, false},
		{"ignored Claude file without hook", ".claude/extra.txt", ".claude/\n", false, false},
		{"untracked file", "extra.txt", ".claude/\n", true, false},
		{"tracked edit", "subdir/base.txt", ".claude/\n", true, false},
		{"staged settings", WorkerSettingsPath, ".claude/\n", true, true},
	}
	if runtime.GOOS == "windows" {
		cases = append(cases, testCase{"case variant of Claude directory", ".CLAUDE/extra.txt", ".CLAUDE/\n", false, false})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, w := cleanupFixture(t, tc.ignore, tc.hook)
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

func TestCleanupRejectsLinkedClaudeDirectory(t *testing.T) {
	g, w := cleanupFixture(t, ".claude/\n", false)
	target := t.TempDir()
	writeCleanupFile(t, target, "keep.txt", "outside")
	link := filepath.Join(w.Path, workerSettingsDir)
	makeCleanupDirectoryLink(t, link, target)
	defer func() {
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
	}()
	if err := g.InstallWorkerHook(t.Context(), w, []byte("{}")); err == nil {
		t.Fatal("installed settings through a directory link")
	}
	w.WorkerHook = true
	if err := g.Cleanup(t.Context(), w, false); err == nil || !strings.Contains(err.Error(), "regular directory") {
		t.Fatalf("expected Claude directory link to block cleanup, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, filepath.Base(WorkerSettingsPath))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worker settings reached link target: %v", err)
	}
}

func TestCleanupPreservesTargetOfIgnoredBuildLink(t *testing.T) {
	g, w := cleanupFixture(t, "/build\n", true)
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

func TestCleanupRejectsReplacedManagedParent(t *testing.T) {
	g, w := cleanupFixture(t, "", false)
	parent := filepath.Dir(w.Path)
	moved := parent + "-moved"
	if err := os.Rename(parent, moved); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Rename(moved, parent); err != nil {
			t.Error(err)
		}
	}()
	makeCleanupDirectoryLink(t, parent, moved)
	defer func() {
		if err := os.Remove(parent); err != nil {
			t.Error(err)
		}
	}()
	if err := g.Cleanup(t.Context(), w, true); err == nil || !strings.Contains(err.Error(), "managed worktree") {
		t.Fatalf("expected managed directory link to block force cleanup, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(moved, "checkout", "subdir", "base.txt")); err != nil {
		t.Fatalf("linked checkout contents: %v", err)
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
