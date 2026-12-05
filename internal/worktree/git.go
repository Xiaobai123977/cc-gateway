package worktree

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"cc-gateway/internal/runner"
	"cc-gateway/internal/subprocess"
	"cc-gateway/internal/topology"
)

type Git struct {
	locks     sync.Map
	excludeMu sync.Mutex
}

func (g *Git) Lock(repo Repo) func() {
	key := repo.Root
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	value, _ := g.locks.LoadOrStore(key, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

func command(ctx context.Context, dir, index string, args ...string) *exec.Cmd {
	args = append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "merge.autoStash=false", "-c", "rerere.enabled=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	subprocess.HideWindow(cmd)
	cmd.Dir = dir
	for _, entry := range cmd.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS":
		default:
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	return cmd
}

func run(ctx context.Context, dir, index string, args ...string) ([]byte, error) {
	return runWithInput(ctx, dir, index, nil, args...)
}

func runWithInput(ctx context.Context, dir, index string, input io.Reader, args ...string) ([]byte, error) {
	var stderr capped
	stderr.limit = 2000
	cmd := command(ctx, dir, index, args...)
	cmd.Stdin = input
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.data.String()))
	}
	return data, nil
}

func line(data []byte) string {
	return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
}
func fields(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}
func baseRef(repo Repo) string { return "refs/heads/" + repo.BaseBranch }

func (g *Git) Detect(ctx context.Context, dir, base string) (Repo, error) {
	info, err := run(ctx, dir, "", "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir")
	if err != nil {
		return Repo{}, err
	}
	lines := strings.Split(strings.TrimRight(string(info), "\r\n"), "\n")
	if len(lines) != 2 {
		return Repo{}, errors.New("cannot resolve repository root")
	}
	root, common := strings.TrimSuffix(lines[0], "\r"), strings.TrimSuffix(lines[1], "\r")
	// The first registered worktree is the main worktree. --porcelain -z
	// preserves names with whitespace and is independent of Git quoting.
	list, err := run(ctx, root, "", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return Repo{}, err
	}
	if len(list) == 0 || !strings.HasPrefix(string(list), "worktree ") {
		return Repo{}, errors.New("cannot resolve main worktree")
	}
	main := strings.TrimPrefix(fields(list)[0], "worktree ")
	main, err = filepath.EvalSymlinks(filepath.Clean(main))
	if err != nil {
		return Repo{}, err
	}
	if common == "" {
		return Repo{}, errors.New("repository has no Git directory")
	}
	if base == "" {
		b, err := run(ctx, main, "", "symbolic-ref", "--quiet", "--short", "HEAD")
		if err != nil {
			return Repo{}, errors.New("main worktree is detached; specify base_branch")
		}
		base = line(b)
	}
	repo := Repo{Root: main, BaseBranch: base}
	if _, err := run(ctx, main, "", "show-ref", "--verify", "--", baseRef(repo)); err != nil {
		return Repo{}, fmt.Errorf("base_branch %q must be an existing local branch: %w", base, err)
	}
	return repo, nil
}

// ReadFile reads an immutable commit's tracked topology blob.
func (g *Git) ReadFile(ctx context.Context, repo Repo, ref, name string) ([]byte, error) {
	if ref == "" {
		ref = baseRef(repo)
	}
	tree, err := run(ctx, repo.Root, "", "--literal-pathspecs", "ls-tree", "-z", ref, "--", name)
	if err != nil {
		return nil, err
	}
	if len(tree) == 0 {
		return nil, os.ErrNotExist
	}
	if !bytes.HasPrefix(tree, []byte("100644 blob ")) && !bytes.HasPrefix(tree, []byte("100755 blob ")) {
		return nil, fmt.Errorf("%s must be a regular tracked file", name)
	}
	var result capped
	result.limit = topology.SizeLimit + 1
	if err := stream(ctx, repo.Root, "", &result, "show", ref+":"+name); err != nil {
		return nil, err
	}
	return result.data.Bytes(), nil
}

