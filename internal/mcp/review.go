package mcp

import (
	"context"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/textutil"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type mergeArgs struct {
	ID                  string `json:"task_id"`
	Message             string `json:"commit_message,omitempty"`
	ApproveVerifyChange string `json:"approve_verify_change,omitempty" jsonschema:"Authorize a verification policy change on the exact tree_hash returned by the gate."`
	Cleanup             *bool  `json:"cleanup,omitempty"`
	Abandon             bool   `json:"abandon,omitempty"`
	Force               bool   `json:"force,omitempty"`
}

type warning struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Summary string `json:"summary"`
	Status  string `json:"status"`
}

type mergeResult struct {
	TreeHash              string                 `json:"tree_hash,omitempty"`
	VerifyChange          bool                   `json:"verify_change_approval_required,omitempty"`
	Steps                 []verifyStep           `json:"verify_steps,omitempty"`
	DebtDelta             gate.DebtDelta         `json:"debt_delta"`
	BlockingDebt          []gate.DebtEntry       `json:"blocking_debt,omitempty"`
	TouchedModules        []string               `json:"touched_modules,omitempty"`
	VerifyStatus          string                 `json:"verify_status,omitempty"`
	Status                string                 `json:"status"`
	Commit                string                 `json:"merge_commit,omitempty"`
	Cleaned               bool                   `json:"cleaned_up"`
	CleanupError          string                 `json:"cleanup_error,omitempty"`
	HardErrors            []string               `json:"hard_errors,omitempty"`
	OpenWarningCount      int                    `json:"open_warning_count"`
	OpenWarnings          []warning              `json:"open_warnings,omitempty"`
	FilesChanged          *[]worktree.MergedFile `json:"files_changed,omitempty"`
	FilesChangedTotal     int                    `json:"files_changed_total,omitempty"`
	FilesChangedTruncated bool                   `json:"files_changed_truncated,omitempty"`
	ReusedVerify          *reusedVerify          `json:"reused_verify,omitempty"`
}

type mergeStep struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
}

type reusedVerify struct {
	TreeHash string      `json:"tree_hash"`
	Steps    []mergeStep `json:"steps"`
}

type verifyArgs struct {
	ID                  string                `json:"task_id"`
	ForceRerun          bool                  `json:"force_rerun,omitempty"`
	ExtraCommands       []string              `json:"extra_commands,omitempty"`
	Steps               []topology.VerifyStep `json:"verify_steps,omitempty"`
	ApproveVerifyChange string                `json:"approve_verify_change,omitempty" jsonschema:"After inspecting the changed candidate verification policy, pass the exact tree_hash to authorize it."`
}

type verifyStep struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Failure string `json:"failure_summary,omitempty"`
	LogPath string `json:"log_path,omitempty"`
}

type verifyResult struct {
	VerifyChange     bool             `json:"verify_change_approval_required,omitempty"`
	DebtDelta        gate.DebtDelta   `json:"debt_delta"`
	BlockingDebt     []gate.DebtEntry `json:"blocking_debt,omitempty"`
	TouchedModules   []string         `json:"touched_modules,omitempty"`
	ID               string           `json:"task_id"`
	TreeHash         string           `json:"tree_hash"`
	PlanHash         string           `json:"plan_hash"`
	Cached           bool             `json:"cached"`
	VerifyStatus     string           `json:"verify_status"`
	VerifySource     string           `json:"verify_source,omitempty"`
	OpenWarningCount int              `json:"open_warning_count"`
	HardErrors       []string         `json:"hard_errors"`
	Warnings         []warning        `json:"warnings"`
	Steps            []verifyStep     `json:"verify_steps"`
}

func warningsForMCP(items []gate.Warning) []warning {
	items = items[:min(len(items), gate.WarningPreviewLimit)]
	out := make([]warning, 0, len(items))
	for _, w := range items {
		summary := w.Message
		if w.Code == "git_merge_conflict" && len(w.Evidence) > 0 {
			summary += " " + w.Evidence[0]
		}
		out = append(out, warning{ID: w.ID, Kind: w.Code, Path: textutil.Clip(w.Target, 512), Summary: textutil.Clip(summary, 350), Status: w.Status})
	}
	return out
}

