package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/textutil"
	"cc-gateway/internal/topology"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

var Version = "2.3.0"

const DefaultCacheKeepalive = 170 * time.Second
const maxWaitSeconds = 600
const maxKeepaliveSeconds = 3600
const protocolHeartbeat = 18 * time.Second

type keepaliveContextKey struct{}

func withKeepaliveQuery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if raw := strings.TrimSpace(r.URL.Query().Get("keepalive")); raw != "" {
			sec, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || sec < 0 || sec > maxKeepaliveSeconds {
				http.Error(w, "keepalive query parameter must be an integer between 0 and 3600", http.StatusBadRequest)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), keepaliveContextKey{}, time.Duration(sec)*time.Second))
		}
		next.ServeHTTP(w, r)
	})
}

type WorkerArgs struct {
	ID               string   `json:"task_id,omitempty" jsonschema:"Existing task_id to resume or interrupt-and-redirect with a new prompt, or omit/new to start a new task."`
	Workdir          string   `json:"workdir,omitempty"`
	Prompt           string   `json:"prompt,omitempty"`
	Title            string   `json:"title,omitempty"`
	Isolate          bool     `json:"isolate,omitempty" jsonschema:"Create an isolated Git worktree for parallel code edits. Omit or false to run directly in workdir."`
	BaseBranch       string   `json:"base_branch,omitempty"`
	Nodes            []string `json:"nodes,omitempty" jsonschema:"Optional topology node IDs to mark as occupied and inject a zero-truncation signpost card (summary, constraints, occupancy, asset counts, inspect command) into the worker."`
	Model            string   `json:"model,omitempty" jsonschema:"Optional ACP model ID (or unique model name) for this task or resumed round."`
	ThoughtLevel     string   `json:"thought_level,omitempty" jsonschema:"Optional ACP reasoning/thinking effort (e.g. low, medium, high, xhigh, max)."`
	Mode             string   `json:"mode,omitempty" jsonschema:"Optional ACP session mode (e.g. default, plan)."`
	MaxTurns         *int     `json:"max_turns,omitempty"`
	Stop             bool     `json:"stop,omitempty" jsonschema:"Stop an active task_id without starting a new round."`
	ListCapabilities bool     `json:"list_capabilities,omitempty" jsonschema:"Query the active ACP agent's available models, thought levels, and modes without starting a task."`
}

type workerResult struct {
	ID                  string               `json:"task_id,omitempty"`
	Status              manager.Status       `json:"status,omitempty"`
	Workdir             string               `json:"workdir,omitempty"`
	WorktreePath        string               `json:"worktree_path,omitempty"`
	Branch              string               `json:"branch,omitempty"`
	Model               string               `json:"model,omitempty"`
	ThoughtLevel        string               `json:"thought_level,omitempty"`
	Mode                string               `json:"mode,omitempty"`
	Nodes               []string             `json:"nodes,omitempty"`
	Concurrent          bool                 `json:"concurrent_workdir_warning,omitempty"`
	ConcurrentNode      bool                 `json:"concurrent_node_warning,omitempty"`
	ConcurrentNodeTasks []string             `json:"concurrent_node_task_ids,omitempty"`
	Capabilities        *runner.Capabilities `json:"capabilities,omitempty"`
}

