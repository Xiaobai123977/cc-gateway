package topology

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"cc-gateway/internal/textutil"
)

const (
	defaultRootProjectionLimit = 200
)

type QueryOptions struct {
	Workdir string   `json:"workdir,omitempty"`
	TaskID  string   `json:"task_id,omitempty"`
	Mode    string   `json:"mode,omitempty"`
	NodeID  string   `json:"node_id,omitempty"`
	NodeIDs []string `json:"node_ids,omitempty"`
	Depth   int      `json:"depth,omitempty"`
	Path    string   `json:"path,omitempty"`
	Line    int      `json:"line,omitempty"`
	Symbol  string   `json:"symbol,omitempty"`
	Query   string   `json:"query,omitempty"`
	Kind    string   `json:"kind,omitempty"`
	Limit   int      `json:"limit,omitempty"`
	Offset  int      `json:"offset,omitempty"`
}

func (opts QueryOptions) Normalized() (QueryOptions, error) {
	opts.Mode = strings.ToLower(strings.TrimSpace(opts.Mode))
	opts.Symbol = strings.TrimSpace(opts.Symbol)
	opts.Query = strings.TrimSpace(opts.Query)
	opts.Kind = strings.ToLower(strings.TrimSpace(opts.Kind))
	if opts.Mode == "" {
		opts.Mode = "shallow"
	}
	if opts.Limit == 0 {
		opts.Limit = 20
	}
	if opts.Limit < 1 {
		return QueryOptions{}, errors.New("limit must be at least 1")
	}
	if opts.Offset < 0 || opts.Line < 0 {
		return QueryOptions{}, errors.New("offset and line must be non-negative")
	}
	switch opts.Mode {
	case "shallow":
		if opts.NodeID != "" && blank(opts.NodeID) {
			return QueryOptions{}, errors.New("node_id must not be blank")
		}
		opts.NodeID = strings.TrimSpace(opts.NodeID)
		if opts.Depth == 0 {
			opts.Depth = 1
			if opts.NodeID == "" {
				opts.Depth = 2
			}
		}
		if opts.Depth < 1 || opts.Depth > 3 {
			return QueryOptions{}, errors.New("depth must be between 1 and 3")
		}
		opts.NodeIDs, opts.Path, opts.Line, opts.Symbol, opts.Query, opts.Kind = nil, "", 0, "", "", ""
	case "node":
		if opts.NodeID != "" && blank(opts.NodeID) {
			return QueryOptions{}, errors.New("node_id must not be blank")
		}
		opts.NodeID = strings.TrimSpace(opts.NodeID)
		if opts.Depth == 0 {
			opts.Depth = 1
		}
		if opts.Depth < 1 || opts.Depth > 3 {
			return QueryOptions{}, errors.New("depth must be between 1 and 3")
		}
		if len(opts.NodeIDs) > 0 {
			var ids []string
			if opts.NodeID != "" {
				ids = append(ids, opts.NodeID)
			}
			for _, id := range opts.NodeIDs {
				if blank(id) {
					return QueryOptions{}, errors.New("node_ids entries must not be blank")
				}
				id = strings.TrimSpace(id)
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
			opts.NodeID, opts.NodeIDs = ids[0], nil
			if len(ids) > 1 {
				opts.NodeIDs = ids
			}
		}
		if opts.NodeID == "" {
			return QueryOptions{}, errors.New("node mode requires node_id or node_ids")
		}
		opts.Path, opts.Line, opts.Symbol, opts.Query, opts.Kind = "", 0, "", "", ""
	case "schema":
		opts.NodeID, opts.NodeIDs, opts.Depth, opts.Path, opts.Line, opts.Symbol, opts.Query, opts.Kind, opts.Offset =
			"", nil, 1, "", 0, "", "", "", 0
	case "lookup":
		selectors := 0
		for _, value := range []string{opts.Path, opts.Symbol, opts.Query} {
			if value != "" {
				selectors++
			}
		}
		if selectors != 1 || opts.Line > 0 && opts.Path == "" {
			return QueryOptions{}, errors.New("lookup requires exactly one of path, symbol, or query; line requires path")
		}
		if opts.Path != "" && !ValidateRelative(opts.Path) {
			return QueryOptions{}, errors.New("path must be a repository-relative slash-separated file path")
		}
		if len(opts.Query) > 512 {
			return QueryOptions{}, errors.New("query must be at most 512 bytes")
		}
		opts.NodeID, opts.NodeIDs, opts.Depth, opts.Kind = "", nil, 1, ""
	case "coverage":
		opts.NodeID, opts.NodeIDs, opts.Depth, opts.Path, opts.Line, opts.Symbol, opts.Query, opts.Kind = "", nil, 1, "", 0, "", "", ""
	case "deps":
		if opts.NodeID != "" && blank(opts.NodeID) {
			return QueryOptions{}, errors.New("node_id must not be blank")
		}
		opts.NodeID = strings.TrimSpace(opts.NodeID)
		if opts.Kind != "" && !dependencyKinds[opts.Kind] {
			return QueryOptions{}, errors.New("kind must be runtime, native_lib, library, cli, service, or env")
		}
		if len(opts.Query) > 512 {
			return QueryOptions{}, errors.New("query must be at most 512 bytes")
		}
		opts.NodeIDs, opts.Depth, opts.Path, opts.Line, opts.Symbol = nil, 1, "", 0, ""
	default:
		return QueryOptions{}, errors.New("mode must be shallow, node, lookup, coverage, deps, or schema")
	}
	return opts, nil
}

type IndexStats struct {
	Layout          string `json:"layout"`
	RootFile        string `json:"root_file,omitempty"`
	ShardCount      int    `json:"shard_count"`
	TotalNodes      int    `json:"total_nodes"`
	LeafNodes       int    `json:"leaf_nodes"`
	MaxDepth        int    `json:"max_depth"`
	EdgeCount       int    `json:"edge_count"`
	IndexedPaths    int    `json:"indexed_paths"`
	IndexedSymbols  int    `json:"indexed_symbols"`
	DepsFile        string `json:"deps_file,omitempty"`
	DependencyCount int    `json:"dependency_count"`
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
	Constraints           []string         `json:"constraints,omitempty"`
	Anchors               []QueryAnchor    `json:"code_anchors,omitempty"`
	Probe                 *ProbeSpec       `json:"probe,omitempty"`
	Ancestors             []NodeRef        `json:"ancestors"`
	RelatedEdges          []QueryEdge      `json:"related_edges"`
	RelatedEdgesTruncated bool             `json:"related_edges_truncated,omitempty"`
	Dependencies          []NodeDependency `json:"dependencies,omitempty"`
	DependenciesTruncated bool             `json:"dependencies_truncated,omitempty"`
	Truncated             bool             `json:"truncated,omitempty"`
}

type NodeDependency struct {
	Dependency
	Inherited bool `json:"inherited,omitempty"`
}

// DependencyView adds resolved consumer modules and the declaration source to
// one dependency.
type DependencyView struct {
	Dependency
	ConsumerNodes []NodeRef `json:"consumer_nodes,omitempty"`
	SourceFile    string    `json:"source_file,omitempty"`
}

type LookupMatch struct {
	SourceFile   string       `json:"source_file,omitempty"`
	Node         NodeSummary  `json:"node"`
	Ancestors    []NodeRef    `json:"ancestors"`
	Anchor       *QueryAnchor `json:"anchor,omitempty"`
	MatchKind    string       `json:"match_kind"`
	MatchedLines [2]int       `json:"matched_lines,omitzero"`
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
	Stats             *IndexStats      `json:"stats,omitempty"`
	Node              *QueryNode       `json:"node,omitempty"`
	NodeDetails       []QueryNode      `json:"node_details,omitempty"`
	Schema            json.RawMessage  `json:"schema,omitempty"`
	Nodes             []NodeSummary    `json:"nodes,omitzero"`
	Edges             []QueryEdge      `json:"edges,omitzero"`
	Matches           []LookupMatch    `json:"matches,omitzero"`
	Dependencies      []DependencyView `json:"dependencies,omitzero"`
	DepsByKind        map[string]int   `json:"deps_by_kind,omitempty"`
	Truncated         bool             `json:"truncated,omitempty"`
	EdgesTruncated    bool             `json:"edges_truncated,omitempty"`
	SourceUnavailable bool             `json:"source_unavailable,omitempty"`
	Hints             []string         `json:"hints,omitempty"`
}

// Query executes a normalized topology query against the index.
func (idx *Index) Query(opts QueryOptions, occupied func(string) bool, load func(string) (*Source, error), probes ProbeDocument) (QueryResult, error) {
	if opts.Mode == "schema" {
		return QuerySchema(), nil
	}
	if opts.Mode == "coverage" {
		return QueryResult{}, errors.New("coverage requires repository state; use the topology query manager")
	}
	if load != nil && (opts.Mode == "node" || opts.Mode == "lookup") {
		type sourceResult struct {
			source *Source
			err    error
		}
		sources := make(map[string]sourceResult)
		readSource := load
		load = func(name string) (*Source, error) {
			item, cached := sources[name]
			if !cached {
				item.source, item.err = readSource(name)
				sources[name] = item
			}
			return item.source, item.err
		}
	}
	result := QueryResult{Mode: opts.Mode, QueryPage: &QueryPage{Limit: opts.Limit, Offset: opts.Offset}}
	if opts.Mode == "lookup" {
		idx.queryMatches(&result, opts, occupied, load)
		idx.addQueryHints(&result, opts)
		return result, nil
	}
	parent := idx.position(opts.NodeID)
	if opts.NodeID != "" && parent < 0 {
		return QueryResult{}, fmt.Errorf("unknown node %q", textutil.Clip(opts.NodeID, 256))
	}
	if opts.Mode == "deps" {
		idx.queryDependencies(&result, opts)
		idx.addQueryHints(&result, opts)
		return result, nil
	}
	if len(opts.NodeIDs) > 1 {
		ordinals := make([]int, 0, len(opts.NodeIDs))
		for _, id := range opts.NodeIDs {
			ordinal := idx.position(id)
			if ordinal < 0 {
				return QueryResult{}, fmt.Errorf("unknown node %q", textutil.Clip(id, 256))
			}
			ordinals = append(ordinals, ordinal)
		}
		first := min(opts.Offset, len(ordinals))
		last := first + min(opts.Limit, len(ordinals)-first)
		result.Total = len(ordinals)
		for _, ordinal := range ordinals[first:last] {
			detail := idx.queryNode(ordinal, opts.Limit, occupied, load, probes)
			result.NodeDetails = append(result.NodeDetails, *detail)
			result.Truncated = result.Truncated || detail.Truncated
		}
		result.finishPage(len(result.NodeDetails))
		idx.addQueryHints(&result, opts)
		return result, nil
	}
	architecture := opts.Mode == "shallow" && parent < 0 && opts.Depth == 2
	if opts.Mode == "shallow" {
		stats := idx.stats
		result.Stats = &stats
		projection, capped := idx.rootProjection, idx.rootEdgesCapped
		if architecture {
			projection, capped = idx.architectureEdges(opts.Limit)
		} else if parent >= 0 || opts.Depth != 1 || (idx.rootEdgesCapped && opts.Limit > len(idx.rootProjection)) {
			projection, capped = idx.projectEdges(parent, opts.Depth, opts.Limit)
		}
		count := min(opts.Limit, len(projection))
		result.Edges = make([]QueryEdge, 0, count)
		for _, edge := range projection[:count] {
			result.Edges = append(result.Edges, idx.compactProjectedEdge(edge))
		}
		result.EdgesTruncated = capped || count < len(projection)
		result.Truncated = result.EdgesTruncated
	} else {
		result.Node = idx.queryNode(parent, opts.Limit, occupied, load, probes)
		result.Truncated = result.Node.Truncated
	}
	levels := idx.visibleLevels(parent, opts.Depth)
	if architecture {
		for i, level := range levels {
			levels[i] = slices.DeleteFunc(slices.Clone(level), func(pos int) bool {
				return !isArchitectureNode(idx.nodes[pos].node)
			})
		}
	}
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
			result.Nodes = append(result.Nodes, idx.summary(ordinal, occupied))
		}
		offset = 0
	}
	result.finishPage(len(result.Nodes))
	idx.addQueryHints(&result, opts)
	return result, nil
}

