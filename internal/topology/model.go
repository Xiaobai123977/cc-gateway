package topology

const (
	JSONFile = ".cc-topology.json"
	YAMLFile = ".cc-topology.yaml"
)

type Topology struct {
	Legend            Legend      `json:"legend,omitzero" yaml:"legend,omitempty"`
	Nodes             []Node      `json:"nodes" yaml:"nodes"`
	Edges             []Edge      `json:"edges,omitempty" yaml:"edges,omitempty"`
	Verify            *VerifySpec `json:"verify,omitempty" yaml:"verify,omitempty"`
	AuxiliaryPaths    []string    `json:"auxiliary_paths,omitempty" yaml:"auxiliary_paths,omitempty"`
	sourceDiagnostics []Diagnostic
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
	Path    string   `json:"path" yaml:"path"`
	Symbols []string `json:"symbols,omitempty" yaml:"symbols"`
	Note    string   `json:"note,omitempty" yaml:"note"`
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
}

type Contract struct {
	Node         Node     `json:"node"`
	Neighbors    []Node   `json:"neighbors,omitempty"`
	Edges        []Edge   `json:"edges,omitempty"`
	AllowedPaths []string `json:"allowed_paths"`
}
