package topology

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	MaxQueryBytes    = 32 << 10
	maxQueryLimit    = 50
	queryPayloadSize = MaxQueryBytes - 1024
	queryEdgeBytes   = 7 << 10
	queryAnchorBytes = 5 << 10
)

type QueryOptions struct {
	Workdir string `json:"workdir,omitempty"`
	TaskID  string `json:"task_id,omitempty"`
	Mode    string `json:"mode,omitempty"`
	NodeID  string `json:"node_id,omitempty"`
	Depth   int    `json:"depth,omitempty"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Symbol  string `json:"symbol,omitempty"`
	Query   string `json:"query,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	Offset  int    `json:"offset,omitempty"`
}

func (opts QueryOptions) Normalized() (QueryOptions, error) {
	opts.Mode = strings.ToLower(strings.TrimSpace(opts.Mode))
	opts.Symbol = strings.TrimSpace(opts.Symbol)
	opts.Query = strings.TrimSpace(opts.Query)
	if opts.Mode == "" {
		opts.Mode = "shallow"
	}
	if opts.Depth == 0 {
		opts.Depth = 1
	}
	if opts.Limit == 0 {
		opts.Limit = 20
	}
	if opts.Depth < 1 || opts.Depth > 3 {
		return QueryOptions{}, errors.New("depth must be between 1 and 3")
	}
	if opts.Limit < 1 || opts.Limit > maxQueryLimit {
		return QueryOptions{}, errors.New("limit must be between 1 and 50")
	}
	if opts.Offset < 0 || opts.Line < 0 {
		return QueryOptions{}, errors.New("offset and line must be non-negative")
	}
	if opts.NodeID != "" && blank(opts.NodeID) {
		return QueryOptions{}, errors.New("node_id must not be blank")
	}
	selectors := 0
	for _, value := range []string{opts.Path, opts.Symbol, opts.Query} {
		if value != "" {
			selectors++
		}
	}
	switch opts.Mode {
	case "shallow", "node":
		if opts.Mode == "node" && opts.NodeID == "" {
			return QueryOptions{}, errors.New("node mode requires node_id")
		}
	case "lookup", "coverage":
		if opts.NodeID != "" || opts.Depth != 1 {
			return QueryOptions{}, errors.New("node_id and depth are only supported for structural queries")
		}
	default:
		return QueryOptions{}, errors.New("mode must be shallow, node, lookup, or coverage")
	}
	if opts.Mode == "lookup" {
		if selectors != 1 || opts.Line > 0 && opts.Path == "" {
			return QueryOptions{}, errors.New("lookup requires exactly one of path, symbol, or query; line requires path")
		}
		if opts.Path != "" && !ValidateRelative(opts.Path) {
			return QueryOptions{}, errors.New("path must be a repository-relative slash-separated file path")
		}
		if len(opts.Query) > 512 {
			return QueryOptions{}, errors.New("query must be at most 512 bytes")
		}
	} else if selectors != 0 || opts.Line != 0 {
		return QueryOptions{}, errors.New("path, line, symbol, and query require lookup mode")
	}
	return opts, nil
}

type IndexStats struct {
	Layout         string `json:"layout"`
	RootFile       string `json:"root_file,omitempty"`
	ShardCount     int    `json:"shard_count"`
	Granularity    string `json:"granularity"`
	TotalNodes     int    `json:"total_nodes"`
	LeafNodes      int    `json:"leaf_nodes"`
	MaxDepth       int    `json:"max_depth"`
	EdgeCount      int    `json:"edge_count"`
	IndexedPaths   int    `json:"indexed_paths"`
	IndexedSymbols int    `json:"indexed_symbols"`
}

type NodeSummary struct {
	SourceFile  string   `json:"source_file,omitempty"`
	Shards      []string `json:"shards,omitempty"`
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind,omitempty"`
	Summary     string   `json:"summary,omitempty"`
	HasChildren bool     `json:"has_children"`
	ChildCount  int      `json:"child_count"`
	LeafCount   int      `json:"leaf_count"`
	AnchorCount int      `json:"anchor_count"`
	Occupied    bool     `json:"occupied"`
}

type QueryEdge struct {
	ID        string `json:"id"`
	From      string `json:"from"`
	To        string `json:"to"`
	Layer     string `json:"layer"`
	Direction string `json:"direction"`
	Label     string `json:"label,omitempty"`
	Response  string `json:"response,omitempty"`
	Count     int    `json:"count"`
	RolledUp  bool   `json:"rolled_up"`
}

