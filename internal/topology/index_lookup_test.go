package topology

import (
	"strings"
	"testing"
)

func TestLookupLineOwnershipUsesRangesAndWholeFileLimit(t *testing.T) {
	const filename = "module.go"
	const label = "Type.Tag"
	src := ParseSource(filename, []byte("package demo\n"+strings.Repeat("// comment\nvar _ = 1\n", 401)))
	loader := func(string) (*Source, error) { return src, nil }
	tree := &Topology{Granularity: "leaf", Nodes: []Node{
		{ID: "tagged", Anchors: []Anchor{{Path: filename, Symbols: []string{label}}}},
		{ID: "range", Anchors: []Anchor{{Path: filename, Lines: [][2]int{{3, 4}, {801, 999}}}}},
	}}
	lookup := func(index *Index, line int) []indexHit {
		t.Helper()
		hits, unavailable := index.lookup(QueryOptions{Path: filename, Line: line}, loader)
		if unavailable {
			t.Fatal("source reported unavailable")
		}
		return hits
	}

	index := NewIndex(tree)
	for _, line := range []int{5, 803, 804} {
		if hits := lookup(index, line); len(hits) != 0 {
			t.Fatalf("line %d should have no owner: %+v", line, hits)
		}
	}
	if hits := lookup(index, 3); len(hits) != 1 || hits[0].ordinal != index.position("range") || hits[0].span != [2]int{3, 4} {
		t.Fatalf("expected the explicit interval: %+v", hits)
	}
	hits, _ := index.lookup(QueryOptions{Symbol: "tag"}, nil)
	if len(hits) != 1 || hits[0].ordinal != index.position("tagged") || hits[0].symbol != label || hits[0].span != [2]int{} {
		t.Fatalf("expected the tag to be searchable: %+v", hits)
	}

	custom := *tree
	custom.WholeFileLineLimit = 401
	index = NewIndex(&custom)
	if hits := lookup(index, 803); len(hits) != 1 || hits[0].ordinal != index.position("tagged") || hits[0].span != [2]int{1, 803} {
		t.Fatalf("expected whole-file ownership at the custom limit: %+v", hits)
	}
	if hits := lookup(index, 3); len(hits) != 2 || hits[0].ordinal != index.position("range") || hits[1].ordinal != index.position("tagged") {
		t.Fatalf("explicit intervals should rank ahead of whole-file claims: %+v", hits)
	}
}
