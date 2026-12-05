package topology

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const indexCacheCapacity = 4

type indexFileDigest struct {
	path   string
	digest [sha256.Size]byte
}

type indexCacheEntry struct {
	root  string
	files []indexFileDigest
	index *Index
	err   error
}

// IndexCache retains the latest index for each of a bounded number of roots.
// Its zero value is ready to use.
type IndexCache struct {
	mu      sync.Mutex
	entries []indexCacheEntry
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
	docs, err := snapshotTopology(diskSource{dir})
	if err != nil {
		return nil, err
	}
	entry := indexCacheEntry{root: root}
	for name, data := range docs.data {
		entry.files = append(entry.files, indexFileDigest{name, sha256.Sum256(data)})
	}
	slices.SortFunc(entry.files, func(a, b indexFileDigest) int { return strings.Compare(a.path, b.path) })

	cache.mu.Lock()
	defer cache.mu.Unlock()
	position := len(cache.entries)
	for number, cached := range cache.entries {
		if cached.root == root {
			position = number
			if slices.Equal(cached.files, entry.files) {
				cache.promote(cached, position)
				return cached.index, cached.err
			}
			break
		}
	}
	tree, err := docs.assemble()
	entry.err = err
	if err == nil {
		entry.index = NewIndex(tree)
	}
	cache.promote(entry, position)
	return entry.index, entry.err
}

func (cache *IndexCache) promote(entry indexCacheEntry, position int) {
	if position == len(cache.entries) && position < indexCacheCapacity {
		cache.entries = append(cache.entries, indexCacheEntry{})
	}
	position = min(position, len(cache.entries)-1)
	copy(cache.entries[1:position+1], cache.entries[:position])
	cache.entries[0] = entry
}

func readIndexFile(dir *os.Root, name string) ([]byte, error) {
	before, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", name)
	}
	if before.Size() > SizeLimit {
		return nil, fmt.Errorf("%s exceeds the %d MiB topology size limit", name, SizeLimit>>20)
	}
	file, err := openIndexFile(dir, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return nil, fmt.Errorf("%s changed before it could be read as a regular file", name)
	}
	data, err := io.ReadAll(io.LimitReader(file, SizeLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > SizeLimit {
		return nil, fmt.Errorf("%s exceeds the %d MiB topology size limit", name, SizeLimit>>20)
	}
	return data, nil
}
