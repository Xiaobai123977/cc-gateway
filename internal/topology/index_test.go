package topology

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTopologyIndexShallowDrilldownAndLookup(test *testing.T) {
	const filename = "src/group.go"
	tree := &Topology{
		Nodes: []Node{
			{ID: "gateway", Name: "Gateway", Description: "private detail", Anchors: []Anchor{{Path: "src/**"}}, Children: []Node{
				{ID: "groups", Name: "Groups", Constraints: []string{"preserve dispatch"}, Verify: &VerifySpec{Steps: []VerifyStep{{Name: "check", Argv: []string{"go", "test"}}}},
					Anchors: []Anchor{{Path: "src/*.go", Symbols: []string{"TCPGroup.Listen"}}}, Children: []Node{
						{ID: "listen", Name: "Listen method", Summary: "Dispatch requests", Anchors: []Anchor{{Path: filename, Symbols: []string{"TCPGroup.Listen"}}}},
						{ID: "process", Name: "Process", Anchors: []Anchor{{Path: filename}}},
					}},
				{ID: "coarser", Name: "Coarser", Anchors: []Anchor{{Path: filename}}},
				{ID: "implementation", Name: "Implementation", Kind: "symbol"},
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
	if shallow.Mode != "shallow" || shallow.Limit != 20 || shallow.Total != 4 || len(shallow.Nodes) != 4 || shallow.Truncated ||
		*shallow.Stats != (IndexStats{Layout: "directory", RootFile: DirJSONFile, TotalNodes: 7, LeafNodes: 5, MaxDepth: 3, EdgeCount: 4, IndexedPaths: 3, IndexedSymbols: 2}) {
		test.Fatalf("unexpected shallow response: %+v", shallow)
	}
	if root := shallow.Nodes[0]; root.ID != "gateway" || !root.HasChildren || !root.Occupied || root.ChildCount != 3 || root.LeafCount != 4 || root.AnchorCount != 5 {
		test.Fatalf("unexpected root summary: %+v", root)
	}
	for _, key := range []string{`"children"`, `"code_anchors"`, `"description"`, `"underlying_edges"`, `"private detail"`, `"listen"`} {
		if bytes.Contains(marshalIndexQuery(test, shallow), []byte(key)) {
			test.Errorf("shallow response contains %s", key)
		}
	}
	if !slices.Equal(indexNodeIDs(shallow.Nodes), []string{"gateway", "peer", "groups", "coarser"}) ||
		len(shallow.Edges) != 3 || shallow.Edges[0].From != "groups" || shallow.Edges[0].To != "peer" ||
		shallow.Edges[0].Count != 2 || !shallow.Edges[0].RolledUp {
		test.Fatalf("shallow projection: %+v", shallow)
	}
	page := query(QueryOptions{Depth: 1, Limit: 1})
	if !page.Truncated || !page.EdgesTruncated || page.NextOffset != 1 || len(page.Edges) != 1 || page.Edges[0].Count != 2 {
		test.Fatalf("shallow paging or edge truncation: %+v", page)
	}
	if next := query(QueryOptions{Depth: 1, Limit: 1, Offset: page.NextOffset}); len(next.Nodes) != 1 || next.Nodes[0].ID != "peer" || next.NextOffset != 0 {
		test.Fatalf("shallow second page: %+v", next)
	}
	levels := query(QueryOptions{NodeID: "gateway", Depth: 3})
	if !slices.Equal(indexNodeIDs(levels.Nodes), []string{"groups", "coarser", "implementation", "listen", "process"}) {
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
	if idx.Node("listen").Name != "Listen method" || idx.Parent("listen") != "groups" || idx.Depth("listen") != 3 ||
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
	owner := query(QueryOptions{Mode: "lookup", Path: filename, Line: 7})
	if owner.Total != 2 || !slices.Equal(indexMatchIDs(owner.Matches), []string{"listen", "process"}) || owner.Matches[0].MatchKind != "line" ||
		owner.Matches[0].MatchedLines != [2]int{6, 9} || !slices.Equal(indexAncestorIDs(owner.Matches[0].Ancestors), []string{"gateway", "groups"}) {
		test.Fatalf("explicit line query: %+v (reads %d)", owner, reads)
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
	opts, err := (QueryOptions{Mode: "node", NodeIDs: []string{"first", "second", "first"}}).Normalized()
	if err != nil {
		t.Fatal(err)
	}
	query, err := idx.Query(opts, nil, nil, probes)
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

func TestBatchNodeQueryPagination(t *testing.T) {
	var tree Topology
	var ids []string
	for i := range maxQueryNodeIDs {
		id := fmt.Sprintf("node-%d", i)
		ids = append(ids, id)
		tree.Nodes = append(tree.Nodes, Node{ID: id})
	}
	idx := NewIndex(&tree)
	result := runIndexQuery(t, idx, QueryOptions{Mode: "node", NodeIDs: ids, Limit: 5}, nil, nil)
	if n := len(result.NodeDetails); n != 5 || result.NextOffset != 5 || !result.Truncated {
		t.Fatalf("batch paging: %d nodes, next %d, truncated %v", n, result.NextOffset, result.Truncated)
	}
	result = runIndexQuery(t, idx, QueryOptions{Mode: "node", NodeIDs: ids, Offset: result.NextOffset, Limit: 1}, nil, nil)
	if len(result.NodeDetails) != 1 || result.NodeDetails[0].ID != ids[5] {
		t.Fatalf("next batch page: %+v", result)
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
	tree := &Topology{Nodes: []Node{branch}, Edges: edges}
	if err := tree.Validate(); err != nil {
		test.Fatal(err)
	}
	idx := NewIndex(tree)
	visited := 0
	shallow := runIndexQuery(test, idx, QueryOptions{}, func(string) bool { visited++; return false }, nil)
	if shallow.Total != 2 || visited != 2 || shallow.Stats.TotalNodes != 5000 || shallow.Stats.MaxDepth != MaxDepth ||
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

func TestTopologyIndexQueryPreservesSymbolsNotesAndSteps(test *testing.T) {
	longNote := strings.Repeat("detailed anchor note ", 10) // > 96 bytes, < 512 bytes
	anchor := Anchor{Path: "src/app.go", Note: longNote}
	for number := range 15 {
		anchor.Symbols = append(anchor.Symbols, fmt.Sprintf("Symbol%02d", number))
	}
	anchor.Symbols = append(anchor.Symbols, "Type.Needle")
	longArgv := make([]string, 70)
	longArgv[0] = "go"
	for i := 1; i < len(longArgv); i++ {
		longArgv[i] = fmt.Sprintf("-arg%d", i)
	}
	verify := &VerifySpec{Steps: []VerifyStep{{Name: "many-args", Argv: longArgv}, {Name: "second", Argv: []string{"go", "test"}}}}
	root := Node{ID: "root", Name: "Root", Anchors: []Anchor{anchor}, Verify: verify}
	for number := range 60 {
		root.Children = append(root.Children, Node{ID: fmt.Sprintf("leaf-%02d", number), Name: "Leaf"})
	}
	idx := NewIndex(&Topology{Nodes: []Node{root}})
	detail := runIndexQuery(test, idx, QueryOptions{Mode: "node", NodeID: "root", Limit: 20}, nil, nil)
	if detail.Node == nil || len(detail.Node.Anchors) != 1 {
		test.Fatalf("node detail: %+v", detail.Node)
	}
	gotAnchor := detail.Node.Anchors[0]
	if len(gotAnchor.Symbols) != 16 || gotAnchor.Note != longNote {
		test.Fatalf("anchor symbols or note were silently dropped: %d symbols, note=%q", len(gotAnchor.Symbols), gotAnchor.Note)
	}
	if detail.Node.Verify == nil || len(detail.Node.Verify.Steps) != 2 || len(detail.Node.Verify.Steps[0].Argv) != 70 {
		test.Fatalf("verify steps with long argv were dropped: %+v", detail.Node.Verify)
	}
	if len(detail.Nodes) != 20 || detail.NextOffset != 20 || !detail.Truncated {
		test.Fatalf("pagination: len=%d, next=%d, truncated=%v", len(detail.Nodes), detail.NextOffset, detail.Truncated)
	}
	lookup := runIndexQuery(test, idx, QueryOptions{Mode: "lookup", Symbol: "needle"}, nil, nil)
	if len(lookup.Matches) != 1 || lookup.Matches[0].Anchor.Symbols[0] != "Type.Needle" || len(lookup.Matches[0].Anchor.Symbols) != 16 {
		test.Fatalf("lookup did not preserve all symbols with match first: %+v", lookup.Matches)
	}
}

func TestTopologyIndexQueryOptions(test *testing.T) {
	opts, err := (QueryOptions{Mode: " LOOKUP ", TaskID: "server-task", Symbol: " DoWork "}).Normalized()
	if err != nil || !reflect.DeepEqual(opts, QueryOptions{Mode: "lookup", TaskID: "server-task", Symbol: "DoWork", Depth: 1, Limit: 20}) {
		test.Fatalf("defaults/options: %+v, %v", opts, err)
	}
	// Unused cross-mode optional parameters are silently ignored.
	for name, crossMode := range map[string]QueryOptions{
		"lookup with node_id":   {Mode: "lookup", Symbol: "name", NodeID: "ignored", Depth: 2},
		"coverage with query":   {Mode: "coverage", Query: "ignored", Depth: 2, NodeID: "ignored"},
		"shallow with path":     {Path: "file.go", Kind: "library", Quadrant: "healthy"},
		"deps with depth/path":  {Mode: "deps", Depth: 2, Path: "file.go", Symbol: "Sym"},
		"schema with extras":    {Mode: "schema", NodeID: "ignored", Depth: 3, Offset: 5},
	} {
		test.Run("ignore/"+name, func(test *testing.T) {
			if _, err := crossMode.Normalized(); err != nil {
				test.Errorf("rejected cross-mode optional parameter %+v: %v", crossMode, err)
			}
		})
	}
	for name, invalid := range map[string]QueryOptions{
		"mode": {Mode: "unknown"}, "missing node": {Mode: "node"}, "blank node": {NodeID: " "}, "depth": {Depth: 4},
		"limit": {Limit: 51}, "offset": {Offset: -1}, "negative line": {Mode: "lookup", Path: "file.go", Line: -1},
		"absolute path": {Mode: "lookup", Path: "/file.go"}, "escaping path": {Mode: "lookup", Path: "src/../file.go"},
		"missing lookup selector": {Mode: "lookup"},
		"ambiguous lookup": {Mode: "lookup", Symbol: "name", Path: "file.go"}, "line without path": {Mode: "lookup", Symbol: "name", Line: 5},
		"coverage quadrant": {Mode: "coverage", Quadrant: "bogus"}, "deps kind": {Mode: "deps", Kind: "bogus"},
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
	normalized, err := opts.Normalized()
	if err != nil {
		test.Fatal(err)
	}
	result, err := idx.Query(normalized, occupied, load, ProbeDocument{})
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

func TestInvertedIndexSearchEquivalenceAndVerifyPlan(t *testing.T) {
	inheritFalse := false
	tree := &Topology{
		Verify: &VerifySpec{Steps: []VerifyStep{{Name: "root", Argv: []string{"go", "test"}}}},
		Nodes: []Node{
			{
				ID: "engine", Name: "架构引擎", Summary: "核心索引与检索",
				Verify: &VerifySpec{Steps: []VerifyStep{{Name: "engine-check", Argv: []string{"go", "vet"}}}},
				Anchors: []Anchor{{Path: "internal/topology/*.go", Symbols: []string{"Index.Query"}}},
				Children: []Node{
					{
						ID: "lookup", Name: "反查器", Summary: "支持中英文、路径、符号与单字检索",
						Verify: &VerifySpec{InheritRoot: &inheritFalse, Steps: []VerifyStep{{Name: "local-only", Argv: []string{"go", "test", "./lookup"}}}},
						Anchors: []Anchor{{Path: "internal/topology/index_lookup.go", Symbols: []string{"Index.search", "bigramKey"}}},
					},
					{
						ID: "cache", Name: "Cache", Summary: "Singleflight cache for roots",
						Anchors: []Anchor{{Path: "internal/topology/index_cache.go", Symbols: []string{"IndexCache.Load"}}},
					},
				},
			},
			{
				ID: "alpha", Name: "Alpha X", Summary: "Single character Z marker",
				Anchors: []Anchor{{Path: "pkg/x/a.go", Symbols: []string{"DoZ"}}},
			},
		},
	}
	idx := NewIndex(tree)
	bruteForce := func(query string) []indexHit {
		terms := strings.Fields(strings.ToLower(query))
		if len(terms) == 0 {
			return nil
		}
		slices.Sort(terms)
		terms = slices.Compact(terms)
		var hits []indexHit
		for ord := range idx.nodes {
			if hit, ok := idx.scoreNode(ord, terms); ok {
				hits = append(hits, hit)
			}
		}
		return hits
	}
	queries := []string{
		"",
		"x",
		"z",
		"引",
		"检索",
		"架构 索引",
		"lookup index_lookup.go",
		"internal/topology/*.go",
		"Index.search bigramKey",
		"singleflight cache",
		"CACHE",
		"notfound",
		"a b c d e",
		"lookup lookup",
		"doz",
	}
	for _, q := range queries {
		got := idx.search(q)
		want := bruteForce(q)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("search(%q) mismatch:\ngot  = %+v\nwant = %+v", q, got, want)
		}
	}
	// Verify O(depth) resolveVerifyPlan matches ResolveTaskVerifyPlan for every node, including inherit_root: false.
	for _, id := range []string{"engine", "lookup", "cache", "alpha"} {
		wantPlan, wantErr := tree.ResolveTaskVerifyPlan([]string{id})
		gotPlan, gotErr := idx.resolveVerifyPlan(idx.position(id))
		if (gotErr != nil) != (wantErr != nil) || !reflect.DeepEqual(gotPlan, wantPlan) {
			t.Fatalf("resolveVerifyPlan(%q) = (%+v, %v), want (%+v, %v)", id, gotPlan, gotErr, wantPlan, wantErr)
		}
	}
}
