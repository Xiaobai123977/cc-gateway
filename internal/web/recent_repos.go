package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

type RecentRepo struct {
	Workdir      string    `json:"workdir"`
	Name         string    `json:"name"`
	LastOpenedAt time.Time `json:"last_opened_at"`
}

// RecentRepos serializes updates made by one daemon to its data directory.
type RecentRepos struct {
	mu      sync.Mutex
	path    string
	entries []RecentRepo
}

func OpenRecentRepos(dataDir string) (*RecentRepos, error) {
	path, err := filepath.Abs(filepath.Join(dataDir, "recent_repos.json"))
	if err != nil {
		return nil, err
	}
	store := &RecentRepos{path: path, entries: []RecentRepo{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	var saved []RecentRepo
	if err := json.Unmarshal(data, &saved); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	slices.SortStableFunc(saved, func(a, b RecentRepo) int { return b.LastOpenedAt.Compare(a.LastOpenedAt) })
	seen := make(map[string]bool, len(saved))
	for _, entry := range saved {
		if !filepath.IsAbs(entry.Workdir) {
			return nil, fmt.Errorf("%s contains a non-absolute repository path", path)
		}
		entry.Workdir = filepath.Clean(entry.Workdir)
		key := repoKey(entry.Workdir)
		if !seen[key] {
			seen[key] = true
			store.entries = append(store.entries, entry)
		}
	}
	return store, nil
}

func repoKey(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func (s *RecentRepos) List() []RecentRepo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.entries)
}

func (s *RecentRepos) Remember(dir, name string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		name = filepath.Base(dir)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := append([]RecentRepo{{dir, name, time.Now().UTC()}}, withoutRepo(s.entries, dir)...)
	slices.SortStableFunc(entries, func(a, b RecentRepo) int { return b.LastOpenedAt.Compare(a.LastOpenedAt) })
	return s.save(entries)
}

func (s *RecentRepos) Forget(dir string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := withoutRepo(s.entries, dir)
	if len(entries) == len(s.entries) {
		return nil
	}
	return s.save(entries)
}

func withoutRepo(entries []RecentRepo, dir string) []RecentRepo {
	key := repoKey(dir)
	next := make([]RecentRepo, 0, len(entries))
	for _, entry := range entries {
		if repoKey(entry.Workdir) != key {
			next = append(next, entry)
		}
	}
	return next
}

func (s *RecentRepos) save(entries []RecentRepo) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".recent-repos-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	writeErr := json.NewEncoder(f).Encode(entries)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), s.path); err != nil {
		return err
	}
	s.entries = entries
	return nil
}
