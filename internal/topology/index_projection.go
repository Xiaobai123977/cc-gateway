package topology

import "slices"

type indexedEdge struct {
	from, to int
}

type indexProjectedEdge struct {
	edge     int
	key      [4]string
	count    int
	rolledUp bool
}

func (idx *Index) indexEdges() {
	idx.edges = make([]indexedEdge, len(idx.tree.Edges))
	idx.edgeStarts = make([]int, len(idx.nodes)+1)
	for number, edge := range idx.tree.Edges {
		from, to := idx.position(edge.From), idx.position(edge.To)
		idx.edges[number] = indexedEdge{from, to}
		if from >= 0 {
			idx.edgeStarts[from+1]++
		}
		if to >= 0 && to != from {
			idx.edgeStarts[to+1]++
		}
	}
	for ordinal := 1; ordinal < len(idx.edgeStarts); ordinal++ {
		idx.edgeStarts[ordinal] += idx.edgeStarts[ordinal-1]
	}
	idx.edgeNumbers = make([]int, idx.edgeStarts[len(idx.nodes)])
	next := slices.Clone(idx.edgeStarts)
	for number, edge := range idx.edges {
		if edge.from >= 0 {
			idx.edgeNumbers[next[edge.from]] = number
			next[edge.from]++
		}
		if edge.to >= 0 && edge.to != edge.from {
			idx.edgeNumbers[next[edge.to]] = number
			next[edge.to]++
		}
	}
}

// visitEdges visits real edges touching a preorder range, in document order.
func (idx *Index) visitEdges(start, end int, visit func(int) bool) {
	numbers := idx.edgeNumbers[idx.edgeStarts[start]:idx.edgeStarts[end]]
	if len(numbers) == 0 {
		return
	}
	if end == start+1 || len(numbers) < len(idx.edges)/8 {
		if end != start+1 {
			numbers = slices.Clone(numbers)
			slices.Sort(numbers)
			numbers = slices.Compact(numbers)
		}
		for _, number := range numbers {
			if !visit(number) {
				return
			}
		}
		return
	}
	for number, edge := range idx.edges {
		if (start <= edge.from && edge.from < end || start <= edge.to && edge.to < end) && !visit(number) {
			return
		}
	}
}

func queryEdgeLayer(edge Edge) string {
	if edge.Layer == "" {
		return "default"
	}
	return edge.Layer
}

func queryEdgeDirection(edge Edge) string {
	if edge.Direction == "" {
		return "oneway"
	}
	return edge.Direction
}

// projectEdges groups edges by their closest visible endpoints.
func (idx *Index) projectEdges(parent, depth, limit int) ([]indexProjectedEdge, bool) {
	start, end, level := 0, len(idx.nodes), depth
	if parent >= 0 {
		start, end, level = parent+1, idx.nodes[parent].end, idx.nodes[parent].depth+depth
	}
	endpoint := func(ordinal int, raw string) (string, bool) {
		if ordinal < start || ordinal >= end {
			return raw, false
		}
		if parent < 0 && depth == 1 {
			ordinal = idx.nodes[ordinal].top
		} else {
			for idx.nodes[ordinal].depth > level {
				ordinal = idx.nodes[ordinal].parent
			}
		}
		return idx.nodes[ordinal].node.ID, true
	}
	return idx.groupEdges(start, end, limit, endpoint)
}

func (idx *Index) groupEdges(start, end, limit int, endpoint func(int, string) (string, bool)) ([]indexProjectedEdge, bool) {
	groups := make(map[[4]string]int)
	var result []indexProjectedEdge
	capped := false
	idx.visitEdges(start, end, func(number int) bool {
		edge := idx.tree.Edges[number]
		from, fromInside := endpoint(idx.edges[number].from, edge.From)
		to, toInside := endpoint(idx.edges[number].to, edge.To)
		if fromInside && toInside && from == to {
			return true
		}
		key := [4]string{from, to, queryEdgeLayer(edge), queryEdgeDirection(edge)}
		if entry, ok := groups[key]; ok {
			result[entry].count++
			result[entry].rolledUp = true
			return true
		}
		if len(result) == limit {
			capped = true
			return true
		}
		groups[key] = len(result)
		result = append(result, indexProjectedEdge{
			edge: number, key: key, count: 1, rolledUp: from != edge.From || to != edge.To,
		})
		return true
	})
	return result, capped
}

