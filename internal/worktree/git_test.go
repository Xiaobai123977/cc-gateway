package worktree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	if err := engine.AutoCommit(ctx, w, "task"); err != nil {
		t.Fatal(err)
	}
	result, err := engine.Merge(ctx, w, "", nil, nil)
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
}
