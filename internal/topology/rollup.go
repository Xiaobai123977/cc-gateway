package topology

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
)

type Projection struct {
	BoundaryNodes []NodeRef       `json:"boundary_nodes,omitempty"`
	Edges         []ProjectedEdge `json:"edges"`
}

type ProjectedEdge struct {
	Edge
	RolledUp        bool   `json:"rolled_up"`
	Count           int    `json:"count"`
	UnderlyingEdges []Edge `json:"underlying_edges,omitempty"`
}

func externalRef(id string) NodeRef {
	return NodeRef{ID: id, Name: "外部", Kind: "external"}
}

// ProjectLevel maps each endpoint to its visible ancestor, retaining the
// original endpoint as a boundary when it is outside the visible subtree.
func (t *Topology) ProjectLevel(parentID string) (Projection, error) {
	nodes := t.index()
	visible := t.Nodes
	if parentID != "" {
		parent := nodes[parentID]
		if parent == nil {
			return Projection{}, fmt.Errorf("unknown node %q", parentID)
		}
		visible = parent.Children
	}
	ancestor := make(map[string]string)
	var assign func([]Node, string)
	assign = func(list []Node, root string) {
		for _, n := range list {
			ancestor[n.ID] = root
			assign(n.Children, root)
		}
	}
	for _, n := range visible {
		ancestor[n.ID] = n.ID
		assign(n.Children, n.ID)
	}

	out := Projection{Edges: []ProjectedEdge{}}
	boundaries := make(map[string]bool)
	addBoundary := func(id string) {
		if boundaries[id] {
			return
		}
		boundaries[id] = true
		ref := NodeRef{ID: id, Name: id}
		if n := nodes[id]; n != nil {
			ref.Name, ref.Kind = n.Name, n.Kind
		} else if id == "external" {
			ref = externalRef(id)
		}
		out.BoundaryNodes = append(out.BoundaryNodes, ref)
	}
	groups := make(map[[4]string]int)
	for i, raw := range t.Edges {
		e := raw.withDefaults(i)
		from, fromInside := ancestor[e.From]
		to, toInside := ancestor[e.To]
		if !fromInside && !toInside || fromInside && toInside && from == to {
			continue
		}
		if !fromInside {
			from = e.From
			addBoundary(from)
		}
		if !toInside {
			to = e.To
			addBoundary(to)
		}
		key := [4]string{from, to, e.Layer, e.Direction}
		j, exists := groups[key]
		if !exists {
			j = len(out.Edges)
			groups[key] = j
			out.Edges = append(out.Edges, ProjectedEdge{Edge: e, RolledUp: from != e.From || to != e.To})
		}
		p := &out.Edges[j]
		p.Count++
		p.RolledUp = p.RolledUp || exists
		p.UnderlyingEdges = append(p.UnderlyingEdges, e)
	}
	for i := range out.Edges {
		e := &out.Edges[i]
		if !e.RolledUp {
			e.UnderlyingEdges = nil
			continue
		}
		original := e.UnderlyingEdges[0]
		from, ok := ancestor[original.From]
		if !ok {
			from = original.From
		}
		to, ok := ancestor[original.To]
		if !ok {
			to = original.To
		}
		key, _ := json.Marshal([5]string{parentID, from, to, e.Layer, e.Direction})
		e.Edge = Edge{ID: "rollup:" + string(key), From: from, To: to, Layer: e.Layer, Direction: e.Direction}
	}
	return out, nil
}

func defaultColor(key string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	color := h.Sum32()
	return fmt.Sprintf("hsl(%d, %d%%, %d%%)", color%360, 55+(color>>12)%25, 62+(color>>20)%13)
}

// EffectiveLegend supplies stable presentation defaults without editing the file.
func (t *Topology) EffectiveLegend() Legend {
	legend := Legend{NodeKinds: make(map[string]NodeKind), EdgeLayers: make(map[string]EdgeLayer)}
	maps.Copy(legend.NodeKinds, t.Legend.NodeKinds)
	maps.Copy(legend.EdgeLayers, t.Legend.EdgeLayers)
	for _, n := range t.index() {
		if _, ok := legend.NodeKinds[n.Kind]; !ok && n.Kind != "" {
			legend.NodeKinds[n.Kind] = NodeKind{}
		}
	}
	for i, raw := range t.Edges {
		e := raw.withDefaults(i)
		if _, ok := legend.EdgeLayers[e.Layer]; !ok {
			legend.EdgeLayers[e.Layer] = EdgeLayer{}
		}
		if e.From == "external" || e.To == "external" {
			if _, ok := legend.NodeKinds["external"]; !ok {
				legend.NodeKinds["external"] = NodeKind{Label: "外部", Shape: "dashed"}
			}
		}
	}
	for key, style := range legend.NodeKinds {
		if style.Label == "" {
			style.Label = key
		}
		if style.Color == "" {
			style.Color = defaultColor(key)
		}
		if style.Shape == "" {
			style.Shape = "rect"
		}
		legend.NodeKinds[key] = style
	}
	for key, style := range legend.EdgeLayers {
		if style.Label == "" {
			style.Label = key
		}
		if style.Color == "" {
			style.Color = defaultColor(key)
		}
		if style.Style == "" {
			style.Style = "solid"
		}
		if style.DefaultVisible == nil {
			visible := true
			style.DefaultVisible = &visible
		}
		legend.EdgeLayers[key] = style
	}
	return legend
}
