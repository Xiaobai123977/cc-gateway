package gate

import (
	"errors"

	"cc-gateway/internal/textutil"
	"cc-gateway/internal/topology"
)

func (r *Report) checkTopology(candidate, original *topology.Topology, err error) {
	hard := func(message string) {
		message = textutil.Clip(message, 512)
		r.TopologyErrors = append(r.TopologyErrors, message)
		r.HardErrors = append(r.HardErrors, message)
	}
	if errors.Is(err, topology.ErrMissing) {
		if original != nil {
			hard("topology_removed: the candidate removes the repository topology")
		}
		return
	}
	if err != nil {
		hard(err.Error())
		return
	}
	r.Diagnostics = topology.Diagnose(candidate, "")
	for _, diagnostic := range r.Diagnostics {
		switch diagnostic.Code {
		case "missing_node_field", "duplicate_node_id", "duplicate_or_blank_edge_id", "unknown_edge_endpoint",
			"self_loop", "invalid_edge_direction", "invalid_anchor", "invalid_auxiliary_path", "invalid_verify":
			hard(diagnostic.Code + ": " + diagnostic.Message)
		}
	}
}
