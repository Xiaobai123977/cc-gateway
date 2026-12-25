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
	ID      string `json:"task_id"`
	Message string `json:"commit_message,omitempty"`
	Abandon bool   `json:"abandon,omitempty" jsonschema:"Discard the task worktree and branch without merging."`
}

type mergeResult struct {
	Status                string                 `json:"status"`
	Commit                string                 `json:"merge_commit,omitempty"`
	TreeHash              string                 `json:"tree_hash,omitempty"`
	Cleaned               bool                   `json:"cleaned_up"`
	CleanupError          string                 `json:"cleanup_error,omitempty"`
	HardErrors            []string               `json:"hard_errors,omitempty"`
	Findings              []gate.Finding         `json:"findings,omitempty"`
	PassedFindings        []gate.Finding         `json:"passed_findings,omitempty"`
	Checks                []topology.CheckEntry  `json:"checks,omitempty"`
	TouchedModules        []string               `json:"touched_modules,omitempty"`
	ConflictingFiles      []string               `json:"conflicting_files,omitempty"`
	ConflictSummary       string                 `json:"conflict_summary,omitempty"`
	FilesChanged          *[]worktree.MergedFile `json:"files_changed,omitempty"`
	FilesChangedTotal     int                    `json:"files_changed_total,omitempty"`
	FilesChangedTruncated bool                   `json:"files_changed_truncated,omitempty"`
}

func registerReview(s *sdk.Server, tasks *manager.Manager) {
	add(s, "merge", "cc-gateway: Queue a fast zero-checkout merge of an idle isolated task after verifying its diff and probe.json ledger, and clean up the temporary worktree; or set abandon: true to discard and clean up.", func(ctx context.Context, _ *sdk.CallToolRequest, args mergeArgs) (mergeResult, error) {
		if args.Abandon {
			err := tasks.Cleanup(ctx, args.ID, true)
			return mergeResult{Status: "abandoned", Cleaned: err == nil}, err
		}
		r, err := tasks.Merge(ctx, args.ID, args.Message, manager.MergeOptions{Cleanup: true})
		out := mergeResult{
			Status:           r.Status,
			Commit:           r.Commit,
			Cleaned:          r.Cleaned,
			CleanupError:     textutil.Clip(r.CleanupError, 512),
			HardErrors:       r.HardErrors,
			ConflictingFiles: r.ConflictingFiles,
			ConflictSummary:  textutil.Clip(r.ConflictSummary, 2000),
		}
		if r.Gate != nil {
			out.TreeHash = r.Gate.TreeHash
			out.Findings = findingPreview(r.Gate.Findings)
			out.PassedFindings = findingPreview(r.Gate.PassedFindings)
			out.Checks = r.Gate.Checks
			out.TouchedModules = r.Gate.TouchedModules
		}
		if r.Status == "merged" {
			out.FilesChanged = &r.Files
			if r.FilesTotal > len(r.Files) {
				out.FilesChangedTotal, out.FilesChangedTruncated = r.FilesTotal, true
			}
		}
		return out, err
	})
}

func findingPreview(items []gate.Finding) []gate.Finding {
	if len(items) == 0 {
		return nil
	}
	out := make([]gate.Finding, 0, min(len(items), gate.WarningPreviewLimit))
	for _, item := range items[:cap(out)] {
		item.Path = textutil.Clip(item.Path, 512)
		item.Message = textutil.Clip(item.Message, 350)
		item.PassNote = textutil.Clip(item.PassNote, 350)
		out = append(out, item)
	}
	return out
}
