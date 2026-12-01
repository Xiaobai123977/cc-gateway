package mcp

import (
	"context"
	"errors"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/topology"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type topologyArgs struct {
	Workdir  string `json:"workdir"`
	NodeID   string `json:"node_id,omitempty"`
	Depth    *int   `json:"depth,omitempty" jsonschema:"Number of visible levels, from 1 to 32 (default 2)"`
	Validate *bool  `json:"validate,omitempty" jsonschema:"Validate the topology before rendering (default true)"`
}

type diffArgs struct {
	ID       string `json:"task_id"`
	Patch    bool   `json:"include_patch,omitempty"`
	MaxBytes *int   `json:"max_bytes,omitempty" jsonschema:"Maximum displayed patch bytes (default 16000)"`
}

type mergeArgs struct {
	ID         string `json:"task_id"`
	Message    string `json:"commit_message,omitempty"`
	Cleanup    *bool  `json:"cleanup,omitempty" jsonschema:"Remove the merged worktree and branch (default true)"`
	Confirm    bool   `json:"confirm_contract_unchanged,omitempty" jsonschema:"Override only the signature-drift guard after review"`
	SkipVerify bool   `json:"skip_verify,omitempty" jsonschema:"Skip dynamic verification only with user approval"`
	ForceRerun bool   `json:"force_rerun,omitempty" jsonschema:"Run dynamic verification without reusing a receipt"`
}

type verifyArgs struct {
	ID            string                `json:"task_id"`
	Scope         string                `json:"scope,omitempty" jsonschema:"local runs steps declared on the bound node; full includes inherited steps (default full)"`
	ForceRerun    bool                  `json:"force_rerun,omitempty"`
	ExtraCommands []string              `json:"extra_commands,omitempty" jsonschema:"Additional verification commands executed with the local OS shell"`
	Steps         []topology.VerifyStep `json:"verify_steps,omitempty" jsonschema:"Override the declared verification plan for this call"`
}

type cleanupArgs struct {
	ID    string `json:"task_id"`
	Force bool   `json:"force,omitempty" jsonschema:"Discard unmerged commits or dirty files in the inactive worktree"`
}

type cleanupResult struct {
	ID      string `json:"task_id"`
	Cleaned bool   `json:"cleaned_up"`
}

func registerReview(s *sdk.Server, tasks *manager.Manager) {
	add(s, "topology_view", "Read a bounded-depth topology and node occupancy for a repository.", func(ctx context.Context, args topologyArgs) (manager.TopologyView, error) {
		depth := 2
		if args.Depth != nil {
			depth = *args.Depth
		}
		if depth < 1 || depth > 32 {
			return manager.TopologyView{}, errors.New("depth must be between 1 and 32")
		}
		return tasks.TopologyView(ctx, args.Workdir, args.NodeID, depth, args.Validate == nil || *args.Validate)
	})
	add(s, "task_diff", "Review an isolated task's changed files and preflight its anti-drift gate.", func(ctx context.Context, args diffArgs) (manager.DiffResult, error) {
		maxBytes := 0
		if args.Patch {
			maxBytes = 16000
			if args.MaxBytes != nil {
				maxBytes = *args.MaxBytes
			}
			if maxBytes < 1 || maxBytes > 128000 {
				return manager.DiffResult{}, errors.New("max_bytes must be between 1 and 128000")
			}
		}
		return tasks.Diff(ctx, args.ID, maxBytes)
	})
	add(s, "task_verify", "Run static checks and verification commands for an idle or aborted task.", func(ctx context.Context, args verifyArgs) (gate.Report, error) {
		return tasks.Verify(ctx, args.ID, manager.VerifyOptions{Scope: args.Scope, ForceRerun: args.ForceRerun, ExtraCommands: args.ExtraCommands, Steps: args.Steps})
	})
	add(s, "task_merge", "Commit and merge an idle isolated task into its local base branch after passing the gate.", func(ctx context.Context, args mergeArgs) (manager.ReviewMerge, error) {
		return tasks.MergeWithOptions(ctx, args.ID, args.Message, manager.MergeOptions{
			Cleanup: args.Cleanup == nil || *args.Cleanup, Confirmed: args.Confirm,
			SkipVerify: args.SkipVerify, ForceRerun: args.ForceRerun,
		})
	})
	add(s, "task_cleanup", "Remove an inactive task worktree and temporary branch; force permits discarding work.", func(ctx context.Context, args cleanupArgs) (cleanupResult, error) {
		err := tasks.Cleanup(ctx, args.ID, args.Force)
		return cleanupResult{args.ID, err == nil}, err
	})
}
