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
	return t.Root.Lstat(name)
}

func (t diskTree) ReadFile(name string) ([]byte, error) {
	file, err := t.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, topology.SizeLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > topology.SizeLimit {
		return nil, fmt.Errorf("%s exceeds the %d MiB scan limit", name, topology.SizeLimit>>20)
	}
	return data, nil
}
