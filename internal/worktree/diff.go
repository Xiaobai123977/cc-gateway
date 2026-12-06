package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"cc-gateway/internal/runner"
)

func exclusions(links []string) []string {
	args := []string{"--", "."}
	for _, name := range links {
		args = append(args, ":(exclude,top,literal)"+name)
	}
	return args
}

func stageSnapshot(ctx context.Context, root, index string, excluded []string) error {
	if len(excluded) == 0 {
		_, err := run(ctx, root, index, "add", "-A")
		return err
	}
	// Passing a broad pathspec to git add can fail on an ignored file even
	// when the file is excluded. Enumerate eligible paths before staging.
	paths, err := run(ctx, root, index, append([]string{"ls-files", "-z", "--modified", "--deleted", "--others", "--exclude-standard", "--deduplicate"}, exclusions(excluded)...)...)
	if err != nil || len(paths) == 0 {
		return err
	}
	_, err = runWithInput(ctx, root, index, bytes.NewReader(paths), "--literal-pathspecs", "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul")
	return err
}

func snapshotIndex(ctx context.Context, root string, links []string) (string, func(), error) {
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
	if err := stageSnapshot(ctx, root, index, links); err != nil {
		cleanup()
		return "", nil, err
	}
	return index, cleanup, nil
}

func (w Workspace) ExcludedPaths() []string {
	if !w.WorkerHook {
		return w.LinkedPaths
	}
	return append(slices.Clone(w.LinkedPaths), WorkerSettingsPath)
}

// SnapshotFingerprint hashes the tree that would be committed using a
// temporary index. Ignored files and configured shared links are excluded.
func (g *Git) SnapshotFingerprint(ctx context.Context, root string, links []string) (string, error) {
	index, cleanup, err := snapshotIndex(ctx, root, links)
	if err != nil {
		return "", err
	}
	defer cleanup()
	data, err := run(ctx, root, index, "write-tree")
	return line(data), err
}

func (g *Git) SnapshotFiles(ctx context.Context, root string, links []string) (string, []string, error) {
	index, cleanup, err := snapshotIndex(ctx, root, links)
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

func (g *Git) TopologyFiles(ctx context.Context, root string, excluded []string) ([]string, error) {
	args := append([]string{"ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate"}, exclusions(excluded)...)
	data, err := run(ctx, root, "", args...)
	return fields(data), err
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

func diffBase(ctx context.Context, w Workspace) (base, head string, canPreflight bool, err error) {
	baseHead, err := run(ctx, w.Path, "", "rev-parse", "--verify", baseRef(w.Repo))
	if err != nil {
		return "", "", false, err
	}
	ancestor, err := run(ctx, w.Path, "", "merge-base", line(baseHead), "HEAD")
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return "", "", false, err
		}
		return w.BaseCommit, line(baseHead), false, nil
	}
	return line(ancestor), line(baseHead), true, nil
}

