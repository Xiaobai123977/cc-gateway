package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/workerapi"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type mockAgent struct{}

func (mockAgent) Run(_ context.Context, req runner.Request, emit func(runner.Event)) error {
	emit(runner.Event{Kind: runner.Session, SessionID: "mock-session", Model: req.Model, ThoughtLevel: req.ThoughtLevel, Mode: req.Mode})
	emit(runner.Event{Kind: runner.Result, Summary: "verified", Stats: runner.Stats{Turns: 2}})
	return nil
}

func (mockAgent) Probe(_ context.Context, _ string) (runner.Capabilities, error) {
	return runner.Capabilities{
		AgentName:      "minimax-code",
		AgentVersion:   "0.9.2",
		LoadSession:    true,
		CurrentModel:   "minimax/MiniMax-M4",
		CurrentThought: "high",
		Models: []runner.ModelChoice{
			{ID: "minimax/MiniMax-M4", Name: "M4", EffortOptions: []string{"low", "medium", "high", "max"}},
		},
		ThoughtLevels: []runner.OptionChoice{{Value: "low"}, {Value: "high"}, {Value: "max"}},
	}, nil
}

func TestStreamableHTTPFourTools(t *testing.T) {
	if Version != "2.3.1" {
		t.Fatalf("Version = %q, want 2.3.1", Version)
	}
	tasks, err := manager.New(mockAgent{}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	mux := http.NewServeMux()
	Register(mux, tasks, DefaultCacheKeepalive)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	transport := &sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if got := client.InitializeResult().ServerInfo.Version; got != "2.3.1" {
		t.Fatalf("server version = %q, want 2.3.1", got)
	}
	var previous []byte
	for range 2 {
		tools, err := client.ListTools(ctx, nil)
		if err != nil || len(tools.Tools) != 4 || tools.NextCursor != "" {
			t.Fatalf("expected exactly 4 tools, got: %+v, %v", tools, err)
		}
		for i, name := range []string{"topology", "worker", "wait", "merge"} {
			if tool := tools.Tools[i]; tool.Name != name || !strings.Contains(tool.Description, "cc-gateway") {
				t.Fatalf("tool %d: %+v", i, tool)
			}
		}
		workerSchema, _ := json.Marshal(tools.Tools[1].InputSchema)
		for _, removed := range []string{`"interrupt"`, `"redirect_prompt"`, `"permission_mode"`, `"system_prompt"`, `"config_options"`, `"symlink_paths"`, `"node_id"`, `"node_ids"`} {
			if bytes.Contains(workerSchema, []byte(removed)) {
				t.Fatalf("worker schema still contains removed field %s: %s", removed, workerSchema)
			}
		}
		for _, kept := range []string{`"isolate"`, `"nodes"`, `"stop"`, `"list_capabilities"`} {
			if !bytes.Contains(workerSchema, []byte(kept)) {
				t.Fatalf("worker schema missing %s: %s", kept, workerSchema)
			}
		}
		waitSchema, err := json.Marshal(tools.Tools[2].InputSchema)
		if err != nil || !bytes.Contains(waitSchema, []byte(`"peek"`)) || bytes.Contains(waitSchema, []byte(`"timeout_sec"`)) {
			t.Fatalf("wait input: %s, %v", waitSchema, err)
		}
		mergeSchema, _ := json.Marshal(tools.Tools[3].InputSchema)
		for _, removed := range []string{`"cleanup"`, `"force"`} {
			if bytes.Contains(mergeSchema, []byte(removed)) {
				t.Fatalf("merge schema still contains removed field %s: %s", removed, mergeSchema)
			}
		}
		data, err := json.Marshal(tools)
		if err != nil || previous != nil && !bytes.Equal(previous, data) {
			t.Fatalf("unstable tools/list: %s vs %s, %v", previous, data, err)
		}
		previous = data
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
	var capsRes workerResult
	decode(call("worker", map[string]any{"list_capabilities": true}), &capsRes)
	if capsRes.Capabilities == nil || capsRes.Capabilities.AgentName != "minimax-code" || len(capsRes.Capabilities.Models) != 1 {
		t.Fatalf("capabilities: %+v", capsRes)
	}
	if errRes := call("worker", map[string]any{"list_capabilities": true, "prompt": "conflict"}); !errRes.IsError {
		t.Fatalf("expected conflict error for list_capabilities with prompt: %+v", errRes)
	}
	var start workerResult
	decode(call("worker", map[string]any{
		"workdir": t.TempDir(), "prompt": "mock",
		"model": "minimax/MiniMax-M4", "thought_level": "high", "mode": "default",
	}), &start)
	if start.Model != "minimax/MiniMax-M4" || start.ThoughtLevel != "high" || start.Mode != "default" {
		t.Fatalf("worker start options: %+v", start)
	}
	for _, key := range []string{"timeout_sec", "unknown"} {
		if result := call("wait", map[string]any{"task_id": start.ID, key: 30}); !result.IsError {
			t.Fatalf("wait accepted unknown parameter %q: %+v", key, result)
		}
	}
	var wait waitResult
	decode(call("wait", map[string]any{"task_id": start.ID}), &wait)
	if wait.Status != manager.Idle || wait.ID != start.ID || wait.Summary != "" || len(wait.Completed) != 1 || wait.Completed[0].Summary != "verified" {
		t.Fatalf("wait: %+v", wait)
	}
	var peer workerResult
	decode(call("worker", map[string]any{"workdir": t.TempDir(), "prompt": "peer"}), &peer)
	// Wait for peer to finish too, then verify batch wait returns BOTH in completed!
	decode(call("wait", map[string]any{"task_id": peer.ID}), &wait)
	var batch waitResult
	decode(call("wait", map[string]any{"task_ids": []string{peer.ID, start.ID}}), &batch)
	if batch.ID != start.ID || batch.Summary != "" || len(batch.Completed) != 2 || len(batch.OtherTasks) != 0 {
		t.Fatalf("batch wait should carry completed payloads only in completed[] without duplicating into other_tasks: %+v", batch)
	}
	var resumed workerResult
	decode(call("worker", map[string]any{"task_id": start.ID, "prompt": "finish"}), &resumed)
	if resumed.ID != start.ID || resumed.Status != manager.Running {
		t.Fatalf("continue: %+v", resumed)
	}
	errorResult := call("worker", map[string]any{"task_id": "missing", "stop": true})
	body, _ := json.Marshal(errorResult.StructuredContent)
	if !errorResult.IsError || string(body) != `{"error":"task not found"}` {
		t.Fatalf("tool error: %s", body)
	}
}

func TestDefaultCacheKeepalive(t *testing.T) {
	if got := DefaultCacheKeepalive; got != 170*time.Second {
		t.Fatalf("DefaultCacheKeepalive = %v, want 170s", got)
	}
}

func TestKeepaliveQueryOverride(t *testing.T) {
	var seen time.Duration
	var hasOverride bool
	h := withKeepaliveQuery(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, hasOverride = r.Context().Value(keepaliveContextKey{}).(time.Duration)
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp?keepalive=1500", nil))
	if rec.Code != http.StatusOK || !hasOverride || seen != 1500*time.Second {
		t.Fatalf("valid override: code=%d has=%v seen=%v", rec.Code, hasOverride, seen)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp?keepalive=0", nil))
	if rec.Code != http.StatusOK || !hasOverride || seen != 0 {
		t.Fatalf("disable override: code=%d has=%v seen=%v", rec.Code, hasOverride, seen)
	}

	for _, bad := range []string{"-1", "3601", "abc"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp?keepalive="+bad, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad keepalive=%s: code=%d, want 400", bad, rec.Code)
		}
	}
}

type heldWorker struct {
	requests chan runner.Request
	finish   chan error
}

func (w heldWorker) Run(ctx context.Context, req runner.Request, emit func(runner.Event)) error {
	emit(runner.Event{Kind: runner.Session, SessionID: "test-session"})
	select {
	case w.requests <- req:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-w.finish:
		if err == nil {
			emit(runner.Event{Kind: runner.Result, Summary: "worker finished"})
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestLocalPRThroughMCP(t *testing.T) {
	dir := t.TempDir()
	git := func(root string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	put := func(root, name, data string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git(dir, "init", "-b", "main")
	git(dir, "config", "user.name", "Gateway Test")
	git(dir, "config", "user.email", "gateway@example.invalid")
	put(dir, "alpha/a.go", "package alpha\n")
	put(dir, "beta/b.go", "package beta\n")
	put(dir, "external.md", "base\n")
	tree := topology.Topology{Nodes: []topology.Node{
		{ID: "alpha", Name: "Alpha", Summary: "Reads fixtures", Anchors: []topology.Anchor{{Path: "alpha/a.go"}}},
		{ID: "beta", Name: "Beta", Summary: "Writes fixtures", Anchors: []topology.Anchor{{Path: "beta/b.go"}, {Path: "beta/extra*.md"}}},
		{ID: "docs", Name: "Docs", Summary: "Documents fixtures", Anchors: []topology.Anchor{{Path: "external.md"}}},
	}, Edges: []topology.Edge{
		{From: "alpha", To: "beta", Direction: "roundtrip", Layer: "data"},
		{From: "beta", To: "docs", Direction: "roundtrip", Layer: "data"},
	}}
	config, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(dir, topology.DirJSONFile, string(config))
	git(dir, "add", "-A")
	git(dir, "commit", "-m", "base")
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	executor := heldWorker{requests: make(chan runner.Request, 1), finish: make(chan error)}
	tasks, err := manager.New(executor, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	mux := http.NewServeMux()
	Register(mux, tasks, 150*time.Millisecond)
	workerapi.Register(mux, tasks)
	server := httptest.NewServer(mux)
	defer server.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tasks.ConfigureWorker(server.URL, exe)
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx,
		&sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(name string, args map[string]any, result any) []byte {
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
		return data
	}
	var start workerResult
	call("worker", map[string]any{"task_id": "new", "workdir": dir, "prompt": "fixture",
		"isolate": true, "nodes": []string{"alpha", "beta", "alpha"}}, &start)
	defer func() {
		if _, err := os.Stat(start.WorktreePath); err == nil {
			_, _ = tasks.Interrupt(ctx, start.ID, "")
			_ = tasks.Cleanup(ctx, start.ID, true)
		}
	}()
	if start.WorktreePath == "" || !slices.Equal(start.Nodes, []string{"alpha", "beta"}) {
		t.Fatalf("start: %+v", start)
	}
	var req runner.Request
	select {
	case req = <-executor.requests:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if req.WorkerToken == "" || req.WorkerID != start.ID || strings.Contains(req.SystemPrompt, exe) || !strings.Contains(req.SystemPrompt, "probe.json") {
		t.Fatalf("unexpected worker request: %+v", req)
	}
	workerCall := func(op string, input any, want int) workerapi.WorkerResponse {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		post, err := http.NewRequestWithContext(ctx, http.MethodPost, req.WorkerURL+"/api/worker/"+req.WorkerID+"/"+op, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		post.Header.Set("Authorization", "Bearer "+req.WorkerToken)
		res, err := server.Client().Do(post)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out workerapi.WorkerResponse
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != want {
			t.Fatalf("%s: status=%d response=%+v err=%v", op, res.StatusCode, out, err)
		}
		return out
	}
	put(start.WorktreePath, "alpha/a_test.go", "package alpha\n")
	put(start.WorktreePath, "beta/b.go", "package beta\n\n// updated\n")
	for i := range 52 {
		put(start.WorktreePath, fmt.Sprintf("beta/extra-fixture-%02d.md", i), "new fixture\n")
	}
	put(start.WorktreePath, "external.md", "updated\n")
	put(start.WorktreePath, "scratch.txt", "unowned\n")
	put(start.WorktreePath, topology.DirJSONFile, strings.Replace(string(config), "Writes fixtures", "Writes updated fixtures", 1))
	var candidate struct {
		Node struct{ Summary string }
	}
	call("topology", map[string]any{"task_id": start.ID, "mode": "node", "node_id": "beta"}, &candidate)
	if candidate.Node.Summary != "Writes updated fixtures" {
		t.Fatalf("topology did not read the candidate worktree: %+v", candidate)
	}
	// Blocked by unowned scratch.txt first.
	failed := workerCall("submit", struct{}{}, http.StatusOK)
	if failed.Submission != nil || len(failed.Findings) != 1 || failed.Findings[0].Path != "scratch.txt" {
		t.Fatalf("expected unowned finding: %+v", failed)
	}
	// Pass via probe.json ledger + record test check.
	put(start.WorktreePath, topology.DirProbeJSONFile, `{"checks":[{"name":"go test","status":"passed","note":"ok"}],"passes":{"scratch.txt":{"kind":"unowned_file","note":"Temporary artifact"}}}`)
	submit := workerCall("submit", struct{}{}, http.StatusOK)
	if submit.Submission == nil || !submit.Submission.Submitted || len(submit.Findings) != 0 || len(submit.PassedFindings) != 1 || len(submit.Checks) != 1 {
		t.Fatalf("submission: %+v", submit)
	}
	id := map[string]any{"task_id": start.ID}
	var ping keepaliveResult
	call("wait", id, &ping)
	if ping.Status != "keepalive" || !slices.Equal(ping.TaskIDs, []string{start.ID}) {
		t.Fatalf("wait before round exit: %+v", ping)
	}
	executor.finish <- nil
	if completed, err := tasks.Wait(ctx, []string{start.ID}, 10*time.Second); err != nil || completed.Status != manager.Idle {
		t.Fatalf("round did not finish: %+v, %v", completed, err)
	}
	var ready waitResult
	call("wait", id, &ready)
	if len(ready.Completed) != 1 {
		t.Fatalf("single wait must wrap result in completed[]: %+v", ready)
	}
	done := ready.Completed[0]
	if done.Status != manager.Idle || done.Submitted == nil || !*done.Submitted ||
		done.Summary != "worker finished" || len(done.Checks) != 1 || done.ChecksTotal != 1 || len(done.PassedFindings) != 1 ||
		!slices.Equal(done.TouchedModules, []string{"beta", "docs"}) ||
		len(done.DiffStat) > 4096 || !utf8.ValidString(done.DiffStat) || !strings.Contains(done.DiffStat, "external.md") {
		t.Fatalf("wait: %+v", ready)
	}
	var merged mergeResult
	body := call("merge", id, &merged)
	if merged.Status != "merged" || !merged.Cleaned || git(dir, "rev-parse", "HEAD") != merged.Commit ||
		git(dir, "status", "--porcelain") != "" || len(merged.Checks) != 1 || len(merged.PassedFindings) != 1 {
		t.Fatalf("merge: %+v", merged)
	}
	if merged.FilesChanged == nil || len(*merged.FilesChanged) != 58 || merged.FilesChangedTotal != 0 || merged.FilesChangedTruncated {
		t.Fatalf("merge file summary: %s", body)
	}
}

func TestNonIsolatedTaskWorkerProtocolAndFullAnchorGate(t *testing.T) {
	dir := t.TempDir()
	git := exec.Command("git", "init", "-b", "main")
	git.Dir = dir
	if output, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %s, %v", output, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	executor := heldWorker{requests: make(chan runner.Request, 1), finish: make(chan error)}
	tasks, err := manager.New(executor, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	mux := http.NewServeMux()
	Register(mux, tasks, time.Second)
	workerapi.Register(mux, tasks)
	server := httptest.NewServer(mux)
	defer server.Close()
	const bin = "cc-gateway-test-bin"
	tasks.ConfigureWorker(server.URL, bin)
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx,
		&sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(tool string, args map[string]any, wantError bool, result any) {
		t.Helper()
		out, err := client.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
		if err != nil || out.IsError != wantError {
			t.Fatalf("%s: %+v, %v", tool, out, err)
		}
		if !wantError {
			data, err := json.Marshal(out.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, result); err != nil {
				t.Fatal(err)
			}
		}
	}
	var started workerResult
	call("worker", map[string]any{"task_id": "new", "workdir": dir, "prompt": "Build the initial topology", "isolate": false}, false, &started)
	var request runner.Request
	select {
	case request = <-executor.requests:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if started.WorktreePath != "" || request.WorkerToken == "" || request.WorkerURL != server.URL ||
		request.WorkerBin != bin || request.WorkerID != started.ID ||
		!strings.Contains(request.SystemPrompt, `"$CC_GATEWAY_BIN" worker`) ||
		!strings.Contains(request.SystemPrompt, "worker submit") {
		t.Fatalf("non-isolated worker protocol: %+v %+v", started, request)
	}
	workerCall := func(operation string, input any, want int) workerapi.WorkerResponse {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		post, err := http.NewRequestWithContext(ctx, http.MethodPost, request.WorkerURL+"/api/worker/"+request.WorkerID+"/"+operation, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		post.Header.Set("Authorization", "Bearer "+request.WorkerToken)
		response, err := server.Client().Do(post)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var result workerapi.WorkerResponse
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != want {
			t.Fatalf("%s: HTTP %d, %+v, %v", operation, response.StatusCode, result, err)
		}
		return result
	}
	for name, text := range map[string]string{
		"fixture.go":         "package fixture\n",
		topology.DirJSONFile: `{"nodes":[{"id":"main","name":"Main","summary":"Documents the fixture","code_anchors":[{"path":"fixture.go"},{"path":"missing.go"}]}]}`,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	before := workerCall("submit", struct{}{}, http.StatusOK)
	if before.Submission != nil || len(before.HardErrors) != 0 || len(before.Findings) != 1 ||
		before.Findings[0].Path != "missing.go" || before.Findings[0].Kind != "missing_anchor_file" {
		t.Fatalf("initial submit did not check anchors: %+v", before)
	}
	if err := os.WriteFile(filepath.Join(dir, "missing.go"), []byte("package fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	submitted := workerCall("submit", struct{}{}, http.StatusOK)
	if submitted.Submission == nil || !submitted.Submission.Submitted || len(submitted.Findings) != 0 {
		t.Fatalf("fixed submit: %+v", submitted)
	}
	select {
	case executor.finish <- nil:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wait, err := tasks.Wait(ctx, []string{started.ID}, 5*time.Second)
	if err != nil || wait.Status != manager.Idle {
		t.Fatalf("wait: %+v, %v", wait, err)
	}
	var ready waitResult
	call("wait", map[string]any{"task_id": started.ID}, false, &ready)
	if len(ready.Completed) != 1 || ready.Completed[0].Submitted == nil || !*ready.Completed[0].Submitted {
		t.Fatalf("non-isolated MCP wait lost submission: %+v", ready)
	}
}

func TestWaitReturnsSummaryForUnsubmittedWorktree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, "git", "init", "-b", "main", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("initialize repository: %v\n%s", err, out)
	}
	cmd = exec.CommandContext(ctx, "git", "-C", dir, "-c", "user.name=Gateway Test", "-c", "user.email=test@example.invalid",
		"commit", "--allow-empty", "-m", "base")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create base commit: %v\n%s", err, out)
	}
	tasks, err := manager.New(mockAgent{}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	task, err := worker(ctx, tasks, WorkerArgs{Workdir: dir, Prompt: "fixture", Isolate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tasks.Cleanup(ctx, task.ID, true); err != nil {
			t.Error(err)
		}
	}()
	res, err := wait(ctx, tasks, nil, waitArgs{ID: task.ID}, time.Hour, 0)
	out, ok := res.(waitResult)
	if err != nil || !ok || out.TimedOut || out.Status != manager.Idle || len(out.Completed) != 1 ||
		out.Completed[0].WorktreePath == "" || out.Completed[0].Submitted == nil || *out.Completed[0].Submitted || out.Completed[0].Summary != "verified" {
		t.Fatalf("wait result: %+v, %v", res, err)
	}
}

func TestWaitSendsHeartbeatsAndReturnsOnFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	executor := heldWorker{requests: make(chan runner.Request, 1), finish: make(chan error)}
	tasks, err := manager.New(executor, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	s := newServer(tasks, 20*time.Millisecond, time.Second)
	httpServer := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil))
	defer httpServer.Close()
	progress := make(chan any, 8)
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, &sdk.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) {
			select {
			case progress <- req.Params.ProgressToken:
			default:
			}
		},
	}).Connect(ctx, &sdk.StreamableClientTransport{Endpoint: httpServer.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	task, err := tasks.Start(ctx, manager.StartRequest{Workdir: t.TempDir(), Prompt: "held"})
	if err != nil {
		t.Fatal(err)
	}
	params := &sdk.CallToolParams{Name: "wait", Arguments: map[string]any{"task_id": task.ID}}
	params.SetProgressToken("worker-progress")
	finished := make(chan error, 1)
	go func() {
		result, err := client.CallTool(ctx, params)
		if err != nil {
			finished <- err
			return
		}
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			finished <- err
			return
		}
		var wait waitResult
		err = json.Unmarshal(data, &wait)
		if err == nil && (result.IsError || wait.TimedOut || wait.Status != manager.Failed || len(wait.Completed) != 1 || wait.Completed[0].Summary != "fixture failed") {
			err = fmt.Errorf("unexpected wait result: %s", data)
		}
		finished <- err
	}()
	for range 2 {
		select {
		case token := <-progress:
			if token != "worker-progress" {
				t.Fatalf("wrong progress token: %v", token)
			}
		case err := <-finished:
			t.Fatalf("wait returned before completion: %v", err)
		case <-ctx.Done():
			t.Fatal("no progress notification")
		}
	}
	executor.finish <- errors.New("fixture failed")
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("wait did not return after failure")
	}
}

func TestWaitCacheKeepalive(t *testing.T) {
	executor := heldWorker{requests: make(chan runner.Request, 4), finish: make(chan error)}
	tasks, err := manager.New(executor, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	mux := http.NewServeMux()
	registerHTTP(mux, newServer(tasks, 20*time.Millisecond, 350*time.Millisecond))
	server := httptest.NewServer(mux)
	defer server.Close()
	transport := &sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	progress := make(chan any, 100)
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, &sdk.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) {
			select {
			case progress <- req.Params.ProgressToken:
			default:
			}
		},
	}).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	start := func() string {
		t.Helper()
		s, err := tasks.Start(ctx, manager.StartRequest{Workdir: t.TempDir(), Prompt: "held"})
		if err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	ids := []string{start(), start()}
	for _, token := range []string{"first", "second"} {
		params := &sdk.CallToolParams{Name: "wait", Arguments: map[string]any{"task_ids": ids}}
		params.SetProgressToken(token)
		result, err := client.CallTool(ctx, params)
		if err != nil || result.IsError {
			t.Fatalf("wait %s: %+v, %v", token, result, err)
		}
		got, err := json.Marshal(result.StructuredContent)
		var ping keepaliveResult
		if err := json.Unmarshal(got, &ping); err != nil ||
			ping.Status != "keepalive" || ping.RunningCount != 2 || !slices.Equal(ping.TaskIDs, ids) ||
			ping.Next != cacheKeepaliveNext || len(ping.Tasks) != 2 ||
			ping.Tasks[0].ID != ids[0] || ping.Tasks[1].ID != ids[1] ||
			ping.Tasks[0].Status != manager.Running || ping.Tasks[1].Status != manager.Running {
			t.Fatalf("keepalive %s: %s, %v", token, got, err)
		}
		beats := 0
		for len(progress) > 0 {
			if <-progress == token {
				beats++
			}
		}
		if beats < 2 {
			t.Fatalf("wait %s returned after %d heartbeats, expected a full new keepalive interval", token, beats)
		}
	}
	for _, id := range ids {
		if _, err := tasks.Interrupt(ctx, id, ""); err != nil {
			t.Fatal(err)
		}
	}
	result, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "wait", Arguments: map[string]any{"task_ids": ids}})
	if err != nil || result.IsError {
		t.Fatalf("completed wait: %+v, %v", result, err)
	}
	data, _ := json.Marshal(result.StructuredContent)
	var done waitResult
	if err := json.Unmarshal(data, &done); err != nil || done.Status != manager.Aborted || done.TimedOut || done.ID != ids[0] || done.Summary != "" || len(done.Completed) != 2 {
		t.Fatalf("entry with completed tasks: %s, %v", data, err)
	}
}

func TestWaitPeekAndDisabledCacheKeepalive(t *testing.T) {
	executor := heldWorker{requests: make(chan runner.Request, 2), finish: make(chan error)}
	tasks, err := manager.New(executor, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	task, err := tasks.Start(ctx, manager.StartRequest{Workdir: t.TempDir(), Prompt: "held"})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := tasks.Start(ctx, manager.StartRequest{Workdir: t.TempDir(), Prompt: "peer"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-executor.requests:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	res, err := wait(ctx, tasks, nil, waitArgs{IDs: []string{task.ID, peer.ID}, Peek: true}, time.Hour, DefaultCacheKeepalive)
	if peek, ok := res.(waitResult); err != nil || !ok || !peek.TimedOut || !peek.Status.Active() ||
		peek.Phase == "" || len(peek.OtherTasks) != 1 || peek.OtherTasks[0].ID != peer.ID || peek.DiffStat != "" {
		t.Fatalf("peek: %+v, %v", res, err)
	}
	short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if res, err := wait(short, tasks, nil, waitArgs{ID: task.ID}, time.Hour, 0); !errors.Is(err, context.DeadlineExceeded) || res != nil {
		t.Fatalf("disabled keepalive should let caller cancel while waiting: %+v, %v", res, err)
	}
}
