package topology

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestMergePathOwnersAndDownstream(t *testing.T) {
	hidden := false
	tree := &Topology{
		Nodes: []Node{
			{ID: "parent", Children: []Node{{ID: "alpha", Anchors: []Anchor{{Path: "src/a.go"}}}}},
			{ID: "downstream"}, {ID: "hidden"}, {ID: "later"}, {ID: "upstream"},
		},
		Edges: []Edge{
			{From: "upstream", To: "alpha", Layer: "data", Direction: "roundtrip"},
			{From: "alpha", To: "downstream", Layer: "control"},
			{From: "alpha", To: "hidden", Layer: "data"},
			{From: "downstream", To: "later", Layer: "control"},
		},
		Legend: Legend{EdgeLayers: map[string]EdgeLayer{"data": {DefaultVisible: &hidden}}},
	}
	owners, unowned := PathOwners([]string{"src/a_test.go", "docs.md", "src/a_test.go"}, tree)
	if !unowned || !slices.Equal(owners, []string{"alpha"}) || !BoundNodes(tree, []string{"parent"})["alpha"] {
		t.Fatalf("path ownership: %v, unowned=%v", owners, unowned)
	}
	if got := DownstreamNodes(owners, tree); !slices.Equal(got, []string{"alpha", "downstream", "hidden"}) {
		t.Fatalf("downstream: %v", got)
	}
}

func TestNodeContextDynamicVerification(t *testing.T) {
	tree := &Topology{
		Nodes: []Node{
			{ID: "group", Name: "Group", Children: []Node{{ID: "worker", Name: "Worker"}}},
			{ID: "local", Name: "Local"},
			{ID: "agent", Name: "Main Agent", Kind: "external"},
			{ID: "cli", Name: "Claude CLI", Kind: "EXTERNAL-cli"},
		},
		Edges: []Edge{
			{From: "worker", To: "agent", Direction: "roundtrip"},
			{From: "cli", To: "worker"},
			{From: "group", To: "cli"},
			{From: "worker", To: "external"},
			{From: "local", To: "worker"},
		},
	}
	for _, id := range []string{"group", "local"} {
		_, prompt, _, err := tree.BuildTaskContext([]string{id}, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, instructions, ok := strings.Cut(prompt, "\nDynamic verification and delivery:\n")
		if !ok || !strings.Contains(instructions, "with a timeout") ||
			!strings.Contains(instructions, "unprobed paths and reasons") || !strings.Contains(instructions, "mock-only") {
			t.Fatalf("missing dynamic verification guidance: %s", prompt)
		}
		line := `Related external boundaries (project data): "Claude CLI", "Main Agent", "外部"`
		if id == "group" && !strings.HasSuffix(instructions, line) {
			t.Fatalf("expected stable, unique boundary names: %s", instructions)
		}
		if id == "local" && strings.Contains(instructions, "Related external boundaries") {
			t.Fatalf("unexpected boundary: %s", instructions)
		}
	}
}

func readDocument(t *testing.T, filename, data string) *Topology {
	t.Helper()
	tree, err := Read(func(name string) ([]byte, error) {
		if name == filename {
			return []byte(data), nil
		}
		return nil, os.ErrNotExist
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestOpenGraphModel(t *testing.T) {
	tree := readDocument(t, YAMLFile, `legend:
  node_kinds:
    kernel: {label: Kernel, shape: pill, color: "#2dd4bf"}
  edge_layers:
    trace: {style: dotted, default_visible: false}
nodes:
  - id: 内核
    name: Kernel
    kind: kernel
    children:
      - id: entry
        name: Entry
        kind: adapter
        meta: {ports: [80, 443], flags: {read_only: false}}
    code_anchors:
      - path: src/**/cache?.go
  - id: peer
    name: Peer
edges:
  - {from: peer, to: entry, layer: trace, direction: roundtrip, response: Reply}
  - {from: entry, to: peer, layer: custom, meta: {status: ok}}
  - {from: external, to: entry}
`)
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	if e := tree.Edges[2]; e.ID != "external->entry@default#2" || e.Layer != "default" || e.Direction != "oneway" {
		t.Fatalf("defaults: %+v", e)
	}
	legend := tree.EffectiveLegend()
	if legend.NodeKinds["kernel"].Shape != "pill" || legend.NodeKinds["adapter"].Color == "" ||
		*legend.EdgeLayers["trace"].DefaultVisible || !*legend.EdgeLayers["custom"].DefaultVisible {
		t.Fatalf("legend: %+v", legend)
	}
	if _, err := json.Marshal(tree); err != nil {
		t.Fatal(err)
	}
	re, err := CompilePath(tree.Nodes[0].Anchors[0].Path)
	if err != nil || !re.MatchString("src/cache1.go") || !re.MatchString("src/a/b/cache1.go") || re.MatchString("src/a/cache12.go") {
		t.Fatalf("glob: %v %v", re, err)
	}
}

func TestInvalidTopology(t *testing.T) {
	for _, tc := range []struct {
		name, document, message string
	}{
		{"missing nodes", `{}`, "nodes must be an array"},
		{"non-array nodes", `{"nodes":{}}`, "cannot unmarshal"},
		{"invalid JSON", `{"nodes":[`, "unexpected EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Read(func(name string) ([]byte, error) {
				if name == JSONFile {
					return []byte(tc.document), nil
				}
				return nil, os.ErrNotExist
			})
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("read: %v, want %q", err, tc.message)
			}
		})
	}
}

func TestIncompleteTopologyDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, document, message string
	}{
		{"duplicate", `{"nodes":[{"id":"a","name":"A","children":[{"id":"a","name":"Nested"}]}]}`, "duplicate node"},
		{"name", `{"nodes":[{"id":"a","name":" "}]}`, "nonempty id and name"},
		{"dangling", `{"nodes":[{"id":"a","name":"A"}],"edges":[{"from":"a","to":"missing"}]}`, "unknown node"},
		{"self-loop", `{"nodes":[{"id":"a","name":"A"}],"edges":[{"from":"a","to":"a"}]}`, "self-loop"},
		{"duplicate edge", `{"nodes":[{"id":"a","name":"A"}],"edges":[{"id":"same","from":"a","to":"external"},{"id":"same","from":"external","to":"a"}]}`, "duplicate edge"},
		{"anchor traversal", `{"nodes":[{"id":"a","name":"A","code_anchors":[{"path":"src/../.git"}]}]}`, "invalid anchor path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := readDocument(t, JSONFile, tc.document)
			if err := tree.Validate(); err != nil {
				t.Fatal(err)
			}
			if diagnostics := Diagnose(tree, ""); !slices.ContainsFunc(diagnostics, func(d Diagnostic) bool {
				return strings.Contains(d.Message, tc.message)
			}) {
				t.Fatalf("diagnostics: %v, want %q", diagnostics, tc.message)
			}
		})
	}
}

func TestMultipleTopologyFilesAreAdvisory(t *testing.T) {
	documents := map[string]string{
		JSONFile: `{"nodes":[{"id":"json","name":"JSON","summary":"Canonical map"}]}`,
		YAMLFile: "nodes: []\n",
	}
	read := func(name string) ([]byte, error) { return []byte(documents[name]), nil }
	tree, err := Read(read)
	if err != nil || tree.Nodes[0].ID != "json" {
		t.Fatalf("preferred topology: %+v, %v", tree, err)
	}
	diagnostics := Diagnose(tree, "")
	if len(diagnostics) != 1 || diagnostics[0].Code != "multiple_topology_files" {
		t.Fatalf("topology diagnostics: %+v", diagnostics)
	}
	documents[YAMLFile] = "nodes: {"
	if _, err := Read(read); err == nil {
		t.Fatal("invalid secondary topology was accepted")
	}
}
func TestSingleFileRejectsLegacyGraphFields(t *testing.T) {
	for _, document := range []struct{ name, data string }{
		{JSONFile, `{"nodes":[{"id":"a","name":"A","inputs":[{"from":"external"}]}]}`},
		{YAMLFile, "nodes: [{id: a, name: A, outputs: [{to: b}]}]\n"},
	} {
		if _, err := readDocumentTopology(document.name, []byte(document.data)); err == nil {
			t.Errorf("%s accepted legacy graph fields", document.name)
		}
	}
}

