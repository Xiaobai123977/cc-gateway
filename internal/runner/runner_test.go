package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestACPProcess(t *testing.T) {
	mode := os.Getenv("CCG_TEST_ACP_MODE")
	if mode == "" {
		return
	}
	scan := bufio.NewScanner(os.Stdin)
	scan.Buffer(make([]byte, 64<<10), 4<<20)
	write := func(v any) {
		data, _ := json.Marshal(v)
		fmt.Println(string(data))
	}

	currentModel := "model-a"
	currentEffort := "medium"
	currentPerm := "bypassPermissions"
	currentMode := "default"

	buildConfig := func() []map[string]any {
		efforts := []map[string]any{
			{"value": "low", "name": "Low"},
			{"value": "medium", "name": "Medium"},
			{"value": "high", "name": "High"},
		}
		if currentModel == "model-b" {
			efforts = []map[string]any{
				{"value": "low", "name": "Low"},
				{"value": "max", "name": "Max"},
			}
			if currentEffort == "medium" || currentEffort == "high" {
				currentEffort = "low"
			}
		}
		opts := []map[string]any{
			{
				"type": "select", "id": "model", "name": "Model", "category": "model",
				"currentValue": currentModel,
				"options": []map[string]any{
					{
						"value": "model-a", "name": "Model A", "description": "Standard model",
						"_meta": map[string]any{"minimax-code/model": map[string]any{"thinking": map[string]any{"defaultEffort": "medium", "effortOptions": []string{"low", "medium", "high"}}}},
					},
					{
						"value": "model-b", "name": "Model B", "description": "Fast model",
						"_meta": map[string]any{"minimax-code/model": map[string]any{"thinking": map[string]any{"defaultEffort": "low", "effortOptions": []string{"low", "max"}}}},
					},
				},
			},
			{
				"type": "select", "id": "thinkingEffort", "name": "Thinking effort", "category": "thought_level",
				"currentValue": currentEffort, "options": efforts,
			},
		}
		if mode != "no-perm-option" {
			permOptions := []map[string]any{
				{"value": "default", "name": "Ask"},
				{"value": "auto", "name": "Auto"},
				{"value": "bypassPermissions", "name": "Full access"},
			}
			if mode == "perm-ask-only" {
				permOptions = []map[string]any{
					{"value": "ask", "name": "Ask"},
					{"value": "bypassPermissions", "name": "Full access"},
				}
			}
			opts = append([]map[string]any{{
				"type": "select", "id": "permissionMode", "name": "Permission mode", "category": "_permission",
				"currentValue": currentPerm,
				"options":      permOptions,
			}}, opts...)
		}
		return opts
	}

	pendingPromptID := json.RawMessage(nil)
	var permReply chan string

	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		if line == "" {
			continue
		}
		var req rpcEnvelope
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			os.Exit(2)
		}
		if req.Method == "" && len(req.ID) > 0 && permReply != nil {
			var res struct {
				Outcome struct {
					Outcome  string `json:"outcome"`
					OptionID string `json:"optionId"`
				} `json:"outcome"`
			}
			_ = json.Unmarshal(req.Result, &res)
			permReply <- res.Outcome.OptionID
			continue
		}
		switch req.Method {
		case "initialize":
			if countFile := os.Getenv("CCG_TEST_PROBE_COUNT_FILE"); countFile != "" {
				f, err := os.OpenFile(countFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
				if err == nil {
					_, _ = f.WriteString("1\n")
					_ = f.Close()
				}
			}
			if mode == "probe-fail" {
				os.Exit(11)
			}
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"loadSession":         mode != "no-load",
						"sessionCapabilities": map[string]any{"close": map[string]any{}},
					},
					"agentInfo": map[string]any{"name": "mock-acp", "title": "Mock ACP", "version": "1.0.0"},
				},
			})
		case "session/new":
			dir, err := os.Getwd()
			if err != nil || filepath.Base(dir) != "project" {
				os.Exit(4)
			}
			sessionID := "sess-123"
			if mode == "long-session" {
				sessionID = "sess-" + strings.Repeat("a", 200)
			}
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"sessionId": sessionID,
					"modes": map[string]any{
						"currentModeId": currentMode,
						"availableModes": []map[string]any{
							{"id": "default", "name": "Default"},
							{"id": "plan", "name": "Plan"},
						},
					},
					"configOptions": buildConfig(),
				},
			})
		case "session/load":
			// Replay historical updates before returning session/load response;
			// the client must suppress these from the active round.
			write(map[string]any{
				"jsonrpc": "2.0", "method": "session/update",
				"params": map[string]any{
					"sessionId": "sess-123",
					"update": map[string]any{
						"sessionUpdate": "tool_call",
						"toolCallId":    "old-read",
						"title":         "read",
						"name":          "read",
						"kind":          "read",
						"status":        "completed",
						"locations":     []map[string]any{{"path": "historical.go"}},
					},
				},
			})
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"modes": map[string]any{
						"currentModeId": currentMode,
						"availableModes": []map[string]any{
							{"id": "default", "name": "Default"},
							{"id": "plan", "name": "Plan"},
						},
					},
					"configOptions": buildConfig(),
				},
			})
		case "session/set_mode":
			var params struct {
				ModeID string `json:"modeId"`
			}
			_ = json.Unmarshal(req.Params, &params)
			currentMode = params.ModeID
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		case "session/set_config_option":
			var params struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(req.Params, &params)
			switch params.ConfigID {
			case "model":
				currentModel = params.Value
			case "thinkingEffort":
				currentEffort = params.Value
			case "permissionMode":
				currentPerm = params.Value
			}
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"configOptions": buildConfig()}})
		case "session/close":
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		case "session/prompt":
			var params struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if len(params.Prompt) == 0 {
				os.Exit(5)
			}
			promptText := params.Prompt[0].Text
			if mode == "normal" || mode == "perm-ask-only" || mode == "no-perm-option" || mode == "perm-auto" {
				if mode == "normal" {
					if !strings.Contains(promptText, "[Gateway Instructions]") || !strings.Contains(promptText, "Scope rules") || !strings.Contains(promptText, "hello\nworld") {
						os.Exit(6)
					}
					if os.Getenv("CC_GATEWAY_WORKER_TOKEN") != "tok-1" {
						os.Exit(7)
					}
				}
				// Verify permission callbacks: prefer allow_once over allow_always for normal tools,
				// and hard-reject recursive cc-gateway MCP calls.
				permReply = make(chan string, 1)
				go func(promptID json.RawMessage) {
					write(map[string]any{
						"jsonrpc": "2.0", "id": "perm-1", "method": "session/request_permission",
						"params": map[string]any{
							"sessionId": "sess-123",
							"toolCall":  map[string]any{"toolCallId": "tc1", "name": "bash", "title": "bash"},
							"options": []map[string]any{
								{"optionId": "opt-allow-always", "name": "Always allow", "kind": "allow_always"},
								{"optionId": "opt-allow-once", "name": "Allow once", "kind": "allow_once"},
								{"optionId": "opt-deny", "name": "Deny", "kind": "reject_once"},
							},
						},
					})
					if got := <-permReply; got != "opt-allow-once" {
						os.Exit(8)
					}
					write(map[string]any{
						"jsonrpc": "2.0", "id": "perm-2", "method": "session/request_permission",
						"params": map[string]any{
							"sessionId": "sess-123",
							"toolCall":  map[string]any{"toolCallId": "tc2", "name": "mcp__cc-gateway__worker", "title": "mcp__cc-gateway__worker"},
							"options": []map[string]any{
								{"optionId": "opt-allow-once", "name": "Allow once", "kind": "allow_once"},
								{"optionId": "opt-deny", "name": "Deny", "kind": "reject_once"},
							},
						},
					})
					if got := <-permReply; got != "opt-deny" {
						os.Exit(9)
					}
					write(map[string]any{
						"jsonrpc": "2.0", "method": "session/update",
						"params": map[string]any{
							"sessionId": "sess-123",
							"update": map[string]any{
								"sessionUpdate": "tool_call", "toolCallId": "r1", "title": "read", "name": "read",
								"kind": "read", "status": "completed", "locations": []map[string]any{{"path": "main.go"}},
							},
						},
					})
					write(map[string]any{
						"jsonrpc": "2.0", "method": "session/update",
						"params": map[string]any{
							"sessionId": "sess-123",
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk", "messageId": "msg-1",
								"content": map[string]any{"type": "text", "text": "ok:" + currentModel + ":" + currentEffort + ":" + currentMode + ":" + currentPerm},
							},
						},
					})
					write(map[string]any{
						"jsonrpc": "2.0", "id": promptID,
						"result": map[string]any{"stopReason": "end_turn"},
					})
				}(req.ID)
				continue
			}
			if mode == "resume" {
				if strings.Contains(promptText, "[Gateway Instructions]") {
					os.Exit(10)
				}
				write(map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{
						"sessionId": "sess-123",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk", "messageId": "msg-2",
							"content": map[string]any{"type": "text", "text": "resumed:" + currentModel + ":" + currentEffort},
						},
					},
				})
				write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			}
			if mode == "long-session" {
				write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			}
			if mode == "max-turns-ignore" {
				// Emit 2 assistant turns and ignore session/cancel to verify Grace+hardStop fallback.
				for i := range 2 {
					write(map[string]any{
						"jsonrpc": "2.0", "method": "session/update",
						"params": map[string]any{
							"sessionId": "sess-123",
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk", "messageId": fmt.Sprintf("msg-%d", i),
								"content": map[string]any{"type": "text", "text": fmt.Sprintf("turn %d", i)},
							},
						},
					})
				}
				if mode == "grandchild" {
				exe, err := os.Executable()
				if err != nil {
					os.Exit(12)
				}
				child := exec.Command(exe)
				child.Env = append(os.Environ(), "CCG_TEST_GRANDCHILD=1")
				child.Stdout = os.Stdout
				if err := child.Start(); err != nil {
					os.Exit(13)
				}
				pendingPromptID = req.ID
				continue
			}
			pendingPromptID = req.ID
				continue
			}
			if mode == "grandchild" {
				exe, err := os.Executable()
				if err != nil {
					os.Exit(12)
				}
				child := exec.Command(exe)
				child.Env = append(os.Environ(), "CCG_TEST_GRANDCHILD=1")
				child.Stdout = os.Stdout
				if err := child.Start(); err != nil {
					os.Exit(13)
				}
				pendingPromptID = req.ID
				continue
			}
			pendingPromptID = req.ID
		case "session/cancel":
			if mode == "interrupt" && len(pendingPromptID) > 0 {
				write(map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{
						"sessionId": "sess-123",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk", "messageId": "msg-cancel",
							"content": map[string]any{"type": "text", "text": "interrupted cleanly"},
						},
					},
				})
				write(map[string]any{"jsonrpc": "2.0", "id": pendingPromptID, "result": map[string]any{"stopReason": "cancelled"}})
				os.Exit(0)
			}
		}
	}
	os.Exit(0)
}

