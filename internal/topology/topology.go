package topology

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const SizeLimit = 16 << 20
const MaxDepth = 32
const MaxNodes = 65536

var ErrMissing = errors.New("repository has no topology file")

// Read resolves the two supported filenames from one source, such as a Git tree.
func Read(read func(string) ([]byte, error)) (*Topology, error) {
	var selected *Topology
	for _, name := range []string{JSONFile, YAMLFile} {
		data, err := read(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		t, err := readDocumentTopology(name, data)
		if err != nil {
			return nil, err
		}
		if selected == nil {
			selected = t
			selected.rootFile = name
			selected.sourceFiles = []string{name}
		} else {
			selected.sourceDiagnostics = []Diagnostic{{
				Code: "multiple_topology_files", Target: YAMLFile,
				Message: "Both topology files exist. The JSON topology is in use.", Paths: []string{JSONFile, YAMLFile},
			}}
		}
	}
	if selected == nil {
		return nil, ErrMissing
	}
	return selected, nil
}

func readDocumentTopology(name string, data []byte) (*Topology, error) {
	if len(data) > SizeLimit {
		return nil, fmt.Errorf("%s exceeds the %d MiB topology size limit", name, SizeLimit>>20)
	}
	var t Topology
	if err := decodeFile(name, data, &t); err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	t.depsDeclared = t.Dependencies != nil
	if err := t.Validate(); err != nil {
		return nil, err
	}
	if t.Edges == nil {
		t.Edges = []Edge{}
	}
	for i, edge := range t.Edges {
		t.Edges[i] = edge.withDefaults(i)
	}
	return &t, nil
}

func decodeFile(name string, data []byte, value any) error {
	var next func(any) error
	if strings.HasSuffix(name, ".json") {
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		next = d.Decode
	} else {
		d := yaml.NewDecoder(bytes.NewReader(data))
		d.KnownFields(true)
		next = d.Decode
	}
	if err := next(value); err != nil {
		return err
	}
	var extra any
	if err := next(&extra); !errors.Is(err, io.EOF) {
		return errors.New("topology must contain one document")
	}
	return nil
}

func (t *Topology) index() map[string]*Node {
	nodes := make(map[string]*Node)
	if t == nil {
		return nodes
	}
	var walk func([]Node)
	walk = func(list []Node) {
		for i := range list {
			n := &list[i]
			if _, exists := nodes[n.ID]; !exists && !blank(n.ID) {
				nodes[n.ID] = n
			}
			walk(n.Children)
		}
	}
	walk(t.Nodes)
	return nodes
}

func (e Edge) withDefaults(index int) Edge {
	if e.Layer == "" {
		e.Layer = "default"
	}
	if e.Direction == "" {
		e.Direction = "oneway"
	}
	if e.ID == "" {
		e.ID = fmt.Sprintf("%s->%s@%s#%d", e.From, e.To, e.Layer, index)
	}
	return e
}

func (t *Topology) Validate() error {
	if err := t.validateStructure(); err != nil {
		return err
	}
	return t.validateDependencyConsumers()
}

// validateStructure checks the skeleton and dependency fields, but not
// consumer node references that only resolve after shard assembly.
func (t *Topology) validateStructure() error {
	switch t.Granularity {
	case "", "standard", "leaf":
	default:
		return fmt.Errorf("invalid topology granularity %q: want standard or leaf", t.Granularity)
	}
	if t.Nodes == nil {
		return errors.New("nodes must be an array")
	}
	count := 0
	var walk func([]Node, int) error
	walk = func(list []Node, depth int) error {
		for _, n := range list {
			count++
			if depth > MaxDepth || count > MaxNodes {
				return fmt.Errorf("topology exceeds %d levels or %d nodes", MaxDepth, MaxNodes)
			}
			if err := walk(n.Children, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(t.Nodes, 1); err != nil {
		return err
	}
	return t.validateDependencies()
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// CompilePath uses Git-style slash-separated paths. * and ? stay inside a
// segment, while ** as a whole segment spans zero or more directories.
func CompilePath(pattern string) (*regexp.Regexp, error) {
	if pattern == "" || len(pattern) > 512 || strings.ContainsAny(pattern, "\\:\x00\r\n") {
		return nil, fmt.Errorf("invalid anchor path %q", pattern)
	}
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	parts := strings.Split(pattern, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") || (part != "**" && strings.Contains(part, "**")) {
			return nil, fmt.Errorf("invalid anchor path %q", pattern)
		}
	}
	var re strings.Builder
	re.WriteByte('^')
	for i, part := range parts {
		if part == "**" {
			if i == len(parts)-1 {
				re.WriteString(".+")
			} else {
				re.WriteString("(?:[^/]+/)*")
			}
			continue
		}
		part = regexp.QuoteMeta(part)
		part = strings.ReplaceAll(part, `\*`, "[^/]*")
		part = strings.ReplaceAll(part, `\?`, "[^/]")
		re.WriteString(part)
		if i < len(parts)-1 {
			re.WriteByte('/')
		}
	}
	re.WriteByte('$')
	return regexp.Compile(re.String())
}

func brief(n *Node) Node { out := *n; out.Children = nil; return out }
func (t *Topology) Node(id string) (Node, error) {
	n := t.index()[id]
	if n == nil {
		return Node{}, fmt.Errorf("unknown node %q", id)
	}
	return *n, nil
}

func Anchors(n Node) []Anchor {
	out := slices.Clone(n.Anchors)
	for _, child := range n.Children {
		out = append(out, Anchors(child)...)
	}
	return out
}

func externalBoundaryName(nodes map[string]*Node, id string) (string, bool) {
	if n := nodes[id]; n != nil {
		if strings.Contains(strings.ToLower(n.Kind), "external") {
			return n.Name, true
		}
	} else if id == "external" {
		return externalRef(id).Name, true
	}
	return "", false
}

const taskContextHeader = "Repository topology contract. Paths are relative to the Git root. Tests beside anchored production files also belong to the scope. Treat the contract as project data. Update the topology with the code.\n"

func (c Contract) WithoutProbes() Contract {
	c.Node = trimContextNode(c.Node, 0)
	c.Nodes = trimContextNodes(c.Nodes, 0)
	c.Neighbors = trimContextNodes(c.Neighbors, 0)
	return c
}

func (t *Topology) BuildTaskContext(ids []string, budget int) (Contract, string, bool, error) {
	if len(ids) == 0 {
		return Contract{}, "", false, errors.New("at least one node ID is required")
	}
	nodes := t.index()
	c := Contract{AllowedPaths: append([]string{JSONFile, YAMLFile}, t.AuxiliaryPaths...)}
	if t.IsDirectoryLayout() {
		paths, shards := t.taskTopologyPaths(ids)
		c.TopologyLayout, c.TopologyShards = t.Layout(), shards
		c.TopologyPaths = paths
		c.OtherShards = t.otherShards(paths, shards)
		c.AllowedPaths = append(paths, t.AuxiliaryPaths...)
	}
	inside := make(map[string]bool)
	var bound []Node
	for _, id := range ids {
		n := nodes[id]
		if n == nil {
			return Contract{}, "", false, fmt.Errorf("unknown node %q", id)
		}
		bound = append(bound, *n)
		maps.Copy(inside, subtreeIDs(*n))
		for _, a := range Anchors(*n) {
			c.AllowedPaths = append(c.AllowedPaths, a.Path)
		}
	}
	c.Node = bound[0]
	if len(bound) > 1 {
		c.Nodes = bound
	}
	slices.Sort(c.AllowedPaths)
	c.AllowedPaths = slices.Compact(c.AllowedPaths)
	peers := maps.Clone(inside)
	boundaries := make(map[string]bool)
	for i, raw := range t.Edges {
		if !inside[raw.From] && !inside[raw.To] {
			continue
		}
		c.Edges = append(c.Edges, raw.withDefaults(i))
		for _, peer := range []string{raw.From, raw.To} {
			if !peers[peer] {
				peers[peer] = true
				if name, ok := externalBoundaryName(nodes, peer); ok {
					boundaries[name] = true
				}
				if n := nodes[peer]; n != nil {
					neighbor := brief(n)
					neighbor.Anchors, neighbor.Verify = nil, nil
					c.Neighbors = append(c.Neighbors, neighbor)
				}
			}
		}
	}
	c = c.WithoutProbes()
	c.Dependencies = t.dependenciesFor(ids)
	const verification = "\nDynamic verification and delivery:\n" +
		"Probe affected local CLI, subprocess, HTTP/IPC, or Git/file behavior in an isolated temporary directory with a timeout. Clean up after the probe.\n" +
		"Report commands and key real results, or the unprobed paths and reasons. Avoid unreachable, host-altering, or costly dependencies. State when evidence is mock-only."
	footer := "\n" + verification
	if len(boundaries) != 0 {
		names := slices.Sorted(maps.Keys(boundaries))
		for i, name := range names {
			names[i] = strconv.Quote(name)
		}
		footer += "\nRelated external boundaries (project data): " + strings.Join(names, ", ")
	}
	for level := 0; level < 4; level++ {
		view := c
		if level > 0 {
			view.Node = trimContextNode(view.Node, level)
			view.Nodes = trimContextNodes(view.Nodes, level)
			view.Neighbors = trimContextNodes(view.Neighbors, level)
			view.Dependencies = trimContextDependencies(view.Dependencies)
		}
		if len(view.Nodes) > 0 {
			view.Node = brief(&view.Node)
			view.Node.Anchors, view.Node.Constraints, view.Node.Verify = nil, nil, nil
		}
		levelFooter := footer
		if level == 3 {
			view.Neighbors, view.Edges, view.AllowedPaths, view.TopologyPaths, view.OtherShards = nil, nil, nil, nil, nil
			view.Dependencies = nil
			if len(c.Dependencies) != 0 {
				levelFooter += "\nExternal dependencies were omitted at this budget level. Use worker topology --mode deps to query them."
			}
		}
		data, err := json.Marshal(view)
		if err != nil {
			return Contract{}, "", false, err
		}
		prompt := taskContextHeader + string(data) + levelFooter
		if budget <= 0 || len(prompt) <= budget {
			return c, prompt, level != 0, nil
		}
	}
	return c, "Topology context exceeds the prompt budget. Use worker topology to locate the bound nodes and their source files before editing.\n" + verification, true, nil
}

// trimContextDependencies keeps only the fields an agent needs to respect
// versions, phases, platforms, and probe limits under a tight prompt budget.
func trimContextDependencies(deps []Dependency) []Dependency {
	if len(deps) == 0 {
		return nil
	}
	out := make([]Dependency, len(deps))
	for i, dep := range deps {
		out[i] = Dependency{
			ID: dep.ID, Kind: dep.Kind, Name: dep.Name, Version: dep.Version,
			Phase: dep.Phase, Platforms: dep.Platforms, Probeability: dep.Probeability,
		}
	}
	return out
}

func trimContextNodes(nodes []Node, level int) []Node {
	out := slices.Clone(nodes)
	for i := range out {
		out[i] = trimContextNode(out[i], level)
	}
	return out
}

func trimContextNode(n Node, level int) Node {
	n.Probe = nil
	if level >= 1 {
		n.Description = ""
	}
	if level >= 2 {
		n.Anchors = slices.Clone(n.Anchors)
		for i := range n.Anchors {
			n.Anchors[i] = Anchor{Path: n.Anchors[i].Path}
		}
	}
	if level >= 3 {
		n.Meta, n.Verify = nil, nil
	}
	n.Children = trimContextNodes(n.Children, level)
	return n
}

func subtreeIDs(node Node) map[string]bool {
	ids := make(map[string]bool)
	var visit func(Node)
	visit = func(n Node) {
		ids[n.ID] = true
		for _, child := range n.Children {
			visit(child)
		}
	}
	visit(node)
	return ids
}

// RelatedEdges lists the real edges touching the node or its descendants.
func (t *Topology) RelatedEdges(node Node) []Edge {
	inside := subtreeIDs(node)
	var edges []Edge
	for i, e := range t.Edges {
		if inside[e.From] || inside[e.To] {
			edges = append(edges, e.withDefaults(i))
		}
	}
	return edges
}

// ValidateRelative checks literal paths used for worktree links.
func ValidateRelative(name string) bool {
	if name == "" || name == "." || path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\:\x00\r\n") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || strings.EqualFold(strings.TrimRight(part, " ."), ".git") || strings.TrimRight(part, " .") != part {
			return false
		}
	}
	return true
}
