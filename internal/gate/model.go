package gate

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"time"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

const WarningPreviewLimit = 50

type Finding struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	Target   string `json:"target,omitempty"`
	Message  string `json:"message"`
	PassNote string `json:"pass_note,omitempty"`
}

type Report struct {
	Passed          bool                  `json:"passed"`
	HardErrors      []string              `json:"hard_errors,omitempty"`
	Findings        []Finding             `json:"findings,omitempty"`
	PassedFindings  []Finding             `json:"passed_findings,omitempty"`
	Checks          []topology.CheckEntry `json:"checks,omitempty"`
	ChecksTotal     int                   `json:"checks_total,omitempty"`
	TouchedModules  []string              `json:"touched_modules,omitempty"`
	TopologyErrors  []string              `json:"topology_errors,omitempty"`
	Diagnostics     []topology.Diagnostic `json:"diagnostics,omitempty"`
	TopologyChanged bool                  `json:"topology_changed,omitempty"`
	TreeHash        string                `json:"tree_hash,omitempty"`
	CheckedAt       time.Time             `json:"checked_at,omitzero"`
}

type CoverageReport struct {
	TotalFiles   int       `json:"total_files"`
	OwnedFiles   int       `json:"owned_files"`
	UnownedFiles int       `json:"unowned_files"`
	Unowned      []string  `json:"unowned,omitempty"`
	Gaps         []Finding `json:"gaps,omitempty"`
	Passed       []Finding `json:"passed,omitempty"`
}

func (r *Report) Clone() *Report {
	if r == nil {
		return nil
	}
	out := *r
	out.HardErrors = slices.Clone(r.HardErrors)
	out.Findings = slices.Clone(r.Findings)
	out.PassedFindings = slices.Clone(r.PassedFindings)
	out.Checks = slices.Clone(r.Checks)
	out.TouchedModules = slices.Clone(r.TouchedModules)
	out.TopologyErrors = slices.Clone(r.TopologyErrors)
	out.Diagnostics = slices.Clone(r.Diagnostics)
	for i := range out.Diagnostics {
		d := &out.Diagnostics[i]
		d.Paths = slices.Clone(d.Paths)
	}
	return &out
}

func findingID(kind, target string) string {
	hash := sha256.Sum256([]byte(kind + ":" + target))
	return fmt.Sprintf("%x", hash[:8])
}

func (r *Report) UpdateStatus() {
	r.Passed = len(r.HardErrors) == 0 && len(r.Findings) == 0
}

func (r *Report) AddTopologyError(err error) {
	if err == nil {
		return
	}
	msg := err.Error()
	r.TopologyErrors = append(r.TopologyErrors, msg)
	r.HardErrors = append(r.HardErrors, msg)
	r.UpdateStatus()
}

func (r *Report) AddConflict(conflict *worktree.MergeResult) {
	if conflict == nil {
		return
	}
	for _, name := range conflict.ConflictingFiles {
		r.HardErrors = append(r.HardErrors, "Git merge conflict: "+name)
	}
	r.UpdateStatus()
}
