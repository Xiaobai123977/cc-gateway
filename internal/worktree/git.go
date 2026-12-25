package worktree

import (
	"bufio"
	"bytes"
	"cc-gateway/internal/subprocess"
	"cc-gateway/internal/topology"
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
)

type Git struct {
	locks sync.Map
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
	if common == "" {
		return Repo{}, errors.New("repository has no Git directory")
	}
	main := root
	if !samePath(common, filepath.Join(root, ".git")) {
		main, err = g.MainRoot(ctx, root)
	} else {
		main, err = filepath.EvalSymlinks(filepath.Clean(root))
	}
	if err != nil {
		return Repo{}, err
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

// MainRoot resolves the primary checkout even when its HEAD is detached.
func (g *Git) MainRoot(ctx context.Context, dir string) (string, error) {
	list, err := run(ctx, dir, "", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", err
	}
	entries := fields(list)
	if len(entries) < 2 || entries[1] == "bare" {
		return "", errors.New("cannot resolve main worktree")
	}
	root, ok := strings.CutPrefix(entries[0], "worktree ")
	if !ok || root == "" {
		return "", errors.New("cannot resolve main worktree")
	}
	return filepath.EvalSymlinks(filepath.Clean(root))
}

func (g *Git) ResolveCommit(ctx context.Context, repo Repo, ref string) (string, error) {
	data, err := run(ctx, repo.Root, "", "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return line(data), err
}

type TopologyFiles struct {
	files map[string][]byte
	list  []string
}

func (s TopologyFiles) ReadFile(name string) ([]byte, error) {
	if data, ok := s.files[name]; ok {
		return data, nil
	}
	return nil, os.ErrNotExist
}

func (s TopologyFiles) ListDir(prefix string) ([]string, error) {
	if prefix != topology.Dir || len(s.list) == 0 {
		return nil, os.ErrNotExist
	}
	return slices.Clone(s.list), nil
}

type topologyBlob struct{ name, oid string }

// ReadTopology lists tracked topology paths and reads the required blobs by ID.
func (g *Git) ReadTopology(ctx context.Context, repo Repo, commit string) (TopologyFiles, error) {
	raw, err := run(ctx, repo.Root, "", "--no-replace-objects", "--literal-pathspecs", "ls-tree", "-r", "-z", commit, "--",
		topology.Dir)
	if err != nil {
		return TopologyFiles{}, err
	}
	out := TopologyFiles{files: make(map[string][]byte)}
	var blobs []topologyBlob
	shards := 0
	for _, entry := range fields(raw) {
		meta, name, ok := strings.Cut(entry, "\t")
		modeType, oid, hasOID := strings.Cut(meta, " blob ")
		inDir := strings.HasPrefix(name, topology.Dir+"/")
		if !ok || !topology.ValidateRelative(name) {
			return TopologyFiles{}, fmt.Errorf("invalid topology tree entry %q", name)
		}
		regular := hasOID && (modeType == "100644" || modeType == "100755")
		if !regular || !inDir {
			return TopologyFiles{}, fmt.Errorf("%s: topology must contain only regular tracked files", name)
		}
		out.list = append(out.list, name)
		if !topology.IsFile(name) {
			if strings.HasPrefix(name, topology.LeavesDir+"/") || name == topology.LeavesDir {
				return TopologyFiles{}, fmt.Errorf("unrecognized topology shard %s", name)
			}
			continue
		}
		if topology.IsShardFile(name) {
			shards++
		}
		blobs = append(blobs, topologyBlob{name, oid})
	}
	if shards > topology.MaxShards {
		return TopologyFiles{}, fmt.Errorf("topology exceeds %d shards", topology.MaxShards)
	}
	if len(blobs) > 0 {
		err = readTopologyBlobs(ctx, repo.Root, blobs, out.files)
	}
	return out, err
}

func readTopologyBlobs(ctx context.Context, root string, blobs []topologyBlob, files map[string][]byte) error {
	var input strings.Builder
	for _, blob := range blobs {
		input.WriteString(blob.oid)
		input.WriteByte('\n')
	}
	cmd := command(ctx, root, "", "--no-replace-objects", "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(input.String())
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	reader := bufio.NewReader(output)
	if err := decodeTopologyBlobs(reader, blobs, files); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return cmd.Wait()
}

func decodeTopologyBlobs(reader *bufio.Reader, blobs []topologyBlob, files map[string][]byte) error {
	total := 0
	for _, blob := range blobs {
		header, err := reader.ReadString('\n')
		parts := strings.Fields(header)
		if err != nil || len(parts) != 3 || parts[0] != blob.oid || parts[1] != "blob" {
			return fmt.Errorf("invalid Git blob header for %s", blob.name)
		}
		size, err := strconv.Atoi(parts[2])
		if err != nil || size < 0 || size > topology.SizeLimit {
			return fmt.Errorf("%s exceeds the %d MiB topology size limit", blob.name, topology.SizeLimit>>20)
		}
		if strings.HasPrefix(blob.name, topology.Dir+"/") {
			total += size
			if total > topology.TotalSizeLimit {
				return fmt.Errorf("directory topology exceeds %d MiB", topology.TotalSizeLimit>>20)
			}
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(reader, data); err != nil {
			return fmt.Errorf("read %s: %w", blob.name, err)
		}
		if end, err := reader.ReadByte(); err != nil || end != '\n' {
			return fmt.Errorf("invalid Git blob terminator for %s", blob.name)
		}
		files[blob.name] = data
	}
	return nil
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

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (g *Git) CheckoutRoot(ctx context.Context, dir string) (string, error) {
	data, err := run(ctx, dir, "", "rev-parse", "--show-toplevel")
	return filepath.Clean(line(data)), err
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

func (g *Git) Cleanup(ctx context.Context, w Workspace, force bool) error {
	parent := filepath.Dir(w.Path)
	if !taskID.MatchString(w.ID) || w.Branch != "cc-task/"+w.ID ||
		!filepath.IsAbs(w.Path) || filepath.Clean(w.Path) != w.Path || filepath.Base(w.Path) != "checkout" ||
		!strings.HasPrefix(filepath.Base(parent), "cc-gateway-"+w.ID+"-") {
		return errors.New("invalid managed worktree identity")
	}
	parentExists, err := managedDirectory(parent)
	if err != nil {
		return err
	}
	if parentExists {
		resolved, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return err
		}
		if !samePath(resolved, parent) {
			return fmt.Errorf("managed worktree parent resolves through a link: %q", parent)
		}
	}
	checkoutExists, err := managedDirectory(w.Path)
	if err != nil {
		return err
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
		forceRemove := force
		if !force && checkoutExists {
			forceRemove, err = checkCleanupStatus(ctx, w)
			if err != nil {
				return err
			}
		}
		args := []string{"worktree", "remove"}
		if forceRemove {
			args = append(args, "--force")
		}
		if _, err := run(ctx, w.Root, "", append(args, "--", w.Path)...); err != nil {
			return err
		}
		// Git for Windows can unregister a checkout while leaving a junction
		// behind. Remove only the residue of this registered checkout.
		if checkoutExists {
			if err := removeCheckoutResidue(parent, w.Path); err != nil {
				return err
			}
		}
		checkoutExists = false
		break
	}
	if checkoutExists {
		return errors.New("managed worktree checkout exists without a matching Git registration")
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
	if err != nil {
		return err
	}
	// Removing the checkout also removes RunDir when it is a subdirectory.
	// Reclaim only the empty parent created by Create.
	if err := os.Remove(parent); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove managed worktree parent: %w", err)
	}
	return nil
}

func managedDirectory(name string) (bool, error) {
	info, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode().Type() != os.ModeDir {
		return false, fmt.Errorf("managed worktree path must be a regular directory: %q", name)
	}
	return true, nil
}

func removeCheckoutResidue(parent, checkout string) error {
	exists, err := managedDirectory(checkout)
	if err != nil || !exists {
		return err
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(filepath.Base(checkout)); err != nil {
		return fmt.Errorf("remove managed worktree checkout residue: %w", err)
	}
	return nil
}

func checkCleanupStatus(ctx context.Context, w Workspace) (bool, error) {
	if err := w.Check(ctx); err != nil {
		return false, err
	}
	// Git normally drops ignored build outputs during cleanup. Keep local
	// agent configuration unless the caller explicitly discards the checkout.
	for _, configDir := range []string{".claude", ".minimax", ".codex", ".gemini"} {
		config, err := os.Lstat(filepath.Join(w.Path, configDir))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if err == nil && !w.hasSharedLink(configDir) {
			if config.Mode()&os.ModeSymlink != 0 {
				return false, fmt.Errorf("worktree %s is a link; use force to discard it", configDir)
			}
			pathspec := configDir
			if runtime.GOOS == "windows" {
				pathspec = ":(icase,literal)" + pathspec
			}
			ignored, err := run(ctx, w.Path, "", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--", pathspec)
			if err != nil {
				return false, err
			}
			for _, name := range fields(ignored) {
				if !w.hasSharedLink(name) {
					return false, fmt.Errorf("worktree has local configuration %q; use force to discard it", name)
				}
			}
		}
	}
	status, err := run(ctx, w.Path, "", "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return false, err
	}
	forceRemove := false
	for _, entry := range fields(status) {
		name, untracked := strings.CutPrefix(entry, "?? ")
		if !untracked || !w.hasSharedLink(name) {
			return false, errors.New("worktree has local files or edits; use force to discard them")
		}
		// Git requires --force to remove these untracked gateway files.
		forceRemove = true
	}
	return forceRemove, nil
}

func (w Workspace) hasSharedLink(name string) bool {
	if !slices.ContainsFunc(w.LinkedPaths, func(link string) bool { return samePath(link, name) }) {
		return false
	}
	info, err := os.Lstat(filepath.Join(w.Path, name))
	return err == nil && info.Mode().Type() == os.ModeSymlink
}
