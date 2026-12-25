package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/topology"
)

type TopologyQueryResult struct {
	topology.QueryResult
	Coverage *CoveragePage `json:"coverage,omitempty"`
}

type CoveragePage struct {
	Quadrant     string                  `json:"quadrant"`
	Files        []gate.FileReachability `json:"files,omitempty"`
	DebtCount    int                     `json:"debt_count"`
	UnownedFiles int                     `json:"unowned_files"`
	Total        int                     `json:"total"`
	Gaps         []gate.DebtEntry        `json:"gaps"`
	Quadrants    map[string]int          `json:"quadrants"`
	Limit        int                     `json:"limit"`
	Offset       int                     `json:"offset"`
	NextOffset   int                     `json:"next_offset,omitempty"`
}

func (m *Manager) TopologyOverview(ctx context.Context, dir string) (topology.Overview, error) {
	dir, err := resolveWorkdir(dir)
	if err != nil {
		return topology.Overview{}, err
	}
	target := taskTree{root: dir}
	if root, err := m.git.CheckoutRoot(ctx, dir); err == nil {
		target = taskTree{root: root, git: true}
	}
	index, err := m.topologyIndex.Load(target.root)
	if err != nil {
		return topology.Overview{}, err
	}
	files, err := m.topologyFiles(ctx, target)
	if err != nil {
		return topology.Overview{}, err
	}
	return index.Overview(files, topology.LoadProbeDocument(target.root)), nil
}

func (m *Manager) QueryTopology(ctx context.Context, options topology.QueryOptions) (TopologyQueryResult, error) {
	options, err := options.Normalized()
	if err != nil {
		return TopologyQueryResult{}, err
	}
	if options.Mode == "schema" {
		return TopologyQueryResult{QueryResult: topology.QuerySchema()}, ctx.Err()
	}
	if (options.Workdir == "") == (options.TaskID == "") {
		return TopologyQueryResult{}, errors.New("specify exactly one of workdir or task_id")
	}
	if options.TaskID != "" {
		m.mu.Lock()
		task, err := m.find(options.TaskID)
		m.mu.Unlock()
		if err == nil {
			task.mu.Lock()
			if task.Cleaned {
				err = errors.New("task worktree has been cleaned up")
			}
			task.mu.Unlock()
		}
		if err != nil {
			return TopologyQueryResult{}, err
		}
		return m.queryTopology(ctx, m.reviewTree(ctx, task), options)
	}
	dir, err := resolveWorkdir(options.Workdir)
	if err != nil {
		return TopologyQueryResult{}, err
	}
	if root, err := m.git.CheckoutRoot(ctx, dir); err == nil {
		return m.queryTopology(ctx, taskTree{root: root, repoRoot: m.gitRepoRoot(ctx, root), git: true}, options)
	}
	return m.queryTopology(ctx, taskTree{root: dir, repoRoot: dir}, options)
}

func resolveWorkdir(workdir string) (string, error) {
	if len(workdir) > 4096 || strings.TrimSpace(workdir) == "" || strings.ContainsRune(workdir, 0) {
		return "", errors.New("workdir must name an existing directory")
	}
	dir, err := filepath.Abs(workdir)
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return "", fmt.Errorf("resolve workdir: %w", err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", errors.New("workdir must name an existing directory")
	}
	return dir, nil
}

