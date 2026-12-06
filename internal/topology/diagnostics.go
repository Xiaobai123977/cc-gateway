package topology

import (
	"fmt"
	"slices"
)

type Diagnostic struct {
	Code    string   `json:"code"`
	NodeID  string   `json:"node_id"`
	Target  string   `json:"target,omitempty"`
	Message string   `json:"message"`
	Paths   []string `json:"paths,omitempty"`
}

// Diagnose reports structural topology errors.
func Diagnose(t *Topology) []Diagnostic {
	if t == nil {
		return nil
	}
	nodes := t.index()
	var out []Diagnostic
	add := func(code, node, target, message string, paths ...string) {
		out = append(out, Diagnostic{Code: code, NodeID: node, Target: target, Message: message, Paths: paths})
	}
	if err := t.Verify.validate(); err != nil {
		add("invalid_verify", "", "verify", err.Error())
	}
	for _, name := range t.AuxiliaryPaths {
		if _, err := CompilePath(name); err != nil {
			add("invalid_auxiliary_path", "", name, err.Error(), name)
		}
	}
	seenEdges := make(map[string]bool)
	edgeCounts := make(map[string]int)
	for index, raw := range t.Edges {
		edgeCounts[raw.withDefaults(index).ID]++
	}
	for i, raw := range t.Edges {
		e := raw.withDefaults(i)
		target := e.ID
		if blank(e.ID) || edgeCounts[e.ID] > 1 {
			target = fmt.Sprintf("%s@edges/%d", e.ID, i)
		}
		if blank(e.ID) || seenEdges[e.ID] {
			add("duplicate_or_blank_edge_id", "", target, fmt.Sprintf("blank or duplicate edge id %q", e.ID))
		}
		seenEdges[e.ID] = true
		for _, id := range slices.Compact([]string{e.From, e.To}) {
			if id != "external" && nodes[id] == nil {
				add("unknown_edge_endpoint", "", target+":"+id, fmt.Sprintf("edge %q references unknown node %q", e.ID, id))
			}
		}
		if e.From == e.To {
			add("self_loop", "", target, fmt.Sprintf("edge %q is a self-loop", e.ID))
		}
		if e.Direction != "oneway" && e.Direction != "roundtrip" {
			add("invalid_edge_direction", "", target, fmt.Sprintf("edge %q has invalid direction %q", e.ID, e.Direction))
		}
	}
	seen := make(map[string]bool)
	var walk func([]Node, string)
	walk = func(list []Node, parent string) {
		for i := range list {
			n := &list[i]
			location := fmt.Sprintf("%s/%d", parent, i)
			target := n.ID
			if blank(n.ID) || seen[n.ID] {
				target = location
			}
			if blank(n.ID) || blank(n.Name) {
				add("missing_node_field", n.ID, target, "node requires a nonempty id and name")
			}
			if seen[n.ID] && !blank(n.ID) {
				add("duplicate_node_id", n.ID, target, fmt.Sprintf("duplicate node id %q", n.ID))
			}
			seen[n.ID] = true
			if err := n.Verify.validate(); err != nil {
				add("invalid_verify", n.ID, target, err.Error())
			}
			for _, a := range n.Anchors {
				if _, err := CompilePath(a.Path); err != nil {
					add("invalid_anchor", n.ID, target, err.Error(), a.Path)
				}
			}
			walk(n.Children, location)
		}
	}
	walk(t.Nodes, "nodes")
	return out
}
