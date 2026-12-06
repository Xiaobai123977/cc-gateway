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
	maxQueryNodeIDs  = 16
)

type QueryOptions struct {
	Workdir  string   `json:"workdir,omitempty"`
	TaskID   string   `json:"task_id,omitempty"`
	Mode     string   `json:"mode,omitempty"`
	NodeID   string   `json:"node_id,omitempty"`
	NodeIDs  []string `json:"node_ids,omitempty"`
	Depth    int      `json:"depth,omitempty"`
	Path     string   `json:"path,omitempty"`
	Line     int      `json:"line,omitempty"`
	Symbol   string   `json:"symbol,omitempty"`
	Query    string   `json:"query,omitempty"`
	Quadrant string   `json:"quadrant,omitempty"`
	Kind     string   `json:"kind,omitempty"`
	Limit    int      `json:"limit,omitempty"`
	Offset   int      `json:"offset,omitempty"`
}

func (opts QueryOptions) Normalized() (QueryOptions, error) {
	opts.Mode = strings.ToLower(strings.TrimSpace(opts.Mode))
	opts.Symbol = strings.TrimSpace(opts.Symbol)
	opts.Query = strings.TrimSpace(opts.Query)
	opts.Quadrant = strings.ToLower(strings.TrimSpace(opts.Quadrant))
	opts.Kind = strings.ToLower(strings.TrimSpace(opts.Kind))
	if opts.Mode == "" {
		opts.Mode = "shallow"
	}
	if opts.Depth == 0 {
		opts.Depth = 1
		if opts.Mode == "shallow" && opts.NodeID == "" {
			opts.Depth = 2
		}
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
	if len(opts.NodeIDs) > 0 {
		if opts.Mode != "node" {
			return QueryOptions{}, errors.New("node_ids is only supported for node mode")
		}
		if len(opts.NodeIDs) > maxQueryNodeIDs {
			return QueryOptions{}, errors.New("node_ids accepts at most 16 entries")
		}
		var ids []string
		if opts.NodeID != "" {
			ids = append(ids, opts.NodeID)
		}
		for _, id := range opts.NodeIDs {
			if blank(id) {
				return QueryOptions{}, errors.New("node_ids entries must not be blank")
			}
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) > maxQueryNodeIDs {
			return QueryOptions{}, errors.New("node mode accepts at most 16 node IDs")
		}
		opts.NodeID, opts.NodeIDs = ids[0], nil
		if len(ids) > 1 {
			opts.NodeIDs = ids
		}
	}
	if opts.Mode == "coverage" {
		switch opts.Quadrant {
		case "", "all":
			opts.Quadrant = "all"
		case "dead_unowned", "dead_owned", "unowned_active", "healthy":
		default:
			return QueryOptions{}, errors.New("invalid coverage quadrant")
		}
	} else if opts.Quadrant != "" {
		return QueryOptions{}, errors.New("quadrant is only supported for coverage mode")
	}
	if opts.Mode != "deps" && opts.Kind != "" {
		return QueryOptions{}, errors.New("kind is only supported for deps mode")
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
			return QueryOptions{}, errors.New("node mode requires node_id or node_ids")
		}
	case "schema":
		if opts.NodeID != "" || opts.Depth != 1 || opts.Offset != 0 {
			return QueryOptions{}, errors.New("schema mode does not accept node_id, depth, or offset")
		}
	case "lookup", "coverage":
		if opts.NodeID != "" || opts.Depth != 1 {
			return QueryOptions{}, errors.New("node_id and depth are only supported for structural queries")
		}
	case "deps":
		if opts.Depth != 1 {
			return QueryOptions{}, errors.New("deps mode does not support depth")
		}
		if opts.Path != "" || opts.Symbol != "" || opts.Line != 0 {
			return QueryOptions{}, errors.New("deps mode supports only node_id, kind, query, limit, and offset")
		}
		if opts.Kind != "" && !dependencyKinds[opts.Kind] {
			return QueryOptions{}, errors.New("kind must be runtime, native_lib, library, cli, service, or env")
		}
	default:
		return QueryOptions{}, errors.New("mode must be shallow, node, lookup, coverage, deps, or schema")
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
	} else if opts.Mode == "deps" {
		if len(opts.Query) > 512 {
			return QueryOptions{}, errors.New("query must be at most 512 bytes")
		}
	} else if selectors != 0 || opts.Line != 0 {
		return QueryOptions{}, errors.New("path, line, symbol, and query require lookup mode")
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
	Verify                *VerifySpec      `json:"verify,omitempty"`
	EffectiveVerify       []VerifyStep     `json:"effective_verify,omitempty"`
	VerifyInherited       bool             `json:"verify_inherited,omitempty"`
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
}

func (idx *Index) Query(opts QueryOptions, occupied func(string) bool, load func(string) (*Source, error), probes ProbeDocument) (QueryResult, error) {
	opts, err := opts.Normalized()
	if err != nil {
		return QueryResult{}, err
	}
	if opts.Mode == "schema" {
		return QuerySchema(), nil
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
		return result, nil
	}
	if opts.Mode == "coverage" {
		return QueryResult{}, errors.New("coverage requires repository state; use the topology query manager")
	}
	parent := idx.position(opts.NodeID)
	if opts.NodeID != "" && parent < 0 {
		return QueryResult{}, fmt.Errorf("unknown node %q", clipQueryText(opts.NodeID, 256, nil))
	}
	if opts.Mode == "deps" {
		idx.queryDependencies(&result, opts)
		return result, nil
	}
	budget := queryBudget(queryPayloadSize)
	if len(opts.NodeIDs) > 1 {
		ordinals := make([]int, 0, len(opts.NodeIDs))
		for _, id := range opts.NodeIDs {
			ordinal := idx.position(id)
			if ordinal < 0 {
				return QueryResult{}, fmt.Errorf("unknown node %q", clipQueryText(id, 256, nil))
			}
			ordinals = append(ordinals, ordinal)
		}
		first := min(opts.Offset, len(ordinals))
		result.Total = len(ordinals)
		for _, ordinal := range ordinals[first:] {
			if len(result.NodeDetails) == opts.Limit {
				break
			}
			detail := idx.queryNode(ordinal, opts.Limit, occupied, load, probes)
			if !budget.take(detail) {
				break
			}
			result.NodeDetails = append(result.NodeDetails, *detail)
			result.Truncated = result.Truncated || detail.Truncated
		}
		result.finishPage(len(result.NodeDetails))
		return result, nil
	}
	architecture := opts.Mode == "shallow" && parent < 0 && opts.Depth == 2
	if opts.Mode == "shallow" {
		stats := idx.stats
		result.Stats = &stats
		projection, capped := idx.rootProjection, idx.rootEdgesCapped
		if architecture {
			projection, capped = idx.architectureEdges(opts.Limit)
		} else if parent >= 0 || opts.Depth != 1 {
			projection, capped = idx.projectEdges(parent, opts.Depth, opts.Limit)
		}
		result.Edges = queryList(projection, opts.Limit, queryEdgeBytes, &result.EdgesTruncated, func(edge indexProjectedEdge, truncated *bool) QueryEdge {
			return idx.compactProjectedEdge(edge, truncated)
		})
		result.EdgesTruncated = result.EdgesTruncated || capped
		result.Truncated = result.EdgesTruncated
		budget.take(result.Edges)
	} else {
		result.Node = idx.queryNode(parent, opts.Limit, occupied, load, probes)
		budget.take(result.Node)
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
	result.Dependencies = queryList(filtered[start:], opts.Limit, queryPayloadSize, &result.Truncated, func(dep Dependency, truncated *bool) DependencyView {
		return idx.compactDependencyView(dep, source, truncated)
	})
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

func (idx *Index) compactDependencyView(dep Dependency, source string, truncated *bool) DependencyView {
	view := DependencyView{Dependency: compactDependency(dep, truncated), SourceFile: source}
	budget := queryBudget(4 << 10)
	seen := make(map[string]bool, len(dep.Consumers))
	for _, consumer := range dep.Consumers {
		if seen[consumer] {
			continue
		}
		seen[consumer] = true
		if len(view.ConsumerNodes) == 16 {
			*truncated = true
			break
		}
		ref := externalRef(consumer)
		if node := idx.ByID[consumer]; node != nil {
			ref = NodeRef{
				ID: clipQueryText(node.ID, 256, truncated), Name: clipQueryText(node.Name, 128, truncated),
				Kind: clipQueryText(node.Kind, 64, truncated),
			}
		}
		if !budget.take(ref) {
			*truncated = true
			break
		}
		view.ConsumerNodes = append(view.ConsumerNodes, ref)
	}
	return view
}

func compactDependency(dep Dependency, truncated *bool) Dependency {
	out := Dependency{
		ID: clipQueryText(dep.ID, 256, truncated), Kind: clipQueryText(dep.Kind, 64, truncated),
		Name: clipQueryText(dep.Name, 256, truncated), Version: clipQueryText(dep.Version, 128, truncated),
		Phase: clipQueryText(dep.Phase, 64, truncated), Optional: dep.Optional,
		Manifest: clipQueryText(dep.Manifest, 512, truncated), Probeability: clipQueryText(dep.Probeability, 64, truncated),
		Note: clipQueryText(dep.Note, 512, truncated),
	}
	out.Platforms = queryList(dep.Platforms, 8, 256, truncated, func(platform string, truncated *bool) string {
		return clipQueryText(platform, 32, truncated)
	})
	out.Consumers = queryList(dep.Consumers, 16, 1<<10, truncated, func(consumer string, truncated *bool) string {
		return clipQueryText(consumer, 256, truncated)
	})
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
	result.Matches = queryList(hits[min(opts.Offset, len(hits)):], opts.Limit, queryPayloadSize, &result.Truncated, func(hit indexHit, truncated *bool) LookupMatch {
		match := LookupMatch{
			Node: idx.summary(hit.ordinal, occupied, truncated), Ancestors: idx.compactAncestors(hit.ordinal, truncated),
			MatchKind: kind, MatchedLines: hit.span,
		}
		match.SourceFile = match.Node.SourceFile
		if hit.anchor != nil {
			anchor := compactQueryAnchor(*hit.anchor, hit.symbol, hit.path, load, truncated)
			match.Anchor = &anchor
			if hit.symbol != "" && match.MatchedLines == [2]int{} && len(anchor.SymbolLocations) != 0 {
				location := anchor.SymbolLocations[0]
				if location.Symbol == hit.symbol {
					match.MatchedLines = [2]int{location.StartLine, location.EndLine}
				}
			}
		}
		return match
	})
	result.finishPage(len(result.Matches))
}

func (idx *Index) queryNode(ordinal, limit int, occupied func(string) bool, load func(string) (*Source, error), probes ProbeDocument) *QueryNode {
	entry := idx.nodes[ordinal]
	node := entry.node
	detail := &QueryNode{}
	detail.NodeSummary = idx.summary(ordinal, occupied, &detail.Truncated)
	detail.Ancestors = idx.compactAncestors(ordinal, &detail.Truncated)
	detail.Constraints = queryList(node.Constraints, limit, 1<<10, &detail.Truncated, func(text string, truncated *bool) string {
		return clipQueryText(text, 256, truncated)
	})
	detail.Anchors = queryList(node.Anchors, limit, queryAnchorBytes, &detail.Truncated, func(anchor Anchor, truncated *bool) QueryAnchor {
		return compactQueryAnchor(anchor, "", "", load, truncated)
	})
	detail.Verify = compactQueryVerify(node.Verify, limit, &detail.Truncated)
	if plan, err := idx.tree.ResolveTaskVerifyPlan([]string{node.ID}); err == nil && len(plan) > 0 {
		detail.VerifyInherited = true
		if node.Verify != nil {
			for _, local := range node.Verify.Steps {
				if slices.ContainsFunc(plan, func(step VerifyStep) bool { return local.Name == step.Name }) {
					detail.VerifyInherited = false
					break
				}
			}
		}
		for i := range plan {
			plan[i].TimeoutSec, plan[i].WorkdirRel = nil, ""
		}
		detail.EffectiveVerify = compactQueryVerify(&VerifySpec{Steps: plan}, MaxVerifySteps, &detail.Truncated).Steps
	}
	probe := probes.Nodes[node.ID]
	if probe.Valid() {
		detail.Probe = &ProbeSpec{Status: probe.Status, Note: clipQueryText(probe.Note, 256, &detail.Truncated)}
	}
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
	detail.Dependencies = queryList(idx.SubtreeDeps(node.ID), limit, 4<<10, &detail.DependenciesTruncated, func(dep Dependency, truncated *bool) NodeDependency {
		direct := slices.ContainsFunc(dep.Consumers, func(consumer string) bool {
			pos := idx.position(consumer)
			return pos >= ordinal && pos < entry.end
		})
		return NodeDependency{Dependency: compactDependency(dep, truncated), Inherited: !direct}
	})
	detail.Truncated = detail.Truncated || detail.RelatedEdgesTruncated || detail.DependenciesTruncated
	budget = queryBudget(queryPayloadSize)
	if !budget.take(detail) {
		detail.Shards, detail.SourceFile, detail.Summary = nil, "", ""
		detail.Truncated = true
	}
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

func compactQueryAnchor(anchor Anchor, preferred, sourcePath string, load func(string) (*Source, error), truncated *bool) QueryAnchor {
	out := QueryAnchor{Anchor: Anchor{Path: clipQueryText(anchor.Path, 512, truncated), Note: clipQueryText(anchor.Note, 96, truncated)}}
	budget := queryBudget(queryAnchorBytes - 96)
	budget.take(out)
	if sourcePath == "" && !strings.ContainsAny(anchor.Path, "*?") && ValidateRelative(anchor.Path) {
		sourcePath = anchor.Path
	}
	var source *Source
	if len(anchor.Symbols) > 0 && sourcePath != "" && load != nil {
		source, _ = load(sourcePath)
	}
	addSymbol := func(name string) bool {
		label := clipQueryText(name, 128, truncated)
		if len(out.Symbols) == 8 || !budget.take(label) {
			*truncated = true
			return false
		}
		out.Symbols = append(out.Symbols, label)
		if source != nil {
			for _, span := range source.SymbolSpans(name) {
				location := SymbolLocation{Symbol: label, StartLine: span[0], EndLine: span[1]}
				if !budget.take(location) {
					*truncated = true
					break
				}
				out.SymbolLocations = append(out.SymbolLocations, location)
			}
		}
		return true
	}
	if preferred != "" {
		addSymbol(preferred)
	}
	for _, name := range anchor.Symbols {
		if name != preferred && !addSymbol(name) {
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

func (idx *Index) compactProjectedEdge(projected indexProjectedEdge, truncated *bool) QueryEdge {
	if !projected.rolledUp {
		return compactQueryEdge(idx.tree.Edges[projected.edge], projected.edge, truncated)
	}
	key := projected.key
	from, to := clipQueryText(key[0], 256, truncated), clipQueryText(key[1], 256, truncated)
	layer, direction := clipQueryText(key[2], 64, truncated), clipQueryText(key[3], 64, truncated)
	return QueryEdge{
		ID: fmt.Sprintf("group:%d", projected.edge), From: from, To: to, Layer: layer, Direction: direction,
		Count: projected.count, RolledUp: true,
	}
}

type queryBudget int

func (budget *queryBudget) take(value any) bool {
	var size int
	switch item := value.(type) {
	case string:
		size = queryStringSize(item)
	case [2]int:
		size = 2*20 + 3 // Two signed 64-bit integers, brackets and comma.
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return false
		}
		size = len(data)
	}
	if size+1 > int(*budget) {
		return false
	}
	*budget -= queryBudget(size + 1)
	return true
}

func queryStringSize(text string) int {
	size := len(text) + 2
	for offset, char := range text {
		switch char {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			size++
		case '<', '>', '&':
			size += 5
		case '\u2028', '\u2029':
			size += 3
		case utf8.RuneError:
			if _, width := utf8.DecodeRuneInString(text[offset:]); width == 1 {
				size += 5
			}
		default:
			if char < ' ' {
				size += 5
			}
		}
	}
	return size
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
