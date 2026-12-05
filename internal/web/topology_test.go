package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	node := topology.Node{ID: "leaf", Name: "Leaf", Kind: "store", Description: "Leaf data"}
	for i := topology.MaxDepth - 1; i >= 1; i-- {
		node = topology.Node{
			ID: "level-" + strings.Repeat("a", i), Name: "Review tree", Kind: "process", Description: "Review step",
			Summary: "Review data", Children: []topology.Node{node},
		}
	}
	writeTopology(t, a, []topology.Node{node})
	writeTopology(t, b, []topology.Node{
		{ID: "a", Name: "A", Kind: "store", Description: "A data"},
		{ID: "b", Name: "B", Kind: "store", Description: "B data"},
	})
	load(invalid, "", false)
	if err := os.WriteFile(filepath.Join(invalid, topology.JSONFile), []byte(`{"nodes":{}}`), 0o600); err != nil {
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
	rootB := load(b, "", true).RepoRoot
	if got := list(); len(got) != 2 || got[0].Workdir != rootB || got[0].Name != filepath.Base(rootB) {
		t.Fatalf("unexpected ordering or fallback name: %+v", got)
	}
	full := load(a, "&full=1", true)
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

func TestTopologyHTTPProbeOverlayAndDefaultLegend(t *testing.T) {
	dir := newTopologyRepo(t)
	inline := &topology.ProbeSpec{Status: "unprobeable", Note: "legacy leaf note"}
	writeTopology(t, dir, []topology.Node{
		{ID: "parent", Name: "Parent", Kind: "service", Summary: "Holds a test node", Children: []topology.Node{
			{ID: "leaf", Name: "Leaf", Kind: "store", Summary: "Stores values", Probe: inline},
		}},
	})
	tasks, err := manager.New(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	repos, err := OpenRecentRepos(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, tasks, repos)
	load := func(node string) manager.TopologyView {
		t.Helper()
		path := "/api/topology?workdir=" + url.QueryEscape(dir) + "&node_id=" + node
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		var view manager.TopologyView
		if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil || res.Code != http.StatusOK || view.Valid == nil || !*view.Valid {
			t.Fatalf("invalid topology: %d %s, %v", res.Code, res.Body, err)
		}
		return view
	}
	before := load("")
	if got := before.Nodes[0].Children[0].Probe; got == nil || *got != *inline {
		t.Fatalf("inline probe: %+v", got)
	}
	for _, kind := range []string{"service", "store", "external"} {
		if style := before.Legend.NodeKinds[kind]; style.Label == "" || style.Color == "" || style.Shape == "" {
			t.Fatalf("missing default kind %s: %+v", kind, style)
		}
	}
	for layer, visible := range map[string]bool{"data": true, "control": true, "wiring": false, "observe": false} {
		style := before.Legend.EdgeLayers[layer]
		if style.Label == "" || style.Color == "" || style.Style == "" || style.DefaultVisible == nil || *style.DefaultVisible != visible {
			t.Fatalf("missing default layer %s: %+v", layer, style)
		}
	}
	sidecar := filepath.Join(dir, topology.ProbeJSONFile)
	if err := os.WriteFile(sidecar, []byte(`{"nodes":{"parent":{"status":"probed","note":"sidecar parent note"},"leaf":{"status":"pending","note":"invalid overlay"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	root := load("")
	if got := root.Nodes[0].Probe; got == nil || got.Status != "probed" || got.Note != "sidecar parent note" {
		t.Fatalf("sidecar note: %+v", got)
	}
	if got := load("leaf").Node.Probe; got == nil || *got != *inline {
		t.Fatalf("invalid entry replaced inline probe: %+v", got)
	}
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	contract, prompt, err := tree.BuildNodeContext("parent")
	if err != nil || contract.Node.Probe != nil || contract.Node.Children[0].Probe != nil ||
		strings.Contains(prompt, "sidecar parent note") || strings.Contains(prompt, inline.Note) {
		t.Fatalf("probe leaked into agent data: %+v, %s, %v", contract, prompt, err)
	}
	if err := os.WriteFile(sidecar, []byte(`{"nodes":{"leaf":{"status":"probed","note":"sidecar leaf note"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := load("leaf").Node.Probe; got == nil || got.Note != "sidecar leaf note" {
		t.Fatalf("drill-down failed to overlay note: %+v", got)
	}
	if err := os.WriteFile(sidecar, []byte("invalid json"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := load("leaf").Node.Probe; got == nil || *got != *inline {
		t.Fatalf("invalid sidecar replaced inline probe: %+v", got)
	}
}

func TestTopologyHTTPProjection(t *testing.T) {
	dir := newTopologyRepo(t)
	tree := topology.Topology{
		Nodes: []topology.Node{
			{ID: "caller", Name: "Caller", Kind: "client", Summary: "Sends notifications"},
			{ID: "container", Name: "Parent", Summary: "Groups consumers", Children: []topology.Node{{ID: "child", Name: "Child", Summary: "Receives notifications"}}},
		},
		Edges: []topology.Edge{
			{From: "caller", To: "child", Layer: "calls", Direction: "roundtrip", Label: "Request", Response: "Reply"},
			{From: "caller", To: "child", Layer: "data", Label: "Notification"},
		},
	}
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, topology.JSONFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	tasks, err := manager.New(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	repos, err := OpenRecentRepos(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, tasks, repos)
	get := func(query string) manager.TopologyView {
		t.Helper()
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/topology?workdir="+url.QueryEscape(dir)+query, nil))
		var view manager.TopologyView
		if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil || res.Code != http.StatusOK || view.Valid == nil || !*view.Valid {
			t.Fatalf("projection response: %s, %v", res.Body, err)
		}
		return view
	}
	root := get("&full=1")
	if len(root.Edges) != 2 || !root.Edges[0].RolledUp || root.Edges[0].To != "container" ||
		len(root.RelatedEdges) != 2 || root.RelatedEdges[0].Response != "Reply" ||
		root.Legend.EdgeLayers["calls"].Label != "calls" {
		t.Fatalf("root projection: %+v", root)
	}
	if len(root.Diagnostics) != 1 || root.Diagnostics[0].Code != "flow_dead_end" || root.Diagnostics[0].NodeID != "child" {
		t.Fatalf("root diagnostics: %+v", root.Diagnostics)
	}
	drill := get("&node_id=container&depth=1")
	if len(drill.Edges) != 2 || drill.Edges[0].RolledUp || drill.Edges[0].To != "child" ||
		len(drill.BoundaryNodes) != 1 || drill.BoundaryNodes[0].Name != "Caller" || drill.BoundaryNodes[0].Kind != "client" {
		t.Fatalf("drill projection: %+v", drill)
	}
}

func TestDirectoryTopologyHTTPNavigationAndSearch(t *testing.T) {
	dir := newTopologyRepo(t)
	if err := os.MkdirAll(filepath.Join(dir, topology.LeavesDir), 0700); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string]string{
		topology.DirJSONFile:                `{"granularity":"leaf","nodes":[{"id":"root","name":"Root","summary":"Architecture","children":[{"id":"module","name":"Module","summary":"Implementation"}]},{"id":"peer","name":"Peer","kind":"external","summary":"Client"}]}`,
		topology.LeavesDir + "/module.json": `{"parent":"module","nodes":[{"id":"leaf","name":"CompilePath","kind":"symbol","code_anchors":[{"path":"source.go","symbols":["CompilePath"],"lines":[[3,3]]}]}],"edges":[{"from":"peer","to":"leaf","direction":"roundtrip"}]}`,
		topology.DirProbeJSONFile:           `{"nodes":{"leaf":{"status":"probed","note":"directory probe"}}}`,
		topology.DirDepsJSONFile: `{"dependencies":[` +
			`{"id":"go","kind":"runtime","name":"go","version":"1.25.0"},` +
			`{"id":"user32","kind":"native_lib","name":"user32.dll","platforms":["windows"],"probeability":"platform_only","consumers":["leaf"]},` +
			`{"id":"yaml","kind":"library","name":"gopkg.in/yaml.v3","version":"v3.0.1","manifest":"go.mod","consumers":["module"]},` +
			`{"id":"git","kind":"cli","name":"git","consumers":["peer"]}]}`,
		"source.go": "package fixture\n\nfunc CompilePath() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tasks, err := manager.New(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	repos, err := OpenRecentRepos(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, tasks, repos)
	get := func(endpoint, query string, value any) {
		t.Helper()
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, endpoint+"?workdir="+url.QueryEscape(dir)+query, nil))
		if err := json.Unmarshal(res.Body.Bytes(), value); err != nil || res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %s, %v", endpoint, res.Code, res.Body, err)
		}
	}
	dependencyIDs := func(deps []topology.Dependency) []string {
		ids := make([]string, len(deps))
		for i := range deps {
			ids[i] = deps[i].ID
		}
		return ids
	}
	dependencyViewIDs := func(views []topology.DependencyView) []string {
		ids := make([]string, len(views))
		for i := range views {
			ids[i] = views[i].ID
		}
		return ids
	}
	var root manager.TopologyView
	get("/api/topology", "&depth=1", &root)
	if root.Layout != "directory" || root.Granularity != "leaf" || root.ShardCount != 1 ||
		len(root.Nodes) != 2 || root.Nodes[0].ChildCount != 1 || root.Nodes[0].LeafCount != 1 ||
		root.Nodes[0].Isolated || len(root.Nodes[0].Children) != 0 || root.Nodes[0].SourceFile != topology.DirJSONFile ||
		len(root.Nodes[0].Shards) != 1 ||
		root.DepsFile != topology.DirDepsJSONFile || root.DependencyCount != 4 || len(root.Dependencies) != 0 {
		t.Fatalf("shallow view: %+v", root)
	}
	var drill manager.TopologyView
	get("/api/topology", "&depth=1&node_id=leaf", &drill)
	if drill.Node == nil || drill.Node.Probe == nil || drill.Node.Probe.Note != "directory probe" ||
		len(drill.Nodes) != 0 || len(drill.Ancestors) != 2 || drill.Ancestors[1].ID != "module" ||
		len(drill.RelatedEdges) != 1 || drill.PeerNames["peer"].Name != "Peer" || !drill.RelatedInside["leaf"] ||
		drill.DependencyCount != 4 || !slices.Equal(dependencyIDs(drill.Dependencies), []string{"go", "user32", "yaml"}) {
		t.Fatalf("detail view: %+v", drill)
	}
	var peer manager.TopologyView
	get("/api/topology", "&depth=1&node_id=peer", &peer)
	if peer.DependencyCount != 4 || !slices.Equal(dependencyIDs(peer.Dependencies), []string{"go", "git"}) {
		t.Fatalf("peer dependencies: %+v", peer)
	}
	type depsPage struct {
		Mode         string                    `json:"mode"`
		Total        int                       `json:"total"`
		Limit        int                       `json:"limit"`
		Offset       int                       `json:"offset"`
		NextOffset   int                       `json:"next_offset"`
		Truncated    bool                      `json:"truncated"`
		DepsByKind   map[string]int            `json:"deps_by_kind"`
		Dependencies []topology.DependencyView `json:"dependencies"`
	}
	var allDeps depsPage
	get("/api/topology/dependencies", "", &allDeps)
	if allDeps.Mode != "deps" || allDeps.Total != 4 || allDeps.Limit != 20 || allDeps.Offset != 0 ||
		len(allDeps.Dependencies) != 4 || allDeps.DepsByKind["native_lib"] != 1 ||
		allDeps.Dependencies[0].SourceFile != topology.DirDepsJSONFile ||
		len(allDeps.Dependencies[1].ConsumerNodes) != 1 || allDeps.Dependencies[1].ConsumerNodes[0].ID != "leaf" {
		t.Fatalf("dependencies endpoint: %+v", allDeps)
	}
	var native depsPage
	get("/api/topology/dependencies", "&kind=native_lib", &native)
	if native.Total != 1 || len(native.Dependencies) != 1 || native.Dependencies[0].ID != "user32" ||
		native.Dependencies[0].Kind != "native_lib" || len(native.Dependencies[0].ConsumerNodes) != 1 ||
		native.Dependencies[0].ConsumerNodes[0].Name != "CompilePath" {
		t.Fatalf("kind-filtered dependencies: %+v", native)
	}
	var keyword depsPage
	get("/api/topology/dependencies", "&q=yaml", &keyword)
	if keyword.Total != 1 || len(keyword.Dependencies) != 1 || keyword.Dependencies[0].ID != "yaml" {
		t.Fatalf("keyword dependencies: %+v", keyword)
	}
	var scoped depsPage
	get("/api/topology/dependencies", "&node_id=peer", &scoped)
	if scoped.Total != 2 || !slices.Equal(dependencyViewIDs(scoped.Dependencies), []string{"go", "git"}) {
		t.Fatalf("node-scoped dependencies: %+v", scoped)
	}
	var paged depsPage
	get("/api/topology/dependencies", "&limit=1&offset=1", &paged)
	if paged.Total != 4 || len(paged.Dependencies) != 1 || paged.Offset != 1 || paged.NextOffset != 2 || !paged.Truncated ||
		paged.Dependencies[0].ID != "user32" {
		t.Fatalf("paged dependencies: %+v", paged)
	}
	for _, query := range []string{"&kind=bogus", "&limit=x", "&offset=-1", "&node_id=missing"} {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/topology/dependencies?workdir="+url.QueryEscape(dir)+query, nil))
		if res.Code != http.StatusBadRequest {
			t.Fatalf("invalid dependencies query %s: HTTP %d, %s", query, res.Code, res.Body)
		}
	}
	missing := httptest.NewRecorder()
	mux.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/api/topology/dependencies", nil))
	if missing.Code != http.StatusBadRequest {
		t.Fatalf("dependencies without workdir: HTTP %d, %s", missing.Code, missing.Body)
	}
	for _, query := range []string{"&q=CompilePath", "&symbol=CompilePath", "&path=source.go&line=3"} {
		var results manager.TopologyQueryResult
		get("/api/topology/search", query, &results)
		if len(results.Matches) != 1 || results.Matches[0].SourceFile != topology.LeavesDir+"/module.json" ||
			len(results.Matches[0].Ancestors) != 2 {
			t.Fatalf("search %s: %+v", query, results)
		}
	}
}
