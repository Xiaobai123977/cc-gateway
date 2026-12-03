package mcp

import (
	"context"
	"errors"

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

type patchArgs struct {
	Patch    bool `json:"include_patch,omitempty"`
	MaxBytes *int `json:"max_bytes,omitempty" jsonschema:"Maximum displayed patch bytes (default 16000)"`
}

func (p patchArgs) limit() (int, error) {
	if !p.Patch {
		return 0, nil
	}
	if p.MaxBytes == nil {
		return 16000, nil
	}
	if *p.MaxBytes < 1 || *p.MaxBytes > 128000 {
		return 0, errors.New("max_bytes must be between 1 and 128000")
	}
	return *p.MaxBytes, nil
}

type diffArgs struct {
	ID string `json:"task_id"`
	patchArgs
}

type mergeArgs struct {
	ID           string                       `json:"task_id"`
	Message      string                       `json:"commit_message,omitempty"`
	Cleanup      *bool                        `json:"cleanup,omitempty" jsonschema:"Remove the merged worktree and branch (default true)"`
	Confirm      bool                         `json:"confirm_contract_unchanged,omitempty" jsonschema:"Record acknowledgment of the signature advisory after review"`
	SkipVerify   bool                         `json:"skip_verify,omitempty" jsonschema:"Skip dynamic verification only with user approval"`
	ForceRerun   bool                         `json:"force_rerun,omitempty" jsonschema:"Run dynamic verification without reusing a receipt"`
	Dispositions []manager.DispositionRequest `json:"dispositions,omitempty" jsonschema:"Warnings to handle on the current tree with a reason per warning"`
}

type handleWarningsArgs struct {
	ID           string                       `json:"task_id"`
	Dispositions []manager.DispositionRequest `json:"dispositions"`
}

type verifyArgs struct {
	ID            string                `json:"task_id"`
	ForceRerun    bool                  `json:"force_rerun,omitempty"`
	ExtraCommands []string              `json:"extra_commands,omitempty" jsonschema:"Additional verification commands executed with the local OS shell"`
	Steps         []topology.VerifyStep `json:"verify_steps,omitempty" jsonschema:"Override the declared verification plan for this call"`
	patchArgs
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
	add(s, "topology_view", "Read a bounded-depth topology, projected edges, legend and node occupancy for a repository.", func(ctx context.Context, args topologyArgs) (manager.TopologyView, error) {
		depth := 2
		if args.Depth != nil {
			depth = *args.Depth
		}
		if depth < 1 || depth > 32 {
			return manager.TopologyView{}, errors.New("depth must be between 1 and 32")
		}
		return tasks.TopologyView(ctx, args.Workdir, args.NodeID, depth, args.Validate == nil || *args.Validate)
	})
	add(s, "task_diff", "Scan an isolated task for warnings, including native Git conflicts. Set include_patch to request a bounded patch.", func(ctx context.Context, args diffArgs) (manager.DiffResult, error) {
		maxBytes, err := args.limit()
		if err != nil {
			return manager.DiffResult{}, err
		}
		return tasks.Diff(ctx, args.ID, maxBytes)
	})
	add(s, "task_verify", "Scan an idle or aborted task and run verification even when warnings are open. Review any failed steps and their logs.", func(ctx context.Context, args verifyArgs) (manager.VerifyResult, error) {
		maxBytes, err := args.limit()
		if err != nil {
			return manager.VerifyResult{}, err
		}
		return tasks.VerifyWithPatch(ctx, args.ID, manager.VerifyOptions{ForceRerun: args.ForceRerun, ExtraCommands: args.ExtraCommands, Steps: args.Steps, PatchBytes: maxBytes})
	})
	add(s, "task_handle_warnings", "Record a nonempty reason for each accepted warning on the current task tree. Edits reopen the warnings.", func(ctx context.Context, args handleWarningsArgs) (manager.DiffResult, error) {
		return tasks.HandleWarnings(ctx, args.ID, args.Dispositions)
	})
	add(s, "task_merge", "Merge an idle isolated task after resolving or explicitly handling every warning. Supply dispositions to record reasons and merge in one call.", func(ctx context.Context, args mergeArgs) (manager.ReviewMerge, error) {
		return tasks.MergeWithOptions(ctx, args.ID, args.Message, manager.MergeOptions{
			Cleanup: args.Cleanup == nil || *args.Cleanup, Confirmed: args.Confirm,
			SkipVerify: args.SkipVerify, ForceRerun: args.ForceRerun, Dispositions: args.Dispositions,
		})
	})
	add(s, "task_cleanup", "Remove an inactive task worktree and temporary branch; force permits discarding work.", func(ctx context.Context, args cleanupArgs) (cleanupResult, error) {
		err := tasks.Cleanup(ctx, args.ID, args.Force)
		return cleanupResult{args.ID, err == nil}, err
	})
}
