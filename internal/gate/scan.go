package gate

import (
	"errors"
	"fmt"
	"io"
	"os"

	"cc-gateway/internal/topology"
)

type sourceScan struct {
	dir   *os.Root
	files map[string]*scanFile
	bytes int
}

type scanFile struct {
	info   os.FileInfo
	err    error
	data   []byte
	loaded bool
	source *topology.Source
}

func newSourceScan(dir *os.Root) *sourceScan {
	return &sourceScan{dir: dir, files: make(map[string]*scanFile)}
}

func (s *sourceScan) file(name string) *scanFile {
	f := s.files[name]
	if f == nil {
		info, err := s.dir.Lstat(name)
		f = &scanFile{info: info, err: err}
		s.files[name] = f
	}
	return f
}

func (s *sourceScan) open(name string, f *scanFile) (*os.File, error) {
	if f.err != nil {
		return nil, f.err
	}
	if !f.info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", name)
	}
	file, err := s.dir.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(f.info, info) {
		file.Close()
		return nil, errors.Join(fmt.Errorf("%s changed before it could be read", name), err)
	}
	return file, nil
}

// A positive limit skips oversized input without caching partial content.
func (s *sourceScan) read(name string, f *scanFile, limit int64) ([]byte, error) {
	if f.loaded {
		if limit > 0 && int64(len(f.data)) > limit {
			return nil, nil
		}
		return f.data, nil
	}
	if limit > 0 && f.err == nil && f.info.Size() > limit {
		return nil, nil
	}
	file, err := s.open(name, f)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var reader io.Reader = file
	if limit > 0 {
		reader = io.LimitReader(reader, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil || limit > 0 && int64(len(data)) > limit {
		return nil, err
	}
	// Reuse normal project sources without retaining unbounded input.
	const maxCachedBytes = 64 << 20
	if len(data) <= maxCachedBytes-s.bytes {
		f.data, f.loaded = data, true
		s.bytes += len(data)
	}
	return data, nil
}

func (f *scanFile) parse(name string, data []byte) *topology.Source {
	if f.source != nil {
		return f.source
	}
	source := topology.ParseSource(name, data)
	if f.loaded {
		f.source = source
	}
	return source
}
