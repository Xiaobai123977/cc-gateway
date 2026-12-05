package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/mcp"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/web"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStdioHelper(t *testing.T) {
	if addr := os.Getenv("CCG_TEST_ADDR"); addr != "" {
		if err := bridge(context.Background(), addr); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
}

type bridgeWorker struct{ finish <-chan struct{} }

func (w bridgeWorker) Run(ctx context.Context, _ runner.Request, emit func(runner.Event)) error {
	select {
	case <-w.finish:
		emit(runner.Event{Kind: runner.Result, Summary: "stdio worker finished"})
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestStdioBridge(t *testing.T) {
	release := make(chan struct{})
	tasks, err := manager.New(bridgeWorker{finish: release}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	repos, err := web.OpenRecentRepos(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mcp.Register(mux, tasks, 150*time.Millisecond)
	web.Register(mux, tasks, repos)
	server := httptest.NewServer(localRequests(mux, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}))
	t.Cleanup(server.Close)

	dashboard, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	dashboard.Body.Close()
	if dashboard.StatusCode != http.StatusOK {
		t.Fatalf("dashboard HTTP %d", dashboard.StatusCode)
	}

	t.Setenv("CCG_TEST_ADDR", strings.TrimPrefix(server.URL, "http://"))
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &sdk.CommandTransport{
		Command: exec.CommandContext(ctx, exe, "-test.run=^TestStdioHelper$"),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if got := client.InitializeResult().ServerInfo.Version; got != "0.9.0" {
		t.Fatalf("bridge version = %q", got)
	}
	tools, err := client.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 5 || tools.NextCursor != "" {
		t.Fatalf("bridge tool list: %+v, %v", tools, err)
	}
	for i, name := range []string{"topology", "worker", "wait", "verify", "merge"} {
		if tools.Tools[i].Name != name || !strings.Contains(tools.Tools[i].Description, "cc-gateway") {
			t.Fatalf("bridge tool %d: %+v", i, tools.Tools[i])
		}
	}
	again, err := client.ListTools(ctx, nil)
	if err != nil || !reflect.DeepEqual(tools, again) {
		t.Fatalf("unstable bridge tool list: %+v, %v", again, err)
	}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out, err := client.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || out.IsError {
			t.Fatalf("bridge %s: %+v, %v", name, out, err)
		}
		data, err := json.Marshal(out.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, topology.JSONFile), []byte(`{"nodes":[{"id":"fixture","name":"Fixture"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if view := call("topology", map[string]any{"workdir": dir}); view["mode"] != "shallow" || view["stats"] == nil {
		t.Fatalf("bridge topology: %+v", view)
	}
	start := call("worker", map[string]any{"workdir": t.TempDir(), "prompt": "stdio smoke"})
	ping := call("wait", map[string]any{"task_id": start["task_id"]})
	if len(ping) != 4 || ping["status"] != "keepalive" || ping["running_count"] != float64(1) ||
		!reflect.DeepEqual(ping["task_ids"], []any{start["task_id"]}) || ping["next"] == "" || ping["next"] == nil {
		t.Fatalf("bridge cache keepalive: %+v", ping)
	}
	close(release)
	if done := call("wait", map[string]any{"task_ids": ping["task_ids"]}); done["status"] != "idle" || done["summary"] != "stdio worker finished" {
		t.Fatalf("bridge completed wait: %+v", done)
	}
}

func TestStdioWaitForwardsProgressAndPings(t *testing.T) {
	identity := &sdk.Implementation{Name: "test", Version: "1"}
	upstream := sdk.NewServer(identity, nil)
	release := make(chan struct{})
	upstream.AddTool(&sdk.Tool{Name: "wait", InputSchema: map[string]any{"type": "object"}},
		func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			token := req.Params.GetProgressToken()
			if token == nil {
				t.Error("wait must request upstream progress")
			}
			if err := req.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{ProgressToken: token, Progress: 1}); err != nil {
				return nil, err
			}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "finished"}}}, nil
		})
	mux := http.NewServeMux()
	mux.Handle("/mcp", sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return upstream }, nil))
	server := httptest.NewServer(mux)
	defer server.Close()
	t.Setenv("CCG_TEST_ADDR", strings.TrimPrefix(server.URL, "http://"))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	progress := make(chan any, 1)
	pings := make(chan struct{}, 1)
	downstream := sdk.NewClient(identity, &sdk.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) {
			progress <- req.Params.ProgressToken
		},
	})
	downstream.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if method == "ping" {
				pings <- struct{}{}
			}
			return next(ctx, method, req)
		}
	})
	client, err := downstream.Connect(ctx, &sdk.CommandTransport{
		Command: exec.CommandContext(ctx, exe, "-test.run=^TestStdioHelper$"),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, withToken := range []bool{true, false} {
		params := &sdk.CallToolParams{Name: "wait"}
		if withToken {
			params.SetProgressToken("original")
		}
		done := make(chan error, 1)
		go func() {
			out, err := client.CallTool(ctx, params)
			if err == nil && out.IsError {
				err = fmt.Errorf("wait failed: %+v", out)
			}
			done <- err
		}()
		if withToken {
			select {
			case token := <-progress:
				if token != "original" {
					t.Fatalf("progress token: %v", token)
				}
			case <-ctx.Done():
				t.Fatal("stdio client did not receive progress")
			}
		} else {
			select {
			case <-pings:
			case <-ctx.Done():
				t.Fatal("stdio client did not receive a keepalive ping")
			}
		}
		release <- struct{}{}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestLocalOrigin(t *testing.T) {
	handler := localRequests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	for _, test := range []struct {
		host, origin string
		code         int
	}{
		{"127.0.0.1:8765", "", 204},
		{"localhost:8765", "http://localhost:8765", 204},
		{"127.0.0.1:8765", "http://example.com", 403},
		{"example.com:8765", "", 403},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://"+test.host+"/", nil)
		if test.origin != "" {
			req.Header.Set("Origin", test.origin)
		}
		handler.ServeHTTP(rec, req)
		if rec.Code != test.code {
			t.Errorf("%+v: status %d", test, rec.Code)
		}
	}
}
