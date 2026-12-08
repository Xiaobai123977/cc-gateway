package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestClaudeProcess(t *testing.T) {
	mode := os.Getenv("CCG_TEST_PROCESS")
	if mode == "" {
		return
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	defer signal.Stop(signals)
	scan := bufio.NewScanner(os.Stdin)
	if !scan.Scan() {
		os.Exit(2)
	}
	var input struct {
		Type    string
		Message struct{ Content string }
	}
	if json.Unmarshal(scan.Bytes(), &input) != nil || input.Type != "user" || input.Message.Content != "hello\nworld" {
		os.Exit(3)
	}
	dir, err := os.Getwd()
	if err != nil || filepath.Base(dir) != "project" || os.Getenv("CLAUDECODE") != "" {
		os.Exit(4)
	}
	fmt.Println(`{"type":"system","subtype":"init","session_id":"session-123"}`)
	if mode == "normal" {
		fmt.Println(`{"type":"result","subtype":"success","result":"ok","num_turns":2}`)
		if scan.Scan() {
			os.Exit(5)
		}
		os.Exit(0)
	}
	incoming := make(chan string, 1)
	go func() {
		if scan.Scan() {
			incoming <- scan.Text()
		}
	}()
	for {
		select {
		case <-signals:
		case line := <-incoming:
			var control struct {
				Type    string
				Request struct{ Subtype string }
			}
			if json.Unmarshal([]byte(line), &control) != nil || control.Type != "control_request" || control.Request.Subtype != "interrupt" {
				os.Exit(6)
			}
		}
		if mode != "ignore" {
			fmt.Println(`{"type":"assistant","message":{"content":[{"type":"text","text":"interrupted cleanly"}]}}`)
			os.Exit(0)
		}
	}
}

func TestRunRealPipesAndInterrupt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"normal", "interrupt", "ignore"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("CCG_TEST_PROCESS", mode)
			t.Setenv("CLAUDECODE", "1")
			t.Setenv("GORACE", "atexit_sleep_ms=0")
			deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			ctx, cancel := context.WithCancel(deadline)
			defer cancel()
			var events []Event
			cli := CLI{Grace: 400 * time.Millisecond}
			err := cli.run(ctx, exec.Command(exe, "-test.run=^TestClaudeProcess$"), Request{
				Workdir: dir, Prompt: "hello\nworld",
			}, func(event Event) {
				events = append(events, event)
				if event.Kind == Session && mode != "normal" {
					cancel()
				}
			})
			switch mode {
			case "normal":
				if err != nil || len(events) != 2 || events[1].Summary != "ok" {
					t.Fatalf("%v %+v", err, events)
				}
			case "interrupt":
				if err != context.Canceled || len(events) != 2 || events[1].Summary != "interrupted cleanly" {
					t.Fatalf("graceful interrupt: %v %+v", err, events)
				}
			case "ignore":
				if err != context.Canceled || len(events) != 1 || deadline.Err() != nil {
					t.Fatalf("forced stop: %v %+v", err, events)
				}
			}
		})
	}
}

func TestClaudeArguments(t *testing.T) {
	got := arguments(Request{SessionID: "session", PermissionMode: "plan", MaxTurns: 7, SystemPrompt: "Scope only"})
	want := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--include-partial-messages", "--permission-mode", "plan", "--max-turns", "7", "--resume", "session",
		"--append-system-prompt", "Scope only", "--disallowedTools", "mcp__cc-gateway__*"}
	if !slices.Equal(got, want) {
		t.Fatalf("arguments = %v", got)
	}
	got = arguments(Request{PermissionMode: "bypassPermissions"})
	if slices.Contains(got, "--max-turns") || !slices.Equal(got[len(got)-4:], []string{"--permission-mode", "bypassPermissions", "--disallowedTools", "mcp__cc-gateway__*"}) {
		t.Fatalf("default arguments = %v", got)
	}
}

func TestWorkerTopologyPermissions(t *testing.T) {
	got := arguments(Request{PermissionMode: "auto", WorkerToken: "token"})
	start := slices.Index(got, "--allowedTools")
	if start < 0 {
		t.Fatalf("missing worker permissions: %v", got)
	}
	want := []string{
		`Bash("$CC_GATEWAY_BIN" worker submit)`, `Bash("$CC_GATEWAY_BIN" worker topology *)`,
		`PowerShell(& $env:CC_GATEWAY_BIN worker submit)`, `PowerShell(& $env:CC_GATEWAY_BIN worker topology *)`,
	}
	if !slices.Equal(got[start+1:], want) {
		t.Fatalf("worker permissions: %v", got[start+1:])
	}
	if slices.Contains(arguments(Request{PermissionMode: "auto"}), "--allowedTools") {
		t.Fatal("worker-only permissions set outside a worker round")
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

func TestMain(m *testing.M) {
	if os.Getenv("CCG_TEST_WORKER_COMMAND") == "1" {
		fmt.Println(strings.Join(os.Args[1:], " "))
		os.Exit(0)
	}
	os.Exit(m.Run())
}
