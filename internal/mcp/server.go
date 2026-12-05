package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/runner"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

var Version = "0.9.0"

const (
	DefaultCacheKeepalive = 220 * time.Second
	maxWaitSeconds        = 600
	protocolHeartbeat     = 18 * time.Second
)

type WorkerArgs struct {
	ID             string   `json:"task_id,omitempty"`
	Workdir        string   `json:"workdir,omitempty"`
	Prompt         string   `json:"prompt,omitempty"`
	Title          string   `json:"title,omitempty"`
	PermissionMode string   `json:"permission_mode,omitempty" jsonschema:"Omit to use auto. Interactive default is unsupported in headless workers."`
	MaxTurns       *int     `json:"max_turns,omitempty"`
	SystemPrompt   string   `json:"system_prompt,omitempty"`
	Isolate        bool     `json:"isolate,omitempty"`
	BaseBranch     string   `json:"base_branch,omitempty"`
	SymlinkPaths   []string `json:"symlink_paths,omitempty"`
	NodeID         string   `json:"node_id,omitempty"`
	NodeIDs        []string `json:"node_ids,omitempty"`
	Interrupt      bool     `json:"interrupt,omitempty"`
	RedirectPrompt string   `json:"redirect_prompt,omitempty"`
}

type workerResult struct {
	ID                  string         `json:"task_id"`
	Status              manager.Status `json:"status"`
	Workdir             string         `json:"workdir"`
	WorktreePath        string         `json:"worktree_path,omitempty"`
	Branch              string         `json:"branch,omitempty"`
	NodeIDs             []string       `json:"node_ids,omitempty"`
	Concurrent          bool           `json:"concurrent_workdir_warning"`
	ConcurrentNode      bool           `json:"concurrent_node_warning,omitempty"`
	ConcurrentNodeTasks []string       `json:"concurrent_node_task_ids,omitempty"`
	ContextWarning      string         `json:"context_warning,omitempty"`
}

func worker(ctx context.Context, tasks *manager.Manager, args WorkerArgs) (workerResult, error) {
	var task manager.Snapshot
	var err error
	switch {
	case args.ID == "" || args.ID == "new":
		if args.Interrupt || args.RedirectPrompt != "" {
			return workerResult{}, errors.New("interrupt and redirect_prompt require an existing task_id")
		}
		task, err = tasks.StartContext(ctx, manager.StartRequest{Workdir: args.Workdir, Prompt: args.Prompt, Title: args.Title,
			PermissionMode: args.PermissionMode, MaxTurns: args.MaxTurns, SystemPrompt: args.SystemPrompt,
			Isolate: args.Isolate, BaseBranch: args.BaseBranch, SymlinkPaths: args.SymlinkPaths, NodeID: args.NodeID, NodeIDs: args.NodeIDs})
	case args.Interrupt:
		if args.Prompt != "" {
			return workerResult{}, errors.New("use redirect_prompt with interrupt: true")
		}
		var interrupted manager.InterruptResult
		interrupted, err = tasks.Interrupt(ctx, args.ID, args.RedirectPrompt)
		if err == nil {
			var detail manager.Inspection
			detail, err = tasks.Inspect(args.ID, 0)
			task = detail.Task
			task.Status = interrupted.Status
		}
	default:
		if args.RedirectPrompt != "" {
			return workerResult{}, errors.New("redirect_prompt requires interrupt: true")
		}
		task, err = tasks.Continue(args.ID, args.Prompt, args.MaxTurns)
	}
	out := workerResult{ID: task.ID, Status: task.Status, Workdir: task.Workdir, WorktreePath: task.WorktreePath,
		Branch: task.Branch, NodeIDs: task.NodeIDs, Concurrent: task.Concurrent, ConcurrentNode: task.ConcurrentNode,
		ConcurrentNodeTasks: task.ConcurrentNodeTasks}
	if task.ContextTrimmed {
		out.ContextWarning = "Topology context was trimmed. Use topology with this task_id to inspect the contract."
	}
	return out, err
}

type waitArgs struct {
	ID   string   `json:"task_id,omitempty"`
	IDs  []string `json:"task_ids,omitempty" jsonschema:"Up to 32 task IDs"`
	Peek bool     `json:"peek,omitempty" jsonschema:"Return current task status immediately without waiting. Omit for normal waiting."`
}

type waitResult struct {
	ID            string                 `json:"task_id"`
	Status        manager.Status         `json:"status"`
	TimedOut      bool                   `json:"timed_out"`
	Phase         string                 `json:"phase,omitempty"`
	CurrentTool   string                 `json:"current_tool,omitempty"`
	RecentActions []string               `json:"recent_actions,omitempty"`
	OtherTasks    []manager.WaitTask     `json:"other_tasks,omitempty"`
	WorktreePath  string                 `json:"worktree_path,omitempty"`
	DiffStat      string                 `json:"diff_stat,omitempty"`
	Submitted     *bool                  `json:"submitted,omitempty"`
	VerifyStatus  string                 `json:"verify_status,omitempty"`
	Unresolved    *bool                  `json:"has_unresolved_warnings,omitempty"`
	WorkerReasons []manager.WorkerReason `json:"worker_reasons,omitempty"`
	Summary       string                 `json:"summary,omitempty"`
}

const cacheKeepaliveNext = "Cache keep-alive only. Do not analyze or run any other tool; immediately call wait again with these task_ids."

