package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/workerapi"
)

func TestMCPTopologyToolAndWorkerCLI(t *testing.T) {
	const id = "1234567890abcdef"
	const secret = "worker-test-secret"
	for _, test := range []struct {
		mode string
		args []string
		want map[string]any
		json string
	}{
		{"lookup", []string{"--mode", "lookup", "--path", "server.go", "--line", "5", "--limit", "2", "--offset", "1"},
			map[string]any{"mode": "lookup", "path": "server.go", "line": float64(5), "limit": float64(2), "offset": float64(1)},
			`{"mode":"lookup","matches":[{"match_kind":"line"}]}`},
		{"coverage", []string{"--mode", "coverage", "--limit=1", "--offset=2"},
			map[string]any{"mode": "coverage", "limit": float64(1), "offset": float64(2)},
			`{"mode":"coverage","coverage":{"total":3}}`},
		{"node", []string{"--mode", "node", "--node", "server", "--depth", "2"},
			map[string]any{"mode": "node", "node_id": "server", "depth": float64(2)},
			`{"mode":"node","node":{"id":"server"}}`},
		{"batch", []string{"--mode", "node", "--node-id", "server", "--node-ids", "listen,store", "--node-id", "http"},
			map[string]any{"mode": "node", "node_ids": []any{"server", "listen", "store", "http"}},
			`{"mode":"node","node_details":[{"id":"server"}]}`},
		{"deps", []string{"--mode", "deps", "--kind", "native_lib", "--query", "user32", "--limit", "5", "--offset", "1"},
			map[string]any{"mode": "deps", "kind": "native_lib", "query": "user32", "limit": float64(5), "offset": float64(1)},
			`{"mode":"deps","deps_by_kind":{"native_lib":1}}`},
		{"symbol", []string{"--mode", "lookup", "--symbol", "Server.Listen"},
			map[string]any{"mode": "lookup", "symbol": "Server.Listen"},
			`{"mode":"lookup","matches":[]}`},
		{"query", []string{"--mode", "lookup", "--query", "accepts connections"},
			map[string]any{"mode": "lookup", "query": "accepts connections"},
			`{"mode":"lookup","matches":[]}`},
	} {
		t.Run(test.mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/worker/"+id+"/topology" || r.URL.RawQuery != "" ||
					r.Header.Get("Authorization") != "Bearer "+secret || r.Header.Get("Content-Type") != "application/json" {
					t.Error("wrong worker topology endpoint or credentials")
				}
				var got map[string]any
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, test.want) {
					t.Errorf("topology request: %+v, %v; want %+v", got, err, test.want)
				}
				var indented bytes.Buffer
				if err := json.Indent(&indented, []byte(test.json), "", "  "); err != nil {
					t.Error(err)
				}
				_, _ = w.Write(indented.Bytes())
			}))
			t.Cleanup(server.Close)
			t.Setenv("CC_GATEWAY_URL", server.URL+"/unused?unused=value")
			t.Setenv("CC_GATEWAY_TASK_ID", id)
			t.Setenv("CC_GATEWAY_WORKER_TOKEN", secret)
			var out bytes.Buffer
			if err := workerCLI(context.Background(), append([]string{"topology"}, test.args...), strings.NewReader(""), &out); err != nil || out.String() != test.json+"\n" {
				t.Fatalf("topology output = %q, %v", out.String(), err)
			}
		})
	}
}

func TestWorkerTopologySchemaWithoutTask(t *testing.T) {
	t.Setenv("CC_GATEWAY_URL", "")
	var out bytes.Buffer
	err := workerCLI(context.Background(), []string{"topology", "--mode", "schema"}, strings.NewReader(""), &out)
	if err != nil || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), `"whole_file_line_limit"`) {
		t.Fatalf("standalone schema: %s, %v", out.String(), err)
	}
}

func TestWorkerTopologyRejectsUnsafeArgumentsAndCredentials(t *testing.T) {
	const secret = "worker-secret-not-for-output"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(workerapi.WorkerResponse{Error: "invalid token " + secret + "\x1b[31m"})
	}))
	t.Cleanup(server.Close)
	t.Setenv("CC_GATEWAY_URL", server.URL)
	t.Setenv("CC_GATEWAY_TASK_ID", "1234567890abcdef")
	t.Setenv("CC_GATEWAY_WORKER_TOKEN", secret)
	assertFailure := func(args ...string) {
		t.Helper()
		var out bytes.Buffer
		err := workerCLI(context.Background(), append([]string{"topology"}, args...), strings.NewReader(""), &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), secret) || strings.ContainsRune(err.Error(), '\x1b') {
			t.Fatal("worker topology accepted invalid input or echoed unsafe data")
		}
	}
	assertFailure("--mode", "coverage", secret)
	assertFailure("--line", secret)
	assertFailure("--workdir=" + secret)
	assertFailure("--task-id=" + secret)
	if requests.Load() != 0 {
		t.Fatal("invalid arguments reached the API")
	}
	assertFailure("--mode", "coverage")
	t.Setenv("CC_GATEWAY_WORKER_TOKEN", "")
	assertFailure()
	t.Setenv("CC_GATEWAY_WORKER_TOKEN", secret)
	t.Setenv("CC_GATEWAY_URL", "http://example.invalid:8765")
	assertFailure()
	if requests.Load() != 1 {
		t.Fatalf("expected only the forbidden request, got %d", requests.Load())
	}
}

