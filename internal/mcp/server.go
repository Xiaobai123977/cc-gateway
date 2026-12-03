package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/runner"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Version is the fallback when the build does not inject one. Release builds
// set it with -ldflags "-X cc-gateway/internal/mcp.Version=<tag>".
var Version = "0.8.2"

type startArgs struct {
	Workdir        string   `json:"workdir" jsonschema:"Existing local directory for the Claude process"`
	Prompt         string   `json:"prompt" jsonschema:"Task and expected deliverables"`
	Title          string   `json:"title,omitempty"`
	PermissionMode string   `json:"permission_mode,omitempty" jsonschema:"Claude Code permission mode (default auto)"`
	MaxTurns       *int     `json:"max_turns,omitempty" jsonschema:"Optional turn limit for this round (omit or pass 0 for no gateway limit)"`
	SystemPrompt   string   `json:"system_prompt,omitempty" jsonschema:"Additional system instructions for this task"`
	Isolate        bool     `json:"isolate,omitempty" jsonschema:"Create a Git worktree"`
	BaseBranch     string   `json:"base_branch,omitempty" jsonschema:"Existing local base branch"`
	SymlinkPaths   []string `json:"symlink_paths,omitempty" jsonschema:"Untracked paths to share from the main worktree"`
	NodeID         string   `json:"node_id,omitempty" jsonschema:"Bind a topology node and force Git isolation"`
}

type continueArgs struct {
	ID       string `json:"task_id"`
	Prompt   string `json:"prompt"`
	MaxTurns *int   `json:"max_turns,omitempty" jsonschema:"Optional turn limit for this round (omit or pass 0 for no gateway limit)"`
}

type waitArgs struct {
	ID      string   `json:"task_id,omitempty"`
	IDs     []string `json:"task_ids,omitempty" jsonschema:"Wait for the first finished round among up to 32 task IDs; use task_id for a single task"`
	Timeout *int     `json:"timeout_sec,omitempty" jsonschema:"Wait from 0 to 55 seconds (default 25)"`
}

type inspectArgs struct {
	ID   string `json:"task_id"`
	Tail *int   `json:"tail,omitempty" jsonschema:"Recent events from 1 to 200 (default 20)"`
}

type interruptArgs struct {
	ID             string `json:"task_id"`
	RedirectPrompt string `json:"redirect_prompt,omitempty" jsonschema:"New instructions to resume with after interruption"`
}

type listArgs struct {
	Filter string `json:"status_filter,omitempty" jsonschema:"all, active (queued or running), or idle"`
}

type started struct {
	ID                  string         `json:"task_id"`
	Status              manager.Status `json:"status"`
	Workdir             string         `json:"workdir"`
	Concurrent          bool           `json:"concurrent_workdir_warning"`
	Isolated            bool           `json:"isolated,omitempty"`
	WorktreePath        string         `json:"worktree_path,omitempty"`
	Branch              string         `json:"branch,omitempty"`
	NodeID              string         `json:"node_id,omitempty"`
	ConcurrentNode      bool           `json:"concurrent_node_warning,omitempty"`
	ConcurrentNodeTasks []string       `json:"concurrent_node_task_ids,omitempty"`
}

type continued struct {
	ID         string         `json:"task_id"`
	SessionID  string         `json:"session_id"`
	Status     manager.Status `json:"status"`
	Concurrent bool           `json:"concurrent_workdir_warning"`
}

type listItem struct {
	ID          string         `json:"task_id"`
	Title       string         `json:"title"`
	Workdir     string         `json:"workdir"`
	Status      manager.Status `json:"status"`
	Phase       string         `json:"phase"`
	CurrentTool string         `json:"current_tool"`
	ElapsedSec  int64          `json:"elapsed_sec"`
	Turns       int            `json:"turns"`
	Isolated    bool           `json:"isolated,omitempty"`
	NodeID      string         `json:"node_id,omitempty"`
	Branch      string         `json:"branch,omitempty"`
	PRStatus    string         `json:"pr_status,omitempty"`
}

type listed struct {
	Tasks []listItem `json:"tasks"`
}

func Register(mux *http.ServeMux, tasks *manager.Manager) {
	server := newServer(tasks)
	get := func(*http.Request) *sdk.Server { return server }
	mux.Handle("/mcp", sdk.NewStreamableHTTPHandler(get, &sdk.StreamableHTTPOptions{
		SessionTimeout:      time.Hour,
		MaxRequestBodyBytes: 2 << 20,
	}))
	mux.Handle("/sse", sdk.NewSSEHandler(get, &sdk.SSEOptions{MaxRequestBodyBytes: 2 << 20}))
}

