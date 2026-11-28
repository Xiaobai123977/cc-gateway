package gate

import (
	"context"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type Report struct {
	Passed          bool     `json:"passed"`
	OutOfBounds     []string `json:"out_of_bounds_files,omitempty"`
	TopologyErrors  []string `json:"topology_errors,omitempty"`
	AnchorErrors    []string `json:"anchor_errors,omitempty"`
	SignatureDrift  bool     `json:"signature_drift_detected"`
	SignatureLines  []string `json:"signature_lines,omitempty"`
	TopologyChanged bool     `json:"topology_changed"`
	Confirmed       bool     `json:"contract_unchanged_confirmed,omitempty"`
}

type Checker interface {
	Review(context.Context, worktree.Workspace, *topology.Topology, string, int, bool) (worktree.Diff, Report, error)
}
