package mcp

import (
	"context"
	"slices"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const reviewWarningLimit = 20
const reviewCoverageHint = `Use topology with task_id and mode="coverage" to page coverage gaps. See the dashboard for the full warning report.`

type mergeArgs struct {
	ID                   string                       `json:"task_id"`
	Message              string                       `json:"commit_message,omitempty"`
	Cleanup              *bool                        `json:"cleanup,omitempty"`
	Dispositions         []manager.DispositionRequest `json:"dispositions,omitempty"`
	ApproveWorkerReasons bool                         `json:"approve_worker_reasons,omitempty"`
	SkipVerify           bool                         `json:"skip_verify,omitempty"`
	Abandon              bool                         `json:"abandon,omitempty"`
	Force                bool                         `json:"force,omitempty"`
}

type warning struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Path          string `json:"path"`
	Summary       string `json:"summary"`
	Status        string `json:"status"`
	Fingerprint   string `json:"fingerprint,omitempty"`
	WaiverExpired bool   `json:"waiver_expired,omitempty"`
	WorkerReason  string `json:"worker_reason,omitempty"`
}

type mergeResult struct {
	Status                string                 `json:"status"`
	Commit                string                 `json:"merge_commit,omitempty"`
	Cleaned               bool                   `json:"cleaned_up"`
	VerifySkipped         bool                   `json:"verify_skipped"`
	HardErrors            []string               `json:"hard_errors,omitempty"`
	OpenWarningCount      int                    `json:"open_warning_count"`
	OpenWarnings          []warning              `json:"open_warnings,omitempty"`
	WarningsTruncated     bool                   `json:"warnings_truncated,omitempty"`
	CoverageHint          string                 `json:"coverage_hint,omitempty"`
	FilesChanged          *[]worktree.MergedFile `json:"files_changed,omitempty"`
	FilesChangedTotal     int                    `json:"files_changed_total,omitempty"`
	FilesChangedTruncated bool                   `json:"files_changed_truncated,omitempty"`
	ReusedVerify          *reusedVerify          `json:"reused_verify,omitempty"`
	IncrementalVerify     *incrementalVerify     `json:"incremental_verify,omitempty"`
}

type mergeStep struct {
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Failure string `json:"failure_summary,omitempty"`
	LogPath string `json:"log_path,omitempty"`
}

type reusedVerify struct {
	TreeHash string      `json:"tree_hash"`
	Steps    []mergeStep `json:"steps"`
}

type incrementalVerify struct {
	Status        string      `json:"status"`
	Reason        string      `json:"reason"`
	AffectedNodes []string    `json:"affected_nodes,omitempty"`
	Steps         []mergeStep `json:"steps,omitempty"`
}

type verifyArgs struct {
	ID                   string                       `json:"task_id"`
	ForceRerun           bool                         `json:"force_rerun,omitempty"`
	ExtraCommands        []string                     `json:"extra_commands,omitempty"`
	Steps                []topology.VerifyStep        `json:"verify_steps,omitempty"`
	Dispositions         []manager.DispositionRequest `json:"dispositions,omitempty"`
	ApproveWorkerReasons bool                         `json:"approve_worker_reasons,omitempty"`
}

type verifyStep struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Failure string `json:"failure_summary,omitempty"`
	LogPath string `json:"log_path,omitempty"`
}

type verifyResult struct {
	ID                string       `json:"task_id"`
	TreeHash          string       `json:"tree_hash"`
	PlanHash          string       `json:"plan_hash"`
	Cached            bool         `json:"cached"`
	VerifyStatus      string       `json:"verify_status"`
	OpenWarningCount  int          `json:"open_warning_count"`
	HardErrors        []string     `json:"hard_errors"`
	Warnings          []warning    `json:"warnings"`
	WarningsTruncated bool         `json:"warnings_truncated,omitempty"`
	CoverageHint      string       `json:"coverage_hint,omitempty"`
	Steps             []verifyStep `json:"verify_steps"`
}

