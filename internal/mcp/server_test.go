package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/runner"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type mockClaude struct{}

func (mockClaude) Run(_ context.Context, _ runner.Request, emit func(runner.Event)) error {
	emit(runner.Event{Kind: runner.Session, SessionID: "mock-session"})
	emit(runner.Event{Kind: runner.Result, Summary: "verified", Stats: runner.Stats{Turns: 2}})
	return nil
}

func TestTransports(t *testing.T) {
	tasks, err := manager.New(mockClaude{}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	mux := http.NewServeMux()
	Register(mux, tasks)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	for name, transport := range map[string]sdk.Transport{
		"streamable": &sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp"},
		"legacy":     &sdk.SSEClientTransport{Endpoint: server.URL + "/sse"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, transport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			tools, err := client.ListTools(ctx, nil)
			if err != nil || len(tools.Tools) != 12 {
				t.Fatalf("tools: %+v, %v", tools, err)
			}
			call := func(name string, args map[string]any) *sdk.CallToolResult {
				t.Helper()
				out, err := client.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			decode := func(res *sdk.CallToolResult, target any) {
				t.Helper()
				body, err := json.Marshal(res.StructuredContent)
				if res.IsError || err != nil {
					t.Fatalf("call failed: %s, %v", body, err)
				}
				if err := json.Unmarshal(body, target); err != nil {
					t.Fatal(err)
				}
			}
			var start started
			decode(call("task_start", map[string]any{"workdir": t.TempDir(), "prompt": "mock"}), &start)
			var wait manager.WaitResult
			decode(call("task_wait", map[string]any{"task_id": start.ID}), &wait)
			if wait.Status != manager.Idle || wait.FinalResult != "verified" || wait.SessionID != "mock-session" || wait.Turns != 2 {
				t.Fatalf("wait: %+v", wait)
			}
			var peer started
			decode(call("task_start", map[string]any{"workdir": t.TempDir(), "prompt": "peer"}), &peer)
			decode(call("task_wait", map[string]any{"task_ids": []string{peer.ID, start.ID}}), &wait)
			if wait.ID != start.ID || len(wait.OtherTasks) != 1 || wait.OtherTasks[0].ID != peer.ID {
				t.Fatalf("batch wait: %+v", wait)
			}
			var list listed
			decode(call("task_list", map[string]any{"status_filter": "idle"}), &list)
			if len(list.Tasks) == 0 {
				t.Fatalf("list: %+v", list)
			}
			var detail manager.Inspection
			decode(call("task_inspect", map[string]any{"task_id": start.ID, "tail": 2}), &detail)
			if len(detail.Events) != 2 || detail.Events[0].Kind != runner.Result {
				t.Fatalf("inspect: %+v", detail)
			}
			var resume continued
			decode(call("task_continue", map[string]any{"task_id": start.ID, "prompt": "finish"}), &resume)
			if resume.SessionID != "mock-session" || resume.Status != manager.Running {
				t.Fatalf("continue: %+v", resume)
			}
			errorResult := call("task_interrupt", map[string]any{"task_id": "missing"})
			body, _ := json.Marshal(errorResult.StructuredContent)
			if !errorResult.IsError || string(body) != `{"error":"task not found"}` {
				t.Fatalf("tool error: %s", body)
			}
		})
	}
}

func TestLocalPRThroughMCP(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-b", "main")
	git("config", "user.name", "Gateway Test")
	git("config", "user.email", "gateway@example.invalid")
	if err := os.WriteFile(filepath.Join(dir, "example.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "example_test.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".cc-topology.yaml"), []byte(
		"nodes:\n  - id: example\n    type: process\n    name: Example\n    summary: Receives incoming data\n    code_anchors:\n      - path: example.txt\n    inputs:\n      - {from: external, schema: Message, description: Incoming data}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-m", "base")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tasks, err := manager.New(mockClaude{}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	mux := http.NewServeMux()
	Register(mux, tasks)
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx,
		&sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(name string, args map[string]any, result any) {
		t.Helper()
		out, err := client.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(out.StructuredContent)
		if err != nil || out.IsError {
			t.Fatalf("%s: %s %v", name, data, err)
		}
		if err := json.Unmarshal(data, result); err != nil {
			t.Fatal(err)
		}
	}
	var topology manager.TopologyView
	call("topology_view", map[string]any{"workdir": dir}, &topology)
	if topology.Valid == nil || !*topology.Valid || len(topology.Nodes) != 1 || len(topology.Diagnostics) != 2 ||
		topology.Diagnostics[0].Code != "flow_dead_end" || topology.Diagnostics[0].NodeID != "example" ||
		topology.Diagnostics[1].Code != "unclaimed_sibling_file" || len(topology.Diagnostics[1].Paths) != 1 ||
		topology.Diagnostics[1].Paths[0] != "example_test.txt" {
		t.Fatalf("topology: %+v", topology)
	}
	var start started
	call("task_start", map[string]any{"workdir": dir, "prompt": "fixture", "node_id": "example"}, &start)
	defer func() {
		if start.ID != "" {
			_ = tasks.Cleanup(context.Background(), start.ID, true)
		}
	}()
	if !start.Isolated || start.NodeID != "example" {
		t.Fatalf("task: %+v", start)
	}
	id := map[string]any{"task_id": start.ID}
	var wait manager.WaitResult
	call("task_wait", id, &wait)
	if wait.Status != manager.Idle {
		t.Fatalf("wait: %+v", wait)
	}
	if err := os.WriteFile(filepath.Join(start.WorktreePath, "example.txt"), []byte("updated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var diff manager.DiffResult
	call("task_diff", map[string]any{"task_id": start.ID, "include_patch": true}, &diff)
	if diff.Gate.Passed || !strings.Contains(diff.Patch, "+updated") || len(diff.Gate.Diagnostics) != 2 ||
		diff.OpenWarningCount != 2 || len(diff.HardErrors) != 0 {
		t.Fatalf("diff: %+v", diff)
	}
	candidate := "auxiliary_paths: [example_test.txt]\nnodes:\n  - id: example\n    name: Example\n    summary: Receives updated messages\n    code_anchors: [{path: example.txt}]\nedges:\n  - {from: external, to: example, layer: data}\n"
	if err := os.WriteFile(filepath.Join(start.WorktreePath, ".cc-topology.yaml"), []byte(candidate), 0600); err != nil {
		t.Fatal(err)
	}
	var verified manager.VerifyResult
	call("task_verify", id, &verified)
	if verified.Passed || len(verified.Diagnostics) != 1 || verified.Diagnostics[0].Code != "flow_dead_end" ||
		verified.OpenWarningCount != 1 || verified.Patch != "" {
		t.Fatalf("verify: %+v", verified)
	}
	call("task_verify", map[string]any{"task_id": start.ID, "include_patch": true, "max_bytes": 10}, &verified)
	if !verified.PatchTruncated || len(verified.Patch) > 10 {
		t.Fatalf("verify patch: %+v", verified)
	}
	var handled manager.DiffResult
	call("task_handle_warnings", map[string]any{
		"task_id": start.ID, "dispositions": []map[string]any{
			{"warning_id": verified.Warnings[0].ID, "action": "ignore", "reason": "The example is a terminal consumer."},
		},
	}, &handled)
	if handled.OpenWarningCount != 0 || len(handled.Warnings) != 1 || handled.Warnings[0].Status != "handled" {
		t.Fatalf("handle: %+v", handled)
	}
	var merged manager.ReviewMerge
	call("task_merge", id, &merged)
	if merged.Status != "merged" || !merged.Cleaned || git("rev-parse", "HEAD") != merged.Commit ||
		merged.Gate == nil || !merged.Gate.Passed || len(merged.HandledWarnings) != 1 ||
		merged.HandledWarnings[0].Code != "topology_quality" {
		t.Fatalf("merge: %+v", merged)
	}
	var cleaned cleanupResult
	call("task_cleanup", id, &cleaned)
	if !cleaned.Cleaned || git("status", "--porcelain") != "" {
		t.Fatalf("cleanup: %+v", cleaned)
	}
}
