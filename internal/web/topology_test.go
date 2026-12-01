package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/topology"
)

func TestRecentReposHTTP(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required")
	}
	tasks, err := manager.New(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	dataDir := t.TempDir()
	newMux := func() *http.ServeMux {
		t.Helper()
		repos, err := OpenRecentRepos(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		Register(mux, tasks, repos)
		return mux
	}
	mux := newMux()
	const reposPath = "/api/topology/repos"
	request := func(method, path, body string, code int) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(method, path, strings.NewReader(body)))
		if res.Code != code {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, res.Code, code, res.Body)
		}
		return res
	}
	list := func() []RecentRepo {
		t.Helper()
		res := request(http.MethodGet, reposPath, "", http.StatusOK)
		var result []RecentRepo
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || result == nil {
			t.Fatalf("expected repository array: %v, %s", err, res.Body)
		}
		return result
	}
	topologyURL := func(dir, query string) string {
		return "/api/topology?workdir=" + url.QueryEscape(dir) + query
	}
	load := func(dir, query string, wantValid bool) manager.TopologyView {
		t.Helper()
		res := request(http.MethodGet, topologyURL(dir, query), "", http.StatusOK)
		var view manager.TopologyView
		if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil || view.Valid == nil || *view.Valid != wantValid {
			t.Fatalf("unexpected topology response: %v, %s", err, res.Body)
		}
		return view
	}
	a := newTopologyRepo(t)
	b := newTopologyRepo(t)
	invalid := newTopologyRepo(t)
	node := topology.Node{ID: "leaf", Name: "Leaf", Type: "store", Description: "Legacy leaf data"}
	for i := topology.MaxDepth - 1; i >= 1; i-- {
		node = topology.Node{
			ID: "level-" + strings.Repeat("a", i), Name: "Review tree", Type: "process", Description: "Review step",
			Transform: &topology.Transform{Summary: "Review data"}, Children: []topology.Node{node},
		}
	}
	writeTopology(t, a, []topology.Node{node})
	writeTopology(t, b, []topology.Node{
		{ID: "a", Name: "A", Type: "store", Description: "A data",
			Outputs: []topology.Output{{To: "b", Schema: "Handle", Description: "Provide handle", Kind: topology.EdgeWiring}},
			Children: []topology.Node{{ID: "a1", Name: "A storage", Type: "store", Description: "A storage",
				Outputs: []topology.Output{{To: "b1", Schema: "Event", Description: "Write event"}}}}},
		{ID: "b", Name: "B", Type: "store", Description: "B data",
			Inputs: []topology.Input{{From: "a", Schema: "Handle", Description: "Receive handle", Kind: topology.EdgeWiring}},
			Children: []topology.Node{{ID: "b1", Name: "B storage", Type: "store", Description: "B storage",
				Inputs: []topology.Input{{From: "a1", Schema: "Event", Description: "Store event"}},
				Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{{Name: "Check storage", Argv: []string{"go", "test"}}}}}}},
	})
	load(invalid, "", false)
	if err := os.WriteFile(filepath.Join(invalid, topology.JSONFile), []byte(`{"nodes":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	load(invalid, "&full=1", false)
	request(http.MethodGet, topologyURL(a, "&node_id=unknown"), "", http.StatusBadRequest)
	request(http.MethodGet, topologyURL(a, "&depth=9"), "", http.StatusBadRequest)
	if len(list()) != 0 {
		t.Fatal("failed requests were added to recent repositories")
	}
	shallow := load(a, "", true)
	if len(shallow.Nodes[0].Children) != 1 || len(shallow.Nodes[0].Children[0].Children) != 0 {
		t.Fatal("existing default depth changed")
	}
	typed := load(b, "", true)
	if len(typed.LintWarnings) != 1 || typed.LintWarnings[0].Code != "hierarchy-edge-missing" ||
		typed.LintWarnings[0].Edge == nil || *typed.LintWarnings[0].Edge != (topology.LintEdge{From: "a", To: "b"}) ||
		typed.LintWarnings[0].DerivedFrom == nil || *typed.LintWarnings[0].DerivedFrom != (topology.LintEdge{From: "a1", To: "b1"}) ||
		typed.Nodes[0].Outputs[0].Kind != topology.EdgeWiring || typed.Nodes[1].Children[0].Verify == nil {
		t.Fatalf("incorrect review metadata: %+v", typed)
	}
	rootB := typed.RepoRoot
	if got := list(); len(got) != 2 || got[0].Workdir != rootB || got[0].Name != filepath.Base(rootB) {
		t.Fatalf("unexpected ordering or fallback name: %+v", got)
	}
	full := load(a, "&full=1", true)
	if len(full.LintWarnings) != 1 || full.LintWarnings[0].NodeID != "leaf" ||
		full.LintWarnings[0].Field != "description" || full.LintWarnings[0].Excerpt != "Legacy" {
		t.Fatalf("incorrect lint warnings in topology API: %+v", full.LintWarnings)
	}
	last, levels := full.Nodes[0], 1
	for len(last.Children) > 0 {
		last = last.Children[0]
		levels++
	}
	if levels != topology.MaxDepth || last.ID != "leaf" {
		t.Fatalf("full topology was truncated after %d levels", levels)
	}
	mux = newMux()
	if got := list(); len(got) != 2 || got[0].Workdir != full.RepoRoot || got[0].Name != "Review tree" {
		t.Fatalf("reopened API returned %+v", got)
	}
	deleteA := reposPath + "?workdir=" + url.QueryEscape(full.RepoRoot)
	request(http.MethodDelete, deleteA, "", http.StatusNoContent)
	request(http.MethodDelete, deleteA, "", http.StatusNoContent)
	request(http.MethodDelete, reposPath, `{"workdir":""} {}`, http.StatusBadRequest)
	request(http.MethodDelete, reposPath, `{}`, http.StatusBadRequest)
	if got := list(); len(got) != 1 || got[0].Workdir != rootB {
		t.Fatalf("unexpected list after idempotent query delete: %+v", got)
	}
	body, err := json.Marshal(map[string]string{"workdir": rootB})
	if err != nil {
		t.Fatal(err)
	}
	request(http.MethodDelete, reposPath, string(body), http.StatusNoContent)
	mux = newMux()
	if got := list(); len(got) != 0 {
		t.Fatalf("deletion failed to persist: %+v", got)
	}
}

func newTopologyRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"-c", "user.name=Gateway Test", "-c", "user.email=gateway@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "Initialize fixture"},
	} {
		git := exec.Command("git", args...)
		git.Dir = dir
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", args[0], err, out)
		}
	}
	return dir
}

func writeTopology(t *testing.T, dir string, nodes []topology.Node) {
	t.Helper()
	data, err := json.Marshal(topology.Topology{Nodes: nodes})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, topology.JSONFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