func warningsForMCP(items []gate.Warning) []warning {
	if len(items) > reviewWarningLimit {
		var groups [3][]gate.Warning
		for _, item := range items {
			priority := 0
			if item.Status == "handled" {
				priority = 2
			} else if item.Code == "topology_quality" {
				priority = 1
			}
			if len(groups[priority]) < reviewWarningLimit {
				groups[priority] = append(groups[priority], item)
			}
		}
		items = slices.Concat(groups[:]...)[:reviewWarningLimit]
	}
	out := make([]warning, 0, len(items))
	for _, w := range items {
		summary := w.Message
		if w.Code == "git_merge_conflict" && len(w.Evidence) > 0 {
			summary += " " + w.Evidence[0]
		}
		out = append(out, warning{ID: w.ID, Kind: w.Code, Path: runner.Clip(w.Target, 512), Summary: runner.Clip(summary, 350), Status: w.Status,
			Fingerprint: w.Fingerprint, WaiverExpired: w.WaiverExpired(), WorkerReason: runner.Clip(w.WorkerReason, 500)})
	}
	return out
}

func registerReview(s *sdk.Server, tasks *manager.Manager) {
	add(s, "verify", "cc-gateway: Verify a task tree, report findings and failed-step logs, or approve reviewed warnings.", func(ctx context.Context, _ *sdk.CallToolRequest, args verifyArgs) (verifyResult, error) {
		r, err := tasks.Verify(ctx, args.ID, manager.VerifyOptions{ForceRerun: args.ForceRerun, ExtraCommands: args.ExtraCommands, Steps: args.Steps,
			Dispositions: args.Dispositions, ApproveWorkerReasons: args.ApproveWorkerReasons})
		out := verifyResult{ID: args.ID, TreeHash: r.TreeHash, PlanHash: r.PlanHash, Cached: r.Cached, VerifyStatus: r.VerifyStatus,
			OpenWarningCount: r.OpenWarningCount,
			HardErrors:       append([]string{}, r.HardErrors...), Warnings: warningsForMCP(r.Warnings), Steps: make([]verifyStep, 0, len(r.VerifySteps))}
		if len(r.Warnings) > len(out.Warnings) {
			out.WarningsTruncated, out.CoverageHint = true, reviewCoverageHint
		}
		for i, step := range r.VerifySteps {
			item := verifyStep{Name: step.Name, Status: step.Status}
			if step.Status == "failed" || step.Status == "warning" {
				item.Failure, item.LogPath = runner.Clip(step.FailureDigest, 500), tasks.VerifyLogPath(args.ID, r.LogRun, i)
			}
			out.Steps = append(out.Steps, item)
		}
		return out, err
	})
	add(s, "merge", "cc-gateway: Merge an idle task, approve reviewed reasons with approve_worker_reasons, or use abandon to clean up.", func(ctx context.Context, _ *sdk.CallToolRequest, args mergeArgs) (mergeResult, error) {
		if args.Abandon {
			err := tasks.Cleanup(ctx, args.ID, args.Force)
			return mergeResult{Status: "abandoned", Cleaned: err == nil}, err
		}
		r, err := tasks.MergeWithOptions(ctx, args.ID, args.Message, manager.MergeOptions{Cleanup: args.Cleanup == nil || *args.Cleanup,
			Dispositions: args.Dispositions, ApproveWorkerReasons: args.ApproveWorkerReasons, SkipVerify: args.SkipVerify})
		out := mergeResult{Status: r.Status, Commit: r.Commit, Cleaned: r.Cleaned, VerifySkipped: r.VerifySkipped,
			HardErrors: r.HardErrors, OpenWarnings: warningsForMCP(r.OpenWarnings)}
		if r.Gate != nil {
			out.OpenWarningCount = r.Gate.OpenWarningCount
		}
		if len(r.OpenWarnings) > len(out.OpenWarnings) {
			out.WarningsTruncated, out.CoverageHint = true, reviewCoverageHint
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
		if incremental := r.IncrementalVerify; incremental != nil {
			out.IncrementalVerify = &incrementalVerify{Status: incremental.Status, Reason: incremental.Reason, AffectedNodes: incremental.AffectedNodes}
			for i, step := range incremental.Steps {
				if step.Status == "skipped" {
					continue
				}
				item := mergeStep{Name: step.Name, Passed: step.Status == "passed"}
				if !item.Passed {
					item.Failure = runner.Clip(step.FailureDigest, 500)
					item.LogPath = tasks.VerifyLogPath(args.ID, incremental.LogRun, i)
				}
				out.IncrementalVerify.Steps = append(out.IncrementalVerify.Steps, item)
			}
		}
		return out, err
	})
}
