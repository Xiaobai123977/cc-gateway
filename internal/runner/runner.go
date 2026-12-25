package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cc-gateway/internal/subprocess"
)

const DefaultCommand = "mcode acp"

type Request struct {
	Workdir        string
	Prompt         string
	SessionID      string
	PermissionMode string
	Mode           string
	Model          string
	ThoughtLevel   string
	MaxTurns       int
	SystemPrompt   string
	WorkerURL      string
	WorkerID       string
	WorkerBin      string
	WorkerToken    string
}

type ACP struct {
	Command             string
	DefaultModel        string
	DefaultThoughtLevel string
	DefaultMode         string
	Grace               time.Duration
	ClientVersion       string
}

// WorkerCommands invokes the executable supplied by the gateway environment.
func WorkerCommands() (bash, powershell string) {
	return `"$CC_GATEWAY_BIN" worker`, `& $env:CC_GATEWAY_BIN worker`
}

// ParseCommand splits an ACP agent command string into argv, supporting simple
// single and double quoting. An empty string selects DefaultCommand.
func ParseCommand(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = DefaultCommand
	}
	var args []string
	var cur strings.Builder
	var quote rune
	inToken := false
	for _, r := range raw {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inToken = true
		case r == ' ' || r == '\t' || r == '\r' || r == '\n':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in agent command %q", raw)
	}
	if inToken {
		args = append(args, cur.String())
	}
	if len(args) == 0 {
		return nil, errors.New("agent command is empty")
	}
	return args, nil
}

// BuildPrompt embeds gateway instructions on the first round of a new ACP session.
func BuildPrompt(req Request) string {
	if req.SessionID == "" && strings.TrimSpace(req.SystemPrompt) != "" {
		return "[Gateway Instructions]\n" + strings.TrimSpace(req.SystemPrompt) + "\n[/Gateway Instructions]\n\n" + req.Prompt
	}
	return req.Prompt
}

func (a ACP) command(reqWorkdir string) (*exec.Cmd, string, error) {
	argv, err := ParseCommand(a.Command)
	if err != nil {
		return nil, "", err
	}
	exe, args, err := resolveCommand(argv)
	if err != nil {
		return nil, "", err
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = reqWorkdir
	return cmd, strings.Join(argv, " "), nil
}

func (a ACP) Run(ctx context.Context, req Request, emit func(Event)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd, _, err := a.command(req.Workdir)
	if err != nil {
		return err
	}
	return a.run(ctx, cmd, req, emit)
}

var probeCacheTTL = 60 * time.Second

const probeCacheMaxEntries = 64

type probeCacheKey struct {
	command string
	workdir string
}

type probeCacheEntry struct {
	caps    Capabilities
	expires time.Time
}

type probeCall struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	caps    Capabilities
	err     error
}

var probeCache = struct {
	mu       sync.Mutex
	entries  map[probeCacheKey]probeCacheEntry
	inflight map[probeCacheKey]*probeCall
}{
	entries:  make(map[probeCacheKey]probeCacheEntry),
	inflight: make(map[probeCacheKey]*probeCall),
}

func clearProbeCache() {
	probeCache.mu.Lock()
	clear(probeCache.entries)
	probeCache.mu.Unlock()
}

func (a ACP) Probe(ctx context.Context, workdir string) (Capabilities, error) {
	if err := ctx.Err(); err != nil {
		return Capabilities{}, err
	}
	if strings.TrimSpace(workdir) == "" {
		var err error
		workdir, err = os.Getwd()
		if err != nil {
			workdir = os.TempDir()
		}
	}
	cmd, label, err := a.command(workdir)
	if err != nil {
		return Capabilities{}, err
	}
	key := probeCacheKey{command: label, workdir: filepath.Clean(workdir)}

	probeCache.mu.Lock()
	ttl := probeCacheTTL
	if ttl > 0 {
		if entry, ok := probeCache.entries[key]; ok {
			if time.Now().Before(entry.expires) {
				probeCache.mu.Unlock()
				return cloneCapabilities(entry.caps), nil
			}
			delete(probeCache.entries, key)
		}
	}
	call, joining := probeCache.inflight[key]
	if joining {
		call.waiters++
		probeCache.mu.Unlock()
	} else {
		probeCtx, cancel := context.WithCancel(context.Background())
		call = &probeCall{
			done:    make(chan struct{}),
			cancel:  cancel,
			waiters: 1,
		}
		probeCache.inflight[key] = call
		probeCache.mu.Unlock()

		go func() {
			defer cancel()
			caps, err := a.probe(probeCtx, cmd, workdir)
			if err == nil && caps.Command == "" {
				caps.Command = label
			}
			probeCache.mu.Lock()
			call.caps = caps
			call.err = err
			if probeCache.inflight[key] == call {
				delete(probeCache.inflight, key)
			}
			if err == nil && ttl > 0 {
				now := time.Now()
				if len(probeCache.entries) >= probeCacheMaxEntries {
					for k, e := range probeCache.entries {
						if !now.Before(e.expires) {
							delete(probeCache.entries, k)
						}
					}
					if len(probeCache.entries) >= probeCacheMaxEntries {
						clear(probeCache.entries)
					}
				}
				probeCache.entries[key] = probeCacheEntry{
					caps:    cloneCapabilities(caps),
					expires: now.Add(ttl),
				}
			}
			close(call.done)
			probeCache.mu.Unlock()
		}()
	}

	select {
	case <-call.done:
		return cloneCapabilities(call.caps), call.err
	case <-ctx.Done():
		probeCache.mu.Lock()
		call.waiters--
		if call.waiters == 0 {
			if probeCache.inflight[key] == call {
				delete(probeCache.inflight, key)
			}
			call.cancel()
		}
		probeCache.mu.Unlock()
		return Capabilities{}, ctx.Err()
	}
}

