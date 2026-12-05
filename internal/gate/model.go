package gate

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type Report struct {
	WarningSummary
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
	VerifyEnv       string                `json:"verify_env,omitempty"`
	CheckedAt       time.Time             `json:"checked_at,omitzero"`
	StaticChecks    []Check               `json:"static_checks"`
	VerifyStatus    string                `json:"verify_status"`
	VerifySkipped   bool                  `json:"verify_skipped,omitempty"`
	VerifyError     string                `json:"verify_error,omitempty"`
	VerifySteps     []StepResult          `json:"verify_steps"`
	LogRun          string                `json:"log_run,omitempty"`
	probeWarnings   map[string]topology.ProbeWarning
	coverageGaps    bool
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
	Fingerprint  string              `json:"fingerprint,omitempty"`
	Message      string              `json:"message"`
	Evidence     []string            `json:"evidence"`
	Status       string              `json:"status"`
	Disposition  *WarningDisposition `json:"disposition"`
	WorkerReason string              `json:"worker_reason,omitempty"`
}

func (r *Report) Warn(code, severity, target, message string, evidence ...string) {
	r.warn(code, severity, target, "", message, evidence...)
}

func warningID(code, target string) string {
	hash := sha256.Sum256([]byte(code + ":" + target))
	return fmt.Sprintf("%x", hash[:8])
}

func (r *Report) warn(code, severity, target, fingerprint, message string, evidence ...string) {
	id := warningID(code, target)
	for i, w := range r.Warnings {
		if w.ID == id {
			w.Evidence = slices.Concat(w.Evidence, []string{message}, evidence)
			r.Warnings[i] = w
			return
		}
	}
	r.Warnings = append(r.Warnings, Warning{
		ID: id, Code: code, Severity: severity, Target: target, Fingerprint: fingerprint, Message: message,
		Evidence: append([]string{}, evidence...), Status: "open",
	})
}

func (w Warning) Persistable() bool {
	return w.Code == "topology_quality" && w.Fingerprint != ""
}

func (r *Report) TrustProbeWarnings(approved ...map[string]topology.ProbeWarning) {
	trusted := make(map[string]topology.ProbeWarning)
	for id, entry := range r.probeWarnings {
		if slices.ContainsFunc(approved, func(entries map[string]topology.ProbeWarning) bool { return entries[id] == entry }) {
			trusted[id] = entry
		}
	}
	r.probeWarnings = trusted
}

const expiredWaiver = "persisted waiver in .cc-probe.json expired due to local change"

func (w Warning) WaiverExpired() bool {
	return slices.Contains(w.Evidence, expiredWaiver)
}

func (r *Report) ApplyDispositions(dispositions map[string]WarningDisposition) {
	r.HardErrors = append([]string{}, r.HardErrors...)
	r.Warnings = append([]Warning{}, r.Warnings...)
	r.OpenWarningCount = 0
	for i := range r.Warnings {
		w := &r.Warnings[i]
		w.Status, w.Disposition = "open", nil
		if w.WaiverExpired() {
			w.Evidence = slices.DeleteFunc(slices.Clone(w.Evidence), func(item string) bool { return item == expiredWaiver })
		}
		if d, ok := dispositions[w.ID]; ok && r.TreeHash != "" && d.TreeHash == r.TreeHash && strings.TrimSpace(d.Reason) != "" {
			w.Status, w.Disposition = "handled", &d
		} else if entry, ok := r.probeWarnings[w.ID]; w.Persistable() && ok && entry.Code == w.Code && entry.Target == w.Target {
			if entry.Fingerprint == w.Fingerprint {
				w.Status = "handled"
				w.Disposition = &WarningDisposition{Action: entry.Action, Reason: entry.Reason, Actor: entry.Actor,
					TreeHash: r.TreeHash, HandledAt: entry.HandledAt}
			} else {
				w.Evidence = slices.Concat(w.Evidence, []string{expiredWaiver})
			}
		}
		if w.Status == "open" {
			r.OpenWarningCount++
		}
	}
	r.Passed = len(r.HardErrors) == 0 && r.OpenWarningCount == 0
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
