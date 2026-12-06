package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const workerSettingsDir = ".claude"
const WorkerSettingsPath = workerSettingsDir + "/.cc-gateway-worker.json"

func (g *Git) InstallWorkerHook(ctx context.Context, w Workspace, settings []byte) error {
	parent := filepath.Join(w.Path, workerSettingsDir)
	if err := os.Mkdir(parent, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(parent)
	if err != nil || info.Mode().Type() != os.ModeDir {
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

func checkIgnoredWorkerFiles(ctx context.Context, w Workspace) (bool, error) {
	info, err := os.Lstat(filepath.Join(w.Path, workerSettingsDir))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !w.WorkerHook && w.hasSharedLink(workerSettingsDir) {
		return false, nil
	}
	if info.Mode().Type() != os.ModeDir && (w.WorkerHook || !info.Mode().IsRegular()) {
		return false, errors.New("worktree .claude is not a regular directory; use force to discard it")
	}
	settings := false
	if w.WorkerHook {
		info, err := os.Lstat(filepath.Join(w.Path, WorkerSettingsPath))
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return false, err
		case !info.Mode().IsRegular():
			return false, errors.New("worktree has unexpected worker settings; use force to discard them")
		default:
			settings = true
		}
	}
	// Enumerate individual files even if Git ignores the whole directory.
	pathspec := workerSettingsDir
	if runtime.GOOS == "windows" {
		pathspec = ":(icase,literal)" + pathspec
	}
	ignored, err := run(ctx, w.Path, "", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--", pathspec)
	if err != nil {
		return false, err
	}
	for _, name := range fields(ignored) {
		if !(settings && samePath(name, WorkerSettingsPath) || w.hasSharedLink(name)) {
			return false, fmt.Errorf("worktree has unrelated local files in %s (%q); use force to discard them", workerSettingsDir, name)
		}
	}
	return settings, nil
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