func (a ACP) probe(ctx context.Context, cmd *exec.Cmd, workdir string) (Capabilities, error) {
	proc, conn, err := a.startProcess(cmd, Request{Workdir: workdir}, nil)
	if err != nil {
		return Capabilities{}, err
	}
	defer proc.stop(a.grace())

	initResp, err := a.initialize(ctx, conn)
	if err != nil {
		return Capabilities{}, proc.wrapError("ACP initialize", err)
	}
	var newResp acpSessionResponse
	if err := conn.call(ctx, "session/new", map[string]any{"cwd": workdir, "mcpServers": []any{}}, &newResp); err != nil {
		return Capabilities{}, proc.wrapError("ACP session/new", err)
	}
	if newResp.SessionID != "" && initResp.AgentCapabilities.SessionCapabilities.Close != nil {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		_ = conn.call(closeCtx, "session/close", map[string]any{"sessionId": newResp.SessionID}, nil)
		cancel()
	}
	return buildCapabilities(initResp, newResp), nil
}

func (a ACP) run(ctx context.Context, cmd *exec.Cmd, req Request, emit func(Event)) error {
	var acceptUpdates atomic.Bool
	var stateMu sync.Mutex
	var latestConfig []acpConfigOpt
	var currentMode string

	promptCtx, cancelPrompt := context.WithCancel(ctx)
	defer cancelPrompt()
	tracker := NewStreamTracker(emit, req.MaxTurns, cancelPrompt)

	proc, conn, err := a.startProcess(cmd, req, func(method string, params json.RawMessage) {
		if method != "session/update" {
			return
		}
		var env acpUpdateEnvelope
		if json.Unmarshal(params, &env) != nil || len(env.Update) == 0 {
			return
		}
		var peek struct {
			SessionUpdate string         `json:"sessionUpdate"`
			ConfigOptions []acpConfigOpt `json:"configOptions"`
			CurrentModeID string         `json:"currentModeId"`
		}
		if json.Unmarshal(env.Update, &peek) == nil {
			switch peek.SessionUpdate {
			case "config_option_update":
				if len(peek.ConfigOptions) > 0 {
					stateMu.Lock()
					latestConfig = peek.ConfigOptions
					stateMu.Unlock()
				}
			case "current_mode_update":
				if peek.CurrentModeID != "" {
					stateMu.Lock()
					currentMode = peek.CurrentModeID
					stateMu.Unlock()
				}
			}
		}
		if acceptUpdates.Load() {
			tracker.HandleUpdate(env.Update)
		}
	})
	if err != nil {
		return err
	}
	defer proc.stop(a.grace())

	initResp, err := a.initialize(ctx, conn)
	if err != nil {
		return proc.wrapError("ACP initialize", err)
	}

	var sessionResp acpSessionResponse
	sessionID := req.SessionID
	if sessionID == "" {
		if err := conn.call(ctx, "session/new", map[string]any{"cwd": req.Workdir, "mcpServers": []any{}}, &sessionResp); err != nil {
			return proc.wrapError("ACP session/new", err)
		}
		sessionID = strings.TrimSpace(sessionResp.SessionID)
		if sessionID == "" {
			return errors.New("ACP session/new returned an empty sessionId")
		}
	} else {
		if !initResp.AgentCapabilities.LoadSession {
			return errors.New("ACP agent does not support session/load for resuming tasks")
		}
		if err := conn.call(ctx, "session/load", map[string]any{"sessionId": sessionID, "cwd": req.Workdir, "mcpServers": []any{}}, &sessionResp); err != nil {
			return proc.wrapError("ACP session/load", err)
		}
	}
	stateMu.Lock()
	if len(sessionResp.ConfigOptions) == 0 && len(latestConfig) > 0 {
		sessionResp.ConfigOptions = latestConfig
	}
	if sessionResp.Modes != nil && sessionResp.Modes.CurrentModeID == "" && currentMode != "" {
		sessionResp.Modes.CurrentModeID = currentMode
	}
	stateMu.Unlock()

	effectiveModel, effectiveThought, effectiveMode, err := a.applySessionConfig(ctx, conn, sessionID, &sessionResp, req)
	if err != nil {
		return err
	}

	emit(Event{
		Kind:         Session,
		SessionID:    sessionID,
		Model:        effectiveModel,
		ThoughtLevel: effectiveThought,
		Mode:         effectiveMode,
		Summary:      "Session captured",
	})

	var cancelOnce sync.Once
	sendCancel := func() {
		cancelOnce.Do(func() {
			_ = conn.notify("session/cancel", map[string]any{"sessionId": sessionID})
		})
	}

	acceptUpdates.Store(true)
	promptStart := time.Now()

	promptDone := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-promptDone:
			return
		case <-promptCtx.Done():
		}
		sendCancel()
		timer := time.NewTimer(a.grace())
		defer timer.Stop()
		select {
		case <-promptDone:
		case <-proc.exited:
		case <-timer.C:
			softStop(cmd)
			proc.killTree()
		}
	}()

	var promptResp acpPromptResponse
	promptErr := conn.call(context.Background(), "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []map[string]any{{"type": "text", "text": BuildPrompt(req)}},
	}, &promptResp)
	close(promptDone)
	<-cancelDone
	tracker.Flush()

	if ctx.Err() != nil {
		return ctx.Err()
	}
	duration := time.Since(promptStart)
	stats := tracker.Stats(duration)
	if metaDuration := extractMetaDurationMS(promptResp.Meta); metaDuration > 0 {
		stats.DurationMS = metaDuration
	}
	if promptErr != nil {
		if tracker.MaxTurnsExceeded() {
			emit(Event{Kind: Result, Summary: fmt.Sprintf("Reached max_turns limit (%d)", req.MaxTurns), Failed: true, Stats: stats})
			return nil
		}
		return proc.wrapError("ACP session/prompt", promptErr)
	}
	summary := tracker.FinalText()
	failed := false
	switch strings.ToLower(strings.TrimSpace(promptResp.StopReason)) {
	case "", "end_turn", "max_tokens":
	case "cancelled", "canceled":
		if tracker.MaxTurnsExceeded() {
			failed = true
			if summary == "" {
				summary = fmt.Sprintf("Reached max_turns limit (%d)", req.MaxTurns)
			}
		}
	case "refusal", "max_turn_requests":
		failed = true
		if summary == "" {
			summary = "Agent stopped: " + promptResp.StopReason
		}
	default:
		if summary == "" {
			summary = promptResp.StopReason
		}
	}
	emit(Event{
		Kind:    Result,
		Summary: summary,
		Failed:  failed,
		Stats:   stats,
	})
	return nil
}

