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
	"cc-gateway/internal/textutil"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

var Version = "2.0.4"

const DefaultCacheKeepalive = 150 * time.Second
const maxWaitSeconds = 600
const protocolHeartbeat = 18 * time.Second

type WorkerArgs struct {
	ID               string            `json:"task_id,omitempty"`
	Workdir          string            `json:"workdir,omitempty"`
	Prompt           string            `json:"prompt,omitempty"`
	Title            string            `json:"title,omitempty"`
	Model            string            `json:"model,omitempty" jsonschema:"Optional ACP model ID (or unique model name) for this task or resumed round."`
	ThoughtLevel     string            `json:"thought_level,omitempty" jsonschema:"Optional ACP reasoning/thinking effort (e.g. low, medium, high, xhigh, max)."`
	Mode             string            `json:"mode,omitempty" jsonschema:"Optional ACP session mode (e.g. default, plan)."`
	PermissionMode   string            `json:"permission_mode,omitempty" jsonschema:"New tasks default to bypassPermissions. Set auto for automatic permission checks. Interactive default is unsupported."`
	ConfigOptions    map[string]string `json:"config_options,omitempty" jsonschema:"Optional arbitrary ACP session/set_config_option key-value overrides."`
	MaxTurns         *int              `json:"max_turns,omitempty"`
	SystemPrompt     string            `json:"system_prompt,omitempty"`
	Isolate          bool              `json:"isolate,omitempty"`
	BaseBranch       string            `json:"base_branch,omitempty"`
	SymlinkPaths     []string          `json:"symlink_paths,omitempty"`
	NodeID           string            `json:"node_id,omitempty"`
	NodeIDs          []string          `json:"node_ids,omitempty"`
	Interrupt        bool              `json:"interrupt,omitempty"`
	RedirectPrompt   string            `json:"redirect_prompt,omitempty"`
	ListCapabilities bool              `json:"list_capabilities,omitempty" jsonschema:"Query the active ACP agent's available models, thought levels, modes, and config options without starting a task."`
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
	NodeIDs             []string             `json:"node_ids,omitempty"`
	Concurrent          bool                 `json:"concurrent_workdir_warning,omitempty"`
	ConcurrentNode      bool                 `json:"concurrent_node_warning,omitempty"`
	ConcurrentNodeTasks []string             `json:"concurrent_node_task_ids,omitempty"`
	ContextWarning      string               `json:"context_warning,omitempty"`
	Capabilities        *runner.Capabilities `json:"capabilities,omitempty"`
}

