package topology

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const indexCacheCapacity = 64

type indexFileMeta struct {
	path    string
	size    int64
	modTime int64
}

type indexCacheEntry struct {
	root  string
	files []indexFileMeta
	index *Index
	err   error
}

type indexLoadCall struct {
	files []indexFileMeta
	done  chan struct{}
	index *Index
	err   error
}

// IndexCache retains the latest index for each of a bounded number of roots.
// Its zero value is ready to use.
type IndexCache struct {
	mu       sync.Mutex
	entries  []indexCacheEntry
	inflight map[string]*indexLoadCall
	onBuild  func(root string)
}

func (cache *IndexCache) Load(root string) (*Index, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	meta, err := statTopology(dir)
	if err != nil {
		return nil, err
	}

	var call *indexLoadCall
	var hook func(string)
	for {
		cache.mu.Lock()
		for number, cached := range cache.entries {
			if cached.root == root {
				if slices.Equal(cached.files, meta) {
					cache.promote(cached, number)
					cache.mu.Unlock()
					return cached.index, cached.err
				}
				break
			}
		}
		if existing := cache.inflight[root]; existing != nil {
			cache.mu.Unlock()
			<-existing.done
			if slices.Equal(existing.files, meta) {
				return existing.index, existing.err
			}
			continue
		}
		if cache.inflight == nil {
			cache.inflight = make(map[string]*indexLoadCall)
		}
		call = &indexLoadCall{files: meta, done: make(chan struct{})}
		cache.inflight[root] = call
		hook = cache.onBuild
		cache.mu.Unlock()
		break
	}

	var built *Index
	var buildErr error
	cacheable := false
	defer func() {
		call.index, call.err = built, buildErr
		cache.mu.Lock()
		delete(cache.inflight, root)
		if cacheable {
			position := len(cache.entries)
			for number, cached := range cache.entries {
				if cached.root == root {
					position = number
					break
				}
			}
			cache.promote(indexCacheEntry{root: root, files: meta, index: built, err: buildErr}, position)
		}
		cache.mu.Unlock()
		close(call.done)
	}()

	if hook != nil {
		hook(root)
	}
	docs, err := readTopologyMeta(dir, meta)
	if err != nil {
		buildErr = err
		return nil, err
	}
	tree, err := docs.assemble()
	buildErr = err
	if err == nil {
		built = NewIndex(tree)
	}
	cacheable = true
	return built, buildErr
}

func (cache *IndexCache) promote(entry indexCacheEntry, position int) {
	if position == len(cache.entries) && position < indexCacheCapacity {
		cache.entries = append(cache.entries, indexCacheEntry{})
	}
	position = min(position, len(cache.entries)-1)
	copy(cache.entries[1:position+1], cache.entries[:position])
	cache.entries[0] = entry
}

func statTopology(dir *os.Root) ([]indexFileMeta, error) {
	info, err := dir.Lstat(Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s must be a directory without symlinks", Dir)
	}
	var files []indexFileMeta
	shards := 0
	err = fs.WalkDir(dir.FS(), Dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name != Dir && strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if name == DirJSONFile || IsDepsFile(name) || IsProbeFile(name) || IsShardFile(name) {
				return fmt.Errorf("%s must be a regular file", name)
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			if IsFile(name) || IsProbeFile(name) || strings.HasPrefix(name, LeavesDir+"/") && entry.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("%s must be a regular file without symlinks", name)
			}
			return nil
		}
		if !IsFile(name) {
			return nil
		}
		if IsShardFile(name) {
			shards++
			if shards > MaxShards {
				return fmt.Errorf("topology exceeds %d shards", MaxShards)
			}
		}
		stat, err := entry.Info()
		if err != nil {
			return err
		}
		if stat.Size() > SizeLimit {
			return fmt.Errorf("%s exceeds the %d MiB topology size limit", name, SizeLimit>>20)
		}
		files = append(files, indexFileMeta{path: name, size: stat.Size(), modTime: stat.ModTime().UnixNano()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b indexFileMeta) int { return strings.Compare(a.path, b.path) })
	return files, nil
}

func readTopologyMeta(dir *os.Root, meta []indexFileMeta) (topologyDocuments, error) {
	docs := topologyDocuments{data: make(map[string][]byte, len(meta))}
	total := 0
	for _, item := range meta {
		data, err := readIndexFile(dir, item.path)
		if err != nil {
			return docs, err
		}
		total += len(data)
		if total > TotalSizeLimit {
			return docs, fmt.Errorf("directory topology exceeds %d MiB", TotalSizeLimit>>20)
		}
		docs.data[item.path] = data
		if IsShardFile(item.path) {
			docs.shards = append(docs.shards, item.path)
		}
	}
	return docs, nil
}

func readIndexFile(dir *os.Root, name string) ([]byte, error) {
	file, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, SizeLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > SizeLimit {
		return nil, fmt.Errorf("%s exceeds the %d MiB topology size limit", name, SizeLimit>>20)
	}
	return data, nil
}
