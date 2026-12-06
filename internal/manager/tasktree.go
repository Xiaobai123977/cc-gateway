package manager

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

type taskTree struct {
	root     string
	git      bool
	excluded []string
}

func (m *Manager) reviewTree(ctx context.Context, t *task) taskTree {
	if w := t.workspace; w != nil {
		return taskTree{root: w.Path, git: true, excluded: w.LinkedPaths}
	}
	if root, err := m.git.CheckoutRoot(ctx, t.Workdir); err == nil {
		return taskTree{root: root, git: true}
	}
	return taskTree{root: t.Workdir}
}

func (m *Manager) checkReviewTree(ctx context.Context, tree taskTree, want string) error {
	if tree.git {
		return m.checkTree(ctx, tree.root, tree.excluded, want)
	}
	state, err := scanDirectory(ctx, tree.root)
	if err != nil {
		return err
	}
	if state.hash != want {
		return errors.New("task directory changed during verification; rerun checks on the final tree")
	}
	return nil
}

type directoryState struct {
	hash  string
	files []string
}

func scanDirectory(ctx context.Context, name string) (directoryState, error) {
	const maxFiles, maxBytes = 50_000, 512 << 20
	root, err := os.OpenRoot(name)
	if err != nil {
		return directoryState{}, err
	}
	defer root.Close()
	whole := sha256.New()
	wholeEntries := json.NewEncoder(whole)
	var state directoryState
	var files int
	var size int64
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
		digest := sha256.New()
		switch {
		case entry.Type().IsRegular():
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Size() > maxBytes-size {
				return fmt.Errorf("task directory exceeds scan limit of %d bytes", maxBytes)
			}
			file, err := root.Open(path)
			if err != nil {
				return err
			}
			n, err := io.Copy(digest, io.LimitReader(file, maxBytes-size+1))
			if err := errors.Join(err, file.Close()); err != nil {
				return err
			}
			size += n
			state.files = append(state.files, path)
		case entry.Type()&os.ModeSymlink != 0:
			target, err := root.Readlink(path)
			if err != nil {
				return err
			}
			_, _ = io.WriteString(digest, target)
			size += int64(len(target))
		default:
			return nil
		}
		if size > maxBytes {
			return fmt.Errorf("task directory exceeds scan limit of %d bytes", maxBytes)
		}
		fingerprint := []any{path, entry.Type(), fmt.Sprintf("%x", digest.Sum(nil))}
		_ = wholeEntries.Encode(fingerprint)
		return nil
	})
	state.hash = fmt.Sprintf("sha256:%x", whole.Sum(nil))
	return state, err
}
