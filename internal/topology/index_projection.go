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

// projectEdges uses ProjectLevel's endpoint grouping, without constructing underlying edges
// or walking unconnected nodes. Only groups that can be returned are retained.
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
