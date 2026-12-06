package topology

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTopologyIndexShallowDrilldownAndLookup(test *testing.T) {
	const filename = "src/group.go"
	tree := &Topology{
		Granularity: "leaf",
		Nodes: []Node{
			{ID: "gateway", Name: "Gateway", Description: "private detail", Anchors: []Anchor{{Path: "src/**", Lines: [][2]int{{1, 9}}}}, Children: []Node{
				{ID: "groups", Name: "Groups", Constraints: []string{"preserve dispatch"}, Verify: &VerifySpec{Steps: []VerifyStep{{Name: "check", Argv: []string{"go", "test"}}}},
					Anchors: []Anchor{{Path: "src/*.go", Symbols: []string{"TCPGroup.Listen"}}}, Children: []Node{
						{ID: "listen", Name: "Listen method", Summary: "Dispatch requests", Anchors: []Anchor{{Path: filename, Symbols: []string{"TCPGroup.Listen"}, Lines: [][2]int{{5, 9}}}}},
						{ID: "process", Name: "Process", Anchors: []Anchor{{Path: filename, Lines: [][2]int{{8, 8}}}}},
					}},
				{ID: "coarser", Name: "Coarser", Anchors: []Anchor{{Path: filename, Lines: [][2]int{{8, 8}}}}},
			}},
			{ID: "peer", Name: "Peer"},
		},
		Edges: []Edge{
			{From: "listen", To: "peer", Layer: "data", Label: "listen"},
			{From: "process", To: "peer", Layer: "data", Label: "process"},
			{From: "listen", To: "coarser"},
			{From: "peer", To: "external", Label: "external", Response: "OK"},
		},
	}
	idx := NewIndex(tree)
	source := ParseSource(filename, []byte("package group\n\ntype TCPGroup struct{}\n\n// Listen queues calls.\nfunc (group *TCPGroup) Listen() {\n\tprintln(\"listen\")\n\tprintln(\"process\")\n}\n"))
	reads := 0
	load := func(path string) (*Source, error) {
		reads++
		if path != filename {
			test.Fatalf("unexpected source read %q", path)
		}
		return source, nil
	}
	query := func(opts QueryOptions) QueryResult {
		return runIndexQuery(test, idx, opts, func(id string) bool { return id == "gateway" || id == "listen" }, load)
	}
	shallow := query(QueryOptions{})
	if shallow.Mode != "shallow" || shallow.Limit != 20 || shallow.Total != 2 || len(shallow.Nodes) != 2 || shallow.Truncated ||
		*shallow.Stats != (IndexStats{Layout: "single_file", Granularity: "leaf", TotalNodes: 6, LeafNodes: 4, MaxDepth: 3, EdgeCount: 4, IndexedPaths: 3, IndexedSymbols: 2}) {
		test.Fatalf("unexpected shallow response: %+v", shallow)
	}
	if root := shallow.Nodes[0]; root.ID != "gateway" || !root.HasChildren || !root.Occupied || root.ChildCount != 2 || root.LeafCount != 3 || root.AnchorCount != 5 {
		test.Fatalf("unexpected root summary: %+v", root)
	}
	for _, key := range []string{`"children"`, `"code_anchors"`, `"description"`, `"underlying_edges"`, `"private detail"`, `"listen"`} {
		if bytes.Contains(marshalIndexQuery(test, shallow), []byte(key)) {
			test.Errorf("shallow response contains %s", key)
		}
	}
	for _, parent := range []string{"", "gateway", "groups"} {
		want, err := idx.WebProjection(parent)
		if err != nil {
			test.Fatal(err)
		}
		projected := query(QueryOptions{NodeID: parent})
		if len(projected.Edges) != len(want.Edges) {
			test.Fatalf("projection for %q: %v, expected %v", parent, projected.Edges, want.Edges)
		}
		for number, edge := range projected.Edges {
			expected := want.Edges[number]
			if edge.ID != expected.ID || edge.From != expected.From || edge.To != expected.To || edge.Count != expected.Count ||
				edge.RolledUp != expected.RolledUp || edge.Layer != expected.Layer || edge.Direction != expected.Direction ||
				edge.Label != expected.Label || edge.Response != expected.Response {
				test.Fatalf("projection for %q edge %d: %+v, expected %+v", parent, number, edge, expected)
			}
		}
	}
	page := query(QueryOptions{Limit: 1})
	if !page.Truncated || !page.EdgesTruncated || page.NextOffset != 1 || len(page.Edges) != 1 || page.Edges[0].Count != 2 {
		test.Fatalf("shallow paging or edge truncation: %+v", page)
	}
	if next := query(QueryOptions{Limit: 1, Offset: page.NextOffset}); len(next.Nodes) != 1 || next.Nodes[0].ID != "peer" || next.NextOffset != 0 {
		test.Fatalf("shallow second page: %+v", next)
	}
	levels := query(QueryOptions{NodeID: "gateway", Depth: 3})
	if !slices.Equal(indexNodeIDs(levels.Nodes), []string{"groups", "coarser", "listen", "process"}) {
		test.Fatalf("flat drilldown: %+v", levels.Nodes)
	}
	detail := query(QueryOptions{Mode: "node", NodeID: "groups", Limit: 2})
	if detail.Node == nil || detail.Node.ID != "groups" || len(detail.Node.Anchors) != 1 || detail.Node.Anchors[0].Path != "src/*.go" ||
		len(detail.Node.Constraints) != 1 || detail.Node.Verify == nil || len(detail.Node.Verify.Steps) != 1 ||
		!slices.Equal(indexAncestorIDs(detail.Node.Ancestors), []string{"gateway"}) || !detail.Node.RelatedEdgesTruncated ||
		len(detail.Node.RelatedEdges) != 2 || detail.Node.RelatedEdges[0].From != "listen" ||
		!slices.Equal(indexNodeIDs(detail.Nodes), []string{"listen", "process"}) || !detail.Nodes[0].Occupied {
		test.Fatalf("node details: %+v, children: %v", detail.Node, detail.Nodes)
	}
	if idx.ByID["listen"].Name != "Listen method" || idx.ParentOf["listen"] != "groups" || idx.DepthOf["listen"] != 3 ||
		!slices.Equal(indexAncestorIDs(idx.Ancestors("listen")), []string{"gateway", "groups"}) || len(idx.ByPath[filename]) != 3 || len(idx.BySymbol["listen"]) != 2 {
		test.Fatal("node, anchor, or ancestor indexes do not match the tree")
	}
	lookupPage := query(QueryOptions{Mode: "lookup", Path: filename, Limit: 2})
	if lookupPage.Total != 5 || lookupPage.NextOffset != 2 || !lookupPage.Truncated || !slices.Equal(indexMatchIDs(lookupPage.Matches), []string{"coarser", "listen"}) {
		test.Fatalf("path lookup: %+v", lookupPage)
	}
	lookupPage = query(QueryOptions{Mode: "lookup", Path: filename, Limit: 3, Offset: lookupPage.NextOffset})
	if lookupPage.NextOffset != 0 || lookupPage.Truncated || !slices.Equal(indexMatchIDs(lookupPage.Matches), []string{"process", "gateway", "groups"}) || lookupPage.Matches[1].Anchor.Path != "src/**" {
		test.Fatalf("path next page: %+v", lookupPage)
	}
	for _, selector := range []string{"tcpgroup.LISTEN", "LISTEN"} {
		matches := query(QueryOptions{Mode: "lookup", Symbol: selector})
		if !slices.Equal(indexMatchIDs(matches.Matches), []string{"listen", "groups"}) || matches.Matches[0].MatchKind != "symbol" ||
			!slices.Equal(matches.Matches[0].Anchor.Symbols, []string{"TCPGroup.Listen"}) {
			test.Fatalf("symbol %q: %+v", selector, matches)
		}
	}
	for _, check := range []struct{ query, id string }{{"listen", "listen"}, {"REQUESTS src/group.go", "listen"}, {"src/*.go", "groups"}} {
		matches := query(QueryOptions{Mode: "lookup", Query: check.query, Limit: 1})
		if len(matches.Matches) != 1 || matches.Matches[0].Node.ID != check.id || matches.Matches[0].MatchKind != "query" {
			test.Fatalf("search %q: %+v", check.query, matches)
		}
	}
	if next := query(QueryOptions{Mode: "lookup", Query: "listen", Limit: 1, Offset: 1}); !slices.Equal(indexMatchIDs(next.Matches), []string{"groups"}) || next.NextOffset != 0 {
		test.Fatalf("stable search page: %+v", next)
	}
	if end := query(QueryOptions{Mode: "lookup", Symbol: "listen", Offset: math.MaxInt}); end.Total != 2 || len(end.Matches) != 0 || end.NextOffset != 0 {
		test.Fatalf("lookup beyond last page: %+v", end)
	}
	if reads != 0 {
		test.Fatalf("non-line queries read source %d times", reads)
	}
	owner := query(QueryOptions{Mode: "lookup", Path: filename, Line: 7})
	if owner.Total != 1 || !slices.Equal(indexMatchIDs(owner.Matches), []string{"listen"}) || owner.Matches[0].MatchKind != "line" ||
		owner.Matches[0].MatchedLines != [2]int{5, 9} || !slices.Equal(indexAncestorIDs(owner.Matches[0].Ancestors), []string{"gateway", "groups"}) || reads != 1 {
		test.Fatalf("explicit line query: %+v (reads %d)", owner, reads)
	}
	line := query(QueryOptions{Mode: "lookup", Path: filename, Line: 8})
	if line.Total != 2 || reads != 2 || !slices.Equal(indexMatchIDs(line.Matches), []string{"listen", "process"}) ||
		line.Matches[1].MatchedLines != [2]int{8, 8} {
		test.Fatalf("overlapping line bindings: %+v (reads %d)", line, reads)
	}
}

