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
	r.Diagnostics = topology.Diagnose(candidate)
	for _, diagnostic := range r.Diagnostics {
		hard(diagnostic.Code + ": " + diagnostic.Message)
	}
}
