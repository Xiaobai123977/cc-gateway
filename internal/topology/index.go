package topology

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

type PathBinding struct {
	NodeID string
	*Anchor
}

type SymbolBinding struct {
	PathBinding
	Symbol string
}

type indexGlob struct {
	pattern  *regexp.Regexp
	bindings []PathBinding
}

type indexField struct {
	text   string
	weight int
	anchor *Anchor
	symbol string
}

type indexedNode struct {
	node                    *Node
	parent, depth, end, top int
	leaves, anchors         int
	fields                  []indexField
}

// An Index and its backing topology are read-only after construction.
type Index struct {
	ByID     map[string]*Node
	ParentOf map[string]string
	DepthOf  map[string]int
	ByPath   map[string][]PathBinding
	BySymbol map[string][]SymbolBinding
	ByDepID  map[string]*Dependency
	// DepsByNode maps a consumer node ID to dependency indexes in declaration order.
	DepsByNode map[string][]int

	tree              *Topology
	positions         map[string]int
	nodes             []indexedNode
	globalDeps        []int
	levels            [][]int
	globs             map[string][]*indexGlob
	stats             IndexStats
	edges             []indexedEdge
	edgeStarts        []int
	edgeNumbers       []int
	rootProjection    []indexProjectedEdge
	rootEdgesCapped   bool
	diagnosticsOnce   sync.Once
	diagnostics       []Diagnostic
	legend            Legend
	rootWebProjection Projection
}

func NewIndex(tree *Topology) *Index {
	if tree == nil {
		tree = &Topology{}
	}
	idx := &Index{
		ByID: make(map[string]*Node), ParentOf: make(map[string]string), DepthOf: make(map[string]int),
		ByPath: make(map[string][]PathBinding), BySymbol: make(map[string][]SymbolBinding),
		ByDepID: make(map[string]*Dependency), DepsByNode: make(map[string][]int),
		tree: tree, positions: make(map[string]int), globs: make(map[string][]*indexGlob),
	}
	patterns := make(map[string]*indexGlob)
	var walk func([]Node, int, int, int) (int, int)
	walk = func(nodes []Node, parent, depth, top int) (int, int) {
		leafCount, anchorCount := 0, 0
		for pos := range nodes {
			node := &nodes[pos]
			ordinal := len(idx.nodes)
			root := top
			if parent < 0 {
				root = ordinal
			}
			idx.nodes = append(idx.nodes, indexedNode{node: node, parent: parent, depth: depth, top: root})
			if len(idx.levels) < depth {
				idx.levels = append(idx.levels, nil)
			}
			idx.levels[depth-1] = append(idx.levels[depth-1], ordinal)
			if !blank(node.ID) && idx.ByID[node.ID] == nil {
				idx.ByID[node.ID], idx.DepthOf[node.ID], idx.positions[node.ID] = node, depth, ordinal
				if parent >= 0 {
					idx.ParentOf[node.ID] = idx.nodes[parent].node.ID
				}
				idx.indexAnchors(&idx.nodes[ordinal], patterns)
			}
			leaves, anchors := walk(node.Children, ordinal, depth+1, root)
			if len(node.Children) == 0 {
				leaves = 1
			}
			anchors += len(node.Anchors)
			entry := &idx.nodes[ordinal]
			entry.end, entry.leaves, entry.anchors = len(idx.nodes), leaves, anchors
			leafCount += leaves
			anchorCount += anchors
		}
		return leafCount, anchorCount
	}
	leaves, _ := walk(tree.Nodes, -1, 1, -1)
	granularity := "standard"
	if tree.IsLeafGranularity() {
		granularity = "leaf"
	}
	shards := 0
	for _, file := range tree.sourceFiles {
		if IsShardFile(file) {
			shards++
		}
	}
	idx.stats = IndexStats{
		Layout: tree.Layout(), RootFile: tree.RootFile(), ShardCount: shards,
		Granularity: granularity, TotalNodes: len(idx.nodes), LeafNodes: leaves, MaxDepth: len(idx.levels),
		EdgeCount: len(tree.Edges), IndexedPaths: len(idx.ByPath) + len(patterns), IndexedSymbols: len(idx.BySymbol),
		DepsFile: tree.DepsFile(), DependencyCount: len(tree.Dependencies),
	}
	idx.indexDependencies()
	idx.indexEdges()
	idx.legend = tree.EffectiveLegend()
	idx.rootWebProjection = idx.webProjection("", -1, 0, len(idx.nodes))
	idx.rootProjection, idx.rootEdgesCapped = idx.projectEdges(-1, 1, maxQueryLimit)
	return idx
}

func (idx *Index) Tree() *Topology { return idx.tree }