func TestTopologyIndexLineOwnership(test *testing.T) {
	tree := &Topology{Granularity: "leaf", Nodes: []Node{{ID: "parent", Anchors: []Anchor{{Path: "src/"}}, Children: []Node{
		{ID: "small", Anchors: []Anchor{{Path: "src/small.go"}}},
		{ID: "large", Anchors: []Anchor{{Path: "src/**/large.go"}}},
		{ID: "missing", Anchors: []Anchor{{Path: "src/missing.go"}}},
		{ID: "explicit", Anchors: []Anchor{{Path: "src/missing.go", Lines: [][2]int{{1, 1}}}}},
		{ID: "script", Anchors: []Anchor{{Path: "src/script.py", Symbols: []string{"work"}}}},
	}}}}
	loads := map[string]string{
		"src/small.go":      "package main\n" + strings.Repeat("// comment\nvar _ = 1\n", 80),
		"src/deep/large.go": "package main\n" + strings.Repeat("var _ = 1\n", 401),
		"src/parent.go":     "package main\nvar _ = 1\n",
		"src/script.py":     "def work():\n    return 1\n\noutside = 2\n",
	}
	loader := func(path string) (*Source, error) {
		if data, ok := loads[path]; ok {
			return ParseSource(path, []byte(data)), nil
		}
		return nil, os.ErrNotExist
	}
	idx := NewIndex(tree)
	standard := *tree
	standard.Granularity = ""
	standardIdx := NewIndex(&standard)
	for _, check := range []struct {
		name, path string
		line       int
		index      *Index
		id         string
		span       [2]int
		unreadable bool
	}{
		{"small leaf file", "src/small.go", 160, idx, "small", [2]int{1, 161}, false},
		{"past small file", "src/small.go", 162, idx, "", [2]int{}, false},
		{"large leaf file", "src/deep/large.go", 5, idx, "", [2]int{}, false},
		{"bare container in leaf mode", "src/parent.go", 2, idx, "", [2]int{}, false},
		{"bare container in standard mode", "src/parent.go", 2, standardIdx, "parent", [2]int{}, false},
		{"large standard file", "src/deep/large.go", 5, standardIdx, "large", [2]int{}, false},
		{"missing source cannot verify explicit span", "src/missing.go", 1, idx, "", [2]int{}, true},
		{"symbol label on whole-file anchor", "src/script.py", 2, idx, "script", [2]int{1, 4}, false},
		{"outside the labeled declaration", "src/script.py", 4, idx, "script", [2]int{1, 4}, false},
	} {
		test.Run(check.name, func(test *testing.T) {
			result := runIndexQuery(test, check.index, QueryOptions{Mode: "lookup", Path: check.path, Line: check.line}, nil, loader)
			if result.SourceUnavailable != check.unreadable {
				test.Fatalf("unexpected source flag: %+v", result)
			}
			if check.id == "" {
				if result.Total != 0 {
					test.Fatalf("expected no line owner: %+v", result.Matches)
				}
			} else if result.Total != 1 || result.Matches[0].Node.ID != check.id || result.Matches[0].MatchedLines != check.span {
				test.Fatalf("expected %s at %v; got %+v", check.id, check.span, result.Matches)
			}
		})
	}
}

