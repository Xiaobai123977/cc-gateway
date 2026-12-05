package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/topology"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPTopologyToolAndWorkerCLI(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		topology.JSONFile: `{"granularity":"leaf","nodes":[{"id":"server","name":"Server","description":"not part of the shallow response","children":[{"id":"listen","name":"Listen","summary":"Accepts connections","code_anchors":[{"path":"server.go","symbols":["Server.Listen"]}]}]}]}`,
		"server.go":       "package fixture\n\ntype Server struct{}\n\nfunc (Server) Listen() {}\n",
		"notes.txt":       "This file has no owner.\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tasks, err := manager.NewWithData(mockClaude{}, "", t.TempDir())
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
	query := func(args map[string]any, target any) []byte {
		t.Helper()
		args["workdir"] = dir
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
	if shallow.Mode != "shallow" || shallow.Stats.Granularity != "leaf" || shallow.Stats.TotalNodes != 2 ||
		len(shallow.Nodes) != 1 || shallow.Nodes[0].ID != "server" || !shallow.Nodes[0].HasChildren {
		t.Fatalf("default query: %s", data)
	}
	for _, key := range []string{`"children"`, `"code_anchors"`, `"description"`, `"listen"`} {
		if bytes.Contains(data, []byte(key)) {
			t.Fatalf("shallow query included %s: %s", key, data)
		}
	}
	var detail struct {
		Mode string
		Node struct {
			ID        string
			Anchors   []topology.Anchor `json:"code_anchors"`
			Ancestors []topology.NodeRef
		}
	}
	data = query(map[string]any{"mode": "node", "node_id": "listen"}, &detail)
	if detail.Mode != "node" || detail.Node.ID != "listen" || len(detail.Node.Anchors) != 1 || detail.Node.Anchors[0].Path != "server.go" ||
		len(detail.Node.Ancestors) != 1 || detail.Node.Ancestors[0].ID != "server" {
		t.Fatalf("node query: %s", data)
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
		if out.Mode != "coverage" || out.Coverage == nil || out.Coverage.Granularity != "leaf" || out.Coverage.UnownedFiles != 1 ||
			out.Coverage.UnownedBlocks != 1 || out.Coverage.Total != 2 || out.Coverage.Offset != offset || len(out.Coverage.Gaps) != 1 ||
			out.Coverage.NextOffset != 1-offset {
			t.Fatalf("coverage page %d: %s", offset, data)
		}
	}
	for _, args := range []map[string]any{{}, {"workdir": dir, "task_id": "ignored"}, {"workdir": dir, "mode": "invalid"}} {
		out, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "topology", Arguments: args})
		if err != nil || !out.IsError {
			t.Fatalf("accepted invalid topology arguments %v: %+v, %v", args, out, err)
		}
	}
}