type OverviewNode struct {
	NodeRef
	ParentID   string          `json:"parent_id,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	OwnedFiles int             `json:"owned_files"`
	Probes     []OverviewProbe `json:"probes,omitempty"`
}

type OverviewProbe struct {
	NodeRef
	ProbeSpec
}

type OverviewEdge struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Layer     string `json:"layer"`
	Direction string `json:"direction"`
	Count     int    `json:"count"`
}

type Overview struct {
	Nodes      []OverviewNode `json:"nodes"`
	Edges      []OverviewEdge `json:"edges"`
	ProbeCount int            `json:"probe_count"`
}

func isArchitectureNode(node *Node) bool {
	switch node.Kind {
	case "file", "symbol", "block", "code":
		return false
	}
	return true
}

func (idx *Index) architectureEdges(limit int) ([]indexProjectedEdge, bool) {
	return idx.groupEdges(0, len(idx.nodes), limit, func(pos int, raw string) (string, bool) {
		for ; pos >= 0; pos = idx.nodes[pos].parent {
			entry := idx.nodes[pos]
			if entry.depth <= 2 && isArchitectureNode(entry.node) {
				return entry.node.ID, true
			}
		}
		return raw, false
	})
}

func (idx *Index) Overview(files []string, probes ProbeDocument) Overview {
	out := Overview{Nodes: []OverviewNode{}, Edges: []OverviewEdge{}}
	visible := make(map[int]int)
	for _, level := range idx.visibleLevels(-1, 2) {
		for _, pos := range level {
			entry := idx.nodes[pos]
			if !isArchitectureNode(entry.node) {
				continue
			}
			item := OverviewNode{NodeRef: NodeRef{entry.node.ID, entry.node.Name, entry.node.Kind}, Summary: entry.node.Summary}
			if _, parentVisible := visible[entry.parent]; parentVisible {
				item.ParentID = idx.nodes[entry.parent].node.ID
			}
			visible[pos] = len(out.Nodes)
			out.Nodes = append(out.Nodes, item)
		}
	}
	for _, file := range files {
		owners := make(map[int]bool)
		idx.visitPath(file, func(binding PathBinding, _ int) {
			for pos := idx.position(binding.NodeID); pos >= 0; pos = idx.nodes[pos].parent {
				if row, ok := visible[pos]; ok && !owners[row] {
					out.Nodes[row].OwnedFiles++
					owners[row] = true
				}
			}
		})
	}
	for pos, entry := range idx.nodes {
		if probe := probes.Nodes[entry.node.ID]; probe.Valid() {
			item := OverviewProbe{NodeRef{entry.node.ID, entry.node.Name, entry.node.Kind}, *probe}
			counted := false
			for ancestor := pos; ancestor >= 0; ancestor = idx.nodes[ancestor].parent {
				if row, ok := visible[ancestor]; ok {
					out.Nodes[row].Probes = append(out.Nodes[row].Probes, item)
					counted = true
				}
			}
			if counted {
				out.ProbeCount++
			}
		}
	}
	edges, _ := idx.architectureEdges(len(idx.edges))
	for _, edge := range edges {
		_, hasSource := visible[idx.position(edge.key[0])]
		_, hasTarget := visible[idx.position(edge.key[1])]
		if hasSource && hasTarget {
			out.Edges = append(out.Edges, OverviewEdge{edge.key[0], edge.key[1], edge.key[2], edge.key[3], edge.count})
		}
	}
	return out
}