func TestACPRunAndResumeAndInterrupt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("normal", func(t *testing.T) {
		t.Setenv("CCG_TEST_ACP_MODE", "normal")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var events []Event
		acp := ACP{Grace: 400 * time.Millisecond}
		err := acp.run(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), Request{
			Workdir:        dir,
			Prompt:         "hello\nworld",
			SystemPrompt:   "Scope rules",
			PermissionMode: "bypassPermissions",
			Model:          "Model B",
			ThoughtLevel:   "max",
			Mode:           "plan",
			WorkerToken:    "tok-1",
			WorkerURL:      "http://127.0.0.1:8765",
			WorkerID:       "task-1",
			WorkerBin:      exe,
		}, func(event Event) { events = append(events, event) })
		if err != nil {
			t.Fatalf("normal run failed: %v", err)
		}
		if len(events) < 3 || events[0].Kind != Session || events[0].SessionID != "sess-123" ||
			events[0].Model != "model-b" || events[0].ThoughtLevel != "max" || events[0].Mode != "plan" {
			t.Fatalf("unexpected session event: %+v", events)
		}
		last := events[len(events)-1]
		if last.Kind != Result || last.Failed || last.Summary != "ok:model-b:max:plan:default" {
			t.Fatalf("unexpected result: %+v", last)
		}
		var reads []string
		for _, e := range events {
			if e.ReadPath != "" {
				reads = append(reads, e.ReadPath)
			}
		}
		if !slices.Equal(reads, []string{"main.go"}) {
			t.Fatalf("reads = %v", reads)
		}
	})

	t.Run("permission-mode-variants", func(t *testing.T) {
		cases := []struct {
			name     string
			envMode  string
			reqPerm  string
			wantPerm string
		}{
			{"auto-preserved", "perm-auto", "auto", "auto"},
			{"bypass-maps-to-ask", "perm-ask-only", "bypassPermissions", "ask"},
			{"no-permission-option-compat", "no-perm-option", "bypassPermissions", "bypassPermissions"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("CCG_TEST_ACP_MODE", tc.envMode)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				var events []Event
				acp := ACP{Grace: 400 * time.Millisecond}
				err := acp.run(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), Request{
					Workdir:        dir,
					Prompt:         "hello",
					PermissionMode: tc.reqPerm,
				}, func(event Event) { events = append(events, event) })
				if err != nil {
					t.Fatalf("%s failed: %v", tc.name, err)
				}
				last := events[len(events)-1]
				wantSummary := "ok:model-a:medium:default:" + tc.wantPerm
				if last.Kind != Result || last.Failed || last.Summary != wantSummary {
					t.Fatalf("%s: got summary=%q, want %q", tc.name, last.Summary, wantSummary)
				}
			})
		}
	})

	t.Run("resume-suppresses-replay", func(t *testing.T) {
		t.Setenv("CCG_TEST_ACP_MODE", "resume")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var events []Event
		acp := ACP{Grace: 400 * time.Millisecond}
		err := acp.run(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), Request{
			Workdir:      dir,
			Prompt:       "follow up",
			SessionID:    "sess-123",
			SystemPrompt: "Scope rules",
			Model:        "model-b",
			ThoughtLevel: "max",
		}, func(event Event) { events = append(events, event) })
		if err != nil {
			t.Fatalf("resume failed: %v", err)
		}
		for _, e := range events {
			if e.ReadPath == "historical.go" {
				t.Fatalf("historical replay leaked into active round: %+v", events)
			}
		}
		last := events[len(events)-1]
		if last.Kind != Result || last.Summary != "resumed:model-b:max" {
			t.Fatalf("unexpected resumed result: %+v", last)
		}
	})

	t.Run("invalid-thought-after-model-switch", func(t *testing.T) {
		t.Setenv("CCG_TEST_ACP_MODE", "normal")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		acp := ACP{Grace: 400 * time.Millisecond}
		err := acp.run(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), Request{
			Workdir:      dir,
			Prompt:       "hello",
			Model:        "model-b",
			ThoughtLevel: "high", // model-b only supports low, max
		}, func(Event) {})
		if err == nil || !strings.Contains(err.Error(), "unsupported thought_level") || !strings.Contains(err.Error(), "low, max") {
			t.Fatalf("expected effort validation error, got %v", err)
		}
	})

	t.Run("invalid-model", func(t *testing.T) {
		t.Setenv("CCG_TEST_ACP_MODE", "normal")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		acp := ACP{Grace: 400 * time.Millisecond}
		err := acp.run(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), Request{
			Workdir: dir,
			Prompt:  "hello",
			Model:   "unknown-model",
		}, func(Event) {})
		if err == nil || !strings.Contains(err.Error(), "unsupported model") || !strings.Contains(err.Error(), "model-a") {
			t.Fatalf("expected model validation error, got %v", err)
		}
	})

	for _, mode := range []string{"interrupt", "ignore"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("CCG_TEST_ACP_MODE", mode)
			deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			ctx, cancel := context.WithCancel(deadline)
			defer cancel()
			var events []Event
			acp := ACP{Grace: 400 * time.Millisecond}
			err := acp.run(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), Request{
				Workdir: dir, Prompt: "hello",
			}, func(event Event) {
				events = append(events, event)
				if event.Kind == Session {
					cancel()
				}
			})
			if err != context.Canceled {
				t.Fatalf("%s: got err=%v, want context.Canceled (events=%+v)", mode, err, events)
			}
			if deadline.Err() != nil {
				t.Fatalf("%s timed out waiting for stop", mode)
			}
		})
	}

	t.Run("long-session-id-not-clipped", func(t *testing.T) {
		t.Setenv("CCG_TEST_ACP_MODE", "long-session")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var events []Event
		acp := ACP{Grace: 400 * time.Millisecond}
		if err := acp.run(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), Request{
			Workdir: dir, Prompt: "hello",
		}, func(event Event) { events = append(events, event) }); err != nil {
			t.Fatalf("long-session failed: %v", err)
		}
		want := "sess-" + strings.Repeat("a", 200)
		if len(events) == 0 || events[0].Kind != Session || events[0].SessionID != want {
			t.Fatalf("session ID was clipped: got len=%d, want len=%d", len(events[0].SessionID), len(want))
		}
	})

	t.Run("max-turns-hard-stops-ignoring-agent", func(t *testing.T) {
		t.Setenv("CCG_TEST_ACP_MODE", "max-turns-ignore")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var events []Event
		acp := ACP{Grace: 300 * time.Millisecond}
		if err := acp.run(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), Request{
			Workdir: dir, Prompt: "hello", MaxTurns: 1,
		}, func(event Event) { events = append(events, event) }); err != nil {
			t.Fatalf("max-turns run returned error: %v", err)
		}
		last := events[len(events)-1]
		if last.Kind != Result || !last.Failed || !strings.Contains(last.Summary, "max_turns") {
			t.Fatalf("unexpected max_turns result: %+v", last)
		}
	})

	t.Run("probe", func(t *testing.T) {
		t.Setenv("CCG_TEST_ACP_MODE", "normal")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		acp := ACP{Grace: 400 * time.Millisecond}
		caps, err := acp.probe(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), dir)
		if err != nil {
			t.Fatalf("probe failed: %v", err)
		}
		if caps.AgentName != "mock-acp" || !caps.LoadSession || caps.CurrentModel != "model-a" ||
			caps.CurrentThought != "medium" || len(caps.Models) != 2 || len(caps.Models[0].EffortOptions) != 3 {
			t.Fatalf("unexpected capabilities: %+v", caps)
		}
	})
}