func (m *Manager) QueryWorkerTopology(ctx context.Context, id, token string, options topology.QueryOptions) (TopologyQueryResult, error) {
	m.mu.Lock()
	task := m.tasks[id]
	if task == nil || m.closing {
		m.mu.Unlock()
		return TopologyQueryResult{}, ErrWorkerAccess
	}
	task.mu.Lock()
	if !m.workerTaskValid(task, token) {
		task.mu.Unlock()
		m.mu.Unlock()
		return TopologyQueryResult{}, ErrWorkerAccess
	}
	round := task.current.ctx
	task.mu.Unlock()
	m.mu.Unlock()
	if options.Workdir != "" || options.TaskID != "" {
		return TopologyQueryResult{}, errors.New("worker topology queries use the current task worktree")
	}
	options, err := options.Normalized()
	if err != nil {
		return TopologyQueryResult{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(round, cancel)
	defer stop()
	return m.queryTopology(ctx, m.reviewTree(ctx, task), options)
}

func (m *Manager) queryTopology(ctx context.Context, target taskTree, options topology.QueryOptions) (TopologyQueryResult, error) {
	if err := ctx.Err(); err != nil {
		return TopologyQueryResult{}, err
	}
	if options.Mode == "schema" {
		return TopologyQueryResult{QueryResult: topology.QuerySchema()}, nil
	}
	index, err := m.topologyIndex.Load(target.root)
	if err != nil {
		return TopologyQueryResult{}, err
	}
	if options.Mode == "coverage" {
		page, err := m.topologyCoverage(ctx, target, index.Tree(), options)
		return TopologyQueryResult{QueryResult: topology.QueryResult{Mode: options.Mode}, Coverage: page}, err
	}
	occRoot := target.repoRoot
	if occRoot == "" {
		occRoot = target.root
	}
	occupied := m.topologyOccupancy(occRoot)
	var probes topology.ProbeDocument
	if options.Mode == "node" {
		probes = topology.LoadProbeDocument(target.root)
	}
	result, err := index.Query(options, func(id string) bool { return occupied[id] }, func(name string) (*topology.Source, error) {
		return m.topologySources.load(ctx, target.root, name)
	}, probes)
	return TopologyQueryResult{QueryResult: result}, err
}

func (m *Manager) topologyOccupancy(repoRoot string) map[string]bool {
	key := workdirKey(filepath.Clean(repoRoot))
	occupied := make(map[string]bool)
	m.mu.Lock()
	list := make([]*task, 0, len(m.tasks))
	for _, t := range m.tasks {
		list = append(list, t)
	}
	m.mu.Unlock()
	for _, task := range list {
		task.mu.Lock()
		active := task.Status.Active()
		task.mu.Unlock()
		if !active {
			continue
		}
		match := (task.RepoRoot != "" && workdirKey(filepath.Clean(task.RepoRoot)) == key) ||
			(task.WorktreePath != "" && workdirKey(filepath.Clean(task.WorktreePath)) == key) ||
			(task.RepoRoot == "" && task.WorktreePath == "" && workdirKey(filepath.Clean(task.Workdir)) == key)
		if !match {
			continue
		}
		for _, id := range task.NodeIDs {
			occupied[id] = true
		}
	}
	return occupied
}

func (m *Manager) topologyCoverage(ctx context.Context, target taskTree, tree *topology.Topology, options topology.QueryOptions) (*CoveragePage, error) {
	page := &CoveragePage{Quadrant: options.Quadrant, Gaps: []gate.DebtEntry{},
		Quadrants: map[string]int{"healthy": 0, "dead_unowned": 0, "dead_owned": 0, "unowned_active": 0},
		Limit:     options.Limit, Offset: options.Offset}
	files, err := m.topologyFiles(ctx, target)
	if err != nil {
		return nil, err
	}
	ledger, err := gate.ScanDebt(ctx, target.root, tree, files)
	if err != nil {
		return nil, err
	}
	for _, item := range ledger.Files {
		page.Quadrants[item.Quadrant]++
	}
	for _, item := range ledger.Entries {
		if item.Kind == "unowned_file" {
			page.UnownedFiles++
		}
	}
	page.DebtCount = len(ledger.Entries)
	if options.Quadrant != "all" {
		var matched []gate.FileReachability
		for _, item := range ledger.Files {
			if item.Quadrant == options.Quadrant {
				matched = append(matched, item)
			}
		}
		page.Total = len(matched)
		first := min(options.Offset, page.Total)
		last := first + min(options.Limit, page.Total-first)
		page.Files = append(page.Files, matched[first:last]...)
		if last < page.Total {
			page.NextOffset = last
		}
		paths := make(map[string]bool, len(page.Files))
		for _, item := range page.Files {
			paths[item.Path] = true
		}
		for _, gap := range ledger.Entries {
			if paths[gap.Path] {
				page.Gaps = append(page.Gaps, gap)
			}
		}
		return page, nil
	}
	result := ledger.Entries
	page.Total = len(result)
	first := min(options.Offset, page.Total)
	last := first + min(options.Limit, page.Total-first)
	page.Gaps = append(page.Gaps, result[first:last]...)
	if last < page.Total {
		page.NextOffset = last
	}
	return page, nil
}

func (m *Manager) topologyFiles(ctx context.Context, target taskTree) ([]string, error) {
	if target.git {
		return m.git.TopologyFiles(ctx, target.root, target.excluded)
	}
	root, err := os.OpenRoot(target.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var files []string
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() && strings.EqualFold(entry.Name(), ".git") {
			return fs.SkipDir
		}
		if entry.Type().IsRegular() {
			files = append(files, name)
		}
		return nil
	})
	return files, err
}

type cachedSource struct {
	size    int64
	modTime int64
	source  *topology.Source
	used    uint64
}

type sourceCache struct {
	mu      sync.Mutex
	clock   uint64
	entries map[string]cachedSource
}

func (c *sourceCache) load(ctx context.Context, rootName, name string) (*topology.Source, error) {
	if !topology.ValidateRelative(name) {
		return nil, errors.New("source path must be relative to the workspace")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootName)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("source path must be a regular file")
	}
	key := workdirKey(filepath.Join(rootName, filepath.FromSlash(name)))
	size, modTime := info.Size(), info.ModTime().UnixNano()
	c.mu.Lock()
	if item, exists := c.entries[key]; exists && item.size == size && item.modTime == modTime {
		c.clock++
		item.used = c.clock
		c.entries[key] = item
		c.mu.Unlock()
		return item.source, nil
	}
	c.mu.Unlock()
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, topology.SizeLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > topology.SizeLimit {
		return nil, errors.New("source file exceeds the line lookup size limit")
	}
	source := topology.ParseSource(name, data)
	if len(data) > 512<<10 || source.LineCount > 16384 {
		return source, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]cachedSource)
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= 128 {
		oldest, used := "", c.clock
		for path, item := range c.entries {
			if item.used <= used {
				oldest, used = path, item.used
			}
		}
		delete(c.entries, oldest)
	}
	c.clock++
	c.entries[key] = cachedSource{size: size, modTime: modTime, source: source, used: c.clock}
	return source, nil
}