func (idx *Index) addQueryHints(result *QueryResult, opts QueryOptions) {
	switch opts.Mode {
	case "shallow":
		if idx.stats.EdgeCount > 0 || idx.stats.DependencyCount > 0 {
			result.Hints = append(result.Hints, fmt.Sprintf("Use --mode node --node-id <id> for anchors, %d edges, and probe notes; --mode deps for %d external deps; --mode lookup --query <term> to search.", idx.stats.EdgeCount, idx.stats.DependencyCount))
		}
		if result.NextOffset > 0 {
			result.Hints = append(result.Hints, fmt.Sprintf("More nodes available: pass --offset %d.", result.NextOffset))
		}
	case "node":
		if len(result.Nodes) > 0 {
			result.Hints = append(result.Hints, "Child/descendant nodes are listed in top-level nodes[] (not node.children).")
		}
		if result.Truncated {
			result.Hints = append(result.Hints, "Some arrays were paged by limit; pass a larger --limit to read complete entries without truncation.")
		}
	case "lookup":
		if result.Total == 0 {
			result.Hints = append(result.Hints, "No match in anchors/symbols; try --mode shallow or --mode coverage.")
		} else if result.NextOffset > 0 {
			result.Hints = append(result.Hints, fmt.Sprintf("More matches available: pass --offset %d.", result.NextOffset))
		}
	case "deps":
		if result.NextOffset > 0 {
			result.Hints = append(result.Hints, fmt.Sprintf("More dependencies available: pass --offset %d.", result.NextOffset))
		}
	}
}

