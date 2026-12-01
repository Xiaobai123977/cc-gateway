package gate

import (
	"context"
	"time"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type Report struct {
	Passed          bool                  `json:"passed"`
	OutOfBounds     []string              `json:"out_of_bounds_files,omitempty"`
	TopologyErrors  []string              `json:"topology_errors,omitempty"`
	AnchorErrors    []string              `json:"anchor_errors,omitempty"`
	Advisories      []string              `json:"advisories,omitempty"`
	Diagnostics     []topology.Diagnostic `json:"diagnostics,omitempty"`
	SignatureDrift  bool                  `json:"signature_drift_detected"`
	SignatureLines  []string              `json:"signature_lines,omitempty"`
	TopologyChanged bool                  `json:"topology_changed"`
	Confirmed       bool                  `json:"contract_unchanged_confirmed,omitempty"`
	Cached          bool                  `json:"cached"`
	TreeHash        string                `json:"tree_hash,omitempty"`
	PlanHash        string                `json:"plan_hash,omitempty"`
	CheckedAt       time.Time             `json:"checked_at,omitzero"`
	StaticChecks    []Check               `json:"static_checks"`
	VerifyStatus    string                `json:"verify_status"`
	VerifySkipped   bool                  `json:"verify_skipped,omitempty"`
	VerifyError     string                `json:"verify_error,omitempty"`
	VerifySteps     []StepResult          `json:"verify_steps"`
	LogRun          string                `json:"log_run,omitempty"`
}

type Check struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	DurationMS *int64 `json:"duration_ms,omitempty"`
}

type StepResult struct {
	Name          string `json:"name"`
	Status        string `json:"status"`
	DurationMS    *int64 `json:"duration_ms,omitempty"`
	ExitCode      *int   `json:"exit_code,omitempty"`
	FailureDigest string `json:"failure_digest,omitempty"`
}

type Checker interface {
	Review(context.Context, worktree.Workspace, *topology.Topology, string, int, bool) (worktree.Diff, Report, error)
}
