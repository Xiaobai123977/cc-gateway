package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/mcp"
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

func TestStdioBridge(t *testing.T) {
	tasks, err := manager.New(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	repos, err := web.OpenRecentRepos(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mcp.Register(mux, tasks)
	web.Register(mux, tasks, repos)
	server := httptest.NewServer(localRequests(mux, true))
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
	tools, err := client.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 10 {
		t.Fatalf("bridge tool list: %+v, %v", tools, err)
	}
	out, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "task_list", Arguments: map[string]any{}})
	if err != nil || out.IsError || out.StructuredContent == nil {
		t.Fatalf("bridge result: %+v, %v", out, err)
	}
}

func TestLocalOrigin(t *testing.T) {
	handler := localRequests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), true)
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