func TestBatchNodeQueryProjections(t *testing.T) {
	rootStep := VerifyStep{Name: "root check", Argv: []string{"check", "."}}
	parentStep := VerifyStep{Name: "build module", Argv: []string{"build", "module"}}
	localStep := VerifyStep{Name: "local check", Command: "test current module"}
	tree := &Topology{
		Verify: &VerifySpec{Steps: []VerifyStep{rootStep}},
		Nodes: []Node{{ID: "parent", Verify: &VerifySpec{Steps: []VerifyStep{parentStep}}, Children: []Node{
			{ID: "first"}, {ID: "second", Verify: &VerifySpec{Steps: []VerifyStep{localStep}}},
		}}},
		Dependencies: []Dependency{
			{ID: "go", Kind: "runtime", Name: "go"},
			{ID: "noweb", Kind: "cli", Name: "noweb", Consumers: []string{"parent"}, Phase: "build"},
			{ID: "cfg", Kind: "env", Name: "BUILD_DIR", Consumers: []string{"parent"}},
		},
	}
	probes := ProbeDocument{Nodes: map[string]*ProbeSpec{"first": {Status: "probed", Note: strings.Repeat("实", 100)}}}
	idx := NewIndex(tree)
	query, err := idx.Query(QueryOptions{Mode: "node", NodeIDs: []string{"first", "second", "first"}}, nil, nil, probes)
	if err != nil || query.Total != 2 || query.Node != nil || len(query.NodeDetails) != 2 {
		t.Fatalf("batch query: %+v, %v", query, err)
	}
	first, second := query.NodeDetails[0], query.NodeDetails[1]
	if first.ID != "first" || !first.VerifyInherited || !reflect.DeepEqual(first.EffectiveVerify, []VerifyStep{parentStep, rootStep}) ||
		first.Probe == nil || first.Probe.Status != "probed" || len(first.Probe.Note) > 256 {
		t.Fatalf("inherited projection: %+v", first)
	}
	if second.ID != "second" || second.VerifyInherited || !reflect.DeepEqual(second.EffectiveVerify, []VerifyStep{localStep, parentStep, rootStep}) {
		t.Fatalf("local projection: %+v", second)
	}
	if len(first.Dependencies) != 3 || slices.ContainsFunc(first.Dependencies, func(dep NodeDependency) bool { return !dep.Inherited }) ||
		first.Dependencies[1].ID != "noweb" || first.Dependencies[2].ID != "cfg" {
		t.Fatalf("inherited dependencies: %+v", first.Dependencies)
	}
}

