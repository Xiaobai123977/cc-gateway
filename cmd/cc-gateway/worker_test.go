package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/topology"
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
			if err := workerCLI(context.Background(), append([]string{"topology"}, test.args...), &out); err != nil || out.String() != test.json+"\n" {
				t.Fatalf("topology output = %q, %v", out.String(), err)
			}
		})
	}
}

func TestWorkerTopologySchemaWithoutTask(t *testing.T) {
	t.Setenv("CC_GATEWAY_URL", "")
	var out bytes.Buffer
	err := workerCLI(context.Background(), []string{"topology", "--mode", "schema"}, &out)
	if err != nil || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), topology.DirJSONFile) {
		t.Fatalf("standalone schema: %s, %v", out.String(), err)
	}
}

func TestTopLevelTopologyCLIAndHelp(t *testing.T) {
	t.Setenv("CC_GATEWAY_WORKER_TOKEN", "")
	var help bytes.Buffer
	if err := topologyCLI(context.Background(), []string{"--help"}, &help, true); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected ErrHelp, got %v", err)
	}
	for _, want := range []string{"When to use each mode:", "--mode lookup", "--mode node", "--mode deps", "--mode coverage", "--mode schema", "-workdir"} {
		if !strings.Contains(help.String(), want) {
			t.Fatalf("help missing %q:\n%s", want, help.String())
		}
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, topology.Dir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, topology.DirJSONFile), []byte(`{"nodes":[{"id":"svc","name":"Service","summary":"Main"}],"edges":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := topologyCLI(context.Background(), []string{"--workdir", dir, "--mode", "shallow"}, &out, true); err != nil {
		t.Fatalf("local topology shallow failed: %v", err)
	}
	if !strings.Contains(out.String(), `"id":"svc"`) {
		t.Fatalf("unexpected shallow output: %s", out.String())
	}
}

func TestWorkerTopologyRejectsUnsafeArgumentsAndCredentials(t *testing.T) {
	const secret = "worker-secret-not-for-output"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(workerapi.WorkerResponse{Error: "worker credentials are invalid"})
	}))
	t.Cleanup(server.Close)
	t.Setenv("CC_GATEWAY_URL", server.URL)
	t.Setenv("CC_GATEWAY_TASK_ID", "1234567890abcdef")
	t.Setenv("CC_GATEWAY_WORKER_TOKEN", secret)
	assertFailure := func(args ...string) {
		t.Helper()
		var out bytes.Buffer
		err := workerCLI(context.Background(), append([]string{"topology"}, args...), &out)
		if err == nil || out.Len() != 0 {
			t.Fatal("worker topology accepted invalid input")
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/worker/"+id+"/submit" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected worker request: %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(workerapi.WorkerResponse{
			FindingCount: 3,
			HardErrors:   []string{"topology_removed: candidate removes topology"},
			Findings:     []gate.Finding{{Path: "new.go", Kind: "unowned_file", Message: "Add an anchor or pass rationale."}},
		})
	}))
	t.Cleanup(server.Close)
	t.Setenv("CC_GATEWAY_URL", server.URL)
	t.Setenv("CC_GATEWAY_TASK_ID", id)
	t.Setenv("CC_GATEWAY_WORKER_TOKEN", "test-token")
	var out bytes.Buffer
	if err := workerCLI(context.Background(), []string{"submit"}, &out); err == nil {
		t.Fatal("expected an unsuccessful submission")
	}
	for _, want := range []string{"topology_removed", "unowned_file new.go", "worker topology --mode coverage"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in output:\n%s", want, out.String())
		}
	}
}

func TestWorkerSubmitPrintsCompletionSignalWithPassedFindings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"submission":{"submitted":true,"checks":[{"name":"unit","status":"passed"}],"passed_findings":[{"kind":"unowned_file","path":"note.txt","pass_note":"temporary"}]},"passed_findings":[{"kind":"unowned_file","path":"note.txt","pass_note":"temporary"}]}`))
	}))
	t.Cleanup(server.Close)
	t.Setenv("CC_GATEWAY_URL", server.URL)
	t.Setenv("CC_GATEWAY_TASK_ID", "1234567890abcdef")
	t.Setenv("CC_GATEWAY_WORKER_TOKEN", "test-token")
	var out bytes.Buffer
	if err := workerCLI(t.Context(), []string{"submit"}, &out); err != nil {
		t.Fatal(err)
	}
	want := "Submission accepted (checks: 1, passed_findings: 1). Do not edit further or re-submit; finish now and return a concise summary.\n"
	if !strings.Contains(out.String(), "passed unowned_file note.txt: temporary") || !strings.HasSuffix(out.String(), want) {
		t.Fatalf("submission output: %q", out.String())
	}
}

func TestCallWorkerAcceptsLocalhostLoopback(t *testing.T) {
	const id = "1234567890abcdef"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/worker/"+id+"/submit" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected worker request: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"submission":{"submitted":true}}`))
	}))
	t.Cleanup(server.Close)
	port := server.Listener.Addr().(*net.TCPAddr).Port
	for _, host := range []string{"localhost", "LOCALHOST"} {
		t.Run(host, func(t *testing.T) {
			t.Setenv("CC_GATEWAY_URL", fmt.Sprintf("http://%s:%d", host, port))
			t.Setenv("CC_GATEWAY_TASK_ID", id)
			t.Setenv("CC_GATEWAY_WORKER_TOKEN", "test-token")
			var out workerapi.WorkerResponse
			if err := callWorker(t.Context(), "submit", struct{}{}, &out); err != nil || out.Submission == nil || !out.Submission.Submitted {
				t.Fatalf("callWorker(%s) = %+v, %v", host, out, err)
			}
		})
	}
}