func TestWorkerSubmitPrintsInlineDiagnostics(t *testing.T) {
	const id = "1234567890abcdef"
	const handledID = "fedcba9876543210"
	const logPath = `D:\host\cc-gateway-data\verify-logs\private.log`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/worker/"+id+"/submit" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected worker request: %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(struct {
			workerapi.WorkerResponse
			LegacyLogs map[string]string `json:"logs"`
		}{workerapi.WorkerResponse{
			Submission: &manager.Submission{VerifyStatus: "failed"},
			Warnings: []gate.Warning{
				{Code: "verify_failed", Message: "Verification step tests failed.", Evidence: []string{strings.Repeat("fixture progress\n", 60) + "FAIL TestReview: missing code anchor", "Command: go test ./..."}},
				{Code: "verify_skipped"},
				{Code: "orphan_code", Target: "new.go", Evidence: []string{"new.go", "NewExport"}},
				{Code: "git_merge_conflict", Evidence: []string{"<<<<<<< HEAD\nconflicting change"}},
				{Code: "out_of_scope_edit", Target: "worker's file.go"},
				{ID: id, Code: "topology_stale"},
				{ID: id, Code: "signature_drift", Evidence: []string{"changed export"}},
				{ID: handledID, Code: "topology_quality", Target: "anchor:fixture:legacy.go", Message: "Previously waived anchor warning", Status: "handled"},
			},
		}, map[string]string{id: logPath}})
	}))
	t.Cleanup(server.Close)
	t.Setenv("CC_GATEWAY_URL", server.URL)
	t.Setenv("CC_GATEWAY_TASK_ID", id)
	t.Setenv("CC_GATEWAY_WORKER_TOKEN", "test-token")
	var out bytes.Buffer
	if err := workerCLI(context.Background(), []string{"submit"}, strings.NewReader(""), &out); err == nil {
		t.Fatal("expected an unsuccessful submission")
	}
	for _, want := range []string{"Command: go test ./...", "Verification step tests failed", "FAIL TestReview: missing code anchor", "code_anchors", "NewExport", "conflicting change", "execute the declared verification plan", "changed export",
		`"$CC_GATEWAY_BIN" worker explain --file 'worker'\''s file.go' --reason "..."`,
		`& $env:CC_GATEWAY_BIN worker explain --file 'worker''s file.go' --reason "..."`,
		`"$CC_GATEWAY_BIN" worker explain --warning ` + id} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in output:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "verify-logs") || strings.Contains(out.String(), "Log:") {
		t.Fatalf("internal log location leaked: %s", out.String())
	}
	if strings.Contains(out.String(), handledID) || strings.Contains(out.String(), "Previously waived anchor warning") {
		t.Fatalf("handled warning or explain command printed: %s", out.String())
	}
}

func TestWorkerSubmitBoundsWarningPreview(t *testing.T) {
	const count = 500
	warnings := []gate.Warning{{Status: "handled", Target: "handled-warning"}, {WorkerReason: "explained", Target: "explained-warning"}}
	for index := range count {
		warnings = append(warnings, gate.Warning{ID: fmt.Sprintf("%016x", index), Code: "topology_quality", Status: "open",
			Target: fmt.Sprintf("unowned_file:fixture-%03d.txt", index), Message: "Needs an owner."})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(workerapi.WorkerResponse{Warnings: warnings, OpenWarningCount: count + 1})
	}))
	t.Cleanup(server.Close)
	t.Setenv("CC_GATEWAY_URL", server.URL)
	t.Setenv("CC_GATEWAY_TASK_ID", "1234567890abcdef")
	t.Setenv("CC_GATEWAY_WORKER_TOKEN", "test-token")
	var out bytes.Buffer
	if err := workerCLI(context.Background(), []string{"submit"}, strings.NewReader(""), &out); err == nil {
		t.Fatal("expected an unsuccessful submission")
	}
	text := out.String()
	if strings.Count(text, "unowned_file:") != gate.WarningPreviewLimit || !strings.Contains(text, "open_warning_count: 501") ||
		!strings.Contains(text, "Warning preview truncated") || !strings.Contains(text, "worker topology --mode coverage") ||
		strings.Contains(text, "handled-warning") || strings.Contains(text, "explained-warning") {
		t.Fatalf("unbounded or uninformative warning preview: %s", text)
	}
}

func TestDiagnosticTailBounds(t *testing.T) {
	for _, prefix := range []string{strings.Repeat("fixture progress\n", 80), strings.Repeat("界", 1000)} {
		got := diagnosticTail(prefix + "\nlast failure")
		if len(got) > 2400 || len(strings.Split(got, "\n")) > 40 || !utf8.ValidString(got) || !strings.HasSuffix(got, "last failure") {
			t.Fatalf("unexpected diagnostic tail length %d or final line", len(got))
		}
	}
}
