package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const WorkerSettingsPath = ".claude/.cc-gateway-worker.json"

func (g *Git) InstallWorkerHook(ctx context.Context, w Workspace, settings []byte) error {
	parent := filepath.Join(w.Path, ".claude")
	if err := os.Mkdir(parent, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(parent)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("worker hook requires a regular .claude directory")
	}
	if err := g.excludeWorkerSettings(ctx, w); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(w.Path, WorkerSettingsPath), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create worker hook: %w", err)
	}
	_, err = f.Write(settings)
	return errors.Join(err, f.Close())
}

func (g *Git) excludeWorkerSettings(ctx context.Context, w Workspace) error {
	g.excludeMu.Lock()
	defer g.excludeMu.Unlock()
	raw, err := run(ctx, w.Path, "", "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return err
	}
	name := line(raw)
	data, err := os.ReadFile(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	pattern := "/" + WorkerSettingsPath
	if slices.Contains(strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), pattern) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(f, "\n"+pattern+"\n")
	return errors.Join(err, f.Close())
}
