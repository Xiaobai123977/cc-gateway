package topology

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

type indexHit struct {
	ordinal int
	anchor  *Anchor
	symbol  string
	span    [2]int
	path    string
	score   int
}

func bigramKey(a, b rune) uint64 {
	return uint64(uint32(a))<<32 | uint64(uint32(b))
}

func (idx *Index) indexFieldText(ordinal int32, text string) {
	var prev rune
	hasPrev := false
	for _, r := range text {
		list := idx.unigrams[r]
		if len(list) == 0 || list[len(list)-1] != ordinal {
			idx.unigrams[r] = append(list, ordinal)
		}
		if hasPrev {
			key := bigramKey(prev, r)
			blist := idx.bigrams[key]
			if len(blist) == 0 || blist[len(blist)-1] != ordinal {
				idx.bigrams[key] = append(blist, ordinal)
			}
		}
		prev, hasPrev = r, true
	}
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
	if len(terms) == 0 || len(idx.nodes) == 0 {
		return nil
	}
	slices.Sort(terms)
	terms = slices.Compact(terms)
	candidates, useCandidates := idx.searchCandidates(terms)
	if useCandidates {
		var hits []indexHit
		for _, ord := range candidates {
			if hit, ok := idx.scoreNode(int(ord), terms); ok {
				hits = append(hits, hit)
			}
		}
		return hits
	}
	var hits []indexHit
	for ordinal := range idx.nodes {
		if hit, ok := idx.scoreNode(ordinal, terms); ok {
			hits = append(hits, hit)
		}
	}
	return hits
}

func (idx *Index) searchCandidates(terms []string) ([]int32, bool) {
	var lists [][]int32
	var seenUnigrams []rune
	var seenBigrams []uint64
	totalNodes := len(idx.nodes)
	for _, term := range terms {
		if !utf8.ValidString(term) {
			return nil, false
		}
		var prev rune
		count := 0
		for _, r := range term {
			if count > 0 {
				key := bigramKey(prev, r)
				if !slices.Contains(seenBigrams, key) {
					seenBigrams = append(seenBigrams, key)
					postings := idx.bigrams[key]
					if len(postings) == 0 {
						return nil, true
					}
					if len(postings) < totalNodes {
						lists = append(lists, postings)
					}
				}
			}
			prev = r
			count++
		}
		if count == 1 && !slices.Contains(seenUnigrams, prev) {
			seenUnigrams = append(seenUnigrams, prev)
			postings := idx.unigrams[prev]
			if len(postings) == 0 {
				return nil, true
			}
			if len(postings) < totalNodes {
				lists = append(lists, postings)
			}
		}
	}
	if len(lists) == 0 {
		return nil, false
	}
	slices.SortFunc(lists, func(a, b []int32) int {
		return cmp.Compare(len(a), len(b))
	})
	if len(lists) == 1 {
		return lists[0], true
	}
	candidates := slices.Clone(lists[0])
	for _, next := range lists[1:] {
		candidates = intersectPostings(candidates, next)
		if len(candidates) == 0 {
			return nil, true
		}
	}
	return candidates, true
}

func intersectPostings(dst, other []int32) []int32 {
	out := dst[:0]
	if len(other) > len(dst)*8 {
		pos := 0
		for _, target := range dst {
			if pos >= len(other) {
				break
			}
			if other[pos] > target {
				continue
			}
			if other[pos] == target {
				out = append(out, target)
				pos++
				continue
			}
			// Galloping (exponential) search forward from pos.
			step := 1
			hi := pos + step
			for hi < len(other) && other[hi] < target {
				pos = hi
				step <<= 1
				hi = pos + step
			}
			if hi > len(other) {
				hi = len(other)
			}
			rel := sort.Search(hi-pos, func(i int) bool { return other[pos+i] >= target })
			pos += rel
			if pos < len(other) && other[pos] == target {
				out = append(out, target)
				pos++
			}
		}
		return out
	}
	i, j := 0, 0
	for i < len(dst) && j < len(other) {
		a, b := dst[i], other[j]
		switch {
		case a == b:
			out = append(out, a)
			i++
			j++
		case a < b:
			i++
		default:
			j++
		}
	}
	return out
}

func (idx *Index) scoreNode(ordinal int, terms []string) (indexHit, bool) {
	entry := &idx.nodes[ordinal]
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
			return indexHit{}, false
		}
		score += best.weight
	}
	if score == 0 {
		return indexHit{}, false
	}
	return indexHit{ordinal: ordinal, anchor: anchor, symbol: symbol, score: score}, true
}

func (idx *Index) lookupPath(path string, line int, load func(string) (*Source, error)) ([]indexHit, bool) {
	best := make(map[int]indexHit)

	var source *Source
	var sourceRequested bool
	idx.visitPath(path, func(binding PathBinding, specificity int) {
		ordinal := idx.position(binding.NodeID)
		hit := indexHit{ordinal: ordinal, anchor: binding.Anchor, score: specificity, path: path}
		if line == 0 {
			keepIndexHit(best, hit)
			return
		}
		if load != nil && !sourceRequested {
			sourceRequested = true
			source, _ = load(path)
		}
		if source == nil || line > source.LineCount {
			return
		}
		for _, symbol := range binding.Symbols {
			for _, span := range source.SymbolSpans(symbol) {
				if span[0] <= line && line <= span[1] && (hit.span[0] == 0 || span[1]-span[0] < hit.span[1]-hit.span[0]) {
					hit.span, hit.symbol = span, symbol
				}
			}
		}
		if len(binding.Symbols) == 0 {
			hit.span = [2]int{1, source.LineCount}
		} else if hit.span[0] == 0 {
			return
		} else {
			hit.score += 30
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