type QueryNode struct {
	NodeSummary
	Constraints           []string    `json:"constraints,omitempty"`
	Anchors               []Anchor    `json:"code_anchors,omitempty"`
	Verify                *VerifySpec `json:"verify,omitempty"`
	Ancestors             []NodeRef   `json:"ancestors"`
	RelatedEdges          []QueryEdge `json:"related_edges"`
	RelatedEdgesTruncated bool        `json:"related_edges_truncated,omitempty"`
	Truncated             bool        `json:"truncated,omitempty"`
}

type LookupMatch struct {
	SourceFile   string      `json:"source_file,omitempty"`
	Node         NodeSummary `json:"node"`
	Ancestors    []NodeRef   `json:"ancestors"`
	Anchor       *Anchor     `json:"anchor,omitempty"`
	MatchKind    string      `json:"match_kind"`
	MatchedLines [2]int      `json:"matched_lines,omitzero"`
}

type QueryPage struct {
	Limit      int `json:"limit"`
	Offset     int `json:"offset"`
	Total      int `json:"total"`
	NextOffset int `json:"next_offset,omitempty"`
}

type QueryResult struct {
	Mode string `json:"mode"`
	*QueryPage
	Stats             *IndexStats   `json:"stats,omitempty"`
	Node              *QueryNode    `json:"node,omitempty"`
	Nodes             []NodeSummary `json:"nodes,omitzero"`
	Edges             []QueryEdge   `json:"edges,omitzero"`
	Matches           []LookupMatch `json:"matches,omitzero"`
	Truncated         bool          `json:"truncated,omitempty"`
	EdgesTruncated    bool          `json:"edges_truncated,omitempty"`
	SourceUnavailable bool          `json:"source_unavailable,omitempty"`
}

func (idx *Index) Query(opts QueryOptions, occupied func(string) bool, load func(string) (*Source, error)) (QueryResult, error) {
	opts, err := opts.Normalized()
	if err != nil {
		return QueryResult{}, err
	}
	result := QueryResult{Mode: opts.Mode, QueryPage: &QueryPage{Limit: opts.Limit, Offset: opts.Offset}}
	if opts.Mode == "lookup" {
		idx.queryMatches(&result, opts, occupied, load)
		return result, nil
	}
	if opts.Mode == "coverage" {
		return QueryResult{}, errors.New("coverage requires repository state; use the topology query manager")
	}
	parent := idx.position(opts.NodeID)
	if opts.NodeID != "" && parent < 0 {
		return QueryResult{}, fmt.Errorf("unknown node %q", clipQueryText(opts.NodeID, 256, nil))
	}
	budget := queryBudget(queryPayloadSize)
	if opts.Mode == "shallow" {
		stats := idx.stats
		result.Stats = &stats
		projection, capped := idx.rootProjection, idx.rootEdgesCapped
		if parent >= 0 || opts.Depth != 1 {
			projection, capped = idx.projectEdges(parent, opts.Depth, opts.Limit)
		}
		result.Edges = queryList(projection, opts.Limit, queryEdgeBytes, &result.EdgesTruncated, func(edge indexProjectedEdge, truncated *bool) QueryEdge {
			return idx.compactProjectedEdge(edge, opts.NodeID, truncated)
		})
		result.EdgesTruncated = result.EdgesTruncated || capped
		result.Truncated = result.EdgesTruncated
		budget.take(result.Edges)
	} else {
		result.Node = idx.queryNode(parent, opts.Limit, occupied)
		result.Truncated = result.Node.Truncated
		budget.take(result.Node)
	}
	levels := idx.visibleLevels(parent, opts.Depth)
	for _, level := range levels {
		result.Total += len(level)
	}
	result.Nodes = make([]NodeSummary, 0, min(opts.Limit, result.Total))
	offset := opts.Offset
page:
	for _, level := range levels {
		if offset >= len(level) {
			offset -= len(level)
			continue
		}
		for _, ordinal := range level[offset:] {
			if len(result.Nodes) == opts.Limit {
				break page
			}
			row := idx.summary(ordinal, occupied, &result.Truncated)
			if !budget.take(row) {
				break page
			}
			result.Nodes = append(result.Nodes, row)
		}
		offset = 0
	}
	result.finishPage(len(result.Nodes))
	return result, nil
}

func (result *QueryResult) finishPage(count int) {
	if result.Offset < result.Total && count < result.Total-result.Offset {
		result.NextOffset = result.Offset + count
		result.Truncated = true
	}
}