// ListFiles lists regular blobs below a directory in an immutable Git tree.
func (g *Git) ListFiles(ctx context.Context, repo Repo, ref, prefix string) ([]string, error) {
	if !topology.ValidateRelative(prefix) {
		return nil, fmt.Errorf("invalid tree directory %q", prefix)
	}
	if ref == "" {
		ref = baseRef(repo)
	}
	raw, err := run(ctx, repo.Root, "", "--literal-pathspecs", "ls-tree", "-r", "-z", ref, "--", prefix)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, os.ErrNotExist
	}
	var paths []string
	for _, entry := range fields(raw) {
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok || !strings.HasPrefix(name, prefix+"/") || !topology.ValidateRelative(name) ||
			(!strings.HasPrefix(meta, "100644 blob ") && !strings.HasPrefix(meta, "100755 blob ")) {
			return nil, fmt.Errorf("%s must contain only regular tracked files: %q", prefix, name)
		}
		paths = append(paths, name)
	}
	slices.Sort(paths)
	return paths, nil
}

var taskID = regexp.MustCompile(`^[a-f0-9]{16}$`)

func (g *Git) Create(ctx context.Context, repo Repo, id string, links []string) (Workspace, error) {
	if !taskID.MatchString(id) {
		return Workspace{}, errors.New("invalid task ID")
	}
	commit, err := run(ctx, repo.Root, "", "rev-parse", "--verify", baseRef(repo)+"^{commit}")
	if err != nil {
		return Workspace{}, err
	}
	parent, err := os.MkdirTemp("", "cc-gateway-"+id+"-")
	if err != nil {
		return Workspace{}, err
	}
	absolute, err := filepath.EvalSymlinks(parent)
	if err != nil {
		_ = os.Remove(parent)
		return Workspace{}, err
	}
	parent = absolute
	w := Workspace{Repo: repo, ID: id, Path: filepath.Join(parent, "checkout"), Branch: "cc-task/" + id, BaseCommit: line(commit)}
	if err := ctx.Err(); err != nil {
		_ = os.Remove(parent)
		return Workspace{}, err
	}
	// Let Git finish registering the worktree before responding to cancellation.
	mutation, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if _, err := run(mutation, repo.Root, "", "worktree", "add", "-b", w.Branch, "--", w.Path, w.BaseCommit); err != nil {
		_ = os.Remove(parent)
		return Workspace{}, err
	}
	if err := ctx.Err(); err != nil {
		return Workspace{}, errors.Join(err, g.Cleanup(context.WithoutCancel(ctx), w, true))
	}
	for _, name := range links {
		if slices.Contains(w.LinkedPaths, name) {
			continue
		}
		if err := link(w, name); err != nil {
			cleanErr := g.Cleanup(context.WithoutCancel(ctx), w, true)
			return Workspace{}, errors.Join(err, cleanErr)
		}
		w.LinkedPaths = append(w.LinkedPaths, name)
	}
	return w, nil
}

func within(root, name string) bool {
	rel, err := filepath.Rel(root, name)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func link(w Workspace, name string) error {
	if !topology.ValidateRelative(name) || topology.IsTopologyPath(strings.ToLower(name)) {
		return fmt.Errorf("invalid symlink path %q", name)
	}
	for _, linked := range w.LinkedPaths {
		if strings.HasPrefix(name, linked+"/") || strings.HasPrefix(linked, name+"/") {
			return fmt.Errorf("overlapping symlink paths %q and %q", linked, name)
		}
	}
	source, err := filepath.EvalSymlinks(filepath.Join(w.Root, filepath.FromSlash(name)))
	if err != nil {
		return fmt.Errorf("resolve symlink source %q: %w", name, err)
	}
	if !within(w.Root, source) || samePath(w.Root, source) {
		return fmt.Errorf("symlink source %q must resolve inside the base checkout", name)
	}
	for current := filepath.Dir(source); within(w.Root, current) && current != w.Root; current = filepath.Dir(current) {
		if strings.EqualFold(filepath.Base(current), ".git") {
			return errors.New("cannot link Git metadata")
		}
	}
	if strings.EqualFold(filepath.Base(source), ".git") {
		return errors.New("cannot link Git metadata")
	}
	dst := filepath.Join(w.Path, filepath.FromSlash(name))
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("symlink path %q already exists in the task worktree", name)
	}
	parent := w.Path
	for _, part := range strings.Split(name, "/")[:strings.Count(name, "/")] {
		parent = filepath.Join(parent, part)
		info, err := os.Lstat(parent)
		if errors.Is(err, os.ErrNotExist) {
			err = os.Mkdir(parent, 0700)
		} else if err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return fmt.Errorf("unsafe symlink parent %q", parent)
		}
		if err != nil {
			return err
		}
	}
	if err := os.Symlink(source, dst); err != nil {
		return fmt.Errorf("create symlink %q: %w", name, err)
	}
	return nil
}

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

