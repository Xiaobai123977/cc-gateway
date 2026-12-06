package topology

import (
	"encoding/json"
	"errors"
)

const (
	JSONFile         = ".cc-topology.json"
	YAMLFile         = ".cc-topology.yaml"
	ProbeJSONFile    = ".cc-probe.json"
	ProbeYAMLFile    = ".cc-probe.yaml"
	Dir              = ".cc-topology"
	DirJSONFile      = Dir + "/topology.json"
	DirYAMLFile      = Dir + "/topology.yaml"
	DirDepsJSONFile  = Dir + "/dependencies.json"
	DirDepsYAMLFile  = Dir + "/dependencies.yaml"
	LeavesDir        = Dir + "/leaves"
	DirProbeJSONFile = Dir + "/probe.json"
	DirProbeYAMLFile = Dir + "/probe.yaml"

	DefaultWholeFileLineLimit = 400
	MinWholeFileLineLimit     = 80
	MaxWholeFileLineLimit     = 2000
)

type Topology struct {
	Granularity        string       `json:"granularity,omitempty" yaml:"granularity,omitempty"`
	WholeFileLineLimit int          `json:"whole_file_line_limit,omitempty" yaml:"whole_file_line_limit,omitempty"`
	Legend             Legend       `json:"legend,omitzero" yaml:"legend,omitempty"`
	Nodes              []Node       `json:"nodes" yaml:"nodes"`
	Edges              []Edge       `json:"edges,omitempty" yaml:"edges,omitempty"`
	Verify             *VerifySpec  `json:"verify,omitempty" yaml:"verify,omitempty"`
	AuxiliaryPaths     []string     `json:"auxiliary_paths,omitempty" yaml:"auxiliary_paths,omitempty"`
	Dependencies       []Dependency `json:"dependencies,omitempty" yaml:"dependencies,omitempty"`
	sourceDiagnostics  []Diagnostic
	rootFile           string
	sourceFiles        []string
	nodeSources        map[string]string
	subtreeShards      map[string][]string
	shardParents       map[string]string
	depsFile           string
	depsDeclared       bool
}

// DependencyDocument is the strict schema of .cc-topology/dependencies.json.
type DependencyDocument struct {
	Dependencies []Dependency `json:"dependencies" yaml:"dependencies"`
}

// Dependency records one direct runtime or external dependency of the project.
type Dependency struct {
	ID           string   `json:"id" yaml:"id"`
	Kind         string   `json:"kind" yaml:"kind"`
	Name         string   `json:"name" yaml:"name"`
	Version      string   `json:"version,omitempty" yaml:"version,omitempty"`
	Phase        string   `json:"phase,omitempty" yaml:"phase,omitempty"`
	Platforms    []string `json:"platforms,omitempty" yaml:"platforms,omitempty"`
	Optional     bool     `json:"optional,omitempty" yaml:"optional,omitempty"`
	Manifest     string   `json:"manifest,omitempty" yaml:"manifest,omitempty"`
	Consumers    []string `json:"consumers,omitempty" yaml:"consumers,omitempty"`
	Probeability string   `json:"probeability,omitempty" yaml:"probeability,omitempty"`
	Note         string   `json:"note,omitempty" yaml:"note,omitempty"`
}

// DepsFile reports where dependencies were loaded from, or "" for an inline list.
func (t *Topology) DepsFile() string {
	if t == nil {
		return ""
	}
	return t.depsFile
}

// DependenciesDeclared distinguishes an absent declaration from an explicitly
// empty one, so dependency checks can skip legacy repositories without
// treating an empty list as missing.
func (t *Topology) DependenciesDeclared() bool {
	return t != nil && (t.depsFile != "" || t.depsDeclared)
}

type LeafShard struct {
	Parent string `json:"parent" yaml:"parent"`
	Nodes  []Node `json:"nodes" yaml:"nodes"`
	Edges  []Edge `json:"edges,omitempty" yaml:"edges,omitempty"`
}

func (t *Topology) IsLeafGranularity() bool { return t != nil && t.Granularity == "leaf" }

// EffectiveWholeFileLineLimit returns the limit used for whole-file ownership.
func (t *Topology) EffectiveWholeFileLineLimit() int {
	if t != nil && validWholeFileLineLimit(t.WholeFileLineLimit) {
		return t.WholeFileLineLimit
	}
	return DefaultWholeFileLineLimit
}