func TestHandlePermissionRequest(t *testing.T) {
	defaultOptions := []map[string]any{
		{"optionId": "allow-always", "name": "Always allow", "kind": "allow_always"},
		{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"},
		{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
	}

	makeParams := func(toolCall map[string]any, options []map[string]any) json.RawMessage {
		t.Helper()
		b, err := json.Marshal(map[string]any{
			"sessionId": "sess-1",
			"toolCall":  toolCall,
			"options":   options,
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	extractOptionID := func(res map[string]any) (outcome, optionID string) {
		out, _ := res["outcome"].(map[string]any)
		outcome, _ = out["outcome"].(string)
		optionID, _ = out["optionId"].(string)
		return outcome, optionID
	}

	cases := []struct {
		name        string
		toolCall    map[string]any
		options     []map[string]any
		wantOutcome string
		wantOption  string
	}{
		{
			name:        "normal-bash-prefers-allow-once",
			toolCall:    map[string]any{"name": "bash", "title": "Run cc-gateway go test", "rawInput": map[string]any{"command": "go test ./cmd/cc-gateway"}},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "allow-once",
		},
		{
			name:        "normal-edit-inside-cc-gateway-repo-allowed",
			toolCall:    map[string]any{"name": "edit", "title": "Edit D:\\CC\\cmd\\cc-gateway\\main.go", "rawInput": map[string]any{"path": "D:\\CC\\cmd\\cc-gateway\\main.go"}},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "allow-once",
		},
		{
			name:        "other-mcp-server-allowed",
			toolCall:    map[string]any{"name": "mcp__github__list_issues", "title": "mcp__github__list_issues"},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "allow-once",
		},
		{
			name:        "other-mcp-invoke-allowed",
			toolCall:    map[string]any{"name": "mcp_invoke", "title": "Invoke MCP tool", "rawInput": map[string]any{"tool_name": "mcp__github__list_issues"}},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "allow-once",
		},
		{
			name:        "mcode-mcp-cc-gateway-denied",
			toolCall:    map[string]any{"name": "mcp__cc-gateway__cc_start", "title": "Start isolated task"},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "deny",
		},
		{
			name:        "underscore-mcp-cc-gateway-denied",
			toolCall:    map[string]any{"name": "mcp__cc_gateway__cc_list", "title": "List tasks"},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "deny",
		},
		{
			name:        "plugin-prefixed-mcp-cc-gateway-denied",
			toolCall:    map[string]any{"name": "mcp__plugin_local_cc-gateway__cc_merge", "title": "Merge task"},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "deny",
		},
		{
			name:        "server-colon-prefixed-denied",
			toolCall:    map[string]any{"name": "cc-gateway:cc_start", "title": "cc-gateway:cc_start"},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "deny",
		},
		{
			name:        "server-slash-prefixed-denied",
			toolCall:    map[string]any{"name": "cc-gateway/cc_verify", "title": "Verify"},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "deny",
		},
		{
			name:        "mcp-invoke-with-gateway-tool-name-denied",
			toolCall:    map[string]any{"name": "mcp_invoke", "title": "mcp_invoke", "rawInput": map[string]any{"tool_name": "mcp__cc-gateway__cc_start"}},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "deny",
		},
		{
			name:        "mcp-proxy-with-gateway-server-denied",
			toolCall:    map[string]any{"name": "use_mcp_tool", "title": "Call MCP tool", "rawInput": map[string]any{"server": "cc-gateway", "tool": "cc_list"}},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "deny",
		},
		{
			name:        "title-only-acp-agent-gateway-mcp-denied",
			toolCall:    map[string]any{"title": "MCP cc-gateway: cc_start"},
			options:     defaultOptions,
			wantOutcome: "selected",
			wantOption:  "deny",
		},
		{
			name:        "fallback-allow-always-when-no-allow-once",
			toolCall:    map[string]any{"name": "bash", "title": "bash"},
			options:     []map[string]any{{"optionId": "allow-always", "name": "Always allow", "kind": "allow_always"}},
			wantOutcome: "selected",
			wantOption:  "allow-always",
		},
		{
			name:        "gateway-mcp-cancelled-when-no-reject-option",
			toolCall:    map[string]any{"name": "mcp__cc-gateway__cc_start", "title": "mcp__cc-gateway__cc_start"},
			options:     []map[string]any{{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"}},
			wantOutcome: "cancelled",
			wantOption:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := handlePermissionRequest(makeParams(tc.toolCall, tc.options))
			outcome, optionID := extractOptionID(res)
			if outcome != tc.wantOutcome || optionID != tc.wantOption {
				t.Fatalf("got (%q, %q), want (%q, %q)", outcome, optionID, tc.wantOutcome, tc.wantOption)
			}
		})
	}
}

func TestParseCommand(t *testing.T) {
	got, err := ParseCommand("")
	if err != nil || !slices.Equal(got, []string{"mcode", "acp"}) {
		t.Fatalf("default = %v, %v", got, err)
	}
	got, err = ParseCommand(`"C:\Program Files\Agent\mcode.exe" acp --profile 'dev'`)
	if err != nil || !slices.Equal(got, []string{`C:\Program Files\Agent\mcode.exe`, "acp", "--profile", "dev"}) {
		t.Fatalf("quoted = %v, %v", got, err)
	}
	if _, err := ParseCommand(`"unterminated`); err == nil {
		t.Fatal("accepted unterminated quote")
	}
}

func TestWorkerShellCommands(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "worker's test bin"+filepath.Ext(exe))
	if err := os.WriteFile(bin, data, 0700); err != nil {
		t.Fatal(err)
	}
	bash, ps := WorkerCommands()
	bashPath, psPath := "bash", "pwsh"
	if runtime.GOOS == "windows" {
		psPath = "powershell.exe"
		if git, err := exec.LookPath("git"); err == nil {
			bashPath = filepath.Join(filepath.Dir(filepath.Dir(git)), "bin", "bash.exe")
		}
	}
	for _, shell := range []struct {
		name string
		path string
		args []string
	}{
		{"bash", bashPath, []string{"-c", bash + " submit"}},
		{"powershell", psPath, []string{"-NoProfile", "-NonInteractive", "-Command", ps + " submit"}},
	} {
		t.Run(shell.name, func(t *testing.T) {
			path, err := exec.LookPath(shell.path)
			if err != nil {
				t.Skip(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, path, shell.args...)
			cmd.Env = append(os.Environ(), "CC_GATEWAY_BIN="+bin, "CCG_TEST_WORKER_COMMAND=1")
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "worker submit" {
				t.Fatalf("worker invocation: %q, %v", out, err)
			}
		})
	}
}

func TestProbeCacheAndSingleflight(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	countFile := filepath.Join(t.TempDir(), "probe.count")
	t.Setenv("CCG_TEST_PROBE_COUNT_FILE", countFile)
	clearProbeCache()
	t.Cleanup(clearProbeCache)

	readCount := func() int {
		data, err := os.ReadFile(countFile)
		if err != nil {
			return 0
		}
		return strings.Count(string(data), "\n")
	}

	acp := ACP{
		Command: fmt.Sprintf("%q -test.run=^TestACPProcess$", exe),
		Grace:   400 * time.Millisecond,
	}

	// Failed probe must not be cached.
	t.Setenv("CCG_TEST_ACP_MODE", "probe-fail")
	if _, err := acp.Probe(t.Context(), dir); err == nil {
		t.Fatal("expected probe-fail error")
	}
	if got := readCount(); got != 1 {
		t.Fatalf("failed probe count = %d, want 1", got)
	}

	// Concurrent probes for the same (command, workdir) coalesce into a single spawn,
	// and subsequent probes within TTL hit the cache.
	t.Setenv("CCG_TEST_ACP_MODE", "normal")
	const concurrency = 4
	results := make([]Capabilities, concurrency)
	errs := make([]error, concurrency)
	var wg sync.WaitGroup
	for i := range concurrency {
		wg.Go(func() {
			results[i], errs[i] = acp.Probe(t.Context(), dir)
		})
	}
	wg.Wait()
	for i := range concurrency {
		if errs[i] != nil || results[i].AgentName != "mock-acp" || len(results[i].Models) != 2 {
			t.Fatalf("concurrent probe %d: %+v, %v", i, results[i], errs[i])
		}
	}
	if got := readCount(); got != 2 {
		t.Fatalf("singleflight probe count = %d, want 2 (1 failed + 1 shared)", got)
	}

	// Mutating returned slices must not poison cached capabilities.
	results[0].Models[0].ID = "poisoned"
	cached, err := acp.Probe(t.Context(), dir)
	if err != nil || cached.Models[0].ID != "model-a" {
		t.Fatalf("cached probe was mutated or failed: %+v, %v", cached, err)
	}
	if got := readCount(); got != 2 {
		t.Fatalf("cached probe respawned process: count = %d, want 2", got)
	}

	// Expiry triggers a fresh probe.
	probeCache.mu.Lock()
	for k, e := range probeCache.entries {
		e.expires = time.Now().Add(-time.Second)
		probeCache.entries[k] = e
	}
	probeCache.mu.Unlock()

	if _, err := acp.Probe(t.Context(), dir); err != nil {
		t.Fatalf("post-expiry probe failed: %v", err)
	}
	if got := readCount(); got != 3 {
		t.Fatalf("expired probe did not respawn: count = %d, want 3", got)
	}
}

func TestStartTreeKillsGrandchild(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	addrFile := filepath.Join(t.TempDir(), "grandchild.addr")
	t.Setenv("CCG_TEST_ACP_MODE", "grandchild")
	t.Setenv("CCG_TEST_GRANDCHILD_ADDR_FILE", addrFile)

	deadline, stop := context.WithTimeout(context.Background(), 8*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()

	var grandAddr string
	addrReady := make(chan string, 1)
	acp := ACP{Grace: 300 * time.Millisecond}
	err = acp.run(ctx, exec.Command(exe, "-test.run=^TestACPProcess$"), Request{
		Workdir: dir,
		Prompt:  "spawn grandchild",
	}, func(event Event) {
		if event.Kind == Session {
			go func() {
				for range 60 {
					if data, err := os.ReadFile(addrFile); err == nil && strings.TrimSpace(string(data)) != "" {
						addrReady <- strings.TrimSpace(string(data))
						cancel()
						return
					}
					time.Sleep(50 * time.Millisecond)
				}
				cancel()
			}()
		}
	})
	if err != context.Canceled {
		t.Fatalf("grandchild run: got err=%v, want context.Canceled", err)
	}
	select {
	case grandAddr = <-addrReady:
	default:
		t.Fatal("grandchild never became ready")
	}
	if deadline.Err() != nil {
		t.Fatal("run timed out waiting for grandchild tree termination")
	}

	// Verify the grandchild TCP listener is gone (process tree killed).
	killed := false
	for range 20 {
		conn, dialErr := net.DialTimeout("tcp", grandAddr, 100*time.Millisecond)
		if dialErr != nil {
			killed = true
			break
		}
		_ = conn.Close()
		time.Sleep(50 * time.Millisecond)
	}
	if !killed {
		t.Fatalf("grandchild process at %s survived process tree kill", grandAddr)
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("CCG_TEST_WORKER_COMMAND") == "1" {
		fmt.Println(strings.Join(os.Args[1:], " "))
		os.Exit(0)
	}
	if os.Getenv("CCG_TEST_GRANDCHILD") == "1" {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(20)
		}
		defer ln.Close()
		if addrFile := os.Getenv("CCG_TEST_GRANDCHILD_ADDR_FILE"); addrFile != "" {
			tmp := addrFile + ".tmp"
			_ = os.WriteFile(tmp, []byte(ln.Addr().String()), 0600)
			_ = os.Rename(tmp, addrFile)
		}
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}
