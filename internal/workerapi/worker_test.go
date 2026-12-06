package workerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
)

type topologyWorker struct{ requests chan runner.Request }

func (worker topologyWorker) Run(ctx context.Context, req runner.Request, _ func(runner.Event)) error {
	worker.requests <- req
	<-ctx.Done()
	return ctx.Err()
}

func TestWorkerTopologyEndpoint(t *testing.T) {
	const gapCount = 32
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(topology.DirJSONFile, `{"nodes":[{"id":"listen","name":"Listen","summary":"Accepts incoming connections","meta":{"entry":true},"code_anchors":[{"path":"server.go"}]}]}`)
	write("server.go", "package fixture\n\nfunc Listen() {}\n")
	for index := range gapCount {
		write(fmt.Sprintf("no-owner-%02d.txt", index), "needs an owner\n")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	executor := topologyWorker{requests: make(chan runner.Request, 1)}
	tasks, err := manager.New(executor, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	mux := http.NewServeMux()
	Register(mux, tasks)
	tasks.ConfigureWorker("http://127.0.0.1:8765", "test-cc-gateway")
	task, err := tasks.Start(ctx, manager.StartRequest{Workdir: dir, Prompt: "Query the fixture"})
	if err != nil {
		t.Fatal(err)
	}
	var token string
	select {
	case req := <-executor.requests:
		token = req.WorkerToken
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if token == "" {
		t.Fatal("fixture worker did not receive a token")
	}
	const local = "127.0.0.1:12345"
	request := func(operation, body, remote, origin, auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/worker/"+task.ID+"/"+operation, strings.NewReader(body))
		req.RemoteAddr = remote
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", auth)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, req)
		return response
	}
	for _, test := range []struct {
		name, body, remote, origin, auth string
		status                           int
	}{
		{"non-loopback", `{}`, "192.0.2.1:12345", "", "Bearer " + token, http.StatusForbidden},
		{"browser origin", `{}`, local, "http://127.0.0.1:8765", "Bearer " + token, http.StatusForbidden},
		{"missing bearer", `{}`, local, "", "", http.StatusUnauthorized},
		{"invalid bearer", `{}`, local, "", "Bearer invalid", http.StatusForbidden},
		{"workdir override", `{"workdir":"other"}`, local, "", "Bearer " + token, http.StatusBadRequest},
		{"task override", `{"task_id":"` + task.ID + `"}`, local, "", "Bearer " + token, http.StatusBadRequest},
		{"unknown scope field", `{"cwd":"other"}`, local, "", "Bearer " + token, http.StatusBadRequest},
		{"trailing JSON", `{} {}`, local, "", "Bearer " + token, http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			out := request("topology", test.body, test.remote, test.origin, test.auth)
			if out.Code != test.status || strings.Contains(out.Body.String(), token) {
				t.Fatalf("topology request returned HTTP %d, want %d", out.Code, test.status)
			}
		})
	}
	lookup := request("topology", `{"mode":"lookup","path":"server.go","line":3}`, local, "", "Bearer "+token)
	if lookup.Code != http.StatusOK || lookup.Header().Get("Cache-Control") != "no-store" ||
		!bytes.Contains(lookup.Body.Bytes(), []byte(`"mode":"lookup"`)) || !bytes.Contains(lookup.Body.Bytes(), []byte(`"match_kind":"line"`)) {
		t.Fatalf("lookup: HTTP %d, %s", lookup.Code, lookup.Body)
	}
	for _, operation := range []string{"check", "explain"} {
		if out := request(operation, `{}`, local, "", "Bearer "+token); out.Code != http.StatusNotFound {
			t.Fatalf("retired worker route %s returned HTTP %d", operation, out.Code)
		}
	}
	coverage := request("topology", `{"mode":"coverage","limit":1,"offset":2}`, local, "", "Bearer "+token)
	var out manager.TopologyQueryResult
	if err := json.Unmarshal(coverage.Body.Bytes(), &out); err != nil || coverage.Code != http.StatusOK || out.Mode != "coverage" || out.Coverage == nil ||
		out.Coverage.UnownedFiles != gapCount || len(out.Coverage.Gaps) != 1 || out.Coverage.Offset != 2 || out.Coverage.NextOffset != 3 {
		t.Fatalf("coverage: HTTP %d, %s, %v", coverage.Code, coverage.Body, err)
	}
	submit := request("submit", `{}`, local, "", "Bearer "+token)
	var preview WorkerResponse
	if err := json.Unmarshal(submit.Body.Bytes(), &preview); err != nil || submit.Code != http.StatusOK || len(preview.BlockingDebt) != gate.WarningPreviewLimit || preview.FindingCount != gapCount || preview.Submission != nil {
		t.Fatalf("submit: HTTP %d, %s, %v", submit.Code, submit.Body, err)
	}
	inspection, err := tasks.Inspect(task.ID, 0)
	if err != nil || inspection.Gate == nil || len(inspection.Gate.BlockingDebt) != gapCount {
		t.Fatalf("stored report lost warnings: %+v, %v", inspection.Gate, err)
	}
	if _, err := tasks.Interrupt(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if out := request("topology", `{}`, local, "", "Bearer "+token); out.Code != http.StatusForbidden {
		t.Fatalf("ended worker round was authorized: HTTP %d", out.Code)
	}
}