func (w Workspace) Check(ctx context.Context) error {
	ref, err := run(ctx, w.Path, "", "symbolic-ref", "--quiet", "HEAD")
	if err != nil || line(ref) != "refs/heads/"+w.Branch {
		return errors.New("task worktree is missing or is on a different branch")
	}
	root, err := run(ctx, w.Path, "", "rev-parse", "--show-toplevel")
	if err != nil || !samePath(line(root), w.Path) {
		return errors.New("task worktree root changed")
	}
	return nil
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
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

func (g *Git) HeadTree(ctx context.Context, root string) (string, error) {
	data, err := run(ctx, root, "", "rev-parse", "--verify", "HEAD^{tree}")
	return line(data), err
}

func (g *Git) CheckoutRoot(ctx context.Context, dir string) (string, error) {
	data, err := run(ctx, dir, "", "rev-parse", "--show-toplevel")
	return filepath.Clean(line(data)), err
}

func (g *Git) TopologyFiles(ctx context.Context, root string, excluded []string) ([]string, error) {
	args := append([]string{"ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate"}, exclusions(excluded)...)
	data, err := run(ctx, root, "", args...)
	return fields(data), err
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

func (g *Git) Diff(ctx context.Context, w Workspace, maxBytes int, observe func(string)) (Diff, error) {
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
	if observe != nil {
		tracked, err := run(ctx, w.Path, index, "ls-files", "--cached", "-z")
		if err != nil {
			return Diff{}, err
		}
		out.Tracked = fields(tracked)
		pathspec := exclusions([]string{topology.Dir, topology.JSONFile, topology.YAMLFile, topology.ProbeJSONFile, topology.ProbeYAMLFile})
		signatures := append(slices.Clone(args), "--unified=0", base)
		if err := diffLines(ctx, w.Path, index, observe, append(signatures, pathspec...)...); err != nil {
			return Diff{}, err
		}
	}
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
		resolved, resolveErr := filepath.EvalSymlinks(destination)
		if filepath.IsAbs(target) || filepath.VolumeName(target) != "" || !within(w.Path, destination) ||
			resolveErr == nil && !within(w.Path, resolved) {
			hard = append(hard, fmt.Sprintf("symlink %q escapes the task worktree", name))
		}
	}
	return hard, nil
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

type capped struct {
	data      bytes.Buffer
	limit     int
	truncated bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := min(len(p), c.limit-c.data.Len())
	c.truncated = c.truncated || n < len(p)
	_, _ = c.data.Write(p[:n])
	return len(p), nil
}

func stream(ctx context.Context, dir, index string, output io.Writer, args ...string) error {
	cmd := command(ctx, dir, index, args...)
	cmd.Stdout = output
	var stderr capped
	stderr.limit = 2000
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, stderr.data.String())
	}
	return nil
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

func diffLines(ctx context.Context, dir, index string, observe func(string), args ...string) error {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() { err := stream(ctx, dir, index, writer, args...); writer.CloseWithError(err); done <- err }()
	defer reader.Close()
	lines := bufio.NewReaderSize(reader, 8192)
	var skipped bool
	for {
		data, prefix, err := lines.ReadLine()
		if err != nil {
			break
		}
		if !skipped {
			observe(string(data))
		}
		skipped = prefix
	}
	return <-done
}

func (g *Git) AutoCommit(ctx context.Context, w Workspace, message string) error {
	return g.CommitSnapshot(ctx, w, message, false)
}

// CommitSnapshot can create a commit for a review that needs merge trailers
// even though the task tree is unchanged.
func (g *Git) CommitSnapshot(ctx context.Context, w Workspace, message string, allowEmpty bool) error {
	if err := w.Check(ctx); err != nil {
		return err
	}
	if err := stageSnapshot(ctx, w.Path, "", w.ExcludedPaths()); err != nil {
		return err
	}
	staged, err := run(ctx, w.Path, "", "diff", "--cached", "--name-only", "-z", "--")
	if err != nil || len(staged) == 0 && !allowEmpty {
		return err
	}
	for _, name := range fields(staged) {
		if w.WorkerHook && name == WorkerSettingsPath {
			return errors.New("gateway worker settings must stay untracked")
		}
		for _, link := range w.LinkedPaths {
			if linkedChange(name, link) {
				return fmt.Errorf("linked path %q is staged; unstage it before merging", name)
			}
		}
	}
	if message == "" {
		message = "cc-gateway: task " + w.ID
	}
	args := []string{"commit", "-m", message}
	if allowEmpty {
		args = append(args, "--allow-empty")
	}
	_, err = runWithIdentity(ctx, w.Path, args...)
	return err
}

func runWithIdentity(ctx context.Context, dir string, args ...string) ([]byte, error) {
	var config []string
	for _, setting := range []string{"user.name=cc-gateway", "user.email=cc-gateway@local"} {
		key, _, _ := strings.Cut(setting, "=")
		value, err := run(ctx, dir, "", "config", "--get", key)
		if err != nil || strings.TrimSpace(string(value)) == "" {
			config = append(config, "-c", setting)
		}
	}
	return run(ctx, dir, "", append(config, args...)...)
}

// Merge expects the caller to hold the repository lock through commit, gate and merge.
func (g *Git) Merge(ctx context.Context, w Workspace, message string, checks MergeChecks) (MergeResult, error) {
	if err := w.Check(ctx); err != nil {
		return MergeResult{}, err
	}
	target, err := run(ctx, w.Path, "", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return MergeResult{}, err
	}
	base, err := run(ctx, w.Root, "", "rev-parse", "--verify", baseRef(w.Repo))
	if err != nil {
		return MergeResult{}, err
	}
	baseDir, cleanup, err := g.mergeCheckout(ctx, w.Repo)
	if err != nil {
		return MergeResult{}, err
	}
	defer cleanup()
	if err := cleanCheckout(ctx, baseDir); err != nil {
		return MergeResult{}, err
	}
	if checks.VerifyTask != nil {
		if err := checks.VerifyTask(); err != nil {
			return MergeResult{}, err
		}
	}
	for _, check := range []struct {
		dir, ref string
		want     []byte
	}{{w.Path, "HEAD", target}, {baseDir, "HEAD", base}} {
		current, err := run(ctx, check.dir, "", "rev-parse", "--verify", check.ref)
		if err != nil || !bytes.Equal(check.want, current) {
			return MergeResult{}, errors.New("task or base HEAD moved during review; retry merge")
		}
	}
	dirty, err := run(ctx, w.Path, "", append([]string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}, exclusions(w.ExcludedPaths())...)...)
	if err != nil {
		return MergeResult{}, err
	}
	if len(dirty) > 0 {
		return MergeResult{}, errors.New("task worktree changed during review; retry merge")
	}
	if err := ctx.Err(); err != nil {
		return MergeResult{}, err
	}
	// Prepare and verify an exact merge commit without changing the base ref.
	mutation, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "cc-gateway-candidate-")
	if err != nil {
		return MergeResult{}, err
	}
	if _, err := run(mutation, w.Root, "", "worktree", "add", "--detach", "--", dir, line(base)); err != nil {
		_ = os.Remove(dir)
		return MergeResult{}, err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		_, _ = run(cleanup, w.Root, "", "worktree", "remove", "--force", "--", dir)
	}()
	if message == "" {
		message = "Merge cc-gateway task " + w.ID
	}
	if _, err := runWithIdentity(mutation, dir, "merge", "--no-ff", "--no-commit", "--no-overwrite-ignore", "--", line(target)); err != nil {
		rollback, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		conflicts, _ := run(rollback, dir, "", "diff", "--name-only", "--diff-filter=U", "-z", "--")
		_, inProgress := run(rollback, dir, "", "rev-parse", "--verify", "MERGE_HEAD")
		if inProgress != nil {
			return MergeResult{}, err
		}
		summary, _, _ := patch(rollback, dir, "", 6000, "diff", "--cc", "--no-ext-diff", "--no-textconv", "--")
		if len(conflicts) == 0 {
			return MergeResult{}, err
		}
		return MergeResult{Status: "conflict", ConflictingFiles: fields(conflicts), ConflictSummary: summary}, nil
	}
	var preparedHash string
	var probeChanged bool
	if checks.PrepareProbe != nil {
		staged, err := run(mutation, dir, "", "write-tree")
		if err != nil {
			return MergeResult{}, err
		}
		before := line(staged)
		preparedHash, err = checks.PrepareProbe(ctx, MergedTree{Dir: dir, Hash: before})
		if err != nil {
			return MergeResult{}, err
		}
		probeChanged = preparedHash != before
		if probeChanged {
			if _, err := run(mutation, dir, "", "add", "-A", "--", topology.ActiveProbePath(dir)); err != nil {
				return MergeResult{}, err
			}
		}
	}
	// Git reports already-integrated branches as a successful no-op.
	if _, err := run(mutation, dir, "", "rev-parse", "--verify", "MERGE_HEAD"); err == nil || probeChanged {
		if _, err := runWithIdentity(mutation, dir, "commit", "--no-edit", "-m", message); err != nil {
			return MergeResult{}, err
		}
	} else if _, err := run(mutation, dir, "", "merge-base", "--is-ancestor", line(target), "HEAD"); err != nil {
		return MergeResult{}, err
	}
	head, err := run(mutation, dir, "", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return MergeResult{}, err
	}
	tree, err := g.HeadTree(mutation, dir)
	if err != nil {
		return MergeResult{}, err
	}
	if checks.PrepareProbe != nil && tree != preparedHash {
		return MergeResult{}, errors.New("committed merge tree differs from the prepared tree")
	}
	if checks.VerifyCandidate != nil {
		candidate := Workspace{Repo: w.Repo, Path: dir}
		for _, name := range w.LinkedPaths {
			if err := link(candidate, name); err != nil {
				return MergeResult{}, err
			}
			candidate.LinkedPaths = append(candidate.LinkedPaths, name)
		}
		if err := checks.VerifyCandidate(ctx, MergedTree{Dir: dir, Hash: tree}); err != nil {
			return MergeResult{}, err
		}
	}
	files, total, err := mergedFiles(ctx, w.Root, line(base), line(head))
	if err != nil {
		return MergeResult{}, err
	}
	if err := cleanCheckout(ctx, baseDir); err != nil {
		return MergeResult{}, err
	}
	current, err := run(ctx, baseDir, "", "rev-parse", "--verify", "HEAD")
	if err != nil || !bytes.Equal(current, base) {
		return MergeResult{}, errors.New("base HEAD moved during verification; retry merge")
	}
	ref, err := run(ctx, baseDir, "", "symbolic-ref", "--quiet", "HEAD")
	if err != nil || line(ref) != baseRef(w.Repo) {
		return MergeResult{}, errors.New("base checkout switched branches during verification; retry merge")
	}
	if err := ctx.Err(); err != nil {
		return MergeResult{}, err
	}
	publish, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer stop()
	if _, err := run(publish, baseDir, "", "merge", "--ff-only", "--no-overwrite-ignore", "--", line(head)); err != nil {
		return MergeResult{}, err
	}
	return MergeResult{Status: "merged", Commit: line(head), Files: files, FilesTotal: total}, nil
}

