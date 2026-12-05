package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

func openLog(dir string, limit int64) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "cc-gateway.log")
	info, err := os.Stat(path)
	if err == nil && info.Size() >= limit {
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, err
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}