func (idx *Index) queryMatches(result *QueryResult, opts QueryOptions, occupied func(string) bool, load func(string) (*Source, error)) {
	hits, unavailable := idx.lookup(opts, load)
	result.Total, result.SourceUnavailable = len(hits), unavailable
	kind := "path"
	switch {
	case opts.Query != "":
		kind = "query"
	case opts.Symbol != "":
		kind = "symbol"
	case opts.Line > 0:
		kind = "line"
	}
	result.Matches = queryList(hits[min(opts.Offset, len(hits)):], opts.Limit, queryPayloadSize, &result.Truncated, func(hit indexHit, truncated *bool) LookupMatch {
		match := LookupMatch{
			Node: idx.summary(hit.ordinal, occupied, truncated), Ancestors: idx.compactAncestors(hit.ordinal, truncated),
			MatchKind: kind, MatchedLines: hit.span,
		}
		match.SourceFile = match.Node.SourceFile
		if hit.anchor != nil {
			anchor := compactQueryAnchor(hit.anchor, hit.symbol, hit.span, truncated)
			match.Anchor = &anchor
		}
		return match
	})
	result.finishPage(len(result.Matches))
}

func (idx *Index) queryNode(ordinal, limit int, occupied func(string) bool) *QueryNode {
	entry := idx.nodes[ordinal]
	node := entry.node
	detail := &QueryNode{}
	detail.NodeSummary = idx.summary(ordinal, occupied, &detail.Truncated)
	detail.Ancestors = idx.compactAncestors(ordinal, &detail.Truncated)
	detail.Constraints = queryList(node.Constraints, limit, 1<<10, &detail.Truncated, func(text string, truncated *bool) string {
		return clipQueryText(text, 256, truncated)
	})
	detail.Anchors = queryList(node.Anchors, limit, queryAnchorBytes, &detail.Truncated, func(anchor Anchor, truncated *bool) Anchor {
		return compactQueryAnchor(&anchor, "", [2]int{}, truncated)
	})
	detail.Verify = compactQueryVerify(node.Verify, limit, &detail.Truncated)
	detail.RelatedEdges = make([]QueryEdge, 0)
	budget := queryBudget(queryEdgeBytes)
	idx.visitEdges(ordinal, entry.end, func(number int) bool {
		if len(detail.RelatedEdges) < limit {
			edge := compactQueryEdge(idx.tree.Edges[number], number, &detail.RelatedEdgesTruncated)
			if budget.take(edge) {
				detail.RelatedEdges = append(detail.RelatedEdges, edge)
				return true
			}
		}
		detail.RelatedEdgesTruncated = true
		return false
	})
	detail.Truncated = detail.Truncated || detail.RelatedEdgesTruncated
	return detail
}

func (idx *Index) summary(ordinal int, occupied func(string) bool, truncated *bool) NodeSummary {
	entry := idx.nodes[ordinal]
	node := entry.node
	return NodeSummary{
		SourceFile: idx.tree.SourceFile(node.ID), Shards: idx.nodeShards(node.ID),
		ID: clipQueryText(node.ID, 256, truncated), Name: clipQueryText(node.Name, 128, truncated),
		Kind: clipQueryText(node.Kind, 64, truncated), Summary: clipQueryText(node.Summary, 512, truncated),
		HasChildren: len(node.Children) > 0, ChildCount: len(node.Children), LeafCount: entry.leaves,
		AnchorCount: entry.anchors, Occupied: occupied != nil && occupied(node.ID),
	}
}

func (idx *Index) compactAncestors(ordinal int, truncated *bool) []NodeRef {
	refs := make([]NodeRef, 0, idx.nodes[ordinal].depth-1)
	budget := queryBudget(4 << 10)
	for parent := idx.nodes[ordinal].parent; parent >= 0; parent = idx.nodes[parent].parent {
		node := idx.nodes[parent].node
		ref := NodeRef{
			ID: clipQueryText(node.ID, 256, truncated), Name: clipQueryText(node.Name, 128, truncated),
			Kind: clipQueryText(node.Kind, 64, truncated),
		}
		if !budget.take(ref) {
			*truncated = true
			break
		}
		refs = append(refs, ref)
	}
	slices.Reverse(refs)
	return refs
}