func worker(ctx context.Context, tasks *manager.Manager, args WorkerArgs) (workerResult, error) {
	if args.ListCapabilities {
		if args.ID != "" || args.Prompt != "" || args.Stop {
			return workerResult{}, errors.New("list_capabilities cannot be combined with task_id, prompt, or stop")
		}
		caps, err := tasks.Capabilities(ctx, args.Workdir)
		if err != nil {
			return workerResult{}, err
		}
		return workerResult{Capabilities: &caps}, nil
	}
	var task manager.Snapshot
	var err error
	switch {
	case args.ID == "" || args.ID == "new":
		if args.Stop {
			return workerResult{}, errors.New("stop requires an existing task_id")
		}
		task, err = tasks.Start(ctx, manager.StartRequest{
			Workdir: args.Workdir, Prompt: args.Prompt, Title: args.Title,
			Model: args.Model, ThoughtLevel: args.ThoughtLevel, Mode: args.Mode,
			MaxTurns: args.MaxTurns, Isolate: args.Isolate, BaseBranch: args.BaseBranch, Nodes: args.Nodes,
		})
	case args.Stop:
		if args.Prompt != "" {
			return workerResult{}, errors.New("stop cannot be combined with prompt; send prompt without stop to redirect an active task")
		}
		task, err = tasks.Interrupt(ctx, args.ID, "")
	default:
		task, err = tasks.Dispatch(ctx, args.ID, manager.ContinueRequest{
			Prompt: args.Prompt, Model: args.Model, ThoughtLevel: args.ThoughtLevel,
			Mode: args.Mode, MaxTurns: args.MaxTurns,
		})
	}
	return workerResult{
		ID: task.ID, Status: task.Status, Workdir: task.Workdir, WorktreePath: task.WorktreePath,
		Branch: task.Branch, Model: task.Model, ThoughtLevel: task.ThoughtLevel, Mode: task.Mode,
		Nodes: task.Nodes, Concurrent: task.Concurrent, ConcurrentNode: task.ConcurrentNode,
		ConcurrentNodeTasks: task.ConcurrentNodeTasks,
	}, err
}

type waitArgs struct {
	ID   string   `json:"task_id,omitempty"`
	IDs  []string `json:"task_ids,omitempty" jsonschema:"Up to 256 task IDs; returns all completed tasks in one batch."`
	Peek bool     `json:"peek,omitempty" jsonschema:"Return current task status immediately without waiting. Omit for normal waiting."`
}

type waitResult struct {
	ID             string                `json:"task_id"`
	Status         manager.Status        `json:"status"`
	TimedOut       bool                  `json:"timed_out"`
	Phase          string                `json:"phase,omitempty"`
	CurrentTool    string                `json:"current_tool,omitempty"`
	Turns          int                   `json:"turns,omitempty"`
	IdleSec        int                   `json:"idle_sec,omitempty"`
	DurationSec    int64                 `json:"duration_sec,omitempty"`
	RecentActions  []string              `json:"recent_actions,omitempty"`
	Completed      []waitResult          `json:"completed,omitempty"`
	OtherTasks     []manager.WaitTask    `json:"other_tasks,omitempty"`
	WorktreePath   string                `json:"worktree_path,omitempty"`
	Model          string                `json:"model,omitempty"`
	ThoughtLevel   string                `json:"thought_level,omitempty"`
	Mode           string                `json:"mode,omitempty"`
	DiffStat       string                `json:"diff_stat,omitempty"`
	Submitted      *bool                 `json:"submitted,omitempty"`
	TouchedModules []string              `json:"touched_modules,omitempty"`
	ProbeUpdated   *bool                 `json:"probe_updated,omitempty"`
	Checks         []topology.CheckEntry `json:"checks,omitempty"`
	ChecksTotal    int                   `json:"checks_total,omitempty"`
	Findings       []gate.Finding        `json:"findings,omitempty"`
	PassedFindings []gate.Finding        `json:"passed_findings,omitempty"`
	TreeHash       string                `json:"tree_hash,omitempty"`
	FilesRead      int                   `json:"files_read"`
	Summary        string                `json:"summary,omitempty"`
}

const cacheKeepaliveNext = "Cache keep-alive only. Do not analyze or run any other tool; immediately call wait again with these task_ids."

type keepaliveResult struct {
	Status       string             `json:"status"`
	RunningCount int                `json:"running_count"`
	TaskIDs      []string           `json:"task_ids"`
	Tasks        []manager.WaitTask `json:"tasks,omitempty"`
	Next         string             `json:"next"`
}

