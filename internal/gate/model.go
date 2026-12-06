package gate

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	"cc-gateway/internal/topology"
)

const WarningPreviewLimit = 20

type Report struct {
	WarningSummary
	DebtDelta       DebtDelta             `json:"debt_delta"`
	BlockingDebt    []DebtEntry           `json:"blocking_debt,omitempty"`
	TouchedModules  []string              `json:"touched_modules,omitempty"`
	Passed          bool                  `json:"passed"`
	OutOfBounds     []string              `json:"out_of_bounds_files,omitempty"`
	TopologyErrors  []string              `json:"topology_errors,omitempty"`
	AnchorErrors    []string              `json:"anchor_errors,omitempty"`
	Diagnostics     []topology.Diagnostic `json:"diagnostics,omitempty"`
	TopologyChanged bool                  `json:"topology_changed"`
	Cached          bool                  `json:"cached"`
	TreeHash        string                `json:"tree_hash,omitempty"`
	PlanHash        string                `json:"plan_hash,omitempty"`
	VerifyEnv       string                `json:"verify_env,omitempty"`
	CheckedAt       time.Time             `json:"checked_at,omitzero"`
	StaticChecks    []Check               `json:"static_checks"`
	VerifyStatus    string                `json:"verify_status"`
	VerifyChange    bool                  `json:"verify_change_approval_required,omitempty"`
	VerifyApproved  bool                  `json:"verify_approved,omitempty"`
	VerifySource    string                `json:"verify_source,omitempty"`
	VerifySkipped   bool                  `json:"verify_skipped,omitempty"`
	VerifyError     string                `json:"verify_error,omitempty"`
	VerifySteps     []StepResult          `json:"verify_steps"`
	LogRun          string                `json:"log_run,omitempty"`
}

type WarningSummary struct {
	HardErrors       []string  `json:"hard_errors"`
	Warnings         []Warning `json:"warnings"`
	OpenWarningCount int       `json:"open_warning_count"`
}

type WarningDisposition struct {
	Action    string    `json:"action"`
	Reason    string    `json:"reason"`
	Actor     string    `json:"actor"`
	TreeHash  string    `json:"tree_hash"`
	HandledAt time.Time `json:"handled_at"`
}

type Warning struct {
	ID           string              `json:"id"`
	Code         string              `json:"code"`
	Severity     string              `json:"severity"`
	Target       string              `json:"target"`
	Message      string              `json:"message"`
	Evidence     []string            `json:"evidence"`
	Status       string              `json:"status"`
	Disposition  *WarningDisposition `json:"disposition"`
	WorkerReason string              `json:"worker_reason,omitempty"`
}

func warningID(code, target string) string {
	hash := sha256.Sum256([]byte(code + ":" + target))
	return fmt.Sprintf("%x", hash[:8])
}

func (r *Report) Warn(code, severity, target, message string, evidence ...string) {
	id := warningID(code, target)
	for i, w := range r.Warnings {
		if w.ID == id {
			w.Evidence = slices.Concat(w.Evidence, []string{message}, evidence)
			r.Warnings[i] = w
			return
		}
	}
	r.Warnings = append(r.Warnings, Warning{
		ID: id, Code: code, Severity: severity, Target: target, Message: message,
		Evidence: append([]string{}, evidence...), Status: "open",
	})
}

func (r *Report) ApplyDispositions(dispositions map[string]WarningDisposition) {
	r.HardErrors = append([]string{}, r.HardErrors...)
	r.Warnings = append([]Warning{}, r.Warnings...)
	r.OpenWarningCount = len(r.BlockingDebt)
	for i := range r.Warnings {
		w := &r.Warnings[i]
		w.Status, w.Disposition = "open", nil
		if d, ok := dispositions[w.ID]; ok && r.TreeHash != "" && d.TreeHash == r.TreeHash && strings.TrimSpace(d.Reason) != "" {
			w.Status, w.Disposition = "handled", &d
		}
		if w.Status == "open" {
			r.OpenWarningCount++
		}
	}
	r.Passed = len(r.HardErrors) == 0 && len(r.BlockingDebt) == 0 &&
		r.VerifyStatus != "failed" && r.VerifyStatus != "approval_required"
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
