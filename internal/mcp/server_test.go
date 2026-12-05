package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/web"
	"cc-gateway/internal/worktree"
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
	Register(mux, tasks, DefaultCacheKeepalive)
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
			if got := client.InitializeResult().ServerInfo.Version; got != "0.9.0" {
				t.Fatalf("server version = %q", got)
			}
			var previous []byte
			for range 2 {
				tools, err := client.ListTools(ctx, nil)
				if err != nil || len(tools.Tools) != 5 || tools.NextCursor != "" {
					t.Fatalf("tools: %+v, %v", tools, err)
				}
				for i, name := range []string{"topology", "worker", "wait", "verify", "merge"} {
					if tool := tools.Tools[i]; tool.Name != name || !strings.Contains(tool.Description, "cc-gateway") {
						t.Fatalf("tool %d: %+v", i, tool)
					}
				}
				waitSchema, err := json.Marshal(tools.Tools[2].InputSchema)
				if err != nil || !bytes.Contains(waitSchema, []byte(`"peek"`)) || bytes.Contains(waitSchema, []byte(`"timeout_sec"`)) {
					t.Fatalf("wait input: %s, %v", waitSchema, err)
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
			var start workerResult
			decode(call("worker", map[string]any{"workdir": t.TempDir(), "prompt": "mock"}), &start)
			for _, key := range []string{"timeout_sec", "unknown"} {
				if result := call("wait", map[string]any{"task_id": start.ID, key: 30}); !result.IsError {
					t.Fatalf("wait accepted unknown parameter %q: %+v", key, result)
				}
			}
			var wait waitResult
			decode(call("wait", map[string]any{"task_id": start.ID}), &wait)
			if wait.Status != manager.Idle || wait.ID != start.ID || wait.Summary != "verified" {
				t.Fatalf("wait: %+v", wait)
			}
			var peer workerResult
			decode(call("worker", map[string]any{"workdir": t.TempDir(), "prompt": "peer"}), &peer)
			decode(call("wait", map[string]any{"task_ids": []string{peer.ID, start.ID}}), &wait)
			if wait.ID != start.ID || len(wait.OtherTasks) != 1 || wait.OtherTasks[0].ID != peer.ID {
				t.Fatalf("batch wait: %+v", wait)
			}
			var resumed workerResult
			decode(call("worker", map[string]any{"task_id": start.ID, "prompt": "finish"}), &resumed)
			if resumed.ID != start.ID || resumed.Status != manager.Running {
				t.Fatalf("continue: %+v", resumed)
			}
			errorResult := call("worker", map[string]any{"task_id": "missing", "interrupt": true})
			body, _ := json.Marshal(errorResult.StructuredContent)
			if !errorResult.IsError || string(body) != `{"error":"task not found"}` {
				t.Fatalf("tool error: %s", body)
			}
		})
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

