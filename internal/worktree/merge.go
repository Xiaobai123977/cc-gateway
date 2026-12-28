package worktree

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"cc-gateway/internal/textutil"
	"cc-gateway/internal/topology"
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

// WorktreeTree returns the current HEAD commit and tree hash of a task worktree.
func (g *Git) WorktreeTree(ctx context.Context, w Workspace) (commit, tree string, err error) {
	return w.head(ctx, true)
}

// CommitSnapshot records the task checkout before publishing a merge.
func (g *Git) CommitSnapshot(ctx context.Context, w Workspace, message string) error {
	if err := w.Check(ctx); err != nil {
		return err
	}
	if err := stageSnapshot(ctx, w.Path, ""); err != nil {
		return err
	}
	staged, err := run(ctx, w.Path, "", "diff", "--cached", "--name-only", "-z", "--")
	if err != nil || len(staged) == 0 {
		return err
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

var ErrMergeChanged = errors.New("base branch or task tree changed during merge; retry merge")

type MergeCandidate struct {
	MergedTree
	base, target, taskTree string
}

// PrepareMerge builds a merge commit purely in the Git object database using
// `git merge-tree --write-tree` with zero disk checkout.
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
		mergedHash, conflict, err := g.mergeTree(ctx, w.Root, ancestor, base, target)
		if err != nil || conflict != nil {
			return MergeCandidate{}, conflict, err
		}
		data, err := runWithIdentity(ctx, w.Root, "commit-tree", mergedHash, "-p", base, "-p", target, "-m", message)
		if err != nil {
			return MergeCandidate{}, nil, err
		}
		c.MergedTree = MergedTree{Hash: mergedHash, Commit: line(data)}
	}
	return c, nil, nil
}

// mergeTree runs `git merge-tree --write-tree --name-only -z <base> <target>`
// in the object database without creating any temporary worktree.
func (g *Git) mergeTree(ctx context.Context, root, ancestor, base, target string) (string, *MergeResult, error) {
	cmd := command(ctx, root, "", "merge-tree", "--write-tree", "--name-only", "-z", base, target)
	var stderr capped
	stderr.limit = 2000
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		first, _, _ := bytes.Cut(out, []byte{0})
		treeHash := strings.TrimSpace(string(first))
		if !isHexOID(treeHash) {
			return "", nil, fmt.Errorf("unexpected git merge-tree output: %q", treeHash)
		}
		return treeHash, nil, nil
	}
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return "", nil, fmt.Errorf("git merge-tree: %w: %s", err, strings.TrimSpace(stderr.data.String()))
	}
	conflicting, summary := parseMergeTreeConflict(out)
	if len(conflicting) == 1 && conflicting[0] == topology.DirProbeJSONFile {
		first, _, _ := bytes.Cut(out, []byte{0})
		if partialTree := strings.TrimSpace(string(first)); isHexOID(partialTree) {
			if resolved, ok := g.resolveProbeConflict(ctx, root, ancestor, base, target, partialTree); ok {
				return resolved, nil, nil
			}
		}
	}
	if len(conflicting) == 0 && summary == "" {
		return "", nil, fmt.Errorf("git merge-tree failed without conflict details: %s", strings.TrimSpace(stderr.data.String()))
	}
	return "", &MergeResult{
		Status:           "conflict",
		ConflictingFiles: conflicting,
		ConflictSummary:  summary,
	}, nil
}

func isHexOID(s string) bool {
	return len(s) == 40 && strings.Trim(s, "0123456789abcdef") == ""
}

func (g *Git) resolveProbeConflict(ctx context.Context, root, ancestor, base, target, partialTree string) (string, bool) {
	readProbe := func(commit string) (topology.ProbeDocument, bool) {
		if commit == "" {
			return topology.ProbeDocument{}, true
		}
		spec := commit + ":" + topology.DirProbeJSONFile
		if _, err := run(ctx, root, "", "cat-file", "-e", spec); err != nil {
			return topology.ProbeDocument{}, true
		}
		data, err := run(ctx, root, "", "cat-file", "-p", spec)
		if err != nil {
			return topology.ProbeDocument{}, false
		}
		doc, err := topology.DecodeProbeDocumentStrict(data)
		return doc, err == nil
	}
	baseDoc, ok1 := readProbe(ancestor)
	oursDoc, ok2 := readProbe(base)
	theirsDoc, ok3 := readProbe(target)
	if !ok1 || !ok2 || !ok3 {
		return "", false
	}
	merged, ok := topology.MergeProbeDocuments(baseDoc, oursDoc, theirsDoc)
	if !ok {
		return "", false
	}
	encoded, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return "", false
	}
	encoded = append(encoded, '\n')
	blobOut, err := runWithInput(ctx, root, "", bytes.NewReader(encoded), "hash-object", "-w", "--stdin")
	blobHash := line(blobOut)
	if err != nil || !isHexOID(blobHash) {
		return "", false
	}
	dirTree, err := run(ctx, root, "", "rev-parse", partialTree+":"+topology.Dir)
	if err != nil || !isHexOID(line(dirTree)) {
		return "", false
	}
	newDirTree, err := replaceTreeEntry(ctx, root, line(dirTree), "probe.json", "100644 blob "+blobHash+"\tprobe.json")
	if err != nil {
		return "", false
	}
	newRootTree, err := replaceTreeEntry(ctx, root, partialTree, topology.Dir, "040000 tree "+newDirTree+"\t"+topology.Dir)
	if err != nil {
		return "", false
	}
	return newRootTree, true
}

