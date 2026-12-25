package topology

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTopologyIndexCacheMetadataInvalidation(test *testing.T) {
	var cache IndexCache
	root := test.TempDir()
	if _, err := cache.Load(root); !errors.Is(err, ErrMissing) {
		test.Fatalf("no topology: %v", err)
	}
	writeIndexTestFile(test, root, DirJSONFile, `{"nodes":[{"id":"alpha","name":"Alpha"}]}`)
	first := loadIndexForTest(test, &cache, root)
	if first.ByID["alpha"] == nil || loadIndexForTest(test, &cache, root+string(os.PathSeparator)+".") != first {
		test.Fatal("unchanged metadata should reuse the index")
	}
	filename := filepath.Join(root, DirJSONFile)
	info, err := os.Stat(filename)
	if err != nil {
		test.Fatal(err)
	}
	writeIndexTestFile(test, root, DirJSONFile, `{"nodes":[{"id":"bravo","name":"Bravo"}]}`)
	nextTime := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(filename, nextTime, nextTime); err != nil {
		test.Fatal(err)
	}
	second := loadIndexForTest(test, &cache, root)
	if second == first || second.ByID["bravo"] == nil || second.ByID["alpha"] != nil {
		test.Fatal("modTime change did not invalidate the index")
	}
	writeIndexTestFile(test, root, DirJSONFile, "")
	if _, err := cache.Load(root); err == nil || errors.Is(err, ErrMissing) {
		test.Fatalf("an empty JSON file differs from absence: %v", err)
	}
	if err := os.Remove(filename); err != nil {
		test.Fatal(err)
	}
	if _, err := cache.Load(root); !errors.Is(err, ErrMissing) {
		test.Fatalf("removed topology files: %v", err)
	}
}

func TestTopologyIndexCacheBoundedByRoot(test *testing.T) {
	var cache IndexCache
	roots := make([]string, indexCacheCapacity+1)
	indexes := make([]*Index, len(roots))
	for number := range roots {
		roots[number] = test.TempDir()
		writeIndexTestFile(test, roots[number], DirJSONFile, `{"nodes":[]}`)
		if number < indexCacheCapacity {
			indexes[number] = loadIndexForTest(test, &cache, roots[number])
		}
	}
	if indexes[0] == indexes[1] || loadIndexForTest(test, &cache, roots[0]) != indexes[0] {
		test.Fatal("distinct roots with identical bytes must have distinct, reusable indexes")
	}
	loadIndexForTest(test, &cache, roots[indexCacheCapacity])
	if len(cache.entries) != indexCacheCapacity || loadIndexForTest(test, &cache, roots[0]) != indexes[0] || loadIndexForTest(test, &cache, roots[1]) == indexes[1] {
		test.Fatal("cache did not evict the least recently used root")
	}
}

func TestTopologyIndexCacheConcurrentLoads(test *testing.T) {
	var cache IndexCache
	root := test.TempDir()
	writeIndexTestFile(test, root, DirJSONFile, `{"nodes":[]}`)
	type outcome struct {
		index *Index
		err   error
	}
	const readers = 8
	start := make(chan struct{})
	results := make(chan outcome, readers)
	for range readers {
		go func() {
			<-start
			index, err := cache.Load(root)
			results <- outcome{index, err}
		}()
	}
	close(start)
	var reused *Index
	for range readers {
		result := <-results
		if result.err != nil || result.index == nil || reused != nil && reused != result.index {
			test.Fatalf("concurrent load did not reuse one index: %v", result.err)
		}
		reused = result.index
	}
}

func TestTopologyIndexCacheRejectsNonRegularAndOversizedFiles(test *testing.T) {
	test.Run("directory", func(test *testing.T) {
		var cache IndexCache
		root := test.TempDir()
		if err := os.MkdirAll(filepath.Join(root, DirJSONFile), 0700); err != nil {
			test.Fatal(err)
		}
		if _, err := cache.Load(root); err == nil || !strings.Contains(err.Error(), "regular file") {
			test.Fatalf("directory should be rejected: %v", err)
		}
	})
	test.Run("symlink", func(test *testing.T) {
		var cache IndexCache
		root, outside := test.TempDir(), test.TempDir()
		writeIndexTestFile(test, outside, DirJSONFile, `{"nodes":[]}`)
		if err := os.MkdirAll(filepath.Join(root, Dir), 0700); err != nil {
			test.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, DirJSONFile), filepath.Join(root, DirJSONFile)); err != nil {
			test.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := cache.Load(root); err == nil || !strings.Contains(err.Error(), "regular file") {
			test.Fatalf("symlink should be rejected: %v", err)
		}
	})
	test.Run("oversized", func(test *testing.T) {
		var cache IndexCache
		root := test.TempDir()
		writeIndexTestFile(test, root, DirJSONFile, "")
		if err := os.Truncate(filepath.Join(root, DirJSONFile), SizeLimit+1); err != nil {
			test.Fatal(err)
		}
		if _, err := cache.Load(root); err == nil || !strings.Contains(err.Error(), "size limit") {
			test.Fatalf("oversized regular file should be rejected: %v", err)
		}
	})
}

func loadIndexForTest(test *testing.T, cache *IndexCache, root string) *Index {
	test.Helper()
	index, err := cache.Load(root)
	if err != nil {
		test.Fatal(err)
	}
	return index
}

func writeIndexTestFile(test *testing.T, root, name, content string) {
	test.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0700); err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
		test.Fatal(err)
	}
}
