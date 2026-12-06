package topology

import (
	"maps"
	"slices"
)

const (
	Dir              = ".cc-topology"
	DirJSONFile      = Dir + "/topology.json"
	DirDepsJSONFile  = Dir + "/dependencies.json"
	LeavesDir        = Dir + "/leaves"
	DirProbeJSONFile = Dir + "/probe.json"
)

type Topology struct {
	Nodes          []Node       `json:"nodes"`
	Edges          []Edge       `json:"edges,omitempty"`
	Verify         *VerifySpec  `json:"verify,omitempty"`
	AuxiliaryPaths []string     `json:"auxiliary_paths,omitempty"`
	Dependencies   []Dependency `json:"-"`
	sourceFiles    []string
	nodeSources    map[string]string
	subtreeShards  map[string][]string
	shardParents   map[string]string
}

// DependencyDocument is the strict schema of .cc-topology/dependencies.json.
type DependencyDocument struct {
	Dependencies []Dependency `json:"dependencies"`
}

// Dependency records one direct runtime or external dependency of the project.
type Dependency struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Name         string   `json:"name"`
	Version      string   `json:"version,omitempty"`
	Phase        string   `json:"phase,omitempty"`
	Platforms    []string `json:"platforms,omitempty"`
	Optional     bool     `json:"optional,omitempty"`
	Manifest     string   `json:"manifest,omitempty"`
	Consumers    []string `json:"consumers,omitempty"`
	Probeability string   `json:"probeability,omitempty"`
	Note         string   `json:"note,omitempty"`
}

type LeafShard struct {
	Parent string `json:"parent"`
	Nodes  []Node `json:"nodes"`
	Edges  []Edge `json:"edges,omitempty"`
}

type Node struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Kind        string         `json:"kind,omitempty"`
	Summary     string         `json:"summary,omitempty"`
	Description string         `json:"description,omitempty"`
	Constraints []string       `json:"constraints,omitempty"`
	Meta        map[string]any `json:"meta,omitempty"`
	Anchors     []Anchor       `json:"code_anchors,omitempty"`
	Verify      *VerifySpec    `json:"verify,omitempty"`
	Children    []Node         `json:"children,omitempty"`
}

type ProbeSpec struct {
	Status string `json:"status"`
	Note   string `json:"note"`
}

func (p *ProbeSpec) Valid() bool {
	return p != nil && (p.Status == "probed" || p.Status == "unprobeable") && !blank(p.Note)
}

type Edge struct {
	ID          string         `json:"id,omitempty"`
	From        string         `json:"from"`
	To          string         `json:"to"`
	Layer       string         `json:"layer,omitempty"`
	Direction   string         `json:"direction,omitempty"`
	Label       string         `json:"label,omitempty"`
	Response    string         `json:"response,omitempty"`
	Description string         `json:"description,omitempty"`
	Meta        map[string]any `json:"meta,omitempty"`
}

type Anchor struct {
	Path    string   `json:"path"`
	Symbols []string `json:"symbols,omitempty"`
	Note    string   `json:"note,omitempty"`
}

type NodeRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"`
}

type ViewNode struct {
	Node
	Probe       *ProbeSpec `json:"probe,omitempty"`
	Upstream    []NodeRef  `json:"upstream,omitempty"`
	Downstream  []NodeRef  `json:"downstream,omitempty"`
	Children    []ViewNode `json:"children,omitempty"`
	HasChildren bool       `json:"has_children,omitempty"`
	Occupied    bool       `json:"occupied"`
	ChildCount  int        `json:"child_count"`
	LeafCount   int        `json:"leaf_count"`
	SourceFile  string     `json:"source_file,omitempty"`
	Shards      []string   `json:"shards,omitempty"`
	Isolated    bool       `json:"isolated"`
}

type Contract struct {
	Node           Node         `json:"node"`
	Nodes          []Node       `json:"nodes,omitempty"`
	Neighbors      []Node       `json:"neighbors,omitempty"`
	Edges          []Edge       `json:"edges,omitempty"`
	AllowedPaths   []string     `json:"allowed_paths"`
	TopologyShards []string     `json:"topology_shards,omitempty"`
	TopologyLayout string       `json:"topology_layout,omitempty"`
	TopologyPaths  []string     `json:"topology_paths,omitempty"`
	OtherShards    []string     `json:"other_shards,omitempty"`
	Dependencies   []Dependency `json:"dependencies,omitempty"`
}

func (c *Contract) Clone() *Contract {
	if c == nil {
		return nil
	}
	out := *c
	out.Node = cloneContractNode(c.Node)
	out.Nodes = slices.Clone(c.Nodes)
	out.Neighbors = slices.Clone(c.Neighbors)
	for i := range out.Nodes {
		out.Nodes[i] = cloneContractNode(out.Nodes[i])
	}
	for i := range out.Neighbors {
		out.Neighbors[i] = cloneContractNode(out.Neighbors[i])
	}
	out.Edges = slices.Clone(c.Edges)
	for i := range out.Edges {
		out.Edges[i].Meta = cloneMetadata(out.Edges[i].Meta)
	}
	out.AllowedPaths = slices.Clone(c.AllowedPaths)
	out.TopologyShards = slices.Clone(c.TopologyShards)
	out.TopologyPaths = slices.Clone(c.TopologyPaths)
	out.OtherShards = slices.Clone(c.OtherShards)
	out.Dependencies = slices.Clone(c.Dependencies)
	for i := range out.Dependencies {
		d := &out.Dependencies[i]
		d.Platforms = slices.Clone(d.Platforms)
		d.Consumers = slices.Clone(d.Consumers)
	}
	return &out
}

func cloneContractNode(node Node) Node {
	node.Constraints = slices.Clone(node.Constraints)
	node.Meta = cloneMetadata(node.Meta)
	node.Anchors = slices.Clone(node.Anchors)
	for i := range node.Anchors {
		node.Anchors[i].Symbols = slices.Clone(node.Anchors[i].Symbols)
	}
	if node.Verify != nil {
		spec := *node.Verify
		spec.InheritRoot = cloneQueryPointer(spec.InheritRoot)
		spec.Steps = slices.Clone(spec.Steps)
		for i := range spec.Steps {
			step := &spec.Steps[i]
			step.Argv = slices.Clone(step.Argv)
			step.TimeoutSec = cloneQueryPointer(step.TimeoutSec)
			step.Required = cloneQueryPointer(step.Required)
		}
		node.Verify = &spec
	}
	node.Children = slices.Clone(node.Children)
	for i := range node.Children {
		node.Children[i] = cloneContractNode(node.Children[i])
	}
	return node
}

func cloneMetadata(meta map[string]any) map[string]any {
	var cloneValue func(any) any
	cloneValue = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			return cloneMetadata(value)
		case []any:
			out := slices.Clone(value)
			for i := range out {
				out[i] = cloneValue(out[i])
			}
			return out
		default:
			return value
		}
	}
	out := maps.Clone(meta)
	for key, value := range out {
		out[key] = cloneValue(value)
	}
	return out
}