func TestBatchNodeQueryBounds(t *testing.T) {
	var tree Topology
	var ids []string
	for i := range maxQueryNodeIDs {
		id := fmt.Sprintf("node-%d", i)
		ids = append(ids, id)
		node := Node{ID: id}
		for j := range 15 {
			node.Anchors = append(node.Anchors, Anchor{Path: fmt.Sprintf("src/%d/%s", j, strings.Repeat("a", 480))})
		}
		tree.Nodes = append(tree.Nodes, node)
	}
	idx := NewIndex(&tree)
	result := runIndexQuery(t, idx, QueryOptions{Mode: "node", NodeIDs: ids}, nil, nil)
	if n := len(result.NodeDetails); n == 0 || n == len(ids) || result.NextOffset != n || !result.Truncated {
		t.Fatalf("batch budget: %d nodes, next %d, truncated %v", n, result.NextOffset, result.Truncated)
	}
	result = runIndexQuery(t, idx, QueryOptions{Mode: "node", NodeIDs: ids, Offset: result.NextOffset, Limit: 1}, nil, nil)
	if len(result.NodeDetails) != 1 || result.NodeDetails[0].ID != ids[result.Offset] {
		t.Fatalf("next batch page: %+v", result)
	}
}

func TestTopologyIndexLineBounds(test *testing.T) {
	const filename = "file.go"
	idx := NewIndex(&Topology{Nodes: []Node{
		{ID: "explicit", Anchors: []Anchor{{Path: filename, Lines: [][2]int{{1, 5}, {2, 2}, {6, 8}}}}},
	}})
	reads := 0
	loader := func(path string) (*Source, error) {
		reads++
		return ParseSource(path, []byte("package main\nvar _ = 1\n")), nil
	}
	for _, line := range []int{1, 7} {
		result := runIndexQuery(test, idx, QueryOptions{Mode: "lookup", Path: filename, Line: line}, nil, loader)
		if result.Total != 0 || result.SourceUnavailable {
			test.Fatalf("line %d matched an invalid explicit span: %+v", line, result.Matches)
		}
	}
	valid := runIndexQuery(test, idx, QueryOptions{Mode: "lookup", Path: filename, Line: 2}, nil, loader)
	if valid.Total != 1 || valid.Matches[0].MatchedLines != [2]int{2, 2} || reads != 3 {
		test.Fatalf("valid span after an invalid one: %+v (%d source reads)", valid.Matches, reads)
	}
	offline := runIndexQuery(test, idx, QueryOptions{Mode: "lookup", Path: filename, Line: 7}, nil, nil)
	if offline.Total != 1 || offline.Matches[0].MatchedLines != [2]int{6, 8} {
		test.Fatalf("loader-free lookup should use declared spans: %+v", offline.Matches)
	}
}

