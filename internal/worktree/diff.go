package worktree

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"cc-gateway/internal/textutil"
)

func stageSnapshot(ctx context.Context, root, index string) error {
	_, err := run(ctx, root, index, "add", "-A")
	return err
}

func snapshotIndex(ctx context.Context, root string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "cc-diff-index-")
	if err != nil {
		return "", nil, err
	}
	index := filepath.Join(dir, "index")
	cleanup := func() {
		_ = os.Remove(index + ".lock")
		_ = os.Remove(index)
		_ = os.Remove(dir)
	}
	if _, err := run(ctx, root, index, "read-tree", "HEAD"); err != nil {
		_, headErr := run(ctx, root, "", "rev-parse", "--quiet", "--verify", "HEAD")
		var exit *exec.ExitError
		if !errors.As(headErr, &exit) || exit.ExitCode() != 1 {
			cleanup()
			return "", nil, err
		}
		if _, err := run(ctx, root, index, "read-tree", "--empty"); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	if err := stageSnapshot(ctx, root, index); err != nil {
		cleanup()
		return "", nil, err
	}
	return index, cleanup, nil
}

// SnapshotFingerprint hashes the tree that would be committed using a
// temporary index. Ignored files are excluded.
func (g *Git) SnapshotFingerprint(ctx context.Context, root string) (string, error) {
	index, cleanup, err := snapshotIndex(ctx, root)
	if err != nil {
		return "", err
	}
	defer cleanup()
	data, err := run(ctx, root, index, "write-tree")
	return line(data), err
}

func (g *Git) SnapshotFiles(ctx context.Context, root string) (string, []string, error) {
	index, cleanup, err := snapshotIndex(ctx, root)
	if err != nil {
		return "", nil, err
	}
	defer cleanup()
	tree, err := run(ctx, root, index, "write-tree")
	if err != nil {
		return "", nil, err
	}
	files, err := run(ctx, root, index, "ls-files", "--cached", "-z")
	return line(tree), fields(files), err
}

func (g *Git) TopologyFiles(ctx context.Context, root string) ([]string, error) {
	data, err := run(ctx, root, "", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate")
	if err != nil {
		return nil, err
	}
	deletedData, err := run(ctx, root, "", "ls-files", "-z", "--deleted")
	if err != nil {
		return nil, err
	}
	all := fields(data)
	deleted := fields(deletedData)
	if len(deleted) == 0 {
		return all, nil
	}
	delSet := make(map[string]bool, len(deleted))
	for _, name := range deleted {
		delSet[name] = true
	}
	out := make([]string, 0, len(all))
	for _, name := range all {
		if !delSet[name] {
			out = append(out, name)
		}
	}
	return out, nil
}

func (g *Git) ChangedFiles(ctx context.Context, repo Repo, base, tree string) ([]Change, error) {
	data, err := run(ctx, repo.Root, "", "diff", "--name-only", "--no-renames", "--no-ext-diff", "-z", base, tree, "--")
	if err != nil {
		return nil, err
	}
	var changes []Change
	for _, name := range fields(data) {
		changes = append(changes, Change{Path: name})
	}
	return changes, nil
}

func diffBase(ctx context.Context, w Workspace) (base, head string, err error) {
	baseHead, err := run(ctx, w.Path, "", "rev-parse", "--verify", baseRef(w.Repo))
	if err != nil {
		return "", "", err
	}
	ancestor, err := run(ctx, w.Path, "", "merge-base", line(baseHead), "HEAD")
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return "", "", err
		}
		return w.BaseCommit, line(baseHead), nil
	}
	return line(ancestor), line(baseHead), nil
}

// DiffStat reports tracked changes and untracked paths without staging files.
func (g *Git) DiffStat(ctx context.Context, w Workspace) string {
	if err := w.Check(ctx); err != nil {
		return ""
	}
	base, _, err := diffBase(ctx, w)
	if err != nil {
		return ""
	}
	const limit = 4096
	out := &capped{limit: limit + 1}
	args := []string{"-c", "core.quotePath=false", "diff", "--stat=1024,900", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", base, "--", "."}
	if err := stream(ctx, w.Path, "", out, args...); err != nil {
		return ""
	}
	untracked := &capped{limit: limit + 1}
	args = []string{"-c", "core.quotePath=false", "ls-files", "--others", "--exclude-standard", "--", "."}
	if err := stream(ctx, w.Path, "", untracked, args...); err != nil {
		return ""
	}
	if untracked.data.Len() != 0 {
		_, _ = io.WriteString(out, "Untracked files:\n"+untracked.data.String())
	}
	return textutil.Clip(strings.TrimRight(strings.ToValidUTF8(out.data.String(), "?"), "\r\n"), limit)
}

func (g *Git) Diff(ctx context.Context, w Workspace) (Diff, error) {
	if err := w.Check(ctx); err != nil {
		return Diff{}, err
	}
	index, cleanup, err := snapshotIndex(ctx, w.Path)
	if err != nil {
		return Diff{}, err
	}
	defer cleanup()
	base, baseHead, err := diffBase(ctx, w)
	if err != nil {
		return Diff{}, err
	}
	args := []string{"diff", "--cached", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", "--ignore-submodules=none"}
	raw, err := run(ctx, w.Path, index, append(args, "--numstat", "-z", base, "--")...)
	if err != nil {
		return Diff{}, err
	}
	tree, err := run(ctx, w.Path, index, "write-tree")
	if err != nil {
		return Diff{}, err
	}
	snapshotFiles, err := run(ctx, w.Path, index, "ls-files", "--cached", "-z")
	if err != nil {
		return Diff{}, err
	}
	out := Diff{Files: make([]Change, 0), TreeHash: line(tree), BaseHead: baseHead, Ancestor: base, SnapshotFiles: fields(snapshotFiles)}
	for _, entry := range fields(raw) {
		parts := strings.SplitN(entry, "\t", 3)
		if len(parts) != 3 {
			return Diff{}, errors.New("invalid Git numstat record")
		}
		add, _ := strconv.Atoi(parts[0])
		deleted, _ := strconv.Atoi(parts[1])
		out.Files = append(out.Files, Change{Path: parts[2], Added: add, Deleted: deleted, Binary: parts[0] == "-"})
		out.Added += add
		out.Deleted += deleted
	}
	return out, nil
}
