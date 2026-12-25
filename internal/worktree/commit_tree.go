package worktree

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"

	"cc-gateway/internal/topology"
)

// CommitTree reads an immutable tree through one listing and one lazy batch
// process. It is owned by a single scan and must be closed.
type CommitTree struct {
	ctx     context.Context
	root    string
	files   map[string]commitEntry
	names   []string
	batch   *exec.Cmd
	request io.WriteCloser
	reader  *bufio.Reader
}

type commitEntry struct {
	name, oid string
	size      int64
	mode      fs.FileMode
}

func (e commitEntry) Name() string       { return path.Base(e.name) }
func (e commitEntry) Size() int64        { return e.size }
func (e commitEntry) Mode() fs.FileMode  { return e.mode }
func (e commitEntry) ModTime() time.Time { return time.Time{} }
func (e commitEntry) IsDir() bool        { return false }
func (e commitEntry) Sys() any           { return nil }

func (g *Git) OpenCommitTree(ctx context.Context, repo Repo, oid string) (*CommitTree, error) {
	if len(oid) != 40 || strings.Trim(oid, "0123456789abcdef") != "" {
		return nil, errors.New("commit tree requires a full commit object ID")
	}
	data, err := run(ctx, repo.Root, "", "ls-tree", "-r", "-l", "-z", oid, "--")
	if err != nil {
		return nil, err
	}
	tree := &CommitTree{ctx: ctx, root: repo.Root, files: make(map[string]commitEntry)}
	for _, record := range fields(data) {
		metadata, name, ok := strings.Cut(record, "\t")
		parts := strings.Fields(metadata)
		if !ok || len(parts) != 4 {
			return nil, errors.New("invalid commit tree listing")
		}
		entry := commitEntry{name: name, oid: parts[2]}
		switch parts[0] {
		case "100644":
			entry.mode = 0o644
		case "100755":
			entry.mode = 0o755
		case "120000":
			entry.mode = fs.ModeSymlink
		default:
			entry.mode = fs.ModeIrregular
		}
		if entry.mode.IsRegular() {
			entry.size, err = strconv.ParseInt(parts[3], 10, 64)
			if err != nil || entry.size < 0 {
				return nil, fmt.Errorf("invalid Git blob size for %q", name)
			}
		}
		tree.files[name] = entry
		tree.names = append(tree.names, name)
	}
	return tree, nil
}

func (t *CommitTree) Files() []string { return append([]string(nil), t.names...) }

func (t *CommitTree) RegularFiles() []string {
	out := make([]string, 0, len(t.names))
	for _, name := range t.names {
		if t.files[name].mode.IsRegular() {
			out = append(out, name)
		}
	}
	return out
}

func (t *CommitTree) ListDir(prefix string) ([]string, error) {
	if _, exists := t.files[prefix]; exists {
		return nil, fmt.Errorf("%s must be a directory without symlinks", prefix)
	}
	var names []string
	for _, name := range t.names {
		if strings.HasPrefix(name, prefix+"/") {
			if !t.files[name].mode.IsRegular() {
				return nil, fmt.Errorf("%s must be a regular file without symlinks", name)
			}
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, fs.ErrNotExist
	}
	return names, nil
}

func (t *CommitTree) Lstat(name string) (fs.FileInfo, error) {
	entry, exists := t.files[name]
	if !exists {
		return nil, fs.ErrNotExist
	}
	return entry, nil
}

func (t *CommitTree) ReadFile(name string) ([]byte, error) {
	if err := t.ctx.Err(); err != nil {
		return nil, err
	}
	entry, exists := t.files[name]
	if !exists {
		return nil, fs.ErrNotExist
	}
	if !entry.mode.IsRegular() || !topology.ValidateRelative(name) {
		return nil, fmt.Errorf("commit tree path %q must be a regular file", name)
	}
	const maxScanBlob = 64 << 20
	if entry.size > maxScanBlob {
		return nil, fmt.Errorf("commit tree file %q exceeds %d MiB", name, maxScanBlob>>20)
	}
	if t.batch == nil {
		if err := t.startBatch(); err != nil {
			return nil, err
		}
	}
	if _, err := io.WriteString(t.request, entry.oid+"\n"); err != nil {
		return nil, err
	}
	header, err := t.reader.ReadString('\n')
	if err != nil {
		return nil, err
	}
	want := fmt.Sprintf("%s blob %d\n", entry.oid, entry.size)
	if header != want {
		return nil, fmt.Errorf("unexpected Git blob header for %q", name)
	}
	data := make([]byte, entry.size)
	if _, err := io.ReadFull(t.reader, data); err != nil {
		return nil, err
	}
	if end, err := t.reader.ReadByte(); err != nil || end != '\n' {
		return nil, fmt.Errorf("invalid Git blob terminator for %q", name)
	}
	return data, nil
}

func (t *CommitTree) startBatch() error {
	cmd := command(t.ctx, t.root, "", "cat-file", "--batch")
	request, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		request.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	t.batch, t.request, t.reader = cmd, request, bufio.NewReader(output)
	return nil
}

func (t *CommitTree) Close() error {
	if t.batch == nil {
		return nil
	}
	err := t.request.Close()
	_, drainErr := io.Copy(io.Discard, t.reader)
	waitErr := t.batch.Wait()
	t.batch, t.request, t.reader = nil, nil, nil
	return errors.Join(err, drainErr, waitErr)
}