func replaceTreeEntry(ctx context.Context, root, treeHash, name, replacement string) (string, error) {
	data, err := run(ctx, root, "", "ls-tree", "-z", treeHash)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	replaced := false
	for _, entry := range bytes.Split(data, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		if _, entryName, ok := bytes.Cut(entry, []byte{'\t'}); ok && string(entryName) == name {
			buf.WriteString(replacement)
			buf.WriteByte(0)
			replaced = true
			continue
		}
		buf.Write(entry)
		buf.WriteByte(0)
	}
	if !replaced {
		buf.WriteString(replacement)
		buf.WriteByte(0)
	}
	outBytes, err := runWithInput(ctx, root, "", bytes.NewReader(buf.Bytes()), "mktree", "-z")
	out := line(outBytes)
	if err != nil || !isHexOID(out) {
		return "", fmt.Errorf("git mktree failed: %w", err)
	}
	return out, nil
}

func parseMergeTreeConflict(data []byte) ([]string, string) {
	parts := strings.Split(string(data), "\x00")
	if len(parts) < 2 {
		return nil, ""
	}
	// Format of `git merge-tree --write-tree --name-only -z`:
	//   [0]: tree OID
	//   [1..sep-1]: conflicting file paths
	//   [sep]: "" (empty record separating file list from informational messages)
	//   [sep+1..]: repeated (<numPaths>, <path1>..<pathN>, <conflictType>, <message>)
	var files []string
	sep := 1
	for sep < len(parts) && parts[sep] != "" {
		files = append(files, parts[sep])
		sep++
	}
	slices.Sort(files)
	files = slices.Compact(files)

	var messages []string
	for i := sep + 1; i < len(parts); {
		if parts[i] == "" {
			break
		}
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			break
		}
		msgIdx := i + 1 + n + 1
		if msgIdx >= len(parts) {
			break
		}
		if msg := strings.TrimSpace(parts[msgIdx]); msg != "" {
			messages = append(messages, msg)
		}
		i = msgIdx + 1
	}
	summary := textutil.Clip(strings.Join(messages, "\n"), 6000)
	return files, summary
}

func (g *Git) PublishMerge(ctx context.Context, w Workspace, c MergeCandidate) (MergeResult, error) {
	files, total := mergedFiles(ctx, w.Root, c.base, c.Commit)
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
	dirty, err := run(ctx, w.Path, "", "status", "--porcelain=v1", "-z", "--untracked-files=all")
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

const mergeFileLimit = 50

func mergedFiles(ctx context.Context, dir, from, to string) ([]MergedFile, int) {
	raw, err := run(ctx, dir, "", "diff", "--no-ext-diff", "--no-textconv", "--find-renames=50%", "--numstat", "-z", from, to, "--")
	if err != nil {
		return nil, 0
	}
	records := fields(raw)
	files := make([]MergedFile, 0, min(len(records), mergeFileLimit))
	total := 0
	for len(records) > 0 {
		parts := strings.SplitN(records[0], "\t", 3)
		records = records[1:]
		if len(parts) != 3 {
			continue
		}
		path, status := parts[2], ""
		if path == "" {
			if len(records) < 2 {
				break
			}
			path, status = records[1], "R"
			records = records[2:]
		}
		if len(files) < mergeFileLimit {
			add, _ := strconv.Atoi(parts[0])
			del, _ := strconv.Atoi(parts[1])
			files = append(files, MergedFile{Path: path, Status: status, Added: add, Deleted: del})
		}
		total++
	}
	return files, total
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
