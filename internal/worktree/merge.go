package worktree

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (w Workspace) Check(ctx context.Context) error {
	_, _, err := w.head(ctx, false)
	return err
}

func (w Workspace) head(ctx context.Context, withTree bool) (commit, tree string, err error) {
	args := []string{"rev-parse", "--show-toplevel"}
	if withTree {
		args = append(args, "HEAD", "HEAD^{tree}")
	}
	data, err := run(ctx, w.Path, "", append(args, "--symbolic-full-name", "HEAD")...)
	lines := strings.Split(strings.ReplaceAll(line(data), "\r\n", "\n"), "\n")
	if err != nil || len(lines) != len(args) || lines[len(lines)-1] != "refs/heads/"+w.Branch {
		return "", "", errors.New("task worktree is missing or is on a different branch")
	}
	if !samePath(lines[0], w.Path) {
		return "", "", errors.New("task worktree root changed")
	}
	if withTree {
		return lines[1], lines[2], nil
	}
	return "", "", nil
}

// CommitSnapshot records the task checkout before publishing a merge.
func (g *Git) CommitSnapshot(ctx context.Context, w Workspace, message string) error {
	if err := w.Check(ctx); err != nil {
		return err
	}
	if err := stageSnapshot(ctx, w.Path, "", w.LinkedPaths); err != nil {
		return err
	}
	staged, err := run(ctx, w.Path, "", "diff", "--cached", "--name-only", "-z", "--")
	if err != nil || len(staged) == 0 {
		return err
	}
	for _, name := range fields(staged) {
		for _, link := range w.LinkedPaths {
			if linkedChange(name, link) {
				return fmt.Errorf("linked path %q is staged; unstage it before merging", name)
			}
		}
	}
	if message == "" {
		message = "cc-gateway: task " + w.ID
	}
	_, err = runWithIdentity(ctx, w.Path, "commit", "-m", message)
	return err
}

func runWithIdentity(ctx context.Context, dir string, args ...string) ([]byte, error) {
	configured := make(map[string]string, 2)
	data, err := run(ctx, dir, "", "config", "--null", "--get-regexp", `^user\.(name|email)$`)
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return nil, err
		}
	}
	for _, entry := range fields(data) {
		key, value, _ := strings.Cut(entry, "\n")
		configured[key] = value
	}
	var config []string
	for _, setting := range []string{"user.name=cc-gateway", "user.email=cc-gateway@local"} {
		key, _, _ := strings.Cut(setting, "=")
		if strings.TrimSpace(configured[key]) == "" {
			config = append(config, "-c", setting)
		}
	}
	return run(ctx, dir, "", append(config, args...)...)
}

var ErrMergeChanged = errors.New("base branch or task tree changed during verification; retry merge")

type MergeCandidate struct {
	MergedTree
	base, target, taskTree string
	remove                 func() error
}

// Close reclaims any detached checkout used to verify the candidate.
func (c MergeCandidate) Close() error {
	if c.remove != nil {
		return c.remove()
	}
	return nil
}

// PrepareMerge fixes the input trees before running any verification. A submit
// can use a synthetic task commit, without staging or moving the worker branch.
func (g *Git) PrepareMerge(ctx context.Context, w Workspace, base, taskTree, message string, committed bool) (MergeCandidate, *MergeResult, error) {
	head, tree, err := func() (string, string, error) {
		unlock := g.Lock(w.Repo)
		defer unlock()
		currentBase, err := g.ResolveCommit(ctx, w.Repo, baseRef(w.Repo))
		if err != nil {
			return "", "", err
		}
		if currentBase != base {
			return "", "", ErrMergeChanged
		}
		return w.head(ctx, true)
	}()
	if err != nil {
		return MergeCandidate{}, nil, err
	}
	target := head
	if tree != taskTree {
		if committed {
			return MergeCandidate{}, nil, ErrMergeChanged
		}
		data, err := runWithIdentity(ctx, w.Root, "commit-tree", taskTree, "-p", head, "-m", "cc-gateway task snapshot")
		if err != nil {
			return MergeCandidate{}, nil, err
		}
		target = line(data)
	}
	if message == "" {
		message = "Merge cc-gateway task " + w.ID
	}
	c := MergeCandidate{base: base, target: head, taskTree: taskTree}
	data, err := run(ctx, w.Root, "", "merge-base", base, target)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return MergeCandidate{}, nil, err
	}
	switch ancestor := line(data); {
	case ancestor == target:
		tree, err := run(ctx, w.Root, "", "rev-parse", base+"^{tree}")
		if err != nil {
			return MergeCandidate{}, nil, err
		}
		c.MergedTree = MergedTree{Hash: line(tree), Commit: base}
	case ancestor == base:
		data, err := runWithIdentity(ctx, w.Root, "commit-tree", taskTree, "-p", base, "-p", target, "-m", message)
		if err != nil {
			return MergeCandidate{}, nil, err
		}
		c.MergedTree = MergedTree{Hash: taskTree, Commit: line(data)}
	default:
		var conflict *MergeResult
		c.MergedTree, c.remove, conflict, err = mergeCandidate(ctx, w, base, target, message)
		if err != nil || conflict != nil {
			return MergeCandidate{}, conflict, err
		}
	}
	// When the base advanced, even a fast-forward-shaped candidate must be
	// tested in a fresh checkout of the combined commit.
	if base != w.BaseCommit && c.Dir == "" {
		c.Dir, c.remove, err = candidateCheckout(ctx, w, c.Commit)
		if err != nil {
			return MergeCandidate{}, nil, err
		}
	}
	if c.Dir == "" {
		c.Dir = w.Path
	}
	return c, nil, nil
}