// DiffStat reports tracked changes and untracked paths without staging files.
func (g *Git) DiffStat(ctx context.Context, w Workspace) string {
	if err := w.Check(ctx); err != nil {
		return ""
	}
	base, _, _, err := diffBase(ctx, w)
	if err != nil {
		return ""
	}
	const limit = 1024
	paths := exclusions(w.ExcludedPaths())
	out := &capped{limit: limit + 1}
	args := []string{"-c", "core.quotePath=false", "diff", "--stat=1024,900", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", base}
	if err := stream(ctx, w.Path, "", out, append(args, paths...)...); err != nil {
		return ""
	}
	untracked := &capped{limit: limit + 1}
	args = []string{"-c", "core.quotePath=false", "ls-files", "--others", "--exclude-standard"}
	if err := stream(ctx, w.Path, "", untracked, append(args, paths...)...); err != nil {
		return ""
	}
	if untracked.data.Len() != 0 {
		_, _ = io.WriteString(out, "Untracked files:\n"+untracked.data.String())
	}
	return runner.Clip(strings.TrimRight(strings.ToValidUTF8(out.data.String(), "?"), "\r\n"), limit)
}

func (g *Git) Diff(ctx context.Context, w Workspace, maxBytes int) (Diff, error) {
	if err := w.Check(ctx); err != nil {
		return Diff{}, err
	}
	index, cleanup, err := snapshotIndex(ctx, w.Path, w.ExcludedPaths())
	if err != nil {
		return Diff{}, err
	}
	defer cleanup()
	base, baseHead, canPreflight, err := diffBase(ctx, w)
	if err != nil {
		return Diff{}, err
	}
	args := []string{"diff", "--cached", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", "--ignore-submodules=none"}
	raw, err := run(ctx, w.Path, index, append(slices.Clone(args), "--numstat", "-z", base, "--")...)
	if err != nil {
		return Diff{}, err
	}
	tree, err := run(ctx, w.Path, index, "write-tree")
	if err != nil {
		return Diff{}, err
	}
	out := Diff{Files: make([]Change, 0), TreeHash: line(tree), BaseHead: baseHead}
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
	out.PathErrors, err = checkPaths(ctx, w, index, base, out.Files)
	if err != nil {
		return out, err
	}
	if canPreflight && base != out.BaseHead && len(out.Files) > 0 && len(out.PathErrors) == 0 {
		out.Conflict = previewMerge(ctx, w.Path, out.BaseHead, out.TreeHash)
		if err := ctx.Err(); err != nil {
			return out, err
		}
	}
	tracked, err := run(ctx, w.Path, index, "ls-files", "--cached", "-z")
	if err != nil {
		return Diff{}, err
	}
	out.Tracked = fields(tracked)
	if maxBytes > 0 {
		out.Patch, out.PatchTruncated, err = patch(ctx, w.Path, index, maxBytes, append(args, "--patch", base, "--")...)
	}
	return out, err
}

func linkedChange(name, linked string) bool {
	if runtime.GOOS == "windows" {
		name, linked = strings.ToLower(name), strings.ToLower(linked)
	}
	return name == linked || strings.HasPrefix(name, linked+"/") || strings.HasPrefix(linked, name+"/")
}

func checkPaths(ctx context.Context, w Workspace, index, base string, changes []Change) ([]string, error) {
	var hard []string
	if w.WorkerHook {
		tracked, err := run(ctx, w.Path, "", "ls-files", "-z", "--", WorkerSettingsPath)
		if err != nil {
			return nil, err
		}
		if len(tracked) > 0 {
			hard = append(hard, "Gateway worker settings must stay untracked: "+WorkerSettingsPath)
		}
	}
	if len(w.LinkedPaths) != 0 {
		staged, err := run(ctx, w.Path, "", "diff", "--cached", "--name-only", "-z", "--")
		if err != nil {
			return nil, err
		}
		for _, linked := range w.LinkedPaths {
			source, sourceErr := filepath.EvalSymlinks(filepath.Join(w.Root, filepath.FromSlash(linked)))
			destination := filepath.Join(w.Path, filepath.FromSlash(linked))
			resolved, resolveErr := filepath.EvalSymlinks(destination)
			linkInfo, statErr := os.Lstat(destination)
			if sourceErr != nil || resolveErr != nil || statErr != nil || linkInfo.Mode()&os.ModeSymlink == 0 ||
				!within(w.Root, source) || !samePath(resolved, source) ||
				slices.ContainsFunc(fields(staged), func(name string) bool { return linkedChange(name, linked) }) ||
				slices.ContainsFunc(changes, func(c Change) bool { return linkedChange(c.Path, linked) }) {
				hard = append(hard, fmt.Sprintf("shared linked path %q was modified", linked))
			}
		}
	}
	if len(changes) == 0 {
		return hard, nil
	}
	links, err := run(ctx, w.Path, index, "diff", "--cached", "--raw", "--no-renames", "-z", base, "--")
	if err != nil {
		return nil, err
	}
	records := fields(links)
	for i := 0; i+1 < len(records); i += 2 {
		meta := strings.Fields(records[i])
		if len(meta) < 2 || meta[1] != "120000" {
			continue
		}
		name := records[i+1]
		data, err := run(ctx, w.Path, index, "show", ":"+name)
		if err != nil {
			return nil, err
		}
		target := filepath.FromSlash(string(data))
		destination := filepath.Join(w.Path, filepath.Dir(filepath.FromSlash(name)), target)
		if filepath.IsAbs(target) || filepath.VolumeName(target) != "" || !within(w.Path, destination) ||
			!linkStaysWithin(w.Path, destination, 0) {
			hard = append(hard, fmt.Sprintf("symlink %q escapes the task worktree", name))
		}
	}
	return hard, nil
}

func linkStaysWithin(root, destination string, depth int) bool {
	if depth >= 40 || !within(root, destination) {
		return false
	}
	relative, err := filepath.Rel(root, destination)
	if err != nil {
		return false
	}
	parts := strings.Split(relative, string(filepath.Separator))
	current := root
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(current)
			if err != nil {
				return false
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(current), target)
			}
			return within(root, target) && linkStaysWithin(root, filepath.Join(append([]string{target}, parts[i+1:]...)...), depth+1)
		}
	}
	return true
}

