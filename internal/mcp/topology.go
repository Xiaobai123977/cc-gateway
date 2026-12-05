package mcp

import (
	"context"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/topology"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type topologyArgs struct {
	Workdir string `json:"workdir,omitempty" jsonschema:"Repository working directory. Provide workdir or task_id, not both."`
	TaskID  string `json:"task_id,omitempty" jsonschema:"Query the candidate topology in this task's worktree or repository instead of workdir."`
	Mode    string `json:"mode,omitempty" jsonschema:"shallow (default), node, lookup, coverage, or deps."`
	NodeID  string `json:"node_id,omitempty" jsonschema:"Required in node mode. In shallow or deps mode, start from this node."`
	Depth   int    `json:"depth,omitempty" jsonschema:"Shallow or node view depth (default 1, maximum 3)."`
	Path    string `json:"path,omitempty" jsonschema:"Repository-relative path to look up."`
	Line    int    `json:"line,omitempty" jsonschema:"1-based line number for a path lookup."`
	Symbol  string `json:"symbol,omitempty" jsonschema:"Symbol name to look up."`
	Query   string `json:"query,omitempty" jsonschema:"Keyword to search node IDs, names, summaries, paths, and symbols, or dependency fields in deps mode."`
	Kind    string `json:"kind,omitempty" jsonschema:"Dependency kind filter in deps mode: runtime, native_lib, library, cli, service, or env."`
	Limit   int    `json:"limit,omitempty" jsonschema:"Page size (default 20, maximum 50)."`
	Offset  int    `json:"offset,omitempty" jsonschema:"Zero-based page offset for lookup, coverage, or deps (default 0)."`
}

func registerTopology(s *sdk.Server, tasks *manager.Manager) {
	add(s, "topology", "cc-gateway: Navigate the shallow topology and cross-shard edges, find a node or code owner's source_file, paginate coverage gaps, or query external dependencies and runtime prerequisites.",
		func(ctx context.Context, _ *sdk.CallToolRequest, args topologyArgs) (manager.TopologyQueryResult, error) {
			return tasks.QueryTopology(ctx, topology.QueryOptions{
				Workdir: args.Workdir, TaskID: args.TaskID, Mode: args.Mode, NodeID: args.NodeID, Depth: args.Depth,
				Path: args.Path, Line: args.Line, Symbol: args.Symbol, Query: args.Query, Kind: args.Kind, Limit: args.Limit, Offset: args.Offset,
			})
		})
}