func (a ACP) grace() time.Duration {
	if a.Grace > 0 {
		return a.Grace
	}
	return 3 * time.Second
}

func (a ACP) initialize(ctx context.Context, conn *acpConn) (acpInitResponse, error) {
	version := a.ClientVersion
	if version == "" {
		version = "dev"
	}
	var resp acpInitResponse
	err := conn.call(ctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo": map[string]any{
			"name":    "cc-gateway",
			"version": version,
		},
	}, &resp)
	return resp, err
}

func (a ACP) applySessionConfig(ctx context.Context, conn *acpConn, sessionID string, state *acpSessionResponse, req Request) (model, thought, mode string, err error) {
	applyConfig := func(configID, value string) error {
		var resp struct {
			ConfigOptions []acpConfigOpt `json:"configOptions"`
		}
		if err := conn.call(ctx, "session/set_config_option", map[string]any{
			"sessionId": sessionID,
			"configId":  configID,
			"value":     value,
		}, &resp); err != nil {
			return fmt.Errorf("ACP set config %q=%q: %w", configID, value, err)
		}
		if len(resp.ConfigOptions) > 0 {
			state.ConfigOptions = resp.ConfigOptions
		} else {
			for i := range state.ConfigOptions {
				if state.ConfigOptions[i].ID == configID {
					state.ConfigOptions[i].CurrentValue = value
				}
			}
		}
		return nil
	}

	// 1. Permission mode (best-effort when the ACP agent exposes a permission config option).
	// When the gateway runs in bypassPermissions mode, prefer switching the agent to
	// client-mediated permissions ("default"/"ask") so tool calls still route through
	// handlePermissionRequest, where normal tools are auto-approved with allow_once
	// and recursive cc-gateway MCP calls are hard-rejected.
	if req.PermissionMode != "" {
		if opt := findConfigOption(state.ConfigOptions, "_permission", "permissionMode", "permission_mode"); opt != nil {
			if value, ok := resolveAgentPermissionMode(opt.Options, req.PermissionMode); ok && value != opt.CurrentValue {
				if err := applyConfig(opt.ID, value); err != nil {
					return "", "", "", err
				}
			}
		}
	}

	// 2. Session mode.
	wantMode := strings.TrimSpace(req.Mode)
	if wantMode == "" && req.SessionID == "" {
		wantMode = strings.TrimSpace(a.DefaultMode)
	}
	if wantMode != "" {
		if state.Modes != nil && len(state.Modes.AvailableModes) > 0 {
			matched, ok := matchModeID(state.Modes.AvailableModes, wantMode)
			if !ok {
				return "", "", "", fmt.Errorf("unsupported mode %q; available modes: %s", wantMode, strings.Join(modeIDs(state.Modes.AvailableModes), ", "))
			}
			if matched != state.Modes.CurrentModeID {
				if err := conn.call(ctx, "session/set_mode", map[string]any{"sessionId": sessionID, "modeId": matched}, nil); err != nil {
					return "", "", "", fmt.Errorf("ACP set mode %q: %w", matched, err)
				}
				state.Modes.CurrentModeID = matched
			}
		} else if opt := findConfigOption(state.ConfigOptions, "mode", "mode"); opt != nil {
			matched, ok := matchOptionValue(opt.Options, wantMode)
			if !ok {
				return "", "", "", fmt.Errorf("unsupported mode %q; available modes: %s", wantMode, strings.Join(optionValues(opt.Options), ", "))
			}
			if matched != opt.CurrentValue {
				if err := applyConfig(opt.ID, matched); err != nil {
					return "", "", "", err
				}
			}
		} else {
			if err := conn.call(ctx, "session/set_mode", map[string]any{"sessionId": sessionID, "modeId": wantMode}, nil); err != nil {
				return "", "", "", fmt.Errorf("ACP set mode %q: %w", wantMode, err)
			}
		}
	}

	// 3. Model (must be applied before thought_level because effort options depend on the selected model).
	wantModel := strings.TrimSpace(req.Model)
	if wantModel == "" && req.SessionID == "" {
		wantModel = strings.TrimSpace(a.DefaultModel)
	}
	if wantModel != "" {
		if opt := findConfigOption(state.ConfigOptions, "model", "model"); opt != nil {
			matched, matchErr := matchModelOption(opt.Options, wantModel)
			if matchErr != nil {
				return "", "", "", matchErr
			}
			if matched != opt.CurrentValue {
				if err := applyConfig(opt.ID, matched); err != nil {
					return "", "", "", err
				}
			}
		} else if state.Models != nil && len(state.Models.AvailableModels) > 0 {
			matched, matchErr := matchModelInfo(state.Models.AvailableModels, wantModel)
			if matchErr != nil {
				return "", "", "", matchErr
			}
			if matched != state.Models.CurrentModelID {
				if err := conn.call(ctx, "session/set_model", map[string]any{"sessionId": sessionID, "modelId": matched}, nil); err != nil {
					return "", "", "", fmt.Errorf("ACP set model %q: %w", matched, err)
				}
				state.Models.CurrentModelID = matched
			}
		} else {
			if err := conn.call(ctx, "session/set_model", map[string]any{"sessionId": sessionID, "modelId": wantModel}, nil); err != nil {
				return "", "", "", fmt.Errorf("ACP set model %q: %w", wantModel, err)
			}
		}
	}

	// 4. Thought level / reasoning effort (validated against the refreshed configOptions).
	wantThought := strings.TrimSpace(req.ThoughtLevel)
	if wantThought == "" && req.SessionID == "" {
		wantThought = strings.TrimSpace(a.DefaultThoughtLevel)
	}
	if wantThought != "" {
		opt := findConfigOption(state.ConfigOptions, "thought_level", "thinkingEffort", "reasoning_effort", "thought_level")
		if opt == nil {
			return "", "", "", fmt.Errorf("active ACP model does not expose a thought_level configuration option (requested %q)", wantThought)
		}
		matched, ok := matchOptionValue(opt.Options, wantThought)
		if !ok {
			return "", "", "", fmt.Errorf("unsupported thought_level %q for current model; available options: %s", wantThought, strings.Join(optionValues(opt.Options), ", "))
		}
		if matched != opt.CurrentValue {
			if err := applyConfig(opt.ID, matched); err != nil {
				return "", "", "", err
			}
		}
	}

	model, thought, mode = currentSessionSelections(state)
	return model, thought, mode, nil
}