type keepaliveResult struct {
	Status       string   `json:"status"`
	RunningCount int      `json:"running_count"`
	TaskIDs      []string `json:"task_ids"`
	Next         string   `json:"next"`
}

func wait(ctx context.Context, tasks *manager.Manager, req *sdk.CallToolRequest, args waitArgs, heartbeat, cacheKeepalive time.Duration) (any, error) {
	if (args.ID == "") == (len(args.IDs) == 0) {
		return nil, errors.New("provide exactly one of task_id or task_ids")
	}
	ids := args.IDs
	if args.ID != "" {
		ids = []string{args.ID}
	}
	timeout := maxWaitSeconds * time.Second
	if args.Peek {
		timeout = 0
	}
	keepaliveFirst := cacheKeepalive > 0 && cacheKeepalive <= timeout
	if keepaliveFirst {
		timeout = cacheKeepalive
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
	result, err := tasks.WaitAny(ctx, ids, timeout)
	if err != nil {
		return nil, err
	}
	// WaitAny checks for completed rounds before delivering a timeout.
	if result.TimedOut && keepaliveFirst {
		return keepaliveResult{"keepalive", len(ids), ids, cacheKeepaliveNext}, nil
	}
	out := waitResult{ID: result.ID, Status: result.Status, TimedOut: result.TimedOut, OtherTasks: result.OtherTasks}
	for i := range out.OtherTasks {
		out.OtherTasks[i].CurrentTool = runner.Clip(out.OtherTasks[i].CurrentTool, 120)
	}
	if result.TimedOut || args.Peek {
		out.Phase, out.CurrentTool = result.Phase, runner.Clip(result.CurrentTool, 120)
		for _, action := range result.RecentActions {
			out.RecentActions = append(out.RecentActions, runner.Clip(action, 120))
		}
	}
	if result.TimedOut {
		return out, nil
	}
	out.WorktreePath = result.WorktreePath
	if result.Error != "" {
		out.Summary = runner.Clip(result.Error, 500)
	}
	if result.WorktreePath != "" && !args.Peek {
		out.DiffStat = tasks.WaitDiffStat(ctx, result)
	}
	if result.WorktreePath != "" || result.Submission != nil {
		submitted, unresolved := false, true
		out.Submitted, out.Unresolved = &submitted, &unresolved
		if s := result.Submission; s != nil {
			out.Submitted, out.Unresolved, out.VerifyStatus = &s.Submitted, &s.Unresolved, s.VerifyStatus
			out.WorkerReasons = append([]manager.WorkerReason(nil), s.Reasons...)
			for i := range out.WorkerReasons {
				out.WorkerReasons[i].Reason = runner.Clip(out.WorkerReasons[i].Reason, 500)
			}
		}
	}
	if out.Summary == "" && (out.Submitted == nil || !*out.Submitted || result.Status == manager.Failed) {
		out.Summary = runner.Clip(result.FinalResult, 800)
	}
	return out, nil
}

func Register(mux *http.ServeMux, tasks *manager.Manager, cacheKeepalive time.Duration) {
	registerTransports(mux, newServer(tasks, protocolHeartbeat, cacheKeepalive))
}

func registerTransports(mux *http.ServeMux, server *sdk.Server) {
	get := func(*http.Request) *sdk.Server { return server }
	mux.Handle("/mcp", sdk.NewStreamableHTTPHandler(get, &sdk.StreamableHTTPOptions{SessionTimeout: time.Hour, MaxRequestBodyBytes: 2 << 20}))
	mux.Handle("/sse", sdk.NewSSEHandler(get, &sdk.SSEOptions{MaxRequestBodyBytes: 2 << 20}))
}

// NewToolServer orders the gateway tools after the SDK's name-sorted lookup.
// Both daemon and stdio serve these five tools on one page.
func NewToolServer() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "cc-gateway", Version: Version}, nil)
	order := []string{"topology", "worker", "wait", "verify", "merge"}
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
	s := NewToolServer()
	registerTopology(s, tasks)
	add(s, "worker", "cc-gateway: Start or resume a task. An active round requires interrupt: true to stop or redirect.", func(ctx context.Context, _ *sdk.CallToolRequest, in WorkerArgs) (workerResult, error) {
		return worker(ctx, tasks, in)
	})
	add(s, "wait", "cc-gateway: Wait for a finished task and its submission for up to 600s, with automatic keepalive after 220s by default. On keepalive, immediately call wait again with the returned task_ids. Use peek: true only to inspect current status immediately.", func(ctx context.Context, req *sdk.CallToolRequest, in waitArgs) (any, error) {
		return wait(ctx, tasks, req, in, heartbeat, cacheKeepalive)
	})
	registerReview(s, tasks)
	return s
}

func add[In, Out any](s *sdk.Server, name, description string, invoke func(context.Context, *sdk.CallToolRequest, In) (Out, error)) {
	sdk.AddTool(s, &sdk.Tool{Name: name, Description: description}, func(ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		out, err := invoke(ctx, req, in)
		if err != nil {
			data, _ := json.Marshal(map[string]string{"error": runner.Clip(err.Error(), 512)})
			return &sdk.CallToolResult{IsError: true, StructuredContent: json.RawMessage(data),
				Content: []sdk.Content{&sdk.TextContent{Text: string(data)}}}, nil, nil
		}
		return nil, out, nil
	})
}
