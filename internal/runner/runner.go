package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type Request struct {
	Workdir        string
	Prompt         string
	SessionID      string
	PermissionMode string
	MaxTurns       int
	SystemPrompt   string
	SettingsPath   string
	WorkerURL      string
	WorkerID       string
	WorkerBin      string
	WorkerToken    string
}

type CLI struct {
	Path  string
	Grace time.Duration
}

// WorkerCommands invokes the executable supplied by the gateway environment.
func WorkerCommands() (bash, powershell string) {
	return `"$CC_GATEWAY_BIN" worker`, `& $env:CC_GATEWAY_BIN worker`
}

func arguments(req Request) []string {
	args := []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--include-partial-messages",
		"--permission-mode", req.PermissionMode,
	}
	if req.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(req.MaxTurns))
	}
	if req.SessionID != "" {
		args = append(args, "--resume", req.SessionID)
	}
	if req.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", req.SystemPrompt)
	}
	if req.SettingsPath != "" {
		args = append(args, "--settings", req.SettingsPath)
		// Limit the CLI permission to operations supported during a worker round.
		bash, ps := WorkerCommands()
		args = append(args, "--allowedTools", "Bash("+bash+" explain *)", "Bash("+bash+" submit *)", "Bash("+bash+" topology *)",
			"PowerShell("+ps+" explain *)", "PowerShell("+ps+" submit *)", "PowerShell("+ps+" topology *)")
	}
	return args
}

func (c CLI) Run(ctx context.Context, req Request, emit func(Event)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := resolve(c.Path)
	if err != nil {
		return err
	}
	return c.run(ctx, exec.Command(path, arguments(req)...), req, emit)
}

func (c CLI) run(ctx context.Context, cmd *exec.Cmd, req Request, emit func(Event)) error {
	cmd.Dir = req.Workdir
	// A daemon started from Claude Code still needs to launch independent sessions.
	for _, entry := range cmd.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "CLAUDECODE", "CC_GATEWAY_URL", "CC_GATEWAY_TASK_ID", "CC_GATEWAY_BIN", "CC_GATEWAY_WORKER_TOKEN":
		default:
			cmd.Env = append(cmd.Env, entry)
		}
	}
	if req.WorkerToken != "" {
		cmd.Env = append(cmd.Env, "CC_GATEWAY_URL="+req.WorkerURL, "CC_GATEWAY_TASK_ID="+req.WorkerID,
			"CC_GATEWAY_BIN="+req.WorkerBin, "CC_GATEWAY_WORKER_TOKEN="+req.WorkerToken)
	}
	configureProcess(cmd)
	var stderr limitedText
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer input.Close()
	output, stdout, err := os.Pipe()
	if err != nil {
		return err
	}
	defer output.Close()
	cmd.Stdout = stdout
	err = cmd.Start()
	stdout.Close()
	if err != nil {
		return fmt.Errorf("start Claude: %w", err)
	}

	exited := make(chan struct{})
	drained := make(chan struct{})
	wait := make(chan error, 1)
	go func() {
		wait <- cmd.Wait()
		close(exited)
		// A descendant may still hold its inherited stdout open.
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-drained:
		case <-timer.C:
			output.Close()
		}
	}()
	inputError := make(chan error, 1)
	go func() {
		message := map[string]any{
			"type": "user", "session_id": req.SessionID, "parent_tool_use_id": nil,
			"message": map[string]string{"role": "user", "content": req.Prompt},
		}
		err := json.NewEncoder(input).Encode(message)
		inputError <- err
		if err != nil {
			input.Close()
			return
		}
		select {
		case <-ctx.Done():
			if sdkInterrupt {
				_ = json.NewEncoder(input).Encode(map[string]any{
					"type": "control_request", "request_id": "cc-gateway-interrupt",
					"request": map[string]any{"subtype": "interrupt", "cancel_queued": true},
				})
				input.Close()
			}
		case <-exited:
		}
	}()
	cancellationDone := make(chan struct{})
	go func() {
		defer close(cancellationDone)
		select {
		case <-exited:
			return
		case <-ctx.Done():
		}
		softStop(cmd)
		grace := c.Grace
		if grace <= 0 {
			grace = 3 * time.Second
		}
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-exited:
		case <-timer.C:
			hardStop(cmd)
		}
	}()
	gotResult := false
	parseErr := Parse(output, func(event Event) {
		emit(event)
		if event.Kind == Result {
			gotResult = true
			input.Close()
		}
	})
	close(drained)
	if parseErr != nil && !errors.Is(parseErr, os.ErrClosed) {
		hardStop(cmd)
	}
	waitErr := <-wait
	<-cancellationDone
	writeErr := <-inputError
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if parseErr != nil && !errors.Is(parseErr, os.ErrClosed) {
		return fmt.Errorf("read Claude output: %w", parseErr)
	}
	if waitErr != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return fmt.Errorf("Claude exited: %w: %s", waitErr, detail)
		}
		return fmt.Errorf("Claude exited: %w", waitErr)
	}
	if !gotResult {
		if writeErr != nil {
			return fmt.Errorf("send prompt to Claude: %w", writeErr)
		}
		return errors.New("Claude exited without a result")
	}
	return nil
}

type limitedText struct{ strings.Builder }

func (w *limitedText) Write(p []byte) (int, error) {
	_, _ = w.Builder.Write(p[:min(len(p), 2048-w.Len())])
	return len(p), nil
}

var _ io.Writer = (*limitedText)(nil)