func (idx *Index) Stats() IndexStats { return idx.stats }

func (idx *Index) indexDependencies() {
	for index := range idx.tree.Dependencies {
		dep := &idx.tree.Dependencies[index]
		if dep.ID != "" && idx.ByDepID[dep.ID] == nil {
			idx.ByDepID[dep.ID] = dep
		}
		if dep.Kind == "runtime" && len(dep.Consumers) == 0 {
			idx.globalDeps = append(idx.globalDeps, index)
		}
		seen := make(map[string]bool, len(dep.Consumers))
		for _, consumer := range dep.Consumers {
			if seen[consumer] {
				continue
			}
			seen[consumer] = true
			idx.DepsByNode[consumer] = append(idx.DepsByNode[consumer], index)
		}
	}
}

// SubtreeDeps merges dependencies consumed by a node and its descendants with
// dependencies inherited from ancestor containers and global runtime
// dependencies. An empty ID returns every declared dependency. Results are
// deduplicated and ordered by kind, then ID.
func (idx *Index) SubtreeDeps(nodeID string) []Dependency {
	if nodeID == "" {
		return idx.tree.allDependencies()
	}
	start := idx.position(nodeID)
	if start < 0 || len(idx.tree.Dependencies) == 0 {
		return nil
	}
	numbers := slices.Clone(idx.globalDeps)
	seen := make(map[int]bool)
	add := func(pos int) {
		for _, number := range idx.DepsByNode[idx.nodes[pos].node.ID] {
			if !seen[number] {
				seen[number] = true
				numbers = append(numbers, number)
			}
		}
	}
	for pos := start; pos < idx.nodes[start].end; pos++ {
		add(pos)
	}
	for parent := idx.nodes[start].parent; parent >= 0; parent = idx.nodes[parent].parent {
		add(parent)
	}
	if len(numbers) == 0 {
		return nil
	}
	deps := idx.tree.Dependencies
	slices.SortFunc(numbers, func(a, b int) int {
		if order := compareDependencies(deps[a], deps[b]); order != 0 {
			return order
		}
		return cmp.Compare(a, b)
	})
	out := make([]Dependency, 0, len(numbers))
	for _, number := range numbers {
		out = append(out, deps[number])
	}
	return out
}

func (idx *Index) Legend() Legend { return idx.legend }

func (idx *Index) WebProjection(id string) (Projection, error) {
	if id == "" {
		return idx.rootWebProjection, nil
	}
	parent := idx.position(id)
	if parent < 0 {
		return Projection{}, fmt.Errorf("unknown node %q", id)
	}
	return idx.webProjection(id, parent, parent+1, idx.nodes[parent].end), nil
}

func (idx *Index) webProjection(id string, parent, start, end int) Projection {
	return projectLevel(id, idx.ByID, func(id string) (string, bool) {
		pos := idx.position(id)
		if pos < start || pos >= end {
			return "", false
		}
		if parent < 0 {
			return idx.nodes[idx.nodes[pos].top].node.ID, true
		}
		for idx.nodes[pos].parent != parent {
			pos = idx.nodes[pos].parent
		}
		return idx.nodes[pos].node.ID, true
	}, func(visit func(int, Edge)) {
		idx.visitEdges(start, end, func(number int) bool {
			visit(number, idx.tree.Edges[number])
			return true
		})
	})
}

// ViewDiagnostics retains graph diagnostics for the lifetime of this index.
// Repository-dependent diagnostics are refreshed separately.
func (idx *Index) ViewDiagnostics(root, id string, depth int) []Diagnostic {
	idx.diagnosticsOnce.Do(func() { idx.diagnostics = Diagnose(idx.tree, "") })
	parent := idx.position(id)
	start, end, lastDepth := 0, len(idx.nodes), depth
	if parent >= 0 {
		start, end, lastDepth = parent, idx.nodes[parent].end, idx.nodes[parent].depth+depth
	}
	inView := func(pos int) bool { return start <= pos && pos < end && idx.nodes[pos].depth <= lastDepth }
	out := make([]Diagnostic, 0, len(idx.diagnostics))
	for _, diagnostic := range idx.diagnostics {
		if pos := idx.position(diagnostic.NodeID); idx.tree.IsLeafGranularity() && depth != MaxDepth && pos >= 0 && !inView(pos) {
			continue
		}
		out = append(out, diagnostic)
	}
	var visible []string
	hasAnchors := false
	for pos := start; pos < end; {
		entry := idx.nodes[pos]
		if idx.ByID[entry.node.ID] != nil {
			visible = append(visible, entry.node.ID)
			hasAnchors = hasAnchors || len(entry.node.Anchors) != 0
		}
		if entry.depth >= lastDepth {
			pos = entry.end
		} else {
			pos++
		}
	}
	if !hasAnchors {
		return out
	}
	slices.Sort(visible)
	visible = slices.Compact(visible)
	out = append(out, siblingDiagnostics(idx.tree, idx.ByID, visible, root)...)
	dir, err := os.OpenRoot(root)
	if err != nil {
		return out
	}
	defer dir.Close()
	for _, id := range visible {
		node := idx.ByID[id]
		if node == nil {
			continue
		}
		for _, anchor := range node.Anchors {
			if strings.ContainsAny(anchor.Path, "*?") || strings.HasSuffix(anchor.Path, "/") || !ValidateRelative(anchor.Path) {
				continue
			}
			if stat, err := fs.Stat(dir.FS(), anchor.Path); err != nil || !stat.Mode().IsRegular() {
				out = append(out, Diagnostic{Code: "unmatched_anchor", NodeID: node.ID, Target: node.ID, Message: "anchor has no matching regular file", Paths: []string{anchor.Path}})
			}
		}
	}
	return out
}

