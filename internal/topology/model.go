package topology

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