func worker(ctx context.Context, tasks *manager.Manager, args WorkerArgs) (workerResult, error) {
	if args.ListCapabilities {
		if args.ID != "" || args.Prompt != "" || args.Interrupt || args.RedirectPrompt != "" {
			return workerResult{}, errors.New("list_capabilities cannot be combined with task_id, prompt, interrupt, or redirect_prompt")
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
		if args.Interrupt || args.RedirectPrompt != "" {
			return workerResult{}, errors.New("interrupt and redirect_prompt require an existing task_id")
		}
		task, err = tasks.Start(ctx, manager.StartRequest{
			Workdir: args.Workdir, Prompt: args.Prompt, Title: args.Title,
			Model: args.Model, ThoughtLevel: args.ThoughtLevel, Mode: args.Mode,
			PermissionMode: args.PermissionMode, ConfigOptions: args.ConfigOptions,
			MaxTurns: args.MaxTurns, SystemPrompt: args.SystemPrompt,
			Isolate: args.Isolate, BaseBranch: args.BaseBranch, SymlinkPaths: args.SymlinkPaths,
			NodeID: args.NodeID, NodeIDs: args.NodeIDs,
		})
	case args.Interrupt:
		if args.Prompt != "" {
			return workerResult{}, errors.New("use redirect_prompt with interrupt: true")
		}
		task, err = tasks.Interrupt(ctx, args.ID, args.RedirectPrompt)
	default:
		if args.RedirectPrompt != "" {
			return workerResult{}, errors.New("redirect_prompt requires interrupt: true")
		}
		task, err = tasks.ContinueWithOptions(args.ID, manager.ContinueRequest{
			Prompt: args.Prompt, Model: args.Model, ThoughtLevel: args.ThoughtLevel,
			Mode: args.Mode, ConfigOptions: args.ConfigOptions, MaxTurns: args.MaxTurns,
		})
	}
	out := workerResult{
		ID: task.ID, Status: task.Status, Workdir: task.Workdir, WorktreePath: task.WorktreePath,
		Branch: task.Branch, Model: task.Model, ThoughtLevel: task.ThoughtLevel, Mode: task.Mode,
		NodeIDs: task.NodeIDs, Concurrent: task.Concurrent, ConcurrentNode: task.ConcurrentNode,
		ConcurrentNodeTasks: task.ConcurrentNodeTasks,
	}
	if task.ContextTrimmed {
		out.ContextWarning = "Topology context was trimmed. Use topology with this task_id to inspect the contract."
	}
	return out, err
}

type waitArgs struct {
	ID   string   `json:"task_id,omitempty"`
	IDs  []string `json:"task_ids,omitempty" jsonschema:"Up to 256 task IDs"`
	Peek bool     `json:"peek,omitempty" jsonschema:"Return current task status immediately without waiting. Omit for normal waiting."`
}

type waitResult struct {
	ID                string             `json:"task_id"`
	Status            manager.Status     `json:"status"`
	TimedOut          bool               `json:"timed_out"`
	Phase             string             `json:"phase,omitempty"`
	CurrentTool       string             `json:"current_tool,omitempty"`
	RecentActions     []string           `json:"recent_actions,omitempty"`
	OtherTasks        []manager.WaitTask `json:"other_tasks,omitempty"`
	WorktreePath      string             `json:"worktree_path,omitempty"`
	Model             string             `json:"model,omitempty"`
	ThoughtLevel      string             `json:"thought_level,omitempty"`
	Mode              string             `json:"mode,omitempty"`
	DiffStat          string             `json:"diff_stat,omitempty"`
	Submitted         *bool              `json:"submitted,omitempty"`
	TouchedModules    []string           `json:"touched_modules,omitempty"`
	ProbeUpdated      *bool              `json:"probe_updated,omitempty"`
	ResolvedDebtCount *int               `json:"resolved_debt_count,omitempty"`
	TreeHash          string             `json:"tree_hash,omitempty"`
	FilesRead         int                `json:"files_read"`
	VerifyStatus      string             `json:"verify_status,omitempty"`
	Summary           string             `json:"summary,omitempty"`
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
	result, err := tasks.Wait(ctx, ids, timeout)
	if err != nil {
		return nil, err
	}
	// Wait checks for completed rounds before delivering a timeout.
	if result.TimedOut && keepaliveFirst {
		return keepaliveResult{"keepalive", len(ids), ids, cacheKeepaliveNext}, nil
	}
	out := waitResult{ID: result.ID, Status: result.Status, TimedOut: result.TimedOut, OtherTasks: result.OtherTasks,
		FilesRead: result.FilesRead, Model: result.Model, ThoughtLevel: result.ThoughtLevel, Mode: result.Mode}
	for i := range out.OtherTasks {
		out.OtherTasks[i].CurrentTool = textutil.Clip(out.OtherTasks[i].CurrentTool, 120)
	}
	if result.TimedOut || args.Peek {
		out.Phase, out.CurrentTool = result.Phase, textutil.Clip(result.CurrentTool, 120)
		for _, action := range result.RecentActions {
			out.RecentActions = append(out.RecentActions, textutil.Clip(action, 120))
		}
	}
	if result.TimedOut {
		return out, nil
	}
	out.WorktreePath = result.WorktreePath
	if result.Error != "" {
		out.Summary = textutil.Clip(result.Error, 500)
	}
	if result.WorktreePath != "" || result.Submission != nil {
		submitted := result.Submitted
		out.Submitted = &submitted
		if s := result.Submission; s != nil {
			out.VerifyStatus, out.TreeHash, out.DiffStat = s.VerifyStatus, s.TreeHash, s.DiffStat
			out.TouchedModules, out.ProbeUpdated, out.ResolvedDebtCount = s.TouchedModules, &s.ProbeUpdated, &s.ResolvedDebtCount
		}
	}
	if out.Summary == "" && (out.Submitted == nil || !*out.Submitted || result.Status == manager.Failed) {
		out.Summary = textutil.Clip(result.FinalResult, 800)
	}
	return out, nil
}

func Register(mux *http.ServeMux, tasks *manager.Manager, cacheKeepalive time.Duration) {
	registerHTTP(mux, newServer(tasks, protocolHeartbeat, cacheKeepalive))
}

func registerHTTP(mux *http.ServeMux, server *sdk.Server) {
	get := func(*http.Request) *sdk.Server { return server }
	mux.Handle("/mcp", sdk.NewStreamableHTTPHandler(get, &sdk.StreamableHTTPOptions{SessionTimeout: time.Hour, MaxRequestBodyBytes: 2 << 20}))
}

// newToolServer orders the gateway tools after the SDK's name-sorted lookup.
func newToolServer() *sdk.Server {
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
	s := newToolServer()
	registerTopology(s, tasks)
	add(s, "worker", "cc-gateway: Start or resume an ACP worker task (with optional model, thought_level, mode, or config_options), interrupt/redirect an active round, or query agent capabilities via list_capabilities: true.", func(ctx context.Context, _ *sdk.CallToolRequest, in WorkerArgs) (workerResult, error) {
		return worker(ctx, tasks, in)
	})
	add(s, "wait", "cc-gateway: Wait for a finished task and its submission for up to 600s, with automatic keepalive after 150s by default. On keepalive, immediately call wait again with the returned task_ids. Use peek: true only to inspect current status immediately.", func(ctx context.Context, req *sdk.CallToolRequest, in waitArgs) (any, error) {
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
