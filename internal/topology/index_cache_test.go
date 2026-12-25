package topology

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	if first.Node("alpha") == nil || loadIndexForTest(test, &cache, root+string(os.PathSeparator)+".") != first {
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
	if second == first || second.Node("bravo") == nil || second.Node("alpha") != nil {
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

func TestIndexCacheConcurrent(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	writeIndexTestFile(t, rootA, DirJSONFile, `{"nodes":[{"id":"a","name":"A"}]}`)
	writeIndexTestFile(t, rootB, DirJSONFile, `{"nodes":[{"id":"b","name":"B"}]}`)
	absA, err := filepath.Abs(rootA)
	if err != nil {
		t.Fatal(err)
	}
	absB, err := filepath.Abs(rootB)
	if err != nil {
		t.Fatal(err)
	}

	var buildsA, buildsB atomic.Int32
	startedA := make(chan struct{})
	startedB := make(chan struct{})
	release := make(chan struct{})

	cache := IndexCache{
		onBuild: func(root string) {
			switch root {
			case absA:
				if buildsA.Add(1) == 1 {
					close(startedA)
					<-release
				}
			case absB:
				if buildsB.Add(1) == 1 {
					close(startedB)
					<-release
				}
			}
		},
	}

	const perRoot = 12
	resultsA := make([]*Index, perRoot)
	resultsB := make([]*Index, perRoot)
	errs := make(chan error, perRoot*2)
	var wg sync.WaitGroup
	for i := range perRoot {
		wg.Go(func() {
			idx, err := cache.Load(rootA)
			resultsA[i] = idx
			errs <- err
		})
		wg.Go(func() {
			idx, err := cache.Load(rootB)
			resultsB[i] = idx
			errs <- err
		})
	}

	// Both roots MUST enter build concurrently; a global lock across builds would deadlock here.
	deadline := time.After(5 * time.Second)
	select {
	case <-startedA:
	case <-deadline:
		t.Fatal("rootA did not start building")
	}
	select {
	case <-startedB:
	case <-deadline:
		close(release)
		t.Fatal("rootB was blocked while rootA was building")
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if buildsA.Load() != 1 || buildsB.Load() != 1 {
		t.Fatalf("expected singleflight builds (1, 1), got (%d, %d)", buildsA.Load(), buildsB.Load())
	}
	for i := range perRoot {
		if resultsA[i] == nil || resultsA[i] != resultsA[0] || resultsA[i].Node("a") == nil {
			t.Fatalf("rootA result %d did not share the built index", i)
		}
		if resultsB[i] == nil || resultsB[i] != resultsB[0] || resultsB[i].Node("b") == nil {
			t.Fatalf("rootB result %d did not share the built index", i)
		}
	}
}