func (g *Git) ChangedPaths(ctx context.Context, repo Repo, from, to string) ([]string, error) {
	raw, err := run(ctx, repo.Root, "", "diff", "--name-only", "--no-renames", "-z", from, to, "--")
	return fields(raw), err
}

const mergeFileLimit = 50

func mergedFiles(ctx context.Context, dir, from, to string) ([]MergedFile, int, error) {
	diff := func(option string) ([]string, error) {
		raw, err := run(ctx, dir, "", "diff", "--no-ext-diff", "--no-textconv", "--find-renames=50%", option, "-z", from, to, "--")
		return fields(raw), err
	}
	status, err := diff("--name-status")
	if err != nil {
		return nil, 0, err
	}
	numstat, err := diff("--numstat")
	if err != nil {
		return nil, 0, err
	}
	files := make([]MergedFile, 0, min(len(status)/2, mergeFileLimit))
	total := 0
	for len(status) > 0 && len(numstat) > 0 {
		parts := strings.SplitN(numstat[0], "\t", 3)
		if len(parts) != 3 || len(status) < 2 || status[0] == "" {
			return nil, 0, errors.New("invalid Git merge statistics")
		}
		kind, path := status[0][:1], status[1]
		status, numstat = status[2:], numstat[1:]
		if parts[2] == "" {
			if len(status) < 1 || len(numstat) < 2 || path != numstat[0] {
				return nil, 0, errors.New("invalid Git merge rename statistics")
			}
			path, parts[2] = status[0], numstat[1]
			status, numstat = status[1:], numstat[2:]
		}
		if path != parts[2] {
			return nil, 0, errors.New("Git merge statistics disagree on changed paths")
		}
		if len(files) < mergeFileLimit {
			add, _ := strconv.Atoi(parts[0])
			del, _ := strconv.Atoi(parts[1])
			files = append(files, MergedFile{Path: path, Status: kind, Added: add, Deleted: del})
		}
		total++
	}
	if len(status) != 0 || len(numstat) != 0 {
		return nil, 0, errors.New("Git merge statistics disagree on file count")
	}
	return files, total, nil
}

