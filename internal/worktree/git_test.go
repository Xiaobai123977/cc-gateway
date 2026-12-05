package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