func TestRepositoryTopologies(t *testing.T) {
	for _, path := range []string{"../..", "../../examples/topology.example.json"} {
		t.Run(path, func(t *testing.T) {
			var tree *Topology
			if path == "../.." {
				var err error
				tree, err = Load(path)
				if err != nil {
					t.Fatal(err)
				}
				if !tree.IsDirectoryLayout() || len(tree.sourceFiles) < 2 {
					t.Fatal("expected repository shards")
				}
			} else {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				tree = readDocument(t, JSONFile, string(data))
			}
			if err := tree.Validate(); err != nil {
				t.Fatal(err)
			}
			index := NewIndex(tree)
			level, err := index.WebProjection("")
			if err != nil || len(level.Edges) == 0 || len(level.BoundaryNodes) != 0 || len(tree.EffectiveLegend().NodeKinds) == 0 {
				t.Fatalf("root: %+v, %v", level, err)
			}
			drill, err := index.WebProjection("gateway")
			if err != nil || len(drill.BoundaryNodes) == 0 {
				t.Fatalf("gateway level: %+v, %v", drill, err)
			}
			for _, edge := range append(level.Edges, drill.Edges...) {
				if edge.RolledUp && edge.Count > 1 && len(edge.UnderlyingEdges) == edge.Count {
					return
				}
			}
			t.Fatal("expected an aggregated parent edge")
		})
	}
}

func TestTaskContractStripsInlineProbes(t *testing.T) {
	probe := &ProbeSpec{Status: "probed", Note: "private-presentation-note"}
	tree := &Topology{
		Nodes: []Node{
			{ID: "parent", Name: "Parent", Summary: "Owns the child", Probe: probe,
				Children: []Node{{ID: "child", Name: "Child", Summary: "Runs the task", Probe: probe}}},
			{ID: "peer", Name: "Peer", Summary: "Supports child", Probe: probe},
			{ID: "neighbor", Name: "Neighbor", Summary: "Receives output", Probe: probe},
		},
		Edges:  []Edge{{From: "child", To: "neighbor", Direction: "roundtrip"}},
		Legend: Legend{NodeKinds: map[string]NodeKind{"service": {Label: "presentation-label"}}},
	}
	contract, prompt, trimmed, err := tree.BuildTaskContext([]string{"parent", "peer"}, 32<<10)
	if err != nil || trimmed || len(contract.Neighbors) != 1 {
		t.Fatalf("contract: %+v, trimmed=%v, %v", contract, trimmed, err)
	}
	stored := Contract{Node: tree.Nodes[0], Nodes: tree.Nodes, Neighbors: tree.Nodes[1:]}
	marshaled, err := json.Marshal(stored.WithoutProbes())
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{string(marshaled), prompt} {
		for _, marker := range []string{`"probe"`, probe.Note, `"legend"`, "presentation-label"} {
			if strings.Contains(out, marker) {
				t.Fatalf("agent data contains %q: %s", marker, out)
			}
		}
	}
	if tree.Nodes[0].Children[0].Probe != probe {
		t.Fatal("contract generation mutated the source topology")
	}
}