func cleanCheckout(ctx context.Context, dir string) error {
	dirty, err := run(ctx, dir, "", "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return err
	}
	if len(dirty) > 0 {
		return errors.New("base branch checkout must be clean before merging")
	}
	for _, marker := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"} {
		data, err := run(ctx, dir, "", "rev-parse", "--path-format=absolute", "--git-path", marker)
		if err != nil {
			return err
		}
		if _, err := os.Stat(line(data)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("base checkout has a Git operation in progress")
		}
	}
	return nil
}

func (g *Git) mergeCheckout(ctx context.Context, repo Repo) (string, func(), error) {
	data, err := run(ctx, repo.Root, "", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", nil, err
	}
	var dir string
	for _, entry := range fields(data) {
		if p, ok := strings.CutPrefix(entry, "worktree "); ok {
			dir = p
		}
		if entry == "branch "+baseRef(repo) {
			return filepath.Clean(dir), func() {}, nil
		}
	}
	dir, err = os.MkdirTemp("", "cc-gateway-merge-")
	if err != nil {
		return "", nil, err
	}
	if _, err := run(ctx, repo.Root, "", "worktree", "add", "--", dir, repo.BaseBranch); err != nil {
		_ = os.Remove(dir)
		return "", nil, err
	}
	return dir, func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, _ = run(clean, repo.Root, "", "worktree", "remove", "--", dir)
	}, nil
}