func TestLargeDeepTopologyLimits(test *testing.T) {
	const spine = MaxDepth - 1
	const leaves = 5000 - spine
	branch := Node{ID: fmt.Sprintf("layer-%02d", spine), Name: "Layer", Children: make([]Node, leaves)}
	edges := make([]Edge, leaves)
	for number := range leaves {
		id := fmt.Sprintf("leaf-%04d", number)
		branch.Children[number] = Node{ID: id, Name: "Leaf", Anchors: []Anchor{{Path: "src/" + id + ".go", Symbols: []string{"Handle" + id}}}}
		edges[number] = Edge{From: id, To: "external"}
	}
	last := branch.Children[leaves-1]
	for depth := spine - 1; depth >= 1; depth-- {
		branch = Node{ID: fmt.Sprintf("layer-%02d", depth), Name: "Layer", Children: []Node{branch}}
	}
	tree := &Topology{Granularity: "leaf", Nodes: []Node{branch}, Edges: edges}
	if err := tree.Validate(); err != nil {
		test.Fatal(err)
	}
	idx := NewIndex(tree)
	visited := 0
	shallow := runIndexQuery(test, idx, QueryOptions{}, func(string) bool { visited++; return false }, nil)
	if shallow.Total != 1 || visited != 1 || shallow.Stats.TotalNodes != 5000 || shallow.Stats.MaxDepth != MaxDepth ||
		shallow.Nodes[0].AnchorCount != leaves || shallow.Nodes[0].LeafCount != leaves || len(shallow.Edges) != 1 || shallow.Edges[0].Count != leaves {
		test.Fatalf("large topology shallow view: %+v, visited %d", shallow, visited)
	}
	detail := runIndexQuery(test, idx, QueryOptions{Mode: "node", NodeID: fmt.Sprintf("layer-%02d", spine), Limit: 2, Offset: leaves - 2}, nil, nil)
	if detail.Total != leaves || len(detail.Nodes) != 2 || detail.Nodes[1].ID != last.ID || detail.NextOffset != 0 || !detail.Node.RelatedEdgesTruncated {
		test.Fatalf("large topology drilldown: %+v", detail)
	}
	lookup := runIndexQuery(test, idx, QueryOptions{Mode: "lookup", Path: last.Anchors[0].Path}, nil, nil)
	if lookup.Total != 1 || lookup.Matches[0].Node.ID != last.ID || len(lookup.Matches[0].Ancestors) != spine || lookup.Truncated {
		test.Fatalf("large topology indexed path: %+v", lookup)
	}
}