func (idx *Index) queryDependencies(result *QueryResult, opts QueryOptions) {
	candidates := idx.SubtreeDeps(opts.NodeID)
	keyword := strings.ToLower(opts.Query)
	counts := make(map[string]int)
	filtered := make([]Dependency, 0, len(candidates))
	for _, dep := range candidates {
		if keyword != "" && !dependencyMatches(dep, keyword) {
			continue
		}
		counts[dep.Kind]++
		if opts.Kind != "" && dep.Kind != opts.Kind {
			continue
		}
		filtered = append(filtered, dep)
	}
	result.DepsByKind = counts
	result.Total = len(filtered)
	source := idx.depsSource()
	start := min(opts.Offset, len(filtered))
	end := start + min(opts.Limit, len(filtered)-start)
	result.Dependencies = make([]DependencyView, 0, end-start)
	for _, dep := range filtered[start:end] {
		result.Dependencies = append(result.Dependencies, idx.compactDependencyView(dep, source))
	}
	result.finishPage(len(result.Dependencies))
}

func dependencyMatches(dep Dependency, keyword string) bool {
	for _, field := range []string{dep.ID, dep.Name, dep.Version, dep.Manifest, dep.Note} {
		if strings.Contains(strings.ToLower(field), keyword) {
			return true
		}
	}
	for _, platform := range dep.Platforms {
		if strings.Contains(strings.ToLower(platform), keyword) {
			return true
		}
	}
	return false
}