func (idx *Index) View(id string, depth int, occupied func(string) bool) ([]ViewNode, *ViewNode, []NodeRef, error) {
	var visit func(*Node, int) ViewNode
	visit = func(node *Node, remaining int) ViewNode {
		pos := idx.position(node.ID)
		entry := idx.nodes[pos]
		view := ViewNode{Node: brief(node), HasChildren: len(node.Children) > 0, ChildCount: len(node.Children),
			LeafCount: entry.leaves, SourceFile: idx.tree.SourceFile(node.ID), Shards: idx.nodeShards(node.ID),
			Isolated: idx.edgeStarts[entry.end] == idx.edgeStarts[pos]}
		view.Upstream, view.Downstream = idx.viewNeighbors(pos)
		view.Occupied = occupied != nil && occupied(node.ID)
		if remaining > 1 {
			for i := range node.Children {
				if idx.position(node.Children[i].ID) >= 0 {
					view.Children = append(view.Children, visit(&node.Children[i], remaining-1))
				}
			}
		}
		return view
	}
	list := idx.tree.Nodes
	var self *ViewNode
	var ancestors []NodeRef
	if id != "" {
		pos := idx.position(id)
		if pos < 0 {
			return nil, nil, nil, fmt.Errorf("unknown node %q", id)
		}
		node := idx.nodes[pos].node
		view := visit(node, 1)
		self = &view
		ancestors = idx.Ancestors(id)
		list = node.Children
	}
	out := make([]ViewNode, 0, len(list))
	for i := range list {
		if idx.position(list[i].ID) >= 0 {
			out = append(out, visit(&list[i], depth))
		}
	}
	return out, self, ancestors, nil
}

func (idx *Index) viewNeighbors(pos int) (upstream, downstream []NodeRef) {
	in, out := make(map[string]NodeRef), make(map[string]NodeRef)
	node := idx.nodes[pos].node
	idx.visitEdges(pos, pos+1, func(number int) bool {
		edge := idx.tree.Edges[number]
		add := func(refs map[string]NodeRef, id string) {
			ref := externalRef(id)
			if peer := idx.ByID[id]; peer != nil {
				ref = NodeRef{peer.ID, peer.Name, peer.Kind}
			}
			refs[id] = ref
		}
		if edge.From == node.ID {
			add(out, edge.To)
			if edge.Direction == "roundtrip" {
				add(in, edge.To)
			}
		}
		if edge.To == node.ID {
			add(in, edge.From)
			if edge.Direction == "roundtrip" {
				add(out, edge.From)
			}
		}
		return true
	})
	for _, ref := range in {
		upstream = append(upstream, ref)
	}
	for _, ref := range out {
		downstream = append(downstream, ref)
	}
	byID := func(a, b NodeRef) int { return strings.Compare(a.ID, b.ID) }
	slices.SortFunc(upstream, byID)
	slices.SortFunc(downstream, byID)
	return upstream, downstream
}

func (idx *Index) ViewEdges(id string) ([]Edge, map[string]NodeRef, map[string]bool) {
	start, end := 0, len(idx.nodes)
	if pos := idx.position(id); pos >= 0 {
		start, end = pos, idx.nodes[pos].end
	}
	peers := make(map[string]NodeRef)
	inside := make(map[string]bool)
	var edges []Edge
	idx.visitEdges(start, end, func(number int) bool {
		edge := idx.tree.Edges[number].withDefaults(number)
		edges = append(edges, edge)
		for _, endpoint := range []string{edge.From, edge.To} {
			if pos := idx.position(endpoint); pos >= 0 {
				node := idx.nodes[pos].node
				peers[endpoint] = NodeRef{node.ID, node.Name, node.Kind}
				if start <= pos && pos < end {
					inside[endpoint] = true
				}
			} else {
				peers[endpoint] = externalRef(endpoint)
			}
		}
		return true
	})
	return edges, peers, inside
}

