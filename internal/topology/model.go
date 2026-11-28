package topology

const (
	JSONFile = ".cc-topology.json"
	YAMLFile = ".cc-topology.yaml"
)

type Topology struct {
	Nodes  []Node      `json:"nodes" yaml:"nodes"`
	Verify *VerifySpec `json:"verify,omitempty" yaml:"verify"`
}

type Node struct {
	ID          string      `json:"id" yaml:"id"`
	Name        string      `json:"name" yaml:"name"`
	Type        string      `json:"type" yaml:"type"`
	Description string      `json:"description" yaml:"description"`
	Inputs      []Input     `json:"inputs,omitempty" yaml:"inputs"`
	Transform   *Transform  `json:"transform,omitempty" yaml:"transform"`
	Outputs     []Output    `json:"outputs,omitempty" yaml:"outputs"`
	Anchors     []Anchor    `json:"code_anchors,omitempty" yaml:"code_anchors"`
	Verify      *VerifySpec `json:"verify,omitempty" yaml:"verify"`
	Children    []Node      `json:"children,omitempty" yaml:"children"`
}

type Input struct {
	From        string `json:"from" yaml:"from"`
	Schema      string `json:"schema" yaml:"schema"`
	Description string `json:"description" yaml:"description"`
}

type Output struct {
	To          string `json:"to" yaml:"to"`
	Schema      string `json:"schema" yaml:"schema"`
	Description string `json:"description" yaml:"description"`
}

type Transform struct {
	Summary     string   `json:"summary" yaml:"summary"`
	Constraints []string `json:"constraints,omitempty" yaml:"constraints"`
}

type Anchor struct {
	Path    string   `json:"path" yaml:"path"`
	Symbols []string `json:"symbols,omitempty" yaml:"symbols"`
	Note    string   `json:"note,omitempty" yaml:"note"`
}

type NodeRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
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
	AllowedPaths []string `json:"allowed_paths"`
}