func registerReview(s *sdk.Server, tasks *manager.Manager) {
	add(s, "verify", "cc-gateway: Verify a task tree and report blocking findings and step results.", func(ctx context.Context, _ *sdk.CallToolRequest, args verifyArgs) (verifyResult, error) {
		r, err := tasks.Verify(ctx, args.ID, manager.VerifyOptions{ForceRerun: args.ForceRerun, ExtraCommands: args.ExtraCommands, Steps: args.Steps,
			ApproveVerifyChange: args.ApproveVerifyChange})
		out := verifyResult{ID: args.ID, TreeHash: r.TreeHash, PlanHash: r.PlanHash, Cached: r.Cached, VerifyStatus: r.VerifyStatus,
			DebtDelta: r.DebtDelta, BlockingDebt: debtPreview(r.BlockingDebt), TouchedModules: r.TouchedModules,
			VerifySource: r.VerifySource, VerifyChange: r.VerifyChange && !r.VerifyApproved,
			OpenWarningCount: r.OpenWarningCount,
			HardErrors:       append([]string{}, r.HardErrors...), Warnings: warningsForMCP(r.Warnings)}
		out.Steps = verificationSteps(tasks, args.ID, r)
		return out, err
	})
	add(s, "merge", "cc-gateway: Merge an idle task after checking the final tree, or use abandon to clean up.", func(ctx context.Context, _ *sdk.CallToolRequest, args mergeArgs) (mergeResult, error) {
		if args.Abandon {
			err := tasks.Cleanup(ctx, args.ID, args.Force)
			return mergeResult{Status: "abandoned", Cleaned: err == nil}, err
		}
		r, err := tasks.Merge(ctx, args.ID, args.Message, manager.MergeOptions{Cleanup: args.Cleanup == nil || *args.Cleanup,
			ApproveVerifyChange: args.ApproveVerifyChange})
		out := mergeResult{Status: r.Status, Commit: r.Commit, Cleaned: r.Cleaned, CleanupError: textutil.Clip(r.CleanupError, 512),
			HardErrors: r.HardErrors, OpenWarnings: warningsForMCP(r.OpenWarnings)}
		if r.Gate != nil {
			out.OpenWarningCount = r.Gate.OpenWarningCount
			out.DebtDelta, out.BlockingDebt, out.TouchedModules = r.Gate.DebtDelta, debtPreview(r.Gate.BlockingDebt), r.Gate.TouchedModules
			out.VerifyStatus, out.TreeHash = r.Gate.VerifyStatus, r.Gate.TreeHash
			out.VerifyChange = r.Gate.VerifyChange && !r.Gate.VerifyApproved
			out.Steps = verificationSteps(tasks, args.ID, *r.Gate)
		}
		if r.Status == "merged" {
			out.FilesChanged = &r.Files
			if r.FilesTotal > len(r.Files) {
				out.FilesChangedTotal, out.FilesChangedTruncated = r.FilesTotal, true
			}
		}
		if reused := r.ReusedVerify; reused != nil {
			out.ReusedVerify = &reusedVerify{TreeHash: reused.TreeHash, Steps: make([]mergeStep, 0, len(reused.Steps))}
			for _, name := range reused.Steps {
				out.ReusedVerify.Steps = append(out.ReusedVerify.Steps, mergeStep{Name: name, Passed: true})
			}
		}
		return out, err
	})
}

func verificationSteps(tasks *manager.Manager, id string, r gate.Report) []verifyStep {
	out := make([]verifyStep, 0, len(r.VerifySteps))
	for i, step := range r.VerifySteps {
		item := verifyStep{Name: step.Name, Status: step.Status}
		if step.Status == "failed" || step.Status == "warning" {
			item.Failure, item.LogPath = textutil.Clip(step.FailureDigest, 500), tasks.VerifyLogPath(id, r.LogRun, i)
		}
		out = append(out, item)
	}
	return out
}

func debtPreview(items []gate.DebtEntry) []gate.DebtEntry {
	out := make([]gate.DebtEntry, 0, min(len(items), gate.WarningPreviewLimit))
	for _, item := range items[:cap(out)] {
		item.Path, item.Message = textutil.Clip(item.Path, 512), textutil.Clip(item.Message, 350)
		out = append(out, item)
	}
	return out
}
