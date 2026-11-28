package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

func dataDirectory(explicit string) (string, error) {
	return resolveDataDirectory(explicit, runtime.GOOS == "windows", os.Executable, os.UserCacheDir, os.UserConfigDir, writableDirectory)
}

func resolveDataDirectory(explicit string, portable bool, executable, cache, config func() (string, error), probe func(string) error) (string, error) {
	if explicit != "" {
		return filepath.Abs(explicit)
	}
	if !portable {
		base, err := config()
		return filepath.Join(base, "cc-gateway"), err
	}
	if exe, err := executable(); err == nil {
		dir := filepath.Join(filepath.Dir(exe), "cc-gateway-data")
		if probe(dir) == nil {
			return dir, nil
		}
	}
	base, err := cache()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "cc-gateway")
	return dir, probe(dir)
}

func writableDirectory(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".write-check-*")
	if err != nil {
		return err
	}
	return errors.Join(f.Close(), os.Remove(f.Name()))
}

type rotatingLog struct {
	mu    sync.Mutex
	path  string
	file  *os.File
	size  int64
	limit int64
}

func openLog(dir string, limit int64) (*rotatingLog, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	log := &rotatingLog{path: filepath.Join(dir, "cc-gateway.log"), limit: limit}
	if err := log.open(); err != nil {
		return nil, err
	}
	return log, nil
}

func (l *rotatingLog) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.file, l.size = f, info.Size()
	return nil
}

func (l *rotatingLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return 0, os.ErrClosed
	}
	if l.size > 0 && l.size+int64(len(p)) > l.limit {
		_ = l.file.Close()
		l.file = nil
		renameErr := os.Rename(l.path, l.path+".1")
		if err := l.open(); err != nil {
			return 0, errors.Join(renameErr, err)
		}
		if renameErr != nil {
			return 0, renameErr
		}
	}
	n, err := l.file.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *rotatingLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	return f.Close()
}

var _ io.WriteCloser = (*rotatingLog)(nil)
