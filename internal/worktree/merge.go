package worktree

import (
	"context"
	"errors"
	"fmt"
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

// Merge expects the caller to hold the repository lock through commit, gate and merge.
func (g *Git) Merge(ctx context.Context, w Workspace, message string, checks MergeChecks) (MergeResult, error) {
	target, tree, err := w.head(ctx, true)
	if err != nil {
		return MergeResult{}, err
	}
	if checks.TreeHash != "" && tree != checks.TreeHash {
		return MergeResult{}, errors.New("task HEAD changed after verification; retry merge")
	}
	baseData, err := run(ctx, w.Root, "", "rev-parse", "--verify", baseRef(w.Repo))
	if err != nil {
		return MergeResult{}, err
	}
	base := line(baseData)
	if checks.BaseHead != "" && base != checks.BaseHead {
		return MergeResult{}, errors.New("base branch changed during review; retry merge")
	}
	baseDir, err := mergeCheckout(ctx, w.Repo)
	if err != nil {
		return MergeResult{}, err
	}
	if baseDir != "" {
		if err := cleanCheckout(ctx, baseDir); err != nil {
			return MergeResult{}, err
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
	if message == "" {
		message = "Merge cc-gateway task " + w.ID
	}
	ancestor := base
	if base != target {
		data, err := run(ctx, w.Root, "", "merge-base", base, target)
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
			return MergeResult{}, err
		}
		ancestor = line(data)
	}
	head := base
	switch {
	case base != target && ancestor == base:
		if checks.VerifyCandidate != nil {
			if err := checks.VerifyCandidate(ctx, MergedTree{Dir: w.Path, Hash: tree, Commit: target}); err != nil {
				return MergeResult{}, err
			}
		}
		data, err := runWithIdentity(ctx, w.Root, "commit-tree", tree, "-p", base, "-p", target, "-m", message)
		if err != nil {
			return MergeResult{}, err
		}
		head = line(data)
	case ancestor == target:
		if checks.VerifyCandidate != nil {
			data, err := run(ctx, w.Root, "", "rev-parse", "--verify", base+"^{tree}")
			if err != nil {
				return MergeResult{}, err
			}
			candidate := MergedTree{Dir: baseDir, Hash: line(data), Commit: base}
			if err := checks.VerifyCandidate(ctx, candidate); err != nil {
				return MergeResult{}, err
			}
		}
	default:
		candidate, err := mergeCandidate(ctx, w, base, target, message, checks.VerifyCandidate)
		if err != nil || candidate.Status == "conflict" {
			return candidate, err
		}
		head = candidate.Commit
	}
	files, total, err := mergedFiles(ctx, w.Root, base, head)
	if err != nil {
		return MergeResult{}, err
	}
	currentTarget, _, err := w.head(ctx, true)
	if err != nil || currentTarget != target {
		return MergeResult{}, errors.New("task HEAD moved during verification; retry merge")
	}
	if baseDir != "" {
		if err := cleanCheckout(ctx, baseDir); err != nil {
			return MergeResult{}, err
		}
		current, err := run(ctx, baseDir, "", "rev-parse", "HEAD", "--symbolic-full-name", "HEAD")
		if err != nil || strings.ReplaceAll(line(current), "\r\n", "\n") != base+"\n"+baseRef(w.Repo) {
			return MergeResult{}, errors.New("base HEAD or branch moved during verification; retry merge")
		}
	} else {
		dir, err := mergeCheckout(ctx, w.Repo)
		if err != nil {
			return MergeResult{}, err
		}
		if dir != "" {
			return MergeResult{}, errors.New("base branch was checked out during verification; retry merge")
		}
	}
	if err := ctx.Err(); err != nil {
		return MergeResult{}, err
	}
	if baseDir == "" {
		if _, err := run(ctx, w.Root, "", "update-ref", "-m", "merge cc-gateway task "+w.ID, baseRef(w.Repo), head, base); err != nil {
			return MergeResult{}, err
		}
	} else if head != base {
		publish, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer stop()
		if _, err := run(publish, baseDir, "", "merge", "--ff-only", "--no-overwrite-ignore", "--", head); err != nil {
			return MergeResult{}, err
		}
	}
	return MergeResult{Status: "merged", Commit: head, Files: files, FilesTotal: total}, nil
}

func mergeCandidate(ctx context.Context, w Workspace, base, target, message string, verify func(context.Context, MergedTree) error) (MergeResult, error) {
	mutation, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "cc-gateway-candidate-")
	if err != nil {
		return MergeResult{}, err
	}
	if _, err := run(mutation, w.Root, "", "worktree", "add", "--detach", "--", dir, base); err != nil {
		_ = os.Remove(dir)
		return MergeResult{}, err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		_, _ = run(cleanup, w.Root, "", "worktree", "remove", "--force", "--", dir)
	}()
	if _, err := runWithIdentity(mutation, dir, "merge", "--no-ff", "--no-commit", "--no-overwrite-ignore", "--", target); err != nil {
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
	if _, err := runWithIdentity(mutation, dir, "commit", "--no-edit", "-m", message); err != nil {
		return MergeResult{}, err
	}
	data, err := run(mutation, dir, "", "rev-parse", "HEAD", "HEAD^{tree}")
	if err != nil {
		return MergeResult{}, err
	}
	head, tree, ok := strings.Cut(line(data), "\n")
	if !ok {
		return MergeResult{}, errors.New("cannot resolve merge commit and tree")
	}
	head = strings.TrimSuffix(head, "\r")
	if verify != nil {
		if err := verify(ctx, MergedTree{Dir: dir, Hash: tree, Commit: head}); err != nil {
			return MergeResult{}, err
		}
	}
	return MergeResult{Commit: head}, nil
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