func TestTopologyIndexQueryBounds(test *testing.T) {
	heavy := strings.Repeat("\x00<>&", 2000)
	anchor := Anchor{Path: "src/" + strings.Repeat("<", 500), Note: heavy}
	for number := range 30 {
		anchor.Lines = append(anchor.Lines, [2]int{number + 1, number + 1})
		anchor.Symbols = append(anchor.Symbols, fmt.Sprintf("large-%02d", number)+heavy)
	}
	anchor.Symbols = append(anchor.Symbols, "Type.Needle")
	verify := &VerifySpec{Steps: []VerifyStep{{Name: "oversized", Command: heavy}, {Name: "kept", Argv: []string{"go", "test"}}}}
	makeNode := func(id string) Node {
		return Node{ID: id + heavy, Name: heavy, Kind: heavy, Summary: heavy, Description: "private detail", Anchors: []Anchor{anchor}}
	}
	root := makeNode("root-")
	root.Verify = verify
	for range 60 {
		root.Constraints = append(root.Constraints, heavy)
		root.Anchors = append(root.Anchors, anchor)
	}
	edges := make([]Edge, 0, 60)
	nodes := make([]Node, 0, 61)
	for number := range 60 {
		child := makeNode(fmt.Sprintf("leaf-%02d-", number))
		root.Children = append(root.Children, child)
		nodes = append(nodes, makeNode(fmt.Sprintf("other-%02d-", number)))
		edges = append(edges, Edge{ID: heavy, From: child.ID, To: "external", Layer: fmt.Sprintf("layer-%02d-", number) + heavy, Label: heavy, Response: heavy, Description: heavy})
	}
	nodes = slices.Insert(nodes, 0, root)
	idx := NewIndex(&Topology{Nodes: nodes, Edges: edges})
	for _, opts := range []QueryOptions{{Limit: 50}, {Mode: "node", NodeID: root.ID, Limit: 50}, {Mode: "lookup", Symbol: "needle", Limit: 50}} {
		result := runIndexQuery(test, idx, opts, nil, nil)
		data := marshalIndexQuery(test, result)
		if len(data) > MaxQueryBytes || !result.Truncated || result.NextOffset < 1 || result.NextOffset >= result.Total {
			test.Fatalf("%s size %d, offset %d, total %d, truncated %t", result.Mode, len(data), result.NextOffset, result.Total, result.Truncated)
		}
		switch result.Mode {
		case "shallow":
			if !result.EdgesTruncated || len(result.Edges) == 0 {
				test.Fatal("shallow projection must be useful and report edge truncation")
			}
		case "node":
			detail := result.Node
			if !detail.RelatedEdgesTruncated || len(detail.RelatedEdges) == 0 || len(detail.Anchors) == 0 ||
				len(detail.Anchors) > 50 || len(detail.Constraints) > 50 || detail.Verify == nil || len(detail.Verify.Steps) != 1 || detail.Verify.Steps[0].Name != "kept" {
				test.Fatal("node query did not retain useful bounded detail")
			}
		case "lookup":
			if result.Matches[0].Anchor.Symbols[0] != "Type.Needle" {
				test.Fatal("lookup lost the winning symbol in a long anchor")
			}
			firstID := result.Matches[0].Node.ID
			opts.Offset = result.NextOffset
			next := runIndexQuery(test, idx, opts, nil, nil)
			if len(next.Matches) == 0 || next.Matches[0].Node.ID == firstID || len(marshalIndexQuery(test, next)) > MaxQueryBytes {
				test.Fatal("byte-based continuation did not reach the next page")
			}
		}
	}
	line := runIndexQuery(test, idx, QueryOptions{Mode: "lookup", Path: anchor.Path, Line: 30, Limit: 1}, nil, nil)
	if len(line.Matches) != 1 || line.Matches[0].MatchedLines != [2]int{30, 30} || !slices.Contains(line.Matches[0].Anchor.Lines, [2]int{30, 30}) {
		test.Fatal("line lookup lost the winning interval in a long anchor")
	}
}