func (idx *Index) compactDependencyView(dep Dependency, source string) DependencyView {
	view := DependencyView{Dependency: compactDependency(dep), SourceFile: source}
	seen := make(map[string]bool, len(dep.Consumers))
	for _, consumer := range dep.Consumers {
		if seen[consumer] {
			continue
		}
		seen[consumer] = true
		ref := externalRef(consumer)
		if node := idx.Node(consumer); node != nil {
			ref = NodeRef{ID: node.ID, Name: node.Name, Kind: node.Kind}
		}
		view.ConsumerNodes = append(view.ConsumerNodes, ref)
	}
	return view
}

func compactDependency(dep Dependency) Dependency {
	out := dep
	out.Platforms = slices.Clone(dep.Platforms)
	out.Consumers = slices.Clone(dep.Consumers)
	return out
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
	start := min(opts.Offset, len(hits))
	end := start + min(opts.Limit, len(hits)-start)
	result.Matches = make([]LookupMatch, 0, end-start)
	for _, hit := range hits[start:end] {
		match := LookupMatch{
			Node: idx.summary(hit.ordinal, occupied), Ancestors: idx.compactAncestors(hit.ordinal),
			MatchKind: kind, MatchedLines: hit.span,
		}
		match.SourceFile = match.Node.SourceFile
		if hit.anchor != nil {
			anchor := compactQueryAnchor(*hit.anchor, hit.symbol, hit.path, load)
			match.Anchor = &anchor
			if hit.symbol != "" && match.MatchedLines == [2]int{} && len(anchor.SymbolLocations) != 0 {
				location := anchor.SymbolLocations[0]
				if location.Symbol == hit.symbol {
					match.MatchedLines = [2]int{location.StartLine, location.EndLine}
				}
			}
		}
		result.Matches = append(result.Matches, match)
	}
	result.finishPage(len(result.Matches))
}