// --- Process & JSON-RPC transport ---

type acpProcess struct {
	cmd      *exec.Cmd
	killTree func()
	stdin    io.WriteCloser
	stdout   *os.File
	stderr   *limitedText
	exited   chan struct{}
	waitCh   chan error
	closed   sync.Once
}

func (a ACP) startProcess(cmd *exec.Cmd, req Request, onNotify func(string, json.RawMessage)) (*acpProcess, *acpConn, error) {
	if cmd.Dir == "" {
		cmd.Dir = req.Workdir
	}
	for _, entry := range cmd.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "CC_GATEWAY_URL", "CC_GATEWAY_TASK_ID", "CC_GATEWAY_BIN", "CC_GATEWAY_WORKER_TOKEN":
		default:
			cmd.Env = append(cmd.Env, entry)
		}
	}
	if req.WorkerToken != "" {
		cmd.Env = append(cmd.Env,
			"CC_GATEWAY_URL="+req.WorkerURL,
			"CC_GATEWAY_TASK_ID="+req.WorkerID,
			"CC_GATEWAY_BIN="+req.WorkerBin,
			"CC_GATEWAY_WORKER_TOKEN="+req.WorkerToken,
		)
	}
	stderr := &limitedText{}
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	output, stdout, err := os.Pipe()
	if err != nil {
		stdin.Close()
		return nil, nil, err
	}
	cmd.Stdout = stdout
	killTree, err := subprocess.StartTree(cmd)
	if err != nil {
		stdout.Close()
		output.Close()
		stdin.Close()
		return nil, nil, fmt.Errorf("start ACP agent: %w", err)
	}
	stdout.Close()

	proc := &acpProcess{
		cmd:      cmd,
		killTree: killTree,
		stdin:    stdin,
		stdout:   output,
		stderr:   stderr,
		exited:   make(chan struct{}),
		waitCh:   make(chan error, 1),
	}
	go func() {
		proc.waitCh <- cmd.Wait()
		close(proc.exited)
	}()

	conn := newACPConn(stdin, output, onNotify, func(method string, params json.RawMessage) (any, *rpcError) {
		if method == "session/request_permission" {
			return handlePermissionRequest(params), nil
		}
		return nil, &rpcError{Code: -32601, Message: "Method not found: " + method}
	})
	return proc, conn, nil
}