func (idx *Index) nodeShards(id string) []string {
	shards := idx.tree.subtreeShards[id]
	return slices.Clone(shards[:min(len(shards), 16)])
}

func (idx *Index) position(id string) int {
	if ordinal, ok := idx.positions[id]; ok {
		return ordinal
	}
	return -1
}

func (idx *Index) indexAnchors(entry *indexedNode, patterns map[string]*indexGlob) {
	node := entry.node
	entry.fields = []indexField{
		{text: strings.ToLower(node.ID), weight: 100},
		{text: strings.ToLower(node.Name), weight: 60},
		{text: strings.ToLower(node.Summary), weight: 10},
	}
	for ordinal := range node.Anchors {
		anchor := &node.Anchors[ordinal]
		binding := PathBinding{NodeID: node.ID, Anchor: anchor}
		if strings.ContainsAny(anchor.Path, "*?") || strings.HasSuffix(anchor.Path, "/") {
			glob := patterns[anchor.Path]
			if glob == nil {
				compiled, err := CompilePath(anchor.Path)
				if err != nil {
					continue
				}
				glob = &indexGlob{pattern: compiled}
				patterns[anchor.Path] = glob
				prefix := anchor.Path
				if wildcard := strings.IndexAny(prefix, "*?"); wildcard >= 0 {
					prefix = prefix[:wildcard]
				}
				prefix = prefix[:strings.LastIndexByte(prefix, '/')+1]
				idx.globs[prefix] = append(idx.globs[prefix], glob)
			}
			glob.bindings = append(glob.bindings, binding)
		} else {
			if len(anchor.Path) > 512 || !ValidateRelative(anchor.Path) {
				continue
			}
			idx.ByPath[anchor.Path] = append(idx.ByPath[anchor.Path], binding)
		}
		entry.fields = append(entry.fields, indexField{text: strings.ToLower(anchor.Path), weight: 45, anchor: anchor})
		for _, symbol := range anchor.Symbols {
			key := strings.ToLower(strings.TrimSpace(symbol))
			if key == "" {
				continue
			}
			symbolBinding := SymbolBinding{PathBinding: binding, Symbol: symbol}
			idx.BySymbol[key] = append(idx.BySymbol[key], symbolBinding)
			entry.fields = append(entry.fields, indexField{text: key, weight: 85, anchor: anchor, symbol: symbol})
			if dot := strings.LastIndexByte(key, '.'); dot >= 0 && dot < len(key)-1 {
				short := key[dot+1:]
				idx.BySymbol[short] = append(idx.BySymbol[short], symbolBinding)
				entry.fields = append(entry.fields, indexField{text: short, weight: 85, anchor: anchor, symbol: symbol})
			}
		}
	}
}

func (idx *Index) visitPath(path string, visit func(PathBinding, int)) {
	for _, binding := range idx.ByPath[path] {
		visit(binding, 2)
	}
	visitGlobs := func(prefix string) {
		for _, glob := range idx.globs[prefix] {
			if glob.pattern.MatchString(path) {
				for _, binding := range glob.bindings {
					visit(binding, 1)
				}
			}
		}
	}
	visitGlobs("")
	for end := 0; end < len(path); end++ {
		if path[end] == '/' {
			visitGlobs(path[:end+1])
		}
	}
}

func (idx *Index) Ancestors(id string) []NodeRef {
	var refs []NodeRef
	for ordinal := idx.position(id); ordinal >= 0 && idx.nodes[ordinal].parent >= 0; {
		ordinal = idx.nodes[ordinal].parent
		node := idx.nodes[ordinal].node
		refs = append(refs, NodeRef{ID: node.ID, Name: node.Name, Kind: node.Kind})
	}
	slices.Reverse(refs)
	return refs
}

func (idx *Index) visibleLevels(parent, depth int) [][]int {
	start, end, firstLevel := 0, len(idx.nodes), 0
	if parent >= 0 {
		start, end, firstLevel = parent+1, idx.nodes[parent].end, idx.nodes[parent].depth
	}
	var levels [][]int
	for _, level := range idx.levels[firstLevel:min(firstLevel+depth, len(idx.levels))] {
		if parent >= 0 {
			left := sort.SearchInts(level, start)
			right := left + sort.SearchInts(level[left:], end)
			level = level[left:right]
		}
		levels = append(levels, level)
	}
	return levels
}