func (g *Git) Cleanup(ctx context.Context, w Workspace, force bool) error {
	if !taskID.MatchString(w.ID) || w.Branch != "cc-task/"+w.ID ||
		filepath.Base(w.Path) != "checkout" || !strings.HasPrefix(filepath.Base(filepath.Dir(w.Path)), "cc-gateway-"+w.ID+"-") {
		return errors.New("invalid managed worktree identity")
	}
	if !force {
		branch := "refs/heads/" + w.Branch
		if _, exists := run(ctx, w.Root, "", "show-ref", "--verify", "--", branch); exists == nil {
			if _, err := run(ctx, w.Root, "", "merge-base", "--is-ancestor", branch, baseRef(w.Repo)); err != nil {
				return errors.New("task branch contains unmerged commits; use force to discard them")
			}
		}
	}
	list, err := run(ctx, w.Root, "", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	for _, field := range fields(list) {
		name, ok := strings.CutPrefix(field, "worktree ")
		if !ok || !samePath(name, w.Path) {
			continue
		}
		args := []string{"worktree", "remove"}
		// Shared links were injected by the gateway. Git considers these
		// untracked, so inspect all other content before force-removing.
		if !force {
			dirty, err := run(ctx, w.Path, "", append([]string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching"}, exclusions(w.ExcludedPaths())...)...)
			if err != nil {
				return err
			}
			if len(dirty) > 0 {
				return errors.New("worktree has local files or edits; use force to discard them")
			}
		}
		if force || len(w.ExcludedPaths()) > 0 {
			args = append(args, "--force")
		}
		if _, err := run(ctx, w.Root, "", append(args, "--", w.Path)...); err != nil {
			return err
		}
		break
	}
	_, err = run(ctx, w.Root, "", "show-ref", "--verify", "--", "refs/heads/"+w.Branch)
	if err == nil {
		_, err = run(ctx, w.Root, "", "branch", "-D", "--", w.Branch)
	} else {
		var exit *exec.ExitError
		if errors.As(err, &exit) && (exit.ExitCode() == 1 || exit.ExitCode() == 128) {
			err = nil
		}
	}
	if err == nil {
		_ = os.Remove(filepath.Dir(w.Path))
	}
	return err
}

var _ Engine = (*Git)(nil)