func newServer(tasks *manager.Manager) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "cc-gateway", Version: Version}, nil)
	add(s, "task_start", "Start a Claude Code task asynchronously. Node tasks use independent worktrees and report same-node peers for review.", func(ctx context.Context, args startArgs) (started, error) {
		t, err := tasks.StartContext(ctx, manager.StartRequest{
			Workdir: args.Workdir, Prompt: args.Prompt, Title: args.Title,
			PermissionMode: args.PermissionMode, MaxTurns: args.MaxTurns, SystemPrompt: args.SystemPrompt,
			Isolate: args.Isolate, BaseBranch: args.BaseBranch, SymlinkPaths: args.SymlinkPaths, NodeID: args.NodeID,
		})
		return started{t.ID, t.Status, t.Workdir, t.Concurrent, t.Isolated, t.WorktreePath, t.Branch, t.NodeID, t.ConcurrentNode, t.ConcurrentNodeTasks}, err
	})
	add(s, "task_continue", "Resume a finished task with a captured session ID.", func(_ context.Context, args continueArgs) (continued, error) {
		t, err := tasks.Continue(args.ID, args.Prompt, args.MaxTurns)
		return continued{t.ID, t.SessionID, t.Status, t.Concurrent}, err
	})
	add(s, "task_list", "List tasks with an optional status filter.", func(_ context.Context, args listArgs) (listed, error) {
		switch args.Filter {
		case "", "all", "active", "idle":
		default:
			return listed{}, errors.New("status_filter must be all, active or idle")
		}
		snapshots := tasks.List(args.Filter)
		out := listed{Tasks: make([]listItem, 0, len(snapshots))}
		for _, t := range snapshots {
			out.Tasks = append(out.Tasks, listItem{
				t.ID, t.Title, t.Workdir, t.Status, t.Phase, t.CurrentTool, t.ElapsedSec, t.Turns, t.Isolated, t.NodeID, t.Branch, t.PRStatus,
			})
		}
		return out, nil
	})
	add(s, "task_wait", "Wait for one task or the first finished round in task_ids. Batch waits also return the other tasks' progress.", func(ctx context.Context, args waitArgs) (manager.WaitResult, error) {
		if (args.ID == "") == (len(args.IDs) == 0) {
			return manager.WaitResult{}, errors.New("specify exactly one of task_id or task_ids")
		}
		seconds := 25
		if args.Timeout != nil {
			if *args.Timeout < 0 {
				return manager.WaitResult{}, errors.New("timeout_sec must be non-negative")
			}
			seconds = min(*args.Timeout, 55)
		}
		ids := args.IDs
		if args.ID != "" {
			ids = []string{args.ID}
		}
		out, err := tasks.WaitAny(ctx, ids, time.Duration(seconds)*time.Second)
		if out.TimedOut {
			out.FinalResult = ""
		}
		return out, err
	})
	add(s, "task_inspect", "Read the latest structured events and task state.", func(_ context.Context, args inspectArgs) (manager.Inspection, error) {
		tail := 20
		if args.Tail != nil {
			if *args.Tail <= 0 {
				return manager.Inspection{}, errors.New("tail must be positive")
			}
			tail = min(*args.Tail, manager.EventLimit)
		}
		out, err := tasks.Inspect(args.ID, tail)
		limit := 720
		if len(out.Events) > 0 {
			limit = min(limit, 7200/len(out.Events))
		}
		for i := range out.Events {
			out.Events[i].Summary = runner.Clip(out.Events[i].Summary, limit)
			out.Events[i].Tool = runner.Clip(out.Events[i].Tool, limit)
		}
		return out, err
	})
	add(s, "task_interrupt", "Stop an active round. If supplied, resume its session with redirect_prompt after the process exits.", func(ctx context.Context, args interruptArgs) (manager.InterruptResult, error) {
		return tasks.Interrupt(ctx, args.ID, args.RedirectPrompt)
	})
	registerReview(s, tasks)
	return s
}

func add[In, Out any](s *sdk.Server, name, description string, invoke func(context.Context, In) (Out, error)) {
	sdk.AddTool(s, &sdk.Tool{Name: name, Description: description}, func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		out, err := invoke(ctx, in)
		if err != nil {
			message := runner.Clip(err.Error(), 512)
			data, _ := json.Marshal(map[string]string{"error": message})
			return &sdk.CallToolResult{IsError: true, StructuredContent: json.RawMessage(data),
				Content: []sdk.Content{&sdk.TextContent{Text: string(data)}}}, nil, nil
		}
		return nil, out, nil
	})
}