// merge-tree writes Git objects without changing refs, checkouts or indexes.
// Older Git versions fall back to the conflict check in Merge.
func previewMerge(ctx context.Context, dir, base, tree string) *MergeResult {
	head, err := run(ctx, dir, "", "rev-parse", "--verify", "HEAD^{tree}")
	if err != nil {
		return nil
	}
	target := "HEAD"
	if line(head) != tree {
		ref, err := run(ctx, dir, "", "-c", "user.name=cc-gateway", "-c", "user.email=cc-gateway@local",
			"commit-tree", tree, "-p", "HEAD", "-m", "cc-gateway merge preview", "--no-gpg-sign")
		if err != nil {
			return nil
		}
		target = line(ref)
	}
	var output capped
	output.limit = 1 << 20
	err = stream(ctx, dir, "", &output, "merge-tree", "--write-tree", "--name-only", "--messages", "-z", base, target)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return nil
	}
	records := fields(output.data.Bytes())
	if len(records) < 2 {
		return nil
	}
	result := &MergeResult{Status: "conflict"}
	i := 1
	for ; i < len(records) && records[i] != ""; i++ {
		result.ConflictingFiles = append(result.ConflictingFiles, records[i])
	}
	const summaryLimit = 6000
	summary := capped{limit: summaryLimit}
	for i++; i < len(records); {
		count, err := strconv.Atoi(records[i])
		if err != nil || count < 0 || count > len(records)-i-3 {
			break
		}
		i += count + 3
		_, _ = io.WriteString(&summary, records[i-1])
	}
	for _, name := range result.ConflictingFiles {
		if summary.data.Len() >= summaryLimit {
			break
		}
		var blob capped
		blob.limit = 256 << 10
		if err := stream(ctx, dir, "", &blob, "cat-file", "blob", records[0]+":"+name); err != nil {
			continue
		}
		lines := strings.Split(blob.data.String(), "\n")
		inConflict := false
		for _, line := range lines {
			if strings.HasPrefix(line, "<<<<<<< ") {
				if !inConflict {
					_, _ = fmt.Fprintf(&summary, "\n--- %s\n", name)
				}
				inConflict = true
			}
			if inConflict {
				_, _ = fmt.Fprintln(&summary, line)
				inConflict = !strings.HasPrefix(line, ">>>>>>> ")
			}
		}
	}
	result.ConflictSummary = strings.ToValidUTF8(summary.data.String(), "?")
	return result
}

func patch(ctx context.Context, dir, index string, limit int, args ...string) (string, bool, error) {
	out := &capped{limit: limit}
	err := stream(ctx, dir, index, out, args...)
	data := out.data.Bytes()
	if out.truncated {
		var i int
		for i = len(data); i > 0 && len(data)-i < utf8.UTFMax && !utf8.Valid(data[i-1:]); i-- {
			if utf8.RuneStart(data[i-1]) {
				data = data[:i-1]
				break
			}
		}
	}
	return strings.ToValidUTF8(string(data), "?"), out.truncated, err
}
