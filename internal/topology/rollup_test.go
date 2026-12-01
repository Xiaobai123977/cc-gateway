package topology

import (
	"reflect"
	"testing"
)

func TestProjectLevel(t *testing.T) {
	tree := &Topology{
		Nodes: []Node{
			{ID: "a", Name: "A", Children: []Node{
				{ID: "a1", Name: "A1", Children: []Node{{ID: "deep", Name: "Deep"}}},
				{ID: "a2", Name: "A2"},
			}},
			{ID: "b", Name: "B", Children: []Node{{ID: "b1", Name: "B1", Kind: "database"}}},
			{ID: "caller", Name: "Caller", Kind: "person"},
		},
		Edges: []Edge{
			{From: "deep", To: "b1", Layer: "data", Direction: "roundtrip", Label: "Read", Response: "Value", Description: "First call"},
			{From: "a2", To: "b1", Layer: "data", Direction: "roundtrip", Label: "Write", Response: "OK"},
			{From: "deep", To: "b1", Layer: "data", Label: "Event"},
			{From: "deep", To: "b1", Layer: "trace", Label: "Log"},
			{From: "deep", To: "a2", Layer: "data", Label: "Internal"},
			{From: "caller", To: "a1", Layer: "data", Label: "Request"},
			{From: "caller", To: "b", Layer: "data", Label: "Direct"},
		},
	}
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	root, err := tree.ProjectLevel("")
	if err != nil || len(root.Edges) != 5 || len(root.BoundaryNodes) != 0 {
		t.Fatalf("root projection: %+v, %v", root, err)
	}
	bundle := root.Edges[0]
	if bundle.From != "a" || bundle.To != "b" || bundle.Layer != "data" || bundle.Direction != "roundtrip" || !bundle.RolledUp ||
		bundle.Count != 2 || len(bundle.UnderlyingEdges) != 2 ||
		!reflect.DeepEqual(bundle.UnderlyingEdges[0], tree.Edges[0].withDefaults(0)) ||
		!reflect.DeepEqual(bundle.UnderlyingEdges[1], tree.Edges[1].withDefaults(1)) {
		t.Fatalf("bundle: %+v", bundle)
	}
	if direct := root.Edges[4]; direct.RolledUp || direct.Count != 1 || direct.Label != "Direct" {
		t.Fatalf("direct: %+v", direct)
	}
	again, _ := tree.ProjectLevel("")
	if !reflect.DeepEqual(root, again) {
		t.Fatal("projection is nondeterministic")
	}
	drilled, err := tree.ProjectLevel("a")
	if err != nil || len(drilled.Edges) != 6 || !reflect.DeepEqual(drilled.BoundaryNodes, []NodeRef{
		{ID: "b1", Name: "B1", Kind: "database"},
		{ID: "caller", Name: "Caller", Kind: "person"},
	}) {
		t.Fatalf("drilled: %+v, %v", drilled, err)
	}
	if drilled.Edges[4].From != "a1" || drilled.Edges[4].To != "a2" || !drilled.Edges[4].RolledUp ||
		drilled.Edges[5].RolledUp || drilled.Edges[5].From != "caller" {
		t.Fatalf("drilled edges: %+v", drilled.Edges)
	}
	leaf, err := tree.ProjectLevel("a1")
	if err != nil || len(leaf.Edges) != 4 || len(leaf.BoundaryNodes) != 2 || leaf.Edges[0].RolledUp {
		t.Fatalf("grandchildren: %+v, %v", leaf, err)
	}
	contract, _, err := tree.BuildNodeContext("a")
	if err != nil || len(contract.Edges) != 6 || len(contract.Neighbors) != 2 || contract.Edges[0].To != "b1" ||
		contract.Edges[4].From != "deep" || len(contract.Node.Children) != 2 {
		t.Fatalf("subtree context: %+v, %v", contract, err)
	}
	view, err := tree.View("a", 2, func(id string) bool { return id == "a1" })
	if err != nil || len(view) != 1 || !view[0].Children[0].Occupied || !view[0].Children[0].HasChildren ||
		len(view[0].Children[0].Children) != 0 {
		t.Fatalf("view depth and occupancy: %+v, %v", view, err)
	}
}