func TestMCPVerifyCommand(t *testing.T) {
	count := os.Getenv("CCG_MCP_TEST_COUNT")
	if count == "" {
		return
	}
	f, err := os.OpenFile(count, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("run\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("external.md")
	if err != nil || string(data) == "break\n" {
		t.Fatal("fixture check failed near", filepath.Join(os.Getenv("CCG_MCP_TEST_DATA"), "verify-logs", "private.log"), err)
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
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	count := filepath.Join(t.TempDir(), "runs")
	dataDir := filepath.Join(t.TempDir(), "cc-gateway-data")
	t.Setenv("CCG_MCP_TEST_COUNT", count)
	t.Setenv("CCG_MCP_TEST_DATA", dataDir)
	step := topology.VerifyStep{Name: "shared check", Argv: []string{exe, "-test.run=^TestMCPVerifyCommand$"}}
	tree := topology.Topology{Nodes: []topology.Node{
		{ID: "alpha", Name: "Alpha", Summary: "Reads fixtures", Description: strings.Repeat("Long description. ", 1100),
			Anchors: []topology.Anchor{{Path: "alpha/a.go"}}, Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{step}}},
		{ID: "beta", Name: "Beta", Summary: "Writes fixtures",
			Anchors: []topology.Anchor{{Path: "beta/b.go"}, {Path: "beta/extra*.md"}}, Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{step}}},
		{ID: "docs", Name: "Docs", Summary: "Documents fixtures", Anchors: []topology.Anchor{{Path: "external.md"}}},
	}, Edges: []topology.Edge{
		{From: "alpha", To: "beta", Direction: "roundtrip", Layer: "data"},
		{From: "beta", To: "docs", Direction: "roundtrip", Layer: "data"},
	}}
	config, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(dir, topology.JSONFile, string(config))
	git(dir, "add", "-A")
	git(dir, "commit", "-m", "base")
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	executor := heldWorker{requests: make(chan runner.Request, 1), finish: make(chan error)}
	tasks, err := manager.NewWithData(executor, "", dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	mux := http.NewServeMux()
	Register(mux, tasks, 150*time.Millisecond)
	web.RegisterWorker(mux, tasks)
	server := httptest.NewServer(mux)
	defer server.Close()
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
		"node_id": "alpha", "node_ids": []string{"beta", "alpha"}}, &start)
	defer func() {
		if _, err := os.Stat(start.WorktreePath); err == nil {
			_, _ = tasks.Interrupt(ctx, start.ID, "")
			_ = tasks.Cleanup(ctx, start.ID, true)
		}
	}()
	if start.WorktreePath == "" || !slices.Equal(start.NodeIDs, []string{"alpha", "beta"}) || start.ContextWarning == "" {
		t.Fatalf("start: %+v", start)
	}
	var req runner.Request
	select {
	case req = <-executor.requests:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if req.WorkerToken == "" || req.WorkerID != start.ID || len(req.SystemPrompt) > 16<<10 ||
		!strings.Contains(req.SystemPrompt, "alpha/a.go") || !strings.Contains(req.SystemPrompt, "beta/b.go") ||
		strings.Contains(req.SystemPrompt, "Long description. ") || strings.Contains(req.SystemPrompt, exe) {
		t.Fatalf("generated worker configuration: settings=%q prompt length=%d", req.SettingsPath, len(req.SystemPrompt))
	}
	if _, err := os.Stat(req.SettingsPath); err != nil {
		t.Fatal(err)
	}
	if status := git(start.WorktreePath, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("worker settings polluted status: %s", status)
	}
	workerCall := func(op string, input web.WorkerInput, want int) web.WorkerResponse {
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
		var out web.WorkerResponse
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != want {
			t.Fatalf("%s: status=%d response=%+v err=%v", op, res.StatusCode, out, err)
		}
		return out
	}
	check := func(file, outside string) {
		t.Helper()
		out := workerCall("check", web.WorkerInput{File: file, Cwd: req.Workdir}, http.StatusOK)
		if out.OutsideScope != outside {
			t.Fatalf("hook %s: %+v", file, out)
		}
	}
	check("alpha/a_test.go", "")
	check("beta/b.go", "")
	check("external.md", "external.md")
	put(start.WorktreePath, "alpha/a_test.go", "package alpha\n")
	put(start.WorktreePath, "beta/b.go", "package beta\n\n// updated\n")
	for i := range 52 {
		put(start.WorktreePath, fmt.Sprintf("beta/extra-fixture-%02d.md", i), "new fixture\n")
	}
	put(start.WorktreePath, topology.JSONFile, strings.Replace(string(config), "Writes fixtures", "Writes updated fixtures", 1))
	var candidate struct {
		Node struct{ Summary string }
	}
	call("topology", map[string]any{"task_id": start.ID, "mode": "node", "node_id": "beta"}, &candidate)
	if candidate.Node.Summary != "Writes updated fixtures" {
		t.Fatalf("topology did not read the candidate worktree: %+v", candidate)
	}
	put(start.WorktreePath, "external.md", "break\n")
	failed := workerCall("submit", web.WorkerInput{}, http.StatusOK)
	if failed.Submission == nil || failed.Submission.Submitted || failed.Submission.VerifyStatus != "failed" ||
		len(failed.Warnings) != 2 {
		t.Fatalf("failed submission: %+v", failed)
	}
	if !slices.ContainsFunc(failed.Warnings, func(w gate.Warning) bool {
		detail := strings.Join(w.Evidence, "\n")
		return w.Code == "verify_failed" && strings.Contains(w.Message, "shared check") &&
			strings.Contains(detail, "Command:") && strings.Contains(detail, "fixture check failed") &&
			strings.Contains(detail, "<gateway-data>") && !strings.Contains(detail, "verify-logs") && !strings.Contains(detail, "log_run=")
	}) {
		t.Fatalf("missing redacted inline diagnostics: %+v", failed.Warnings)
	}
	log, err := tasks.OpenVerifyLog(start.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(log)
	_ = log.Close()
	if err != nil || !bytes.Contains(data, []byte(filepath.Join(dataDir, "verify-logs"))) {
		t.Fatalf("original log: %q, %v", data, err)
	}
	const reason = "The fixture documents the new test behavior."
	workerCall("explain", web.WorkerInput{File: "external.md", Reason: reason}, http.StatusOK)
	check("external.md", "")
	put(start.WorktreePath, "external.md", "updated\n")
	submit := workerCall("submit", web.WorkerInput{}, http.StatusOK)
	if submit.Submission == nil || !submit.Submission.Submitted || len(submit.Warnings) != 1 ||
		submit.Warnings[0].Status != "open" || submit.Warnings[0].WorkerReason != reason {
		t.Fatalf("submission: %+v", submit)
	}
	id := map[string]any{"task_id": start.ID}
	var ping keepaliveResult
	call("wait", id, &ping)
	if ping.Status != "keepalive" || !slices.Equal(ping.TaskIDs, []string{start.ID}) {
		t.Fatalf("wait before round exit: %+v", ping)
	}
	executor.finish <- nil
	if completed, err := tasks.Wait(ctx, start.ID, 10*time.Second); err != nil || completed.Status != manager.Idle {
		t.Fatalf("round did not finish: %+v, %v", completed, err)
	}
	var ready waitResult
	call("wait", id, &ready)
	if ready.Status != manager.Idle || ready.Submitted == nil || !*ready.Submitted ||
		ready.Summary != "" ||
		ready.Unresolved == nil || *ready.Unresolved || ready.VerifyStatus != "passed" ||
		len(ready.WorkerReasons) != 1 || ready.WorkerReasons[0].Reason != reason ||
		len(ready.DiffStat) > 1024 || !utf8.ValidString(ready.DiffStat) || !strings.HasSuffix(ready.DiffStat, "...") ||
		!strings.Contains(ready.DiffStat, "beta/b.go") || !strings.Contains(ready.DiffStat, "Untracked files:\nalpha/a_test.go\nbeta/extra-fixture-00.md") ||
		strings.Contains(ready.DiffStat, worktree.WorkerSettingsPath) {
		t.Fatalf("wait: %+v", ready)
	}
	workerCall("explain", web.WorkerInput{File: "external.md", Reason: reason}, http.StatusForbidden)
	var verified verifyResult
	call("verify", id, &verified)
	if !verified.Cached || len(verified.Steps) != 1 || verified.VerifyStatus != "passed" ||
		len(verified.Warnings) != 1 || verified.Warnings[0].WorkerReason != reason {
		t.Fatalf("verify: %+v", verified)
	}
	defaultPlan := verified.PlanHash
	call("verify", map[string]any{"task_id": start.ID, "verify_steps": []topology.VerifyStep{
		{Name: "additional check", Argv: []string{exe, "-test.run=^$"}},
	}}, &verified)
	if verified.Cached || verified.PlanHash == defaultPlan || verified.VerifyStatus != "passed" {
		t.Fatalf("additional plan: %+v", verified)
	}
	var blocked mergeResult
	call("merge", id, &blocked)
	if blocked.Status != "warnings_open" || blocked.OpenWarningCount != 1 || len(blocked.OpenWarnings) != 1 || blocked.OpenWarnings[0].WorkerReason != reason {
		t.Fatalf("merge without approval: %+v", blocked)
	}
	var merged mergeResult
	body := call("merge", map[string]any{"task_id": start.ID, "approve_worker_reasons": true}, &merged)
	if merged.Status != "merged" || !merged.Cleaned || git(dir, "rev-parse", "HEAD") != merged.Commit ||
		git(dir, "status", "--porcelain") != "" {
		t.Fatalf("merge: %+v", merged)
	}
	if merged.IncrementalVerify == nil || merged.IncrementalVerify.Status != "skipped" ||
		merged.IncrementalVerify.Reason != "already_covered" || merged.ReusedVerify == nil ||
		len(merged.ReusedVerify.Steps) != 1 || !merged.ReusedVerify.Steps[0].Passed {
		t.Fatalf("merge evidence: reused=%+v incremental=%+v", merged.ReusedVerify, merged.IncrementalVerify)
	}
	if merged.FilesChanged == nil || len(*merged.FilesChanged) != 50 || merged.FilesChangedTotal != 56 || !merged.FilesChangedTruncated {
		t.Fatalf("merge file summary: %s", body)
	}
	for _, field := range []string{`"contract"`, `"patch"`, `"gate_report"`} {
		if bytes.Contains(body, []byte(field)) {
			t.Fatalf("merge result leaked field %s: %s", field, body)
		}
	}
	if data, err := os.ReadFile(count); err != nil || string(data) != "run\nrun\n" {
		t.Fatalf("verification ran more than once per snapshot: %q, %v", data, err)
	}
	if output := git(dir, "ls-tree", "-r", "--name-only", "HEAD"); strings.Contains(output, ".cc-gateway-worker.json") {
		t.Fatalf("worker settings were merged: %s", output)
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
	tasks, err := manager.NewWithData(executor, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	mux := http.NewServeMux()
	Register(mux, tasks, time.Second)
	web.RegisterWorker(mux, tasks)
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
		!strings.Contains(request.SystemPrompt, "Do not inspect the gateway installation, source, or data directories.") ||
		!strings.Contains(request.SystemPrompt, `"$CC_GATEWAY_BIN" worker`) ||
		!strings.Contains(request.SystemPrompt, "worker submit") || !strings.Contains(request.SystemPrompt, "worker explain --warning") {
		t.Fatalf("non-isolated worker protocol: %+v %+v", started, request)
	}
	settings, err := os.ReadFile(request.SettingsPath)
	if err != nil || !bytes.Contains(settings, []byte(`"mcp__cc-gateway__*"`)) || bytes.Contains(settings, []byte(`"hooks"`)) {
		t.Fatalf("non-isolated settings: %s, %v", settings, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("non-isolated settings polluted repository: %v", err)
	}
	workerCall := func(operation string, input web.WorkerInput, want int) web.WorkerResponse {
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
		var result web.WorkerResponse
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != want {
			t.Fatalf("%s: HTTP %d, %+v, %v", operation, response.StatusCode, result, err)
		}
		return result
	}
	for name, text := range map[string]string{
		"fixture.go":      "package fixture\n",
		topology.JSONFile: `{"verify":{"steps":[{"name":"Draft plan","argv":["cc-gateway-test-missing-command"]}]},"nodes":[{"id":"main","name":"Main","summary":"Documents the fixture","code_anchors":[{"path":"fixture.go","symbols":["Deferred"]}]}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	workerCall("explain", web.WorkerInput{File: "fixture.go", Reason: "Not a scoped edit"}, http.StatusBadRequest)
	before := workerCall("submit", web.WorkerInput{}, http.StatusOK)
	if before.Submission == nil || before.Submission.Submitted || before.Submission.VerifyStatus != "skipped" ||
		len(before.HardErrors) != 0 || len(before.Warnings) != 1 ||
		before.Warnings[0].Target != "anchor:main:fixture.go#Deferred" || before.Warnings[0].Fingerprint == "" {
		t.Fatalf("initial submit did not check anchors: %+v", before)
	}
	warn := before.Warnings[0]
	const reason = "The optional build is unavailable in the fixture."
	workerCall("explain", web.WorkerInput{Warning: warn.ID, Reason: reason}, http.StatusOK)
	submitted := workerCall("submit", web.WorkerInput{}, http.StatusOK)
	if submitted.Submission == nil || !submitted.Submission.Submitted || len(submitted.Submission.Reasons) != 1 {
		t.Fatalf("explained submit: %+v", submitted)
	}
	select {
	case executor.finish <- nil:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wait, err := tasks.Wait(ctx, started.ID, 5*time.Second)
	if err != nil || wait.Status != manager.Idle {
		t.Fatalf("wait: %+v, %v", wait, err)
	}
	if _, err := os.Stat(request.SettingsPath); !os.IsNotExist(err) {
		t.Fatalf("temporary settings were not removed: %v", err)
	}
	var ready waitResult
	call("wait", map[string]any{"task_id": started.ID}, false, &ready)
	if ready.Submitted == nil || !*ready.Submitted || len(ready.WorkerReasons) != 1 {
		t.Fatalf("non-isolated MCP wait lost submission: %+v", ready)
	}
	var verified verifyResult
	call("verify", map[string]any{"task_id": started.ID}, false, &verified)
	if verified.OpenWarningCount != 1 || len(verified.HardErrors) != 0 || len(verified.Warnings) != 1 || len(verified.Steps) != 0 ||
		verified.Warnings[0].Status != "open" || verified.Warnings[0].WorkerReason != reason {
		t.Fatalf("unapproved verify: %+v", verified)
	}
	prior := verified.TreeHash
	call("verify", map[string]any{"task_id": started.ID, "dispositions": []manager.DispositionRequest{
		{WarningID: warn.ID, Action: "ignore", Reason: " "},
	}}, true, nil)
	call("verify", map[string]any{"task_id": started.ID, "approve_worker_reasons": true}, false, &verified)
	if verified.OpenWarningCount != 0 || len(verified.HardErrors) != 0 || len(verified.Warnings) != 1 ||
		verified.Warnings[0].Status != "handled" || verified.TreeHash == prior {
		t.Fatalf("approved verify: %+v", verified)
	}
	stored := topology.LoadProbeDocument(dir).Warnings[warn.ID]
	if stored.Fingerprint != warn.Fingerprint || stored.Reason != reason || stored.Actor != "main_agent" {
		t.Fatalf("persisted reason: %+v", stored)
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
	tasks, err := manager.New(mockClaude{}, "")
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
	if err != nil || !ok || out.TimedOut || out.Status != manager.Idle || out.WorktreePath == "" ||
		out.Submitted == nil || *out.Submitted || out.Summary != "verified" {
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
	task, err := tasks.Start(manager.StartRequest{Workdir: t.TempDir(), Prompt: "held"})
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
		if err == nil && (result.IsError || wait.TimedOut || wait.Status != manager.Failed || wait.Summary != "fixture failed") {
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
	registerTransports(mux, newServer(tasks, 20*time.Millisecond, 350*time.Millisecond))
	server := httptest.NewServer(mux)
	defer server.Close()
	for name, transport := range map[string]sdk.Transport{
		"streamable": &sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true},
		"legacy":     &sdk.SSEClientTransport{Endpoint: server.URL + "/sse"},
	} {
		t.Run(name, func(t *testing.T) {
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
				s, err := tasks.Start(manager.StartRequest{Workdir: t.TempDir(), Prompt: "held"})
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
				want, _ := json.Marshal(map[string]any{
					"status": "keepalive", "running_count": 2, "task_ids": ids, "next": cacheKeepaliveNext,
				})
				if err != nil || !bytes.Equal(got, want) {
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
			if err := json.Unmarshal(data, &done); err != nil || done.Status != manager.Aborted || done.TimedOut || done.ID != ids[0] {
				t.Fatalf("entry with completed tasks: %s, %v", data, err)
			}
		})
	}
}

func TestWaitPeekAndDisabledCacheKeepalive(t *testing.T) {
	executor := heldWorker{requests: make(chan runner.Request, 2), finish: make(chan error)}
	tasks, err := manager.New(executor, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tasks.Close()
	task, err := tasks.Start(manager.StartRequest{Workdir: t.TempDir(), Prompt: "held"})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := tasks.Start(manager.StartRequest{Workdir: t.TempDir(), Prompt: "peer"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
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