func waitPulse(result manager.WaitResult) []manager.WaitTask {
	tasks := make([]manager.WaitTask, 0, 1+len(result.OtherTasks))
	if result.ID != "" {
		tasks = append(tasks, manager.WaitTask{
			ID: result.ID, Status: result.Status, Phase: result.Phase,
			CurrentTool: textutil.Clip(result.CurrentTool, 256),
			Turns: result.Turns, IdleSec: result.IdleSec,
		})
	}
	for _, task := range result.OtherTasks {
		task.CurrentTool = textutil.Clip(task.CurrentTool, 256)
		tasks = append(tasks, task)
	}
	return tasks
}

func buildWaitResult(result manager.WaitResult, peek bool) waitResult {
	out := waitResult{
		ID: result.ID, Status: result.Status, TimedOut: result.TimedOut,
		Turns: result.Turns, DurationSec: result.ElapsedSec,
		FilesRead: result.FilesRead, Model: result.Model, ThoughtLevel: result.ThoughtLevel, Mode: result.Mode,
	}
	if result.TimedOut || peek {
		out.Phase, out.CurrentTool = result.Phase, textutil.Clip(result.CurrentTool, 256)
		out.IdleSec = result.IdleSec
		for _, action := range result.RecentActions {
			out.RecentActions = append(out.RecentActions, textutil.Clip(action, 256))
		}
	}
	if result.TimedOut {
		return out
	}
	out.WorktreePath = result.WorktreePath
	if result.Error != "" {
		out.Summary = textutil.Clip(result.Error, 2048)
	}
	if result.WorktreePath != "" || result.Submission != nil {
		submitted := result.Submitted
		out.Submitted = &submitted
		if s := result.Submission; s != nil {
			out.TreeHash, out.DiffStat = s.TreeHash, s.DiffStat
			out.TouchedModules, out.ProbeUpdated = s.TouchedModules, &s.ProbeUpdated
			out.Checks = slices.Clone(s.Checks)
			out.ChecksTotal = s.ChecksTotal
			out.PassedFindings = findingPreview(s.PassedFindings)
		} else if len(result.Findings) > 0 {
			out.Findings = findingPreview(result.Findings)
		}
	}
	if out.Summary == "" {
		out.Summary = textutil.Clip(result.FinalResult, 4096)
	}
	return out
}

func wait(ctx context.Context, tasks *manager.Manager, req *sdk.CallToolRequest, args waitArgs, heartbeat, cacheKeepalive time.Duration) (any, error) {
	if (args.ID == "") == (len(args.IDs) == 0) {
		return nil, errors.New("provide exactly one of task_id or task_ids")
	}
	ids := args.IDs
	if args.ID != "" {
		ids = []string{args.ID}
	}
	if override, ok := ctx.Value(keepaliveContextKey{}).(time.Duration); ok {
		cacheKeepalive = override
	}
	timeout := maxWaitSeconds * time.Second
	if args.Peek {
		timeout = 0
	}
	keepaliveFirst := !args.Peek && cacheKeepalive > 0
	if keepaliveFirst {
		timeout = min(cacheKeepalive, maxKeepaliveSeconds*time.Second)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !args.Peek && req != nil {
		go func() {
			start := time.Now()
			ticker := time.NewTicker(heartbeat)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if token := req.Params.GetProgressToken(); token != nil {
						_ = req.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{ProgressToken: token,
							Progress: time.Since(start).Seconds(), Message: "Waiting for worker completion"})
					} else {
						ping, stop := context.WithTimeout(ctx, 3*time.Second)
						_ = req.Session.Ping(ping, nil)
						stop()
					}
				}
			}
		}()
	}
	result, err := tasks.Wait(ctx, ids, timeout)
	if err != nil {
		return nil, err
	}
	if result.TimedOut && keepaliveFirst {
		return keepaliveResult{"keepalive", len(ids), ids, waitPulse(result), cacheKeepaliveNext}, nil
	}
	otherTasks := slices.Clone(result.OtherTasks)
	for i := range otherTasks {
		otherTasks[i].CurrentTool = textutil.Clip(otherTasks[i].CurrentTool, 256)
	}
	if len(result.Completed) > 0 {
		completed := make([]waitResult, len(result.Completed))
		for i, item := range result.Completed {
			completed[i] = buildWaitResult(item, false)
		}
		return waitResult{
			ID: result.ID, Status: result.Status, TimedOut: result.TimedOut,
			OtherTasks: otherTasks, Completed: completed,
		}, nil
	}
	if !args.Peek && !result.Status.Active() {
		return waitResult{
			ID: result.ID, Status: result.Status, TimedOut: result.TimedOut,
			OtherTasks: otherTasks, Completed: []waitResult{buildWaitResult(result, false)},
		}, nil
	}
	out := buildWaitResult(result, args.Peek)
	out.OtherTasks = otherTasks
	return out, nil
}