func (p *acpProcess) stop(grace time.Duration) {
	p.closed.Do(func() {
		defer p.killTree()
		_ = p.stdin.Close()
		_ = p.stdout.Close()
		if grace <= 0 || grace > time.Second {
			grace = time.Second
		}
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-p.exited:
		case <-timer.C:
			softStop(p.cmd)
			p.killTree()
			<-p.exited
		}
	})
}

func (p *acpProcess) wrapError(stage string, err error) error {
	if detail := strings.TrimSpace(p.stderr.String()); detail != "" {
		return fmt.Errorf("%s: %w (stderr: %s)", stage, err, detail)
	}
	return fmt.Errorf("%s: %w", stage, err)
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("RPC error %d: %s", e.Code, e.Message)
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcResult struct {
	result json.RawMessage
	err    error
}

type acpConn struct {
	writer   io.Writer
	writeMu  sync.Mutex
	nextID   atomic.Int64
	mu       sync.Mutex
	pending  map[string]chan rpcResult
	closed   chan struct{}
	closeErr error
	onNotify func(string, json.RawMessage)
	onReq    func(string, json.RawMessage) (any, *rpcError)
}

func newACPConn(w io.Writer, r io.Reader, onNotify func(string, json.RawMessage), onReq func(string, json.RawMessage) (any, *rpcError)) *acpConn {
	c := &acpConn{
		writer:   w,
		pending:  make(map[string]chan rpcResult),
		closed:   make(chan struct{}),
		onNotify: onNotify,
		onReq:    onReq,
	}
	go c.readLoop(r)
	return c
}

func (c *acpConn) readLoop(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg rpcEnvelope
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		hasID := len(msg.ID) > 0 && string(msg.ID) != "null"
		switch {
		case msg.Method != "" && hasID:
			go c.handleServerRequest(msg.ID, msg.Method, msg.Params)
		case msg.Method != "":
			if c.onNotify != nil {
				c.onNotify(msg.Method, msg.Params)
			}
		case hasID:
			key := canonicalID(msg.ID)
			c.mu.Lock()
			ch := c.pending[key]
			delete(c.pending, key)
			c.mu.Unlock()
			if ch != nil {
				var err error
				if msg.Error != nil {
					err = msg.Error
				}
				ch <- rpcResult{result: msg.Result, err: err}
			}
		}
	}
	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	c.mu.Lock()
	c.closeErr = err
	for key, ch := range c.pending {
		delete(c.pending, key)
		ch <- rpcResult{err: err}
	}
	close(c.closed)
	c.mu.Unlock()
}

func (c *acpConn) handleServerRequest(id json.RawMessage, method string, params json.RawMessage) {
	var result any
	var rpcErr *rpcError
	if c.onReq != nil {
		result, rpcErr = c.onReq(method, params)
	} else {
		rpcErr = &rpcError{Code: -32601, Message: "Method not found"}
	}
	payload := map[string]any{"jsonrpc": "2.0", "id": id}
	if rpcErr != nil {
		payload["error"] = rpcErr
	} else {
		payload["result"] = result
	}
	_ = c.writeJSON(payload)
}

