package topology

import (
	"maps"
	"slices"
)

type legacyTopology struct {
	Nodes          []legacyNode `json:"nodes" yaml:"nodes"`
	Legend         Legend       `json:"legend" yaml:"legend"`
	Verify         *VerifySpec  `json:"verify" yaml:"verify"`
	AuxiliaryPaths []string     `json:"auxiliary_paths" yaml:"auxiliary_paths"`
}

type legacyNode struct {
	ID          string         `json:"id" yaml:"id"`
	Name        string         `json:"name" yaml:"name"`
	Kind        string         `json:"kind" yaml:"kind"`
	Summary     string         `json:"summary" yaml:"summary"`
	Constraints []string       `json:"constraints" yaml:"constraints"`
	Meta        map[string]any `json:"meta" yaml:"meta"`
	Probe       *ProbeSpec     `json:"probe" yaml:"probe"`
	Type        string         `json:"type" yaml:"type"`
	Description string         `json:"description" yaml:"description"`
	Inputs      []legacyInput  `json:"inputs" yaml:"inputs"`
	Outputs     []legacyOutput `json:"outputs" yaml:"outputs"`
	Transform   *struct {
		Summary     string   `json:"summary" yaml:"summary"`
		Constraints []string `json:"constraints" yaml:"constraints"`
	} `json:"transform" yaml:"transform"`
	Anchors  []Anchor     `json:"code_anchors" yaml:"code_anchors"`
	Verify   *VerifySpec  `json:"verify" yaml:"verify"`
	Children []legacyNode `json:"children" yaml:"children"`
}

type legacyInput struct {
	From        string `json:"from" yaml:"from"`
	Schema      string `json:"schema" yaml:"schema"`
	Description string `json:"description" yaml:"description"`
}

type legacyOutput struct {
	To          string `json:"to" yaml:"to"`
	Schema      string `json:"schema" yaml:"schema"`
	Description string `json:"description" yaml:"description"`
}

// The strict legacy decoder only accepts files without a top-level edges field.
func readLegacy(name string, data []byte) (Topology, error) {
	var old legacyTopology
	if err := decodeFile(name, data, &old); err != nil {
		return Topology{}, err
	}
	t := Topology{
		Verify:         old.Verify,
		AuxiliaryPaths: old.AuxiliaryPaths,
		Legend: Legend{
			NodeKinds: map[string]NodeKind{
				"process":  {Label: "模块", Color: "#38bdf8", Shape: "rect"},
				"store":    {Label: "存储", Color: "#f59e0b", Shape: "cylinder"},
				"external": {Label: "外部", Color: "#94a3b8", Shape: "dashed"},
			},
			EdgeLayers: map[string]EdgeLayer{"default": {Label: "数据流", Color: "#38bdf8", Style: "solid"}},
		},
	}
	maps.Copy(t.Legend.NodeKinds, old.Legend.NodeKinds)
	maps.Copy(t.Legend.EdgeLayers, old.Legend.EdgeLayers)

	type flow struct{ from, to, label string }
	positions := make(map[flow]int)
	descriptions := make(map[flow]map[string]bool)
	add := func(from, to, label, description string) {
		key := flow{from, to, label}
		if i, duplicate := positions[key]; duplicate {
			if description != "" && !descriptions[key][description] {
				descriptions[key][description] = true
				if t.Edges[i].Description != "" {
					t.Edges[i].Description += "\n"
				}
				t.Edges[i].Description += description
			}
			return
		}
		positions[key] = len(t.Edges)
		descriptions[key] = map[string]bool{description: true}
		t.Edges = append(t.Edges, Edge{From: from, To: to, Label: label, Description: description})
	}
	var convert func([]legacyNode) []Node
	convert = func(list []legacyNode) []Node {
		if list == nil {
			return nil
		}
		out := make([]Node, 0, len(list))
		for _, n := range list {
			node := Node{
				ID: n.ID, Name: n.Name, Kind: n.Kind, Summary: n.Summary, Description: n.Description,
				Constraints: n.Constraints, Meta: n.Meta, Probe: n.Probe, Anchors: n.Anchors, Verify: n.Verify,
			}
			if node.Kind == "" {
				node.Kind = n.Type
			}
			if n.Transform != nil {
				if summary := n.Transform.Summary; summary != "" && summary != node.Summary {
					if node.Summary != "" {
						node.Summary += "\n"
					}
					node.Summary += summary
				}
				for _, constraint := range n.Transform.Constraints {
					if !slices.Contains(node.Constraints, constraint) {
						node.Constraints = append(node.Constraints, constraint)
					}
				}
			}
			for _, e := range n.Inputs {
				add(e.From, n.ID, e.Schema, e.Description)
			}
			for _, e := range n.Outputs {
				add(n.ID, e.To, e.Schema, e.Description)
			}
			node.Children = convert(n.Children)
			out = append(out, node)
		}
		return out
	}
	t.Nodes = convert(old.Nodes)
	return t, nil
}