func (idx *Index) queryNode(ordinal, limit int, occupied func(string) bool, load func(string) (*Source, error), probes ProbeDocument) *QueryNode {
	entry := idx.nodes[ordinal]
	node := entry.node
	detail := &QueryNode{}
	detail.NodeSummary = idx.summary(ordinal, occupied)
	detail.Ancestors = idx.compactAncestors(ordinal)
	if len(node.Constraints) > 0 {
		count := min(limit, len(node.Constraints))
		detail.Constraints = slices.Clone(node.Constraints[:count])
		if count < len(node.Constraints) {
			detail.Truncated = true
		}
	}
	if len(node.Anchors) > 0 {
		count := min(limit, len(node.Anchors))
		detail.Anchors = make([]QueryAnchor, 0, count)
		for _, anchor := range node.Anchors[:count] {
			detail.Anchors = append(detail.Anchors, compactQueryAnchor(anchor, "", "", load))
		}
		if count < len(node.Anchors) {
			detail.Truncated = true
		}
	}
	probe := probes.Nodes[node.ID]
	if probe.Valid() {
		detail.Probe = &ProbeSpec{Status: probe.Status, Note: probe.Note}
	}
	detail.RelatedEdges = make([]QueryEdge, 0)
	idx.visitEdges(ordinal, entry.end, func(number int) bool {
		if len(detail.RelatedEdges) < limit {
			detail.RelatedEdges = append(detail.RelatedEdges, compactQueryEdge(idx.tree.Edges[number], number))
			return true
		}
		detail.RelatedEdgesTruncated = true
		return false
	})
	deps := idx.SubtreeDeps(node.ID)
	depCount := min(limit, len(deps))
	if depCount > 0 {
		detail.Dependencies = make([]NodeDependency, 0, depCount)
		for _, dep := range deps[:depCount] {
			direct := slices.ContainsFunc(dep.Consumers, func(consumer string) bool {
				pos := idx.position(consumer)
				return pos >= ordinal && pos < entry.end
			})
			detail.Dependencies = append(detail.Dependencies, NodeDependency{Dependency: compactDependency(dep), Inherited: !direct})
		}
	}
	if depCount < len(deps) {
		detail.DependenciesTruncated = true
	}
	detail.Truncated = detail.Truncated || detail.RelatedEdgesTruncated || detail.DependenciesTruncated
	return detail
}

func (idx *Index) summary(ordinal int, occupied func(string) bool) NodeSummary {
	entry := idx.nodes[ordinal]
	node := entry.node
	return NodeSummary{
		SourceFile: idx.tree.SourceFile(node.ID), Shards: idx.nodeShards(node.ID),
		ID: node.ID, Name: node.Name, Kind: node.Kind, Summary: node.Summary,
		HasChildren: len(node.Children) > 0, ChildCount: len(node.Children), LeafCount: entry.leaves,
		AnchorCount: entry.anchors, Occupied: occupied != nil && occupied(node.ID),
	}
}

func (idx *Index) compactAncestors(ordinal int) []NodeRef {
	refs := make([]NodeRef, 0, idx.nodes[ordinal].depth-1)
	for parent := idx.nodes[ordinal].parent; parent >= 0; parent = idx.nodes[parent].parent {
		node := idx.nodes[parent].node
		refs = append(refs, NodeRef{ID: node.ID, Name: node.Name, Kind: node.Kind})
	}
	slices.Reverse(refs)
	return refs
}

type QueryAnchor struct {
	Anchor
	SymbolLocations []SymbolLocation `json:"symbol_locations,omitempty"`
}

