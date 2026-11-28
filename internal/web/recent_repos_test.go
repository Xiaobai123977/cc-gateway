package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRecentReposNormalizeOrderAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	open := func() *RecentRepos {
		t.Helper()
		repos, err := OpenRecentRepos(dir)
		if err != nil {
			t.Fatal(err)
		}
		return repos
	}
	root := t.TempDir()
	a, b := filepath.Join(root, "first"), filepath.Join(root, "second")
	repos := open()
	if initial := repos.List(); len(initial) != 0 || initial == nil {
		t.Fatalf("expected empty array, got %#v", initial)
	}
	remember := func(path, title string) {
		t.Helper()
		if err := repos.Remember(path, title); err != nil {
			t.Fatal(err)
		}
	}
	remember(a, "")
	first := repos.List()[0]
	if first.Workdir != a || first.Name != "first" || first.LastOpenedAt.IsZero() {
		t.Fatalf("unexpected first entry: %+v", first)
	}
	remember(b, "Second repo")
	if got := repos.List(); len(got) != 2 || got[0].Workdir != b {
		t.Fatalf("second repo did not move to the top: %+v", got)
	}
	alias := root + string(filepath.Separator) + "unused" + string(filepath.Separator) + ".." + string(filepath.Separator) + "first" + string(filepath.Separator)
	if runtime.GOOS == "windows" {
		alias = strings.ToUpper(filepath.ToSlash(alias))
	}
	remember(alias, "New name")
	got := repos.List()
	if len(got) != 2 || repoKey(got[0].Workdir) != repoKey(a) || got[0].Name != "New name" ||
		!got[0].LastOpenedAt.After(first.LastOpenedAt) || got[0].LastOpenedAt.Before(got[1].LastOpenedAt) {
		t.Fatalf("normalization and ordering failed: %+v", got)
	}
	if err := repos.Forget(filepath.Join(root, "missing")); err != nil || !reflect.DeepEqual(got, repos.List()) {
		t.Fatalf("forgetting an unknown repo changed the list: %v, %+v", err, repos.List())
	}
	repos = open()
	if loaded := repos.List(); !reflect.DeepEqual(got, loaded) {
		t.Fatalf("reopen returned %+v, want %+v", loaded, got)
	}
	if err := repos.Forget(a); err != nil {
		t.Fatal(err)
	}
	if loaded := open().List(); len(loaded) != 1 || loaded[0].Workdir != b {
		t.Fatalf("deletion did not persist: %+v", loaded)
	}
}

func TestRecentReposConcurrentUpdates(t *testing.T) {
	dir := t.TempDir()
	repos, err := OpenRecentRepos(dir)
	if err != nil {
		t.Fatal(err)
	}
	var writes sync.WaitGroup
	for _, name := range []string{"one", "two", "three", "four", "five"} {
		writes.Go(func() {
			if err := repos.Remember(filepath.Join(dir, name), name); err != nil {
				t.Error(err)
			}
		})
	}
	writes.Wait()
	reopened, err := OpenRecentRepos(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.List(); len(got) != 5 {
		t.Fatalf("lost concurrent writes: %+v", got)
	}
}

func TestRecentReposLoadsNewestEntryForEachPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "repo")
	now := time.Now().UTC()
	data, err := json.Marshal([]RecentRepo{
		{path, "older", now.Add(-time.Hour)},
		{path + string(filepath.Separator), "newest", now},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "recent_repos.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	repos, err := OpenRecentRepos(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := repos.List(); len(got) != 1 || got[0].Name != "newest" || got[0].Workdir != path {
		t.Fatalf("unexpected restored entries: %+v", got)
	}
}