func TestNodeQueryBoundsLongShardPaths(t *testing.T) {
	tree := &Topology{rootFile: DirJSONFile, Nodes: []Node{{ID: "root"}}}
	paths := make([]string, 16)
	for i := range paths {
		paths[i] = LeavesDir + "/" + strings.Repeat("<", 400) + fmt.Sprintf("%d.json", i)
	}
	tree.subtreeShards = map[string][]string{"root": paths}
	idx := NewIndex(tree)
	result := runIndexQuery(t, idx, QueryOptions{Mode: "node", NodeID: "root"}, nil, nil)
	if size := len(marshalIndexQuery(t, result)); size > MaxQueryBytes || !result.Truncated || result.Node.ID != "root" {
		t.Fatalf("node with long shard paths: size=%d, truncated=%v", size, result.Truncated)
	}
}

func TestTopologyIndexQueryOptions(test *testing.T) {
	opts, err := (QueryOptions{Mode: " LOOKUP ", TaskID: "server-task", Symbol: " DoWork "}).Normalized()
	if err != nil || !reflect.DeepEqual(opts, QueryOptions{Mode: "lookup", TaskID: "server-task", Symbol: "DoWork", Depth: 1, Limit: 20}) {
		test.Fatalf("defaults/options: %+v, %v", opts, err)
	}
	for name, invalid := range map[string]QueryOptions{
		"mode": {Mode: "unknown"}, "missing node": {Mode: "node"}, "blank node": {NodeID: " "}, "depth": {Depth: 4},
		"limit": {Limit: 51}, "offset": {Offset: -1}, "negative line": {Mode: "lookup", Path: "file.go", Line: -1},
		"absolute path": {Mode: "lookup", Path: "/file.go"}, "escaping path": {Mode: "lookup", Path: "src/../file.go"},
		"lookup node": {Mode: "lookup", Symbol: "name", NodeID: "node"}, "missing lookup selector": {Mode: "lookup"},
		"ambiguous lookup": {Mode: "lookup", Symbol: "name", Path: "file.go"}, "line without path": {Mode: "lookup", Symbol: "name", Line: 5},
		"coverage query": {Mode: "coverage", Query: "query"}, "coverage depth": {Mode: "coverage", Depth: 2}, "shallow path": {Path: "file.go"},
	} {
		test.Run(name, func(test *testing.T) {
			if _, err := invalid.Normalized(); err == nil {
				test.Errorf("accepted invalid options %+v", invalid)
			}
		})
	}
	if _, err := NewIndex(nil).Query(QueryOptions{Mode: "coverage"}, nil, nil, ProbeDocument{}); err == nil {
		test.Fatal("the structural index should not handle coverage")
	}
}

func runIndexQuery(test *testing.T, idx *Index, opts QueryOptions, occupied func(string) bool, load func(string) (*Source, error)) QueryResult {
	test.Helper()
	result, err := idx.Query(opts, occupied, load, ProbeDocument{})
	if err != nil {
		test.Fatal(err)
	}
	return result
}

func marshalIndexQuery(test *testing.T, result QueryResult) []byte {
	test.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		test.Fatal(err)
	}
	return data
}

func indexNodeIDs(rows []NodeSummary) []string {
	ids := make([]string, len(rows))
	for number, row := range rows {
		ids[number] = row.ID
	}
	return ids
}

func indexMatchIDs(rows []LookupMatch) []string {
	ids := make([]string, len(rows))
	for number, row := range rows {
		ids[number] = row.Node.ID
	}
	return ids
}

func indexAncestorIDs(refs []NodeRef) []string {
	ids := make([]string, len(refs))
	for number, ref := range refs {
		ids[number] = ref.ID
	}
	return ids
}
