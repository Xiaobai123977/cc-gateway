package gate

import (
	"cc-gateway/internal/topology"
)

func (r *Report) checkTopology(candidate, original *topology.Topology) {
	hard := func(message string) {
		r.TopologyErrors = append(r.TopologyErrors, message)
		r.HardErrors = append(r.HardErrors, message)
	}
	if candidate == nil {
		if original != nil {
			hard("topology_removed: the candidate removes the repository topology")
		}
		return
	}
	r.Diagnostics = topology.Diagnose(candidate)
	for _, diagnostic := range r.Diagnostics {
		hard(diagnostic.Code + ": " + diagnostic.Message)
	}
}