type SymbolLocation struct {
	Symbol    string `json:"symbol"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

func (idx *Index) depsSource() string {
	if idx.tree.Dependencies != nil {
		return DirDepsJSONFile
	}
	return ""
}

func compactQueryAnchor(anchor Anchor, preferred, sourcePath string, load func(string) (*Source, error)) QueryAnchor {
	out := QueryAnchor{Anchor: Anchor{Path: anchor.Path, Note: anchor.Note}}
	if sourcePath == "" && !strings.ContainsAny(anchor.Path, "*?") && ValidateRelative(anchor.Path) {
		sourcePath = anchor.Path
	}
	var source *Source
	if len(anchor.Symbols) > 0 && sourcePath != "" && load != nil {
		source, _ = load(sourcePath)
	}
	addSymbol := func(name string) {
		out.Symbols = append(out.Symbols, name)
		if source != nil {
			for _, span := range source.SymbolSpans(name) {
				out.SymbolLocations = append(out.SymbolLocations, SymbolLocation{Symbol: name, StartLine: span[0], EndLine: span[1]})
			}
		}
	}
	if preferred != "" {
		addSymbol(preferred)
	}
	for _, name := range anchor.Symbols {
		if name != preferred {
			addSymbol(name)
		}
	}
	return out
}

func compactQueryEdge(raw Edge, number int) QueryEdge {
	layer, direction := queryEdgeLayer(raw), queryEdgeDirection(raw)
	id := raw.ID
	if id == "" {
		id = fmt.Sprintf("%s->%s@%s#%d", raw.From, raw.To, layer, number)
	}
	return QueryEdge{
		ID: id, From: raw.From, To: raw.To, Layer: layer, Direction: direction, Count: 1,
		Label: raw.Label, Response: raw.Response,
	}
}

func (idx *Index) compactProjectedEdge(projected indexProjectedEdge) QueryEdge {
	if !projected.rolledUp {
		return compactQueryEdge(idx.tree.Edges[projected.edge], projected.edge)
	}
	key := projected.key
	return QueryEdge{
		ID: fmt.Sprintf("group:%d", projected.edge), From: key[0], To: key[1], Layer: key[2], Direction: key[3],
		Count: projected.count, RolledUp: true,
	}
}

// NavigationCard formats a compact, zero-truncation signpost card for assigned
// topology node IDs so workers know what assets exist without half-truncated dumps.
func (idx *Index) NavigationCard(nodeIDs []string, probes ProbeDocument, occupied func(string) bool) string {
	if len(nodeIDs) == 0 {
		return ""
	}
	var b strings.Builder
	seenNode := make(map[string]bool, len(nodeIDs))
	for _, id := range nodeIDs {
		if seenNode[id] {
			continue
		}
		seenNode[id] = true
		pos, ok := idx.positions[id]
		if !ok {
			continue
		}
		if b.Len() == 0 {
			b.WriteString("Assigned topology nodes (reference only; pull full details via worker topology):\n")
		}
		entry := idx.nodes[pos]
		node := entry.node
		head := "- " + node.ID
		if node.Name != "" && node.Name != node.ID {
			head += " (" + node.Name + ")"
		}
		if occupied != nil && occupied(node.ID) {
			head += " [occupied by another task]"
		}
		if node.Summary != "" {
			head += ": " + node.Summary
		}
		b.WriteString(head)
		b.WriteByte('\n')
		if len(node.Constraints) > 0 {
			b.WriteString("  constraints: ")
			b.WriteString(strings.Join(node.Constraints, "; "))
			b.WriteByte('\n')
		}
		uniquePaths := make(map[string]struct{})
		for i := pos; i < entry.end; i++ {
			for _, raw := range idx.nodes[i].node.Anchors {
				if raw.Path != "" {
					uniquePaths[raw.Path] = struct{}{}
				}
			}
		}
		edgeCount := 0
		idx.visitEdges(pos, entry.end, func(int) bool {
			edgeCount++
			return true
		})
		depCount := len(idx.SubtreeDeps(node.ID))
		assets := fmt.Sprintf("  assets: %d files, %d edges, %d deps", len(uniquePaths), edgeCount, depCount)
		if probe := probes.Nodes[node.ID]; probe.Valid() {
			assets += ", probe: " + probe.Status
		}
		b.WriteString(assets)
		b.WriteByte('\n')
		b.WriteString("  inspect: worker topology --mode node --node-id ")
		b.WriteString(node.ID)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}