func compactQueryAnchor(anchor *Anchor, symbol string, span [2]int, truncated *bool) Anchor {
	out := Anchor{Path: clipQueryText(anchor.Path, 512, truncated), Note: clipQueryText(anchor.Note, 96, truncated)}
	budget := queryBudget(queryAnchorBytes - 96)
	budget.take(out)
	for _, interval := range anchor.Lines {
		if len(out.Lines) == 8 || !budget.take(interval) {
			*truncated = true
			break
		}
		out.Lines = append(out.Lines, interval)
	}
	if span[0] != 0 && symbol == "" && len(out.Lines) > 0 && !slices.Contains(out.Lines, span) {
		out.Lines[len(out.Lines)-1] = span
	}
	addSymbol := func(name string) bool {
		name = clipQueryText(name, 128, truncated)
		if len(out.Symbols) == 8 || !budget.take(name) {
			*truncated = true
			return false
		}
		out.Symbols = append(out.Symbols, name)
		return true
	}
	if symbol != "" {
		addSymbol(symbol)
	}
	for _, name := range anchor.Symbols {
		if (symbol == "" || name != symbol) && !addSymbol(name) {
			break
		}
	}
	return out
}

func compactQueryVerify(spec *VerifySpec, limit int, truncated *bool) *VerifySpec {
	if spec == nil {
		return nil
	}
	out := &VerifySpec{InheritRoot: cloneQueryPointer(spec.InheritRoot), Steps: []VerifyStep{}}
	budget := queryBudget(2 << 10)
	count := min(limit, MaxVerifySteps, len(spec.Steps))
	*truncated = *truncated || count < len(spec.Steps)
	for _, step := range spec.Steps[:count] {
		length := len(step.Name) + len(step.Command) + len(step.WorkdirRel)
		if len(step.Argv) > 64 {
			*truncated = true
			continue
		}
		for _, arg := range step.Argv {
			length += len(arg)
		}
		if length > int(budget) || !budget.take(step) {
			*truncated = true
			continue
		}
		step.Argv = slices.Clone(step.Argv)
		step.TimeoutSec, step.Required = cloneQueryPointer(step.TimeoutSec), cloneQueryPointer(step.Required)
		out.Steps = append(out.Steps, step)
	}
	return out
}

func cloneQueryPointer[Value any](pointer *Value) *Value {
	if pointer == nil {
		return nil
	}
	value := *pointer
	return &value
}

func compactQueryEdge(raw Edge, number int, truncated *bool) QueryEdge {
	from, to := clipQueryText(raw.From, 256, truncated), clipQueryText(raw.To, 256, truncated)
	layer, direction := clipQueryText(queryEdgeLayer(raw), 64, truncated), clipQueryText(queryEdgeDirection(raw), 64, truncated)
	id := raw.ID
	if id == "" {
		id = fmt.Sprintf("%s->%s@%s#%d", from, to, layer, number)
	}
	return QueryEdge{
		ID: clipQueryText(id, 192, truncated), From: from, To: to, Layer: layer, Direction: direction, Count: 1,
		Label: clipQueryText(raw.Label, 128, truncated), Response: clipQueryText(raw.Response, 128, truncated),
	}
}

func (idx *Index) compactProjectedEdge(projected indexProjectedEdge, parentID string, truncated *bool) QueryEdge {
	if !projected.rolledUp {
		return compactQueryEdge(idx.tree.Edges[projected.edge], projected.edge, truncated)
	}
	key := projected.key
	from, to := clipQueryText(key[0], 256, truncated), clipQueryText(key[1], 256, truncated)
	layer, direction := clipQueryText(key[2], 64, truncated), clipQueryText(key[3], 64, truncated)
	id, _ := json.Marshal([5]string{clipQueryText(parentID, 256, truncated), from, to, layer, direction})
	return QueryEdge{
		ID: clipQueryText("rollup:"+string(id), 192, truncated), From: from, To: to, Layer: layer, Direction: direction,
		Count: projected.count, RolledUp: true,
	}
}

type queryBudget int

func (budget *queryBudget) take(value any) bool {
	data, err := json.Marshal(value)
	if err != nil || len(data)+1 > int(*budget) {
		return false
	}
	*budget -= queryBudget(len(data) + 1)
	return true
}

func queryList[Input, Output any](items []Input, limit, size int, truncated *bool, pack func(Input, *bool) Output) []Output {
	maxItems := min(limit, len(items))
	out := make([]Output, 0, maxItems)
	budget := queryBudget(size)
	for _, item := range items[:maxItems] {
		value := pack(item, truncated)
		if !budget.take(value) {
			break
		}
		out = append(out, value)
	}
	*truncated = *truncated || len(out) < len(items)
	return out
}

func clipQueryText(text string, limit int, truncated *bool) string {
	if len(text) <= limit {
		return text
	}
	if truncated != nil {
		*truncated = true
	}
	end := limit - len("...")
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "..."
}
