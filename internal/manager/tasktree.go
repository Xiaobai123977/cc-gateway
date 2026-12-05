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
	"path/filepath"

	"cc-gateway/internal/topology"
)

type taskTree struct {
	root     string
	git      bool
	excluded []string
}

func (m *Manager) reviewTree(ctx context.Context, t *task) taskTree {
	if w := t.workspace; w != nil {
		return taskTree{root: w.Path, git: true, excluded: w.ExcludedPaths()}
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
	hash, withoutProbe string
	files              []string
}

func scanDirectory(ctx context.Context, name string) (directoryState, error) {
	root, err := os.OpenRoot(name)
	if err != nil {
		return directoryState{}, err
	}
	defer root.Close()
	whole, withoutProbe := sha256.New(), sha256.New()
	wholeEntries, otherEntries := json.NewEncoder(whole), json.NewEncoder(withoutProbe)
	var state directoryState
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		digest := sha256.New()
		switch {
		case entry.Type().IsRegular():
			file, err := root.Open(path)
			if err != nil {
				return err
			}
			_, err = io.Copy(digest, file)
			if err := errors.Join(err, file.Close()); err != nil {
				return err
			}
			state.files = append(state.files, path)
		case entry.Type()&os.ModeSymlink != 0:
			target, err := root.Readlink(path)
			if err != nil {
				return err
			}
			_, _ = io.WriteString(digest, target)
		default:
			return nil
		}
		fingerprint := []any{path, entry.Type(), fmt.Sprintf("%x", digest.Sum(nil))}
		_ = wholeEntries.Encode(fingerprint)
		if !topology.IsProbeFile(path) {
			_ = otherEntries.Encode(fingerprint)
		}
		return nil
	})
	state.hash = fmt.Sprintf("sha256:%x", whole.Sum(nil))
	state.withoutProbe = fmt.Sprintf("sha256:%x", withoutProbe.Sum(nil))
	return state, err
}

func nonIsolatedSettings() (string, error) {
	file, err := os.CreateTemp("", "cc-worker-settings-*.json")
	if err != nil {
		return "", err
	}
	name := filepath.Clean(file.Name())
	_, err = file.WriteString(workerDenySettings)
	if err := errors.Join(err, file.Close()); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}
