package manager

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
	Granularity   string             `json:"granularity"`
	UnownedFiles  int                `json:"unowned_files"`
	UnownedBlocks int                `json:"unowned_blocks"`
	Total         int                `json:"total"`
	Gaps          []gate.CoverageGap `json:"gaps"`
	Limit         int                `json:"limit"`
	Offset        int                `json:"offset"`
	NextOffset    int                `json:"next_offset,omitempty"`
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
		if err == nil && task.Cleaned {
			err = errors.New("task worktree has been cleaned up")
		}
		m.mu.Unlock()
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
		return m.queryTopology(ctx, taskTree{root: root, git: true}, options)
	}
	return m.queryTopology(ctx, taskTree{root: dir}, options)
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
	task, err := m.workerTask(id, token)
	if err != nil {
		m.mu.Unlock()
		return TopologyQueryResult{}, err
	}
	round := task.current.ctx
	m.mu.Unlock()
	if options.Workdir != "" || options.TaskID != "" {
		return TopologyQueryResult{}, errors.New("worker topology queries use the current task worktree")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(round, cancel)
	defer stop()
	return m.queryTopology(ctx, m.reviewTree(ctx, task), options)
}

func (m *Manager) queryTopology(ctx context.Context, target taskTree, options topology.QueryOptions) (TopologyQueryResult, error) {
	options, err := options.Normalized()
	if err != nil {
		return TopologyQueryResult{}, err
	}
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
	occupied := m.topologyOccupancy(target.root)
	var probes topology.ProbeDocument
	if options.Mode == "node" {
		probes = topology.LoadProbeDocument(target.root)
	}
	result, err := index.Query(options, func(id string) bool { return occupied[id] }, func(name string) (*topology.Source, error) {
		return m.topologySources.load(ctx, target.root, name)
	}, probes)
	return TopologyQueryResult{QueryResult: result}, err
}

func (m *Manager) topologyOccupancy(root string) map[string]bool {
	key := workdirKey(filepath.Clean(root))
	occupied := make(map[string]bool)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, task := range m.tasks {
		if !task.Status.Active() || (workdirKey(filepath.Clean(task.RepoRoot)) != key && workdirKey(filepath.Clean(task.WorktreePath)) != key) {
			continue
		}
		for _, id := range task.NodeIDs {
			occupied[id] = true
		}
	}
	return occupied
}

func (m *Manager) topologyCoverage(ctx context.Context, target taskTree, tree *topology.Topology, options topology.QueryOptions) (*CoveragePage, error) {
	page := &CoveragePage{Granularity: "standard", Gaps: []gate.CoverageGap{}, Limit: options.Limit, Offset: options.Offset}
	if !tree.IsLeafGranularity() {
		return page, nil
	}
	page.Granularity = "leaf"
	files, err := m.topologyFiles(ctx, target)
	if err != nil {
		return nil, err
	}
	result, err := gate.ScanLeafCoverage(ctx, target.root, tree, files)
	if err != nil {
		return nil, err
	}
	page.UnownedFiles, page.UnownedBlocks, page.Total = result.UnownedFiles, result.UnownedBlocks, len(result.Gaps)
	first := min(options.Offset, page.Total)
	last := first + min(options.Limit, page.Total-first)
	const maxGapBytes = 24 << 10
	count := 0
	for _, gap := range result.Gaps[first:last] {
		data, err := json.Marshal(gap)
		if err != nil {
			return nil, err
		}
		count += len(data) + 1
		if count > maxGapBytes {
			if len(page.Gaps) == 0 {
				return nil, errors.New("coverage gap exceeds the query response size limit")
			}
			break
		}
		page.Gaps = append(page.Gaps, gap)
	}
	if next := first + len(page.Gaps); next < page.Total {
		page.NextOffset = next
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
	digest [sha256.Size]byte
	source *topology.Source
	used   uint64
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
	key, digest := workdirKey(filepath.Join(rootName, filepath.FromSlash(name))), sha256.Sum256(data)
	c.mu.Lock()
	if item, exists := c.entries[key]; exists && item.digest == digest {
		c.clock++
		item.used = c.clock
		c.entries[key] = item
		c.mu.Unlock()
		return item.source, nil
	}
	c.mu.Unlock()
	source := topology.ParseSource(name, data)
	if len(data) > 512<<10 || len(source.Lines) > 16384 {
		return source, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]cachedSource)
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= 16 {
		oldest, used := "", c.clock
		for path, item := range c.entries {
			if item.used <= used {
				oldest, used = path, item.used
			}
		}
		delete(c.entries, oldest)
	}
	c.clock++
	c.entries[key] = cachedSource{digest: digest, source: source, used: c.clock}
	return source, nil
}