func (c *acpConn) call(ctx context.Context, method string, params any, out any) error {
	id := c.nextID.Add(1)
	key := fmt.Sprintf("%d", id)
	ch := make(chan rpcResult, 1)
	c.mu.Lock()
	select {
	case <-c.closed:
		err := c.closeErr
		c.mu.Unlock()
		return err
	default:
		c.pending[key] = ch
	}
	c.mu.Unlock()

	if err := c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
		return err
	}

	select {
	case res := <-ch:
		if res.err != nil {
			return res.err
		}
		if out != nil && len(res.result) > 0 {
			if err := json.Unmarshal(res.result, out); err != nil {
				return fmt.Errorf("decode %s response: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
		return ctx.Err()
	}
}

func (c *acpConn) notify(method string, params any) error {
	return c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *acpConn) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.writer.Write(data)
	return err
}

func canonicalID(raw json.RawMessage) string {
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return fmt.Sprintf("%d", n)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

// --- ACP protocol schema types & helpers ---

type acpInitResponse struct {
	ProtocolVersion   int `json:"protocolVersion"`
	AgentCapabilities struct {
		LoadSession         bool `json:"loadSession"`
		SessionCapabilities struct {
			Close json.RawMessage `json:"close"`
		} `json:"sessionCapabilities"`
	} `json:"agentCapabilities"`
	AgentInfo struct {
		Name    string `json:"name"`
		Title   string `json:"title"`
		Version string `json:"version"`
	} `json:"agentInfo"`
}

type acpModeInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type acpModesState struct {
	CurrentModeID  string        `json:"currentModeId"`
	AvailableModes []acpModeInfo `json:"availableModes"`
}

type acpModelInfo struct {
	ModelID     string          `json:"modelId"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Meta        json.RawMessage `json:"_meta"`
}

type acpModelsState struct {
	CurrentModelID  string         `json:"currentModelId"`
	AvailableModels []acpModelInfo `json:"availableModels"`
}

type acpConfigOptChoice struct {
	Value       string          `json:"value"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Meta        json.RawMessage `json:"_meta"`
}

type acpConfigOpt struct {
	Type         string               `json:"type"`
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Description  string               `json:"description"`
	Category     string               `json:"category"`
	CurrentValue string               `json:"currentValue"`
	Options      []acpConfigOptChoice `json:"options"`
}

type acpSessionResponse struct {
	SessionID     string          `json:"sessionId"`
	Modes         *acpModesState  `json:"modes"`
	Models        *acpModelsState `json:"models"`
	ConfigOptions []acpConfigOpt  `json:"configOptions"`
}

type acpPromptResponse struct {
	StopReason string          `json:"stopReason"`
	Meta       json.RawMessage `json:"_meta"`
}

type acpPermissionRequest struct {
	SessionID string `json:"sessionId"`
	ToolCall  struct {
		ToolCallID string          `json:"toolCallId"`
		Title      string          `json:"title"`
		Name       string          `json:"name"`
		Kind       string          `json:"kind"`
		RawInput   json.RawMessage `json:"rawInput"`
	} `json:"toolCall"`
	Options []struct {
		OptionID string `json:"optionId"`
		Name     string `json:"name"`
		Kind     string `json:"kind"`
	} `json:"options"`
}

func resolveAgentPermissionMode(choices []acpConfigOptChoice, requested string) (string, bool) {
	if strings.EqualFold(strings.TrimSpace(requested), "bypassPermissions") {
		for _, candidate := range []string{"default", "ask"} {
			if value, ok := matchOptionValue(choices, candidate); ok {
				return value, true
			}
		}
	}
	return matchOptionValue(choices, requested)
}

func handlePermissionRequest(params json.RawMessage) map[string]any {
	var req acpPermissionRequest
	if json.Unmarshal(params, &req) != nil {
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
	}
	if isDisallowedGatewayMCP(req.ToolCall.Name, req.ToolCall.Title, req.ToolCall.RawInput) {
		for _, kind := range []string{"reject_once", "reject_always"} {
			for _, opt := range req.Options {
				if strings.EqualFold(opt.Kind, kind) {
					return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": opt.OptionID}}
				}
			}
		}
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
	}
	// Prefer allow_once over allow_always so every tool call remains subject to
	// gateway inspection and we never persist global allow rules in the ACP agent.
	for _, kind := range []string{"allow_once", "allow_always"} {
		for _, opt := range req.Options {
			if strings.EqualFold(opt.Kind, kind) {
				return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": opt.OptionID}}
			}
		}
	}
	if len(req.Options) > 0 {
		return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": req.Options[0].OptionID}}
	}
	return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
}

func isDisallowedGatewayMCP(name, title string, rawInput json.RawMessage) bool {
	if isGatewayMCPIdentifier(name) || isGatewayMCPIdentifier(title) {
		return true
	}
	normName := strings.ToLower(strings.TrimSpace(name))
	if normName == "" || isMCPProxyTool(normName) {
		if rawInputTargetsGatewayMCP(rawInput) {
			return true
		}
		normTitle := strings.ToLower(strings.TrimSpace(title))
		if strings.Contains(normTitle, "mcp") && isGatewayServerMention(normTitle) {
			return true
		}
	}
	return false
}

func isMCPProxyTool(normName string) bool {
	switch normName {
	case "mcp", "mcp_invoke", "use_mcp_tool", "call_mcp_tool", "mcp_call":
		return true
	default:
		return false
	}
}

func isGatewayServerName(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	return lower == "cc-gateway" || lower == "cc_gateway"
}

func isGatewayServerMention(lower string) bool {
	return strings.Contains(lower, "cc-gateway") || strings.Contains(lower, "cc_gateway")
}

func isGatewayMCPIdentifier(candidate string) bool {
	lower := strings.ToLower(strings.TrimSpace(candidate))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "mcp__cc-gateway") || strings.Contains(lower, "mcp__cc_gateway") {
		return true
	}
	if rest, ok := strings.CutPrefix(lower, "mcp__"); ok {
		server, _, _ := strings.Cut(rest, "__")
		if isGatewayServerMention(server) {
			return true
		}
	}
	for _, prefix := range []string{"mcp:", "mcp/", "mcp."} {
		if rest, ok := strings.CutPrefix(lower, prefix); ok {
			lower = strings.TrimSpace(rest)
			break
		}
	}
	for _, server := range []string{"cc-gateway", "cc_gateway"} {
		if lower == server {
			return true
		}
		for _, sep := range []string{"__", ":", "/", "."} {
			if strings.HasPrefix(lower, server+sep) {
				return true
			}
		}
	}
	return false
}

func rawInputTargetsGatewayMCP(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for _, key := range []string{"server", "server_name", "serverName", "mcp_server", "mcpServer"} {
		if v, ok := fields[key].(string); ok && isGatewayServerName(v) {
			return true
		}
	}
	for _, key := range []string{"tool_name", "toolName", "tool", "name"} {
		if v, ok := fields[key].(string); ok && isGatewayMCPIdentifier(v) {
			return true
		}
	}
	return false
}

func buildCapabilities(initResp acpInitResponse, sess acpSessionResponse) Capabilities {
	caps := Capabilities{
		AgentName:    initResp.AgentInfo.Name,
		AgentTitle:   initResp.AgentInfo.Title,
		AgentVersion: initResp.AgentInfo.Version,
		LoadSession:  initResp.AgentCapabilities.LoadSession,
	}
	if sess.Modes != nil {
		caps.CurrentMode = sess.Modes.CurrentModeID
		for _, m := range sess.Modes.AvailableModes {
			caps.Modes = append(caps.Modes, OptionChoice{Value: m.ID, Name: m.Name, Description: m.Description})
		}
	}
	for _, opt := range sess.ConfigOptions {
		co := ConfigOption{
			ID:           opt.ID,
			Name:         opt.Name,
			Description:  opt.Description,
			Category:     opt.Category,
			Type:         opt.Type,
			CurrentValue: opt.CurrentValue,
		}
		for _, choice := range opt.Options {
			co.Options = append(co.Options, OptionChoice{Value: choice.Value, Name: choice.Name, Description: choice.Description})
		}
		caps.ConfigOptions = append(caps.ConfigOptions, co)
		switch strings.ToLower(opt.Category) {
		case "model":
			caps.CurrentModel = opt.CurrentValue
			for _, choice := range opt.Options {
				mc := ModelChoice{ID: choice.Value, Name: choice.Name, Description: choice.Description}
				mc.EffortOptions, mc.DefaultEffort = extractModelEffortMeta(choice.Meta)
				caps.Models = append(caps.Models, mc)
			}
		case "thought_level":
			caps.CurrentThought = opt.CurrentValue
			caps.ThoughtLevels = co.Options
		case "mode":
			if caps.CurrentMode == "" {
				caps.CurrentMode = opt.CurrentValue
			}
			if len(caps.Modes) == 0 {
				caps.Modes = co.Options
			}
		}
	}
	if len(caps.Models) == 0 && sess.Models != nil {
		caps.CurrentModel = sess.Models.CurrentModelID
		for _, m := range sess.Models.AvailableModels {
			mc := ModelChoice{ID: m.ModelID, Name: m.Name, Description: m.Description}
			mc.EffortOptions, mc.DefaultEffort = extractModelEffortMeta(m.Meta)
			caps.Models = append(caps.Models, mc)
		}
	}
	return caps
}

func cloneCapabilities(c Capabilities) Capabilities {
	c.Modes = slices.Clone(c.Modes)
	c.ThoughtLevels = slices.Clone(c.ThoughtLevels)
	if len(c.Models) > 0 {
		models := make([]ModelChoice, len(c.Models))
		for i, m := range c.Models {
			m.EffortOptions = slices.Clone(m.EffortOptions)
			models[i] = m
		}
		c.Models = models
	}
	if len(c.ConfigOptions) > 0 {
		opts := make([]ConfigOption, len(c.ConfigOptions))
		for i, o := range c.ConfigOptions {
			o.Options = slices.Clone(o.Options)
			opts[i] = o
		}
		c.ConfigOptions = opts
	}
	return c
}

func extractModelEffortMeta(meta json.RawMessage) ([]string, string) {
	if len(meta) == 0 {
		return nil, ""
	}
	var obj struct {
		MinimaxModel *struct {
			Thinking *struct {
				DefaultEffort string   `json:"defaultEffort"`
				EffortOptions []string `json:"effortOptions"`
			} `json:"thinking"`
		} `json:"minimax-code/model"`
	}
	if json.Unmarshal(meta, &obj) != nil || obj.MinimaxModel == nil || obj.MinimaxModel.Thinking == nil {
		return nil, ""
	}
	return slices.Clone(obj.MinimaxModel.Thinking.EffortOptions), obj.MinimaxModel.Thinking.DefaultEffort
}

func extractMetaDurationMS(meta json.RawMessage) int64 {
	if len(meta) == 0 {
		return 0
	}
	var obj struct {
		MinimaxTurn *struct {
			DurationMS int64 `json:"durationMs"`
		} `json:"minimax-code/turn"`
	}
	if json.Unmarshal(meta, &obj) != nil || obj.MinimaxTurn == nil {
		return 0
	}
	return obj.MinimaxTurn.DurationMS
}

func currentSessionSelections(state *acpSessionResponse) (model, thought, mode string) {
	if state.Modes != nil {
		mode = state.Modes.CurrentModeID
	}
	if state.Models != nil {
		model = state.Models.CurrentModelID
	}
	for _, opt := range state.ConfigOptions {
		switch strings.ToLower(opt.Category) {
		case "model":
			if opt.CurrentValue != "" {
				model = opt.CurrentValue
			}
		case "thought_level":
			if opt.CurrentValue != "" {
				thought = opt.CurrentValue
			}
		case "mode":
			if opt.CurrentValue != "" && mode == "" {
				mode = opt.CurrentValue
			}
		}
	}
	return model, thought, mode
}

func findConfigOption(options []acpConfigOpt, category string, fallbackIDs ...string) *acpConfigOpt {
	for i := range options {
		if category != "" && strings.EqualFold(options[i].Category, category) {
			return &options[i]
		}
	}
	for _, id := range fallbackIDs {
		for i := range options {
			if strings.EqualFold(options[i].ID, id) {
				return &options[i]
			}
		}
	}
	return nil
}

func matchOptionValue(choices []acpConfigOptChoice, want string) (string, bool) {
	for _, c := range choices {
		if c.Value == want {
			return c.Value, true
		}
	}
	for _, c := range choices {
		if strings.EqualFold(c.Value, want) {
			return c.Value, true
		}
	}
	return "", false
}

func matchModelOption(choices []acpConfigOptChoice, want string) (string, error) {
	if v, ok := matchOptionValue(choices, want); ok {
		return v, nil
	}
	var matched []string
	for _, c := range choices {
		if strings.EqualFold(strings.TrimSpace(c.Name), want) {
			matched = append(matched, c.Value)
		}
	}
	if len(matched) == 1 {
		return matched[0], nil
	}
	if len(matched) > 1 {
		return "", fmt.Errorf("ambiguous model %q; matches: %s", want, strings.Join(matched, ", "))
	}
	return "", fmt.Errorf("unsupported model %q; available models: %s", want, strings.Join(optionValues(choices), ", "))
}

func matchModelInfo(models []acpModelInfo, want string) (string, error) {
	choices := make([]acpConfigOptChoice, len(models))
	for i, m := range models {
		choices[i] = acpConfigOptChoice{Value: m.ModelID, Name: m.Name}
	}
	return matchModelOption(choices, want)
}

func matchModeID(modes []acpModeInfo, want string) (string, bool) {
	for _, m := range modes {
		if m.ID == want {
			return m.ID, true
		}
	}
	for _, m := range modes {
		if strings.EqualFold(m.ID, want) || strings.EqualFold(m.Name, want) {
			return m.ID, true
		}
	}
	return "", false
}

func optionValues(choices []acpConfigOptChoice) []string {
	out := make([]string, 0, len(choices))
	for _, c := range choices {
		out = append(out, c.Value)
	}
	return out
}

func modeIDs(modes []acpModeInfo) []string {
	out := make([]string, 0, len(modes))
	for _, m := range modes {
		out = append(out, m.ID)
	}
	return out
}

type limitedText struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *limitedText) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.b.Write(p[:min(len(p), 2048-w.b.Len())])
	return len(p), nil
}

func (w *limitedText) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}
