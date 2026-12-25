package manager

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

type taskTree struct {
	root     string
	repoRoot string
	git      bool
}

func (m *Manager) gitRepoRoot(ctx context.Context, checkoutRoot string) string {
	if main, err := m.git.MainRoot(ctx, checkoutRoot); err == nil {
		return main
	}
	if resolved, err := filepath.EvalSymlinks(checkoutRoot); err == nil {
		return resolved
	}
	return checkoutRoot
}

func (m *Manager) reviewTree(ctx context.Context, t *task) taskTree {
	if w := t.workspace; w != nil {
		repoRoot := t.RepoRoot
		if repoRoot == "" {
			repoRoot = w.Root
		}
		return taskTree{root: w.Path, repoRoot: repoRoot, git: true}
	}
	if root, err := m.git.CheckoutRoot(ctx, t.Workdir); err == nil {
		return taskTree{root: root, repoRoot: m.gitRepoRoot(ctx, root), git: true}
	}
	return taskTree{root: t.Workdir, repoRoot: t.Workdir}
}

func (m *Manager) checkReviewTree(ctx context.Context, tree taskTree, want string) error {
	if tree.git {
		current, err := m.git.SnapshotFingerprint(ctx, tree.root)
		if err != nil {
			return err
		}
		if current != want {
			return errors.New("worktree changed after submission; rerun worker submit")
		}
		return nil
	}
	state, err := scanDirectory(ctx, tree.root)
	if err != nil {
		return err
	}
	if state.hash != want {
		return errors.New("task directory changed after submission; rerun worker submit")
	}
	return nil
}

type directoryState struct {
	hash  string
	files []string
}

func scanDirectory(ctx context.Context, name string) (directoryState, error) {
	const maxFiles = 50_000
	root, err := os.OpenRoot(name)
	if err != nil {
		return directoryState{}, err
	}
	defer root.Close()
	whole := sha256.New()
	var state directoryState
	var files int
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "node_modules", "target", "dist", "build", ".venv", "__pycache__", ".cache":
				return fs.SkipDir
			}
			return nil
		}
		files++
		if files > maxFiles {
			return fmt.Errorf("task directory exceeds scan limit of %d files", maxFiles)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			state.files = append(state.files, path)
		} else if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		_, _ = fmt.Fprintf(whole, "%s\x00%d\x00%d\x00%o\n", path, info.Size(), info.ModTime().UnixNano(), info.Mode())
		return nil
	})
	state.hash = fmt.Sprintf("meta:%x", whole.Sum(nil))
	return state, err
}