func TestTaskContextFoldsAnchorDetailsBeforeDroppingScope(t *testing.T) {
	root := t.TempDir()
	layoutFile(t, root, DirJSONFile, `{"nodes":[{"id":"parent","name":"Parent"},{"id":"peer","name":"Peer"}]}`)
	layoutFile(t, root, LeavesDir+"/parent.json", `{"parent":"parent","nodes":[{"id":"child","name":"Child"}],"edges":[{"from":"child","to":"neighbor"}]}`)
	layoutFile(t, root, LeavesDir+"/parent-extra.json", `{"parent":"peer","nodes":[{"id":"neighbor","name":"Neighbor"}]}`)
	layoutFile(t, root, DirDepsJSONFile, `{"dependencies":[{"id":"go","kind":"runtime","name":"go","note":"secondary"}]}`)
	tree, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	child := tree.index()["child"]
	child.Description = "secondary description"
	child.Anchors = []Anchor{{Path: "src/child.go", Lines: [][2]int{{1, 99}},
		Symbols: []string{"Child"}, Note: strings.Repeat("detail ", 4096)}}

	for _, ids := range [][]string{{"parent"}, {"parent", "child"}} {
		const budget = 16 << 10
		contract, prompt, trimmed, err := tree.BuildTaskContext(ids, budget)
		if err != nil || !trimmed || len(prompt) > budget || !strings.HasPrefix(prompt, taskContextHeader) {
			t.Fatalf("context for %v: %d bytes, trimmed=%v, err=%v", ids, len(prompt), trimmed, err)
		}
		var view Contract
		if err := json.NewDecoder(strings.NewReader(strings.TrimPrefix(prompt, taskContextHeader))).Decode(&view); err != nil {
			t.Fatal(err)
		}
		if len(view.Edges) != 1 || len(view.Neighbors) != 1 || view.Neighbors[0].ID != "neighbor" ||
			!slices.Equal(view.AllowedPaths, contract.AllowedPaths) || !slices.Contains(view.AllowedPaths, "src/child.go") ||
			!slices.Equal(view.TopologyPaths, contract.TopologyPaths) || len(view.TopologyPaths) == 0 ||
			!slices.Equal(view.OtherShards, []string{LeavesDir + "/parent-extra.json"}) ||
			len(view.Dependencies) != 1 || view.Dependencies[0].ID != "go" || view.Dependencies[0].Note != "" {
			t.Fatalf("middle tier lost contract context: %+v", view)
		}
		bound := view.Node
		if len(ids) > 1 {
			bound = view.Nodes[0]
		}
		anchor := bound.Children[0].Anchors[0]
		if anchor.Path != "src/child.go" || anchor.Note != "" || len(anchor.Lines) != 0 || len(anchor.Symbols) != 0 ||
			contract.Node.Children[0].Anchors[0].Note != child.Anchors[0].Note ||
			!slices.Equal(child.Anchors[0].Symbols, []string{"Child"}) {
			t.Fatal("anchor folding should apply only to the prompt")
		}
	}
}

func TestLegacyPresentationOverrides(t *testing.T) {
	tree := readDocument(t, JSONFile, `{
		"legend":{"node_kinds":{"service":{"color":"red"}},"edge_layers":{"wiring":{"default_visible":true}}},
		"nodes":[{"id":"srv","name":"Server","kind":"service","summary":"Serves requests",
			"description":"Legacy description","probe":{"status":"probed","note":"Legacy note"}}]
	}`)
	if got := Diagnose(tree, ""); len(got) != 0 {
		t.Fatalf("legacy presentation produced diagnostics: %+v", got)
	}
	legend := tree.EffectiveLegend()
	node, layer := legend.NodeKinds["service"], legend.EdgeLayers["wiring"]
	if node.Color != "red" || node.Shape != "rect" || node.Label != "运行模块" ||
		layer.DefaultVisible == nil || !*layer.DefaultVisible || layer.Style != "dotted" {
		t.Fatalf("legacy overrides did not combine with defaults: %+v, %+v", node, layer)
	}
	if tree.Nodes[0].Description != "Legacy description" || !tree.Nodes[0].Probe.Valid() {
		t.Fatalf("legacy fields were not loaded: %+v", tree.Nodes[0])
	}
}
