package topology

import (
	"fmt"
	"testing"
)

func buildLargeBenchmarkIndex(tb testing.TB, totalLeaves int) *Index {
	tb.Helper()
	const groups = 100
	const subgroups = 100
	perSubgroup := totalLeaves / (groups * subgroups)
	if perSubgroup < 1 {
		perSubgroup = 1
	}
	tree := &Topology{
		Verify: &VerifySpec{Steps: []VerifyStep{{Name: "root-check", Argv: []string{"go", "test", "./..."}}}},
		Nodes:  make([]Node, groups),
	}
	leafID := 0
	for g := range groups {
		subNodes := make([]Node, subgroups)
		for s := range subgroups {
			children := make([]Node, perSubgroup)
			for l := range perSubgroup {
				id := fmt.Sprintf("svc-%02d-mod-%02d-leaf-%05d", g, s, leafID)
				path := fmt.Sprintf("pkg/svc%02d/mod%02d/handler_%05d.go", g, s, leafID)
				sym := fmt.Sprintf("Service%02d.Handle%05d", g, leafID)
				children[l] = Node{
					ID:      id,
					Name:    fmt.Sprintf("Handler %05d", leafID),
					Kind:    "symbol",
					Summary: fmt.Sprintf("Handles request route %05d in service %02d module %02d", leafID, g, s),
					Anchors: []Anchor{{Path: path, Symbols: []string{sym}}},
				}
				leafID++
			}
			subNodes[s] = Node{
				ID:       fmt.Sprintf("svc-%02d-mod-%02d", g, s),
				Name:     fmt.Sprintf("Module %02d.%02d", g, s),
				Kind:     "module",
				Children: children,
			}
		}
		tree.Nodes[g] = Node{
			ID:       fmt.Sprintf("svc-%02d", g),
			Name:     fmt.Sprintf("Service %02d", g),
			Kind:     "service",
			Verify:   &VerifySpec{Steps: []VerifyStep{{Name: fmt.Sprintf("svc-%02d-test", g), Argv: []string{"go", "test", fmt.Sprintf("./pkg/svc%02d/...", g)}}}},
			Children: subNodes,
		}
	}
	return NewIndex(tree)
}

func BenchmarkIndexSearchLarge(b *testing.B) {
	idx := buildLargeBenchmarkIndex(b, 100_000)
	searchOpts, err := (QueryOptions{Mode: "lookup", Query: "handler_98765 svc-98", Limit: 20}).Normalized()
	if err != nil {
		b.Fatal(err)
	}
	nodeOpts, err := (QueryOptions{Mode: "node", NodeID: "svc-98-mod-76-leaf-98765", Limit: 20}).Normalized()
	if err != nil {
		b.Fatal(err)
	}

	b.Run("Search100k", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			res, err := idx.Query(searchOpts, nil, nil, ProbeDocument{})
			if err != nil || res.Total == 0 {
				b.Fatalf("unexpected search result: total=%d err=%v", res.Total, err)
			}
		}
	})

	b.Run("QueryNode100k", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			res, err := idx.Query(nodeOpts, nil, nil, ProbeDocument{})
			if err != nil || res.Node == nil || len(res.Node.EffectiveVerify) != 2 {
				b.Fatalf("unexpected node result: %+v err=%v", res.Node, err)
			}
		}
	})
}