func validWholeFileLineLimit(limit int) bool {
	return limit >= MinWholeFileLineLimit && limit <= MaxWholeFileLineLimit
}

type Node struct {
	ID          string         `json:"id" yaml:"id"`
	Name        string         `json:"name" yaml:"name"`
	Kind        string         `json:"kind,omitempty" yaml:"kind,omitempty"`
	Summary     string         `json:"summary,omitempty" yaml:"summary,omitempty"`
	Description string         `json:"description,omitempty" yaml:"description,omitempty"`
	Constraints []string       `json:"constraints,omitempty" yaml:"constraints,omitempty"`
	Meta        map[string]any `json:"meta,omitempty" yaml:"meta,omitempty"`
	Probe       *ProbeSpec     `json:"probe,omitempty" yaml:"probe,omitempty"`
	Anchors     []Anchor       `json:"code_anchors,omitempty" yaml:"code_anchors,omitempty"`
	Verify      *VerifySpec    `json:"verify,omitempty" yaml:"verify,omitempty"`
	Children    []Node         `json:"children,omitempty" yaml:"children,omitempty"`
}

type ProbeSpec struct {
	Status string `json:"status" yaml:"status"`
	Note   string `json:"note" yaml:"note"`
}

func (p *ProbeSpec) Valid() bool {
	return p != nil && (p.Status == "probed" || p.Status == "unprobeable") && !blank(p.Note)
}

type Edge struct {
	ID          string         `json:"id,omitempty" yaml:"id,omitempty"`
	From        string         `json:"from" yaml:"from"`
	To          string         `json:"to" yaml:"to"`
	Layer       string         `json:"layer,omitempty" yaml:"layer,omitempty"`
	Direction   string         `json:"direction,omitempty" yaml:"direction,omitempty"`
	Label       string         `json:"label,omitempty" yaml:"label,omitempty"`
	Response    string         `json:"response,omitempty" yaml:"response,omitempty"`
	Description string         `json:"description,omitempty" yaml:"description,omitempty"`
	Meta        map[string]any `json:"meta,omitempty" yaml:"meta,omitempty"`
}

type Legend struct {
	NodeKinds  map[string]NodeKind  `json:"node_kinds,omitempty" yaml:"node_kinds,omitempty"`
	EdgeLayers map[string]EdgeLayer `json:"edge_layers,omitempty" yaml:"edge_layers,omitempty"`
}

type NodeKind struct {
	Label string `json:"label,omitempty" yaml:"label,omitempty"`
	Color string `json:"color,omitempty" yaml:"color,omitempty"`
	Shape string `json:"shape,omitempty" yaml:"shape,omitempty"`
}

type EdgeLayer struct {
	Label          string `json:"label,omitempty" yaml:"label,omitempty"`
	Color          string `json:"color,omitempty" yaml:"color,omitempty"`
	Style          string `json:"style,omitempty" yaml:"style,omitempty"`
	DefaultVisible *bool  `json:"default_visible,omitempty" yaml:"default_visible,omitempty"`
}

type Anchor struct {
	Path    string      `json:"path" yaml:"path"`
	Symbols []string    `json:"symbols,omitempty" yaml:"symbols"`
	Lines   anchorLines `json:"lines,omitempty" yaml:"lines,omitempty"`
	Note    string      `json:"note,omitempty" yaml:"note"`
}

type anchorLines [][2]int

func (lines *anchorLines) UnmarshalJSON(data []byte) error {
	return lines.decode(func(value any) error { return json.Unmarshal(data, value) })
}

// Use the decoder callback so alias expansion is counted across the document.
func (lines *anchorLines) UnmarshalYAML(unmarshal func(any) error) error {
	return lines.decode(unmarshal)
}

func (lines *anchorLines) decode(unmarshal func(any) error) error {
	var spans [][]*int
	if err := unmarshal(&spans); err != nil {
		return err
	}
	out := make(anchorLines, 0, len(spans))
	for _, span := range spans {
		if len(span) != 2 || span[0] == nil || span[1] == nil {
			return errors.New("an anchor line interval requires exactly two integer endpoints")
		}
		out = append(out, [2]int{*span[0], *span[1]})
	}
	*lines = out
	return nil
}

type NodeRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"`
}

type ViewNode struct {
	Node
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