func Register(mux *http.ServeMux, tasks *manager.Manager, cacheKeepalive time.Duration) {
	registerHTTP(mux, newServer(tasks, protocolHeartbeat, cacheKeepalive))
}

func registerHTTP(mux *http.ServeMux, server *sdk.Server) {
	get := func(*http.Request) *sdk.Server { return server }
	handler := sdk.NewStreamableHTTPHandler(get, &sdk.StreamableHTTPOptions{SessionTimeout: time.Hour, MaxRequestBodyBytes: 2 << 20})
	mux.Handle("/mcp", withKeepaliveQuery(handler))
}

// newToolServer orders the 4 gateway tools after the SDK's name-sorted lookup.
func newToolServer() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "cc-gateway", Version: Version}, nil)
	order := []string{"topology", "worker", "wait", "merge"}
	s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			result, err := next(ctx, method, req)
			if list, ok := result.(*sdk.ListToolsResult); method == "tools/list" && ok && list != nil {
				out := *list
				out.Tools = slices.Clone(list.Tools)
				slices.SortStableFunc(out.Tools, func(a, b *sdk.Tool) int {
					return cmp.Compare(slices.Index(order, a.Name), slices.Index(order, b.Name))
				})
				return &out, err
			}
			return result, err
		}
	})
	return s
}

func newServer(tasks *manager.Manager, heartbeat, cacheKeepalive time.Duration) *sdk.Server {
	s := newToolServer()
	registerTopology(s, tasks)
	add(s, "worker", "cc-gateway: Start an ACP worker (optional isolate, nodes, model, thought_level, mode), send a new prompt to resume an idle task or auto-interrupt-and-redirect a running task, stop: true to stop, or list_capabilities: true to query agent options.", func(ctx context.Context, _ *sdk.CallToolRequest, in WorkerArgs) (workerResult, error) {
		return worker(ctx, tasks, in)
	})
	add(s, "wait", "cc-gateway: Wait for finished tasks (up to 256 task_ids, returning all completed tasks in one batch) with automatic cache keepalive (default 170s, configurable via --cache-keepalive-sec or /mcp?keepalive=<sec>). On keepalive, immediately call wait again with the returned task_ids. Use peek: true only for immediate status.", func(ctx context.Context, req *sdk.CallToolRequest, in waitArgs) (any, error) {
		return wait(ctx, tasks, req, in, heartbeat, cacheKeepalive)
	})
	registerReview(s, tasks)
	return s
}

func add[In, Out any](s *sdk.Server, name, description string, invoke func(context.Context, *sdk.CallToolRequest, In) (Out, error)) {
	sdk.AddTool(s, &sdk.Tool{Name: name, Description: description}, func(ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		out, err := invoke(ctx, req, in)
		if err != nil {
			data, _ := json.Marshal(map[string]string{"error": textutil.Clip(err.Error(), 2048)})
			return &sdk.CallToolResult{IsError: true, StructuredContent: json.RawMessage(data),
				Content: []sdk.Content{&sdk.TextContent{Text: string(data)}}}, nil, nil
		}
		return nil, out, nil
	})
}