func (g *Git) PublishMerge(ctx context.Context, w Workspace, c MergeCandidate) (MergeResult, error) {
	files, total, err := mergedFiles(ctx, w.Root, c.base, c.Commit)
	if err != nil {
		return MergeResult{}, err
	}
	snapshot, err := g.SnapshotFingerprint(ctx, w.Path, w.LinkedPaths)
	if err != nil {
		return MergeResult{}, err
	}
	if snapshot != c.taskTree {
		return MergeResult{}, ErrMergeChanged
	}
	unlock := g.Lock(w.Repo)
	defer unlock()
	current, err := g.ResolveCommit(ctx, w.Repo, baseRef(w.Repo))
	if err != nil {
		return MergeResult{}, err
	}
	target, tree, err := w.head(ctx, true)
	if err != nil {
		return MergeResult{}, err
	}
	if current != c.base || target != c.target || tree != c.taskTree {
		return MergeResult{}, ErrMergeChanged
	}
	dirty, err := run(ctx, w.Path, "", append([]string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}, exclusions(w.LinkedPaths)...)...)
	if err != nil {
		return MergeResult{}, err
	}
	if len(dirty) != 0 {
		return MergeResult{}, ErrMergeChanged
	}
	baseDir, err := mergeCheckout(ctx, w.Repo)
	if err != nil {
		return MergeResult{}, err
	}
	if baseDir != "" {
		if err := cleanCheckout(ctx, baseDir); err != nil {
			return MergeResult{}, err
		}
		data, err := run(ctx, baseDir, "", "rev-parse", "HEAD", "--symbolic-full-name", "HEAD")
		if err != nil || strings.ReplaceAll(line(data), "\r\n", "\n") != c.base+"\n"+baseRef(w.Repo) {
			return MergeResult{}, ErrMergeChanged
		}
	}
	if err := ctx.Err(); err != nil {
		return MergeResult{}, err
	}
	if c.Commit != c.base {
		if err := publishRef(ctx, w, c, baseDir); err != nil {
			return MergeResult{}, err
		}
	}
	return MergeResult{Status: "merged", Commit: c.Commit, Files: files, FilesTotal: total}, nil
}

// CheckCandidatePaths checks link targets in the combined checkout. Changes
// from either side can alter where a tracked link resolves.
func (g *Git) CheckCandidatePaths(ctx context.Context, candidate MergedTree) ([]string, error) {
	raw, err := run(ctx, candidate.Dir, "", "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	var findings []string
	for _, entry := range fields(raw) {
		meta, path, _ := strings.Cut(entry, "\t")
		if !strings.HasPrefix(meta, "120000 ") {
			continue
		}
		target, err := run(ctx, candidate.Dir, "", "show", ":"+path)
		if err != nil {
			return nil, err
		}
		if !validLinkTarget(candidate.Dir, path, target) {
			findings = append(findings, fmt.Sprintf("symlink %q escapes the combined worktree", path))
		}
	}
	return findings, nil
}

// Hold the ref transaction's CAS locks while synchronizing a checked-out base.
// read-tree uses the same two-tree update that preserves local checkout files
// during a Git fast-forward.
func publishRef(ctx context.Context, w Workspace, c MergeCandidate, baseDir string) error {
	update, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	cmd := command(update, w.Root, "", "update-ref", "-m", "merge cc-gateway task "+w.ID, "--stdin")
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return err
	}
	var stderr capped
	stderr.limit = 1000
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		return err
	}
	reader := bufio.NewReader(out)
	waited := false
	defer func() {
		if !waited {
			_ = in.Close()
			_ = cmd.Wait()
		}
	}()
	prepare := fmt.Sprintf("start\nverify refs/heads/%s %s\nupdate %s %s %s\nprepare\n", w.Branch, c.target, baseRef(w.Repo), c.Commit, c.base)
	if _, err := io.WriteString(in, prepare); err != nil {
		return err
	}
	for _, want := range []string{"start: ok", "prepare: ok"} {
		reply, err := reader.ReadString('\n')
		if err != nil || strings.TrimSpace(reply) != want {
			_ = in.Close()
			gitErr := cmd.Wait()
			waited = true
			return fmt.Errorf("%w: %v %s", ErrMergeChanged, gitErr, stderr.data.String())
		}
	}
	if baseDir != "" {
		if _, err := run(update, baseDir, "", "read-tree", "-m", "-u", c.base, c.Commit); err != nil {
			return err
		}
	}
	_, writeErr := io.WriteString(in, "commit\n")
	_ = in.Close()
	reply, readErr := reader.ReadString('\n')
	gitErr := cmd.Wait()
	waited = true
	if writeErr != nil || readErr != nil || strings.TrimSpace(reply) != "commit: ok" || gitErr != nil {
		if baseDir != "" {
			rollback, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer stop()
			if base, err := run(rollback, baseDir, "", "rev-parse", "HEAD"); err == nil && line(base) == c.base {
				_, err = run(rollback, baseDir, "", "read-tree", "-m", "-u", c.Commit, c.base)
				gitErr = errors.Join(gitErr, err)
			}
		}
		return fmt.Errorf("publish merge ref: %v %s", errors.Join(writeErr, readErr, gitErr), stderr.data.String())
	}
	return nil
}

