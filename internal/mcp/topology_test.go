package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/topology"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPTopologyToolAndWorkerCLI(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, topology.Dir), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		topology.DirJSONFile:      `{"auxiliary_paths":["go.mod"],"nodes":[{"id":"server","name":"Server","description":"not part of the shallow response","children":[{"id":"listen","name":"Listen","summary":"Accepts connections","meta":{"entry":true},"code_anchors":[{"path":"server.go","symbols":["Server.Listen"]}]},{"id":"store","name":"Store","summary":"Persists records"}]}]}`,
		topology.DirDepsJSONFile:  `{"dependencies":[{"id":"go","kind":"runtime","name":"go","version":"1.25.0"},{"id":"sdk","kind":"library","name":"github.com/modelcontextprotocol/go-sdk","version":"v1.8.0","manifest":"go.mod","consumers":["listen"]},{"id":"user32","kind":"native_lib","name":"user32.dll","platforms":["windows"],"probeability":"platform_only","consumers":["server"]},{"id":"git","kind":"cli","name":"git","consumers":["store"]}]}`,
		"server.go":               "package fixture\n\ntype Server struct{}\n\nfunc (Server) Listen() {}\n",
		"go.mod":                  "module fixture\n",
		"notes.txt":               "This file has no owner.\n",
		topology.DirProbeJSONFile: `{"nodes":{"listen":{"status":"probed","note":"Accepted a local test connection"}}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tasks, err := manager.New(mockAgent{}, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	mux := http.NewServeMux()
	Register(mux, tasks, DefaultCacheKeepalive)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx,
		&sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tools, err := client.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 5 || tools.Tools[0].Name != "topology" ||
		!strings.Contains(tools.Tools[0].Description, "dependencies") {
		t.Fatalf("deps must extend the existing topology tool: %+v, %v", tools, err)
	}
	schema, err := json.Marshal(tools.Tools[0].InputSchema)
	if err != nil || !bytes.Contains(schema, []byte(`"kind"`)) || !bytes.Contains(schema, []byte("deps")) {
		t.Fatalf("topology schema lacks deps fields: %s, %v", schema, err)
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
	query := func(args map[string]any, target any) []byte {
		t.Helper()
		if args["mode"] != "schema" {
			args["workdir"] = dir
		}
		out, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "topology", Arguments: args})
		if err != nil || out.IsError {
			t.Fatalf("topology %v: %+v, %v", args, out, err)
		}
		data, err := json.Marshal(out.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, target); err != nil {
			t.Fatal(err)
		}
		return data
	}
	var shallow struct {
		Mode  string
		Stats struct {
			Granularity string
			TotalNodes  int `json:"total_nodes"`
		}
		Nodes []struct {
			ID          string
			HasChildren bool `json:"has_children"`
		}
	}
	data := query(map[string]any{}, &shallow)
	if shallow.Mode != "shallow" || shallow.Stats.TotalNodes != 3 ||
		len(shallow.Nodes) != 3 || shallow.Nodes[0].ID != "server" || !shallow.Nodes[0].HasChildren {
		t.Fatalf("default query: %s", data)
	}
	for _, key := range []string{`"children"`, `"code_anchors"`, `"description"`} {
		if bytes.Contains(data, []byte(key)) {
			t.Fatalf("shallow query included %s: %s", key, data)
		}
	}
	var detail struct {
		Mode string
		Node struct {
			ID                    string
			Anchors               []topology.Anchor `json:"code_anchors"`
			Ancestors             []topology.NodeRef
			Dependencies          []topology.Dependency `json:"dependencies"`
			DependenciesTruncated bool                  `json:"dependencies_truncated"`
		}
	}
	data = query(map[string]any{"mode": "node", "node_id": "listen"}, &detail)
	if detail.Mode != "node" || detail.Node.ID != "listen" || len(detail.Node.Anchors) != 1 || detail.Node.Anchors[0].Path != "server.go" ||
		len(detail.Node.Ancestors) != 1 || detail.Node.Ancestors[0].ID != "server" ||
		!slices.Equal(dependencyIDs(detail.Node.Dependencies), []string{"go", "user32", "sdk"}) || detail.Node.DependenciesTruncated {
		t.Fatalf("node query: %s", data)
	}
	var batch manager.TopologyQueryResult
	data = query(map[string]any{"mode": "node", "node_id": "listen", "node_ids": []string{"store", "listen"}}, &batch)
	if batch.Node != nil || len(batch.NodeDetails) != 2 || batch.NodeDetails[0].ID != "listen" ||
		batch.NodeDetails[1].ID != "store" || batch.NodeDetails[0].Probe == nil || batch.NodeDetails[0].Probe.Status != "probed" {
		t.Fatalf("batch node query: %s", data)
	}
	var contract manager.TopologyQueryResult
	data = query(map[string]any{"mode": "schema"}, &contract)
	if contract.Mode != "schema" || !bytes.Contains(contract.Schema, []byte(`"roundtrip"`)) {
		t.Fatalf("schema without repository: %s", data)
	}
	var allDeps manager.TopologyQueryResult
	data = query(map[string]any{"mode": "deps"}, &allDeps)
	if allDeps.Mode != "deps" || allDeps.Total != 4 || len(allDeps.Dependencies) != 4 ||
		!slices.Equal(dependencyViewIDs(allDeps.Dependencies), []string{"go", "user32", "sdk", "git"}) ||
		allDeps.Dependencies[0].SourceFile != topology.DirDepsJSONFile ||
		allDeps.DepsByKind["runtime"] != 1 || allDeps.DepsByKind["native_lib"] != 1 ||
		allDeps.DepsByKind["library"] != 1 || allDeps.DepsByKind["cli"] != 1 ||
		len(allDeps.Dependencies[1].ConsumerNodes) != 1 || allDeps.Dependencies[1].ConsumerNodes[0].ID != "server" {
		t.Fatalf("deps query: %s", data)
	}
	var scoped manager.TopologyQueryResult
	data = query(map[string]any{"mode": "deps", "node_id": "listen"}, &scoped)
	if scoped.Total != 3 || !slices.Equal(dependencyViewIDs(scoped.Dependencies), []string{"go", "user32", "sdk"}) {
		t.Fatalf("node-scoped deps: %s", data)
	}
	var libraries manager.TopologyQueryResult
	data = query(map[string]any{"mode": "deps", "kind": "library"}, &libraries)
	if libraries.Total != 1 || len(libraries.Dependencies) != 1 || libraries.Dependencies[0].ID != "sdk" ||
		libraries.DepsByKind["native_lib"] != 1 {
		t.Fatalf("kind-filtered deps: %s", data)
	}
	var keyword manager.TopologyQueryResult
	data = query(map[string]any{"mode": "deps", "query": "user32"}, &keyword)
	if keyword.Total != 1 || len(keyword.Dependencies) != 1 || keyword.Dependencies[0].ID != "user32" ||
		len(keyword.Dependencies[0].ConsumerNodes) != 1 || keyword.Dependencies[0].ConsumerNodes[0].Name != "Server" {
		t.Fatalf("keyword deps: %s", data)
	}
	var page manager.TopologyQueryResult
	data = query(map[string]any{"mode": "deps", "limit": 2, "offset": 1}, &page)
	if page.Total != 4 || len(page.Dependencies) != 2 || page.NextOffset != 3 || !page.Truncated ||
		!slices.Equal(dependencyViewIDs(page.Dependencies), []string{"user32", "sdk"}) {
		t.Fatalf("paged deps: %s", data)
	}
	for _, lookup := range []struct {
		kind string
		args map[string]any
	}{
		{"path", map[string]any{"path": "server.go"}},
		{"line", map[string]any{"path": "server.go", "line": 5}},
		{"symbol", map[string]any{"symbol": "Listen"}},
		{"query", map[string]any{"query": "connections"}},
	} {
		lookup.args["mode"], lookup.args["limit"] = "lookup", 1
		var out struct{ Mode string }
		data := query(lookup.args, &out)
		if out.Mode != "lookup" || !bytes.Contains(data, []byte(`"match_kind":"`+lookup.kind+`"`)) ||
			!bytes.Contains(data, []byte(`"id":"listen"`)) {
			t.Fatalf("%s lookup: %s", lookup.kind, data)
		}
	}
	for offset := range 2 {
		var out manager.TopologyQueryResult
		data := query(map[string]any{"mode": "coverage", "limit": 1, "offset": offset}, &out)
		if out.Mode != "coverage" || out.Coverage == nil || out.Coverage.UnownedFiles != 1 ||
			out.Coverage.Total != 1 || out.Coverage.Offset != offset || len(out.Coverage.Gaps) != 1-offset ||
			out.Coverage.NextOffset != 0 {
			t.Fatalf("coverage page %d: %s", offset, data)
		}
	}
	var filtered manager.TopologyQueryResult
	query(map[string]any{"mode": "coverage", "quadrant": "unowned_active", "limit": 1}, &filtered)
	if filtered.Coverage == nil || len(filtered.Coverage.Files) != 1 || filtered.Coverage.Files[0].Path != "notes.txt" ||
		len(filtered.Coverage.Gaps) != 1 || filtered.Coverage.Gaps[0].Kind != "unowned_file" {
		t.Fatalf("filtered coverage: %+v", filtered.Coverage)
	}
	// Cross-mode optional parameters are ignored instead of rejected.
	for _, args := range []map[string]any{
		{"workdir": dir, "kind": "library"},
		{"workdir": dir, "mode": "deps", "depth": 2},
		{"workdir": dir, "mode": "deps", "path": "server.go"},
	} {
		out, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "topology", Arguments: args})
		if err != nil || out.IsError {
			t.Fatalf("rejected cross-mode optional arguments %v: %+v, %v", args, out, err)
		}
	}
	for _, args := range []map[string]any{
		{"workdir": dir, "mode": "coverage", "quadrant": "unknown"}, {}, {"workdir": dir, "task_id": "ignored"}, {"workdir": dir, "mode": "invalid"},
		{"workdir": dir, "mode": "deps", "kind": "bogus"},
	} {
		out, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "topology", Arguments: args})
		if err != nil || !out.IsError {
			t.Fatalf("accepted invalid topology arguments %v: %+v, %v", args, out, err)
		}
	}
}
