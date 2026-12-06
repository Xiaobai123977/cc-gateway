package gate

import (
	"fmt"
	"io"
	"io/fs"
	"os"

	"cc-gateway/internal/topology"
)

type readTree interface {
	Lstat(string) (fs.FileInfo, error)
	ReadFile(string) ([]byte, error)
}

type diskTree struct{ *os.Root }

func (t diskTree) Lstat(name string) (fs.FileInfo, error) {
	for end, char := range name {
		if char != '/' {
			continue
		}
		info, err := t.Root.Lstat(name[:end])
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s has a non-directory ancestor", name)
		}
	}
	return t.Root.Lstat(name)
}

func (t diskTree) ReadFile(name string) ([]byte, error) {
	before, err := t.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > topology.SizeLimit {
		return nil, fmt.Errorf("%s must be a regular file of at most %d MiB", name, topology.SizeLimit>>20)
	}
	file, err := t.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, info) {
		return nil, fmt.Errorf("%s changed before it could be read", name)
	}
	return io.ReadAll(io.LimitReader(file, topology.SizeLimit+1))
}
