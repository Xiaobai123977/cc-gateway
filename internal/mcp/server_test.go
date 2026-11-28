package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
			if err != nil || len(tools.Tools) != 6 {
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
			var started started
			decode(call("task_start", map[string]any{"workdir": t.TempDir(), "prompt": "mock"}), &started)
			var wait manager.WaitResult
			decode(call("task_wait", map[string]any{"task_id": started.ID}), &wait)
			if wait.Status != manager.Idle || wait.FinalResult != "verified" || wait.SessionID != "mock-session" || wait.Turns != 2 {
				t.Fatalf("wait: %+v", wait)
			}
			var list listed
			decode(call("task_list", map[string]any{"status_filter": "idle"}), &list)
			if len(list.Tasks) == 0 || list.Tasks[0].ID != started.ID {
				t.Fatalf("list: %+v", list)
			}
			var detail manager.Inspection
			decode(call("task_inspect", map[string]any{"task_id": started.ID, "tail": 2}), &detail)
			if len(detail.Events) != 2 || detail.Events[0].Kind != runner.Result {
				t.Fatalf("inspect: %+v", detail)
			}
			var resume continued
			decode(call("task_continue", map[string]any{"task_id": started.ID, "prompt": "finish"}), &resume)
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
