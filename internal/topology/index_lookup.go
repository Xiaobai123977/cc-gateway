package topology

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

const smallSourceLineLimit = 80

type indexHit struct {
	ordinal int
	anchor  *Anchor
	symbol  string
	span    [2]int
	score   int
}

func (idx *Index) leaf(ordinal int) bool { return len(idx.nodes[ordinal].node.Children) == 0 }

func (idx *Index) lookup(opts QueryOptions, load func(string) (*Source, error)) ([]indexHit, bool) {
	var hits []indexHit
	sourceUnavailable := false
	switch {
	case opts.Query != "":
		hits = idx.search(opts.Query)
	case opts.Symbol != "":
		best := make(map[int]indexHit)
		key := strings.ToLower(opts.Symbol)
		for _, binding := range idx.BySymbol[key] {
			score := 1
			if strings.EqualFold(strings.TrimSpace(binding.Symbol), opts.Symbol) {
				score = 2
			}
			ordinal := idx.position(binding.NodeID)
			keepIndexHit(best, indexHit{ordinal: ordinal, anchor: binding.Anchor, symbol: binding.Symbol, score: score})
		}
		for _, hit := range best {
			hits = append(hits, hit)
		}
	default:
		hits, sourceUnavailable = idx.lookupPath(opts.Path, opts.Line, load)
	}
	slices.SortFunc(hits, func(left, right indexHit) int {
		if opts.Query == "" && idx.leaf(left.ordinal) != idx.leaf(right.ordinal) {
			if idx.leaf(left.ordinal) {
				return -1
			}
			return 1
		}
		if ranked := cmp.Compare(right.score, left.score); ranked != 0 {
			return ranked
		}
		return strings.Compare(idx.nodes[left.ordinal].node.ID, idx.nodes[right.ordinal].node.ID)
	})
	return hits, sourceUnavailable
}

func keepIndexHit(best map[int]indexHit, hit indexHit) {
	if existing, found := best[hit.ordinal]; !found || hit.score > existing.score {
		best[hit.ordinal] = hit
	}
}

func (idx *Index) search(query string) []indexHit {
	terms := strings.Fields(strings.ToLower(query))
	slices.Sort(terms)
	terms = slices.Compact(terms)
	var hits []indexHit
	for ordinal, entry := range idx.nodes {
		score, anchorScore := 0, 0
		var anchor *Anchor
		var symbol string
		for _, term := range terms {
			var best indexField
			for _, field := range entry.fields {
				weight := field.weight
				if field.text == term {
					weight *= 2
				} else if !strings.Contains(field.text, term) {
					continue
				}
				if field.anchor != nil && weight > anchorScore {
					anchor, anchorScore, symbol = field.anchor, weight, field.symbol
				}
				if weight > best.weight {
					best = field
					best.weight = weight
				}
			}
			if best.weight == 0 {
				score = 0
				break
			}
			score += best.weight
		}
		if score > 0 {
			hits = append(hits, indexHit{ordinal: ordinal, anchor: anchor, symbol: symbol, score: score})
		}
	}
	return hits
}

func (idx *Index) lookupPath(path string, line int, load func(string) (*Source, error)) ([]indexHit, bool) {
	best := make(map[int]indexHit)
	var source *Source
	var sourceRequested bool
	lastLine := math.MaxInt
	leafMode, sourcePath := idx.tree.IsLeafGranularity(), IsSourcePath(path)
	var shortFile bool
	var counted bool
	var symbols map[string][2]int
	idx.visitPath(path, func(binding PathBinding, specificity int) {
		ordinal := idx.position(binding.NodeID)
		hit := indexHit{ordinal: ordinal, anchor: binding.Anchor, score: specificity}
		if line == 0 {
			keepIndexHit(best, hit)
			return
		}
		if load != nil && !sourceRequested {
			sourceRequested = true
			if parsed, err := load(path); err == nil && parsed != nil {
				source, lastLine = parsed, len(parsed.Lines)
			}
		}
		if sourceRequested && source == nil || line > lastLine {
			return
		}
		if span := indexSpan(binding.Lines, line, lastLine); span[0] != 0 {
			hit.span, hit.score = span, hit.score+30
			keepIndexHit(best, hit)
			return
		}
		if len(binding.Symbols) != 0 && sourcePath && source != nil {
			if symbols == nil {
				symbols = make(map[string][2]int)
			}
			for _, symbol := range binding.Symbols {
				span, seen := symbols[symbol]
				if !seen {
					span = indexSpan(source.SymbolSpans(symbol), line, lastLine)
					symbols[symbol] = span
				}
				if span[0] != 0 {
					hit.span, hit.symbol, hit.score = span, symbol, hit.score+20
					keepIndexHit(best, hit)
					return
				}
			}
		}
		if len(binding.Lines) != 0 || len(binding.Symbols) != 0 {
			return
		}
		if leafMode {
			if !idx.leaf(ordinal) || !sourcePath || source == nil {
				return
			}
			if !counted {
				counted = true
				lines := 0
				for _, substantive := range source.Substantive {
					if substantive {
						lines++
						if lines > smallSourceLineLimit {
							break
						}
					}
				}
				shortFile = lines <= smallSourceLineLimit
			}
			if !shortFile {
				return
			}
			hit.span = [2]int{1, len(source.Lines)}
		}
		keepIndexHit(best, hit)
	})
	var hits []indexHit
	bestDepth, bestLeaf := 0, false
	for _, hit := range best {
		if line > 0 {
			leaf, depth := idx.leaf(hit.ordinal), idx.nodes[hit.ordinal].depth
			if bestLeaf && !leaf || leaf == bestLeaf && depth < bestDepth {
				continue
			}
			if leaf != bestLeaf || depth > bestDepth {
				hits = hits[:0]
				bestLeaf, bestDepth = leaf, depth
			}
		}
		hits = append(hits, hit)
	}
	return hits, sourceRequested && source == nil
}

func indexSpan(spans [][2]int, line, lastLine int) [2]int {
	for _, span := range spans {
		if span[0] > 0 && span[0] <= line && line <= span[1] && span[1] <= lastLine {
			return span
		}
	}
	return [2]int{}
}