func candidateCheckout(ctx context.Context, w Workspace, ref string) (string, func() error, error) {
	mutation, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "cc-gateway-candidate-")
	if err != nil {
		return "", nil, err
	}
	if _, err := run(mutation, w.Root, "", "worktree", "add", "--detach", "--", dir, ref); err != nil {
		_ = os.Remove(dir)
		return "", nil, err
	}
	remove := func() error {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		_, err := run(cleanup, w.Root, "", "worktree", "remove", "--force", "--", dir)
		return err
	}
	for _, name := range w.LinkedPaths {
		linked := w
		linked.Path, linked.LinkedPaths = dir, nil
		if err := link(linked, name); err != nil {
			return "", nil, errors.Join(err, remove())
		}
	}
	return dir, remove, nil
}

func mergeCandidate(ctx context.Context, w Workspace, base, target, message string) (MergedTree, func() error, *MergeResult, error) {
	dir, remove, err := candidateCheckout(ctx, w, base)
	if err != nil {
		return MergedTree{}, nil, nil, err
	}
	if _, err := runWithIdentity(ctx, dir, "merge", "--no-ff", "--no-commit", "--no-overwrite-ignore", "--", target); err != nil {
		conflicts, _ := run(ctx, dir, "", "diff", "--name-only", "--diff-filter=U", "-z", "--")
		summary, _, _ := patch(ctx, dir, "", 6000, "diff", "--cc", "--no-ext-diff", "--no-textconv", "--")
		cleanupErr := remove()
		if len(conflicts) == 0 || cleanupErr != nil {
			return MergedTree{}, nil, nil, errors.Join(err, cleanupErr)
		}
		return MergedTree{}, nil, &MergeResult{Status: "conflict", ConflictingFiles: fields(conflicts), ConflictSummary: summary}, nil
	}
	if _, err := runWithIdentity(ctx, dir, "commit", "--no-edit", "-m", message); err != nil {
		return MergedTree{}, nil, nil, errors.Join(err, remove())
	}
	data, err := run(ctx, dir, "", "rev-parse", "HEAD", "HEAD^{tree}")
	if err != nil {
		return MergedTree{}, nil, nil, errors.Join(err, remove())
	}
	head, tree, ok := strings.Cut(line(data), "\n")
	if !ok {
		return MergedTree{}, nil, nil, errors.Join(errors.New("cannot resolve merge commit and tree"), remove())
	}
	return MergedTree{Dir: dir, Hash: tree, Commit: strings.TrimSuffix(head, "\r")}, remove, nil, nil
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
	gitDir, err := run(ctx, dir, "", "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return err
	}
	for _, marker := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"} {
		if _, err := os.Stat(filepath.Join(line(gitDir), marker)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("base checkout has a Git operation in progress")
		}
	}
	return nil
}

func mergeCheckout(ctx context.Context, repo Repo) (string, error) {
	data, err := run(ctx, repo.Root, "", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", err
	}
	var dir string
	for _, entry := range fields(data) {
		if p, ok := strings.CutPrefix(entry, "worktree "); ok {
			dir = p
		}
		if entry == "branch "+baseRef(repo) {
			return filepath.Clean(dir), nil
		}
	}
	return "", nil
}
