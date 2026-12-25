package topology

import (
	"cmp"
	"regexp"
	"slices"
	"sort"
	"strings"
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
	ByPath   map[string][]PathBinding
	BySymbol map[string][]SymbolBinding
	ByDepID  map[string]*Dependency
	// DepsByNode maps a consumer node ID to dependency indexes in declaration order.
	DepsByNode map[string][]int

	tree            *Topology
	positions       map[string]int
	nodes           []indexedNode
	unigrams        map[rune][]int32
	bigrams         map[uint64][]int32
	globalDeps      []int
	levels          [][]int
	globs           map[string][]*indexGlob
	stats           IndexStats
	edges           []indexedEdge
	edgeStarts      []int
	edgeNumbers     []int
	rootProjection  []indexProjectedEdge
	rootEdgesCapped bool
}

func NewIndex(tree *Topology) *Index {
	if tree == nil {
		tree = &Topology{}
	}
	idx := &Index{
		ByPath: make(map[string][]PathBinding), BySymbol: make(map[string][]SymbolBinding),
		ByDepID: make(map[string]*Dependency), DepsByNode: make(map[string][]int),
		tree: tree, positions: make(map[string]int), globs: make(map[string][]*indexGlob),
		unigrams: make(map[rune][]int32), bigrams: make(map[uint64][]int32),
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
			if _, exists := idx.positions[node.ID]; !blank(node.ID) && !exists {
				idx.positions[node.ID] = ordinal
				idx.indexAnchors(ordinal, patterns)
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
	shards := 0
	for _, file := range tree.sourceFiles {
		if IsShardFile(file) {
			shards++
		}
	}
	idx.stats = IndexStats{
		Layout: "directory", RootFile: DirJSONFile, ShardCount: shards,
		TotalNodes: len(idx.nodes), LeafNodes: leaves, MaxDepth: len(idx.levels),
		EdgeCount: len(tree.Edges), IndexedPaths: len(idx.ByPath) + len(patterns), IndexedSymbols: len(idx.BySymbol),
		DepsFile: idx.depsSource(), DependencyCount: len(tree.Dependencies),
	}
	idx.indexDependencies()
	idx.indexEdges()
	idx.rootProjection, idx.rootEdgesCapped = idx.projectEdges(-1, 1, maxQueryLimit)
	return idx
}

func (idx *Index) Tree() *Topology { return idx.tree }

func (idx *Index) Stats() IndexStats { return idx.stats }

func (idx *Index) Node(id string) *Node {
	if pos, ok := idx.positions[id]; ok {
		return idx.nodes[pos].node
	}
	return nil
}

func (idx *Index) Parent(id string) string {
	if pos, ok := idx.positions[id]; ok && idx.nodes[pos].parent >= 0 {
		return idx.nodes[idx.nodes[pos].parent].node.ID
	}
	return ""
}

func (idx *Index) Depth(id string) int {
	if pos, ok := idx.positions[id]; ok {
		return idx.nodes[pos].depth
	}
	return 0
}

func (idx *Index) resolveVerifyPlan(ordinal int) ([]VerifyStep, error) {
	if ordinal < 0 || ordinal >= len(idx.nodes) || idx.tree == nil {
		return nil, nil
	}
	var path []*VerifySpec
	for cur := ordinal; cur >= 0; cur = idx.nodes[cur].parent {
		path = append(path, idx.nodes[cur].node.Verify)
	}
	path = append(path, idx.tree.Verify)
	steps, err := resolveVerifySpecs(path)
	if err != nil {
		return nil, err
	}
	return CombineVerifyPlans(steps)
}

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

func (idx *Index) indexAnchors(ordinal int, patterns map[string]*indexGlob) {
	entry := &idx.nodes[ordinal]
	node := entry.node
	entry.fields = []indexField{
		{text: strings.ToLower(node.ID), weight: 100},
		{text: strings.ToLower(node.Name), weight: 60},
		{text: strings.ToLower(node.Summary), weight: 10},
	}
	for anchorIdx := range node.Anchors {
		anchor := &node.Anchors[anchorIdx]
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
	ord32 := int32(ordinal)
	for _, field := range entry.fields {
		idx.indexFieldText(ord32, field.text)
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
