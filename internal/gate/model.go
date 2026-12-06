package gate

import (
	"crypto/sha256"
	"fmt"
	"slices"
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
	VerifyError     string                `json:"verify_error,omitempty"`
	VerifySteps     []StepResult          `json:"verify_steps"`
	LogRun          string                `json:"log_run,omitempty"`
}

type WarningSummary struct {
	HardErrors       []string  `json:"hard_errors"`
	Warnings         []Warning `json:"warnings"`
	OpenWarningCount int       `json:"open_warning_count"`
}

type Warning struct {
	ID       string   `json:"id"`
	Code     string   `json:"code"`
	Severity string   `json:"severity"`
	Target   string   `json:"target"`
	Message  string   `json:"message"`
	Evidence []string `json:"evidence"`
	Status   string   `json:"status"`
}

func (r *Report) Clone() *Report {
	if r == nil {
		return nil
	}
	out := *r
	out.HardErrors = slices.Clone(r.HardErrors)
	out.Warnings = slices.Clone(r.Warnings)
	for i := range out.Warnings {
		out.Warnings[i].Evidence = slices.Clone(out.Warnings[i].Evidence)
	}
	out.BlockingDebt = slices.Clone(r.BlockingDebt)
	out.TouchedModules = slices.Clone(r.TouchedModules)
	out.TopologyErrors = slices.Clone(r.TopologyErrors)
	out.AnchorErrors = slices.Clone(r.AnchorErrors)
	out.Diagnostics = slices.Clone(r.Diagnostics)
	for i := range out.Diagnostics {
		d := &out.Diagnostics[i]
		d.Paths = slices.Clone(d.Paths)
		d.EdgeIndex = clonePointer(d.EdgeIndex)
	}
	out.StaticChecks = slices.Clone(r.StaticChecks)
	for i := range out.StaticChecks {
		out.StaticChecks[i].DurationMS = clonePointer(out.StaticChecks[i].DurationMS)
	}
	out.VerifySteps = cloneSteps(r.VerifySteps)
	return &out
}

func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	value := *p
	return &value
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

func (r *Report) UpdateStatus() {
	r.OpenWarningCount = len(r.BlockingDebt) + len(r.Warnings)
	r.Passed = len(r.HardErrors) == 0 && len(r.BlockingDebt) == 0 &&
		r.VerifyStatus != "failed" && r.VerifyStatus != "approval_required"
}

type Receipt struct {
	TreeHash string       `json:"tree_hash"`
	BaseHead string       `json:"base_head"`
	PlanHash string       `json:"plan_hash"`
	Passed   bool         `json:"passed"`
	Steps    []StepResult `json:"steps"`
	LogRun   string       `json:"log_run,omitempty"`
	Env      string       `json:"verify_env"`
}

func (r Report) Receipt(base string) *Receipt {
	if !r.Passed || r.VerifyStatus != "passed" && r.VerifyStatus != "skipped" {
		return nil
	}
	return &Receipt{r.TreeHash, base, r.PlanHash, true, cloneSteps(r.VerifySteps), r.LogRun, r.VerifyEnv}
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

func cloneSteps(steps []StepResult) []StepResult {
	out := slices.Clone(steps)
	for i := range out {
		out[i].DurationMS = clonePointer(out[i].DurationMS)
		out[i].ExitCode = clonePointer(out[i].ExitCode)
	}
	return out
}
