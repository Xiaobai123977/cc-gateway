package topology

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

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
	tree, err := ReadSource(layoutTestSource{files: []string{filename}, data: map[string][]byte{filename: []byte(data)}})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestOpenGraphModel(t *testing.T) {
	tree := readDocument(t, DirJSONFile, `{
		"nodes":[{"id":"core","name":"Kernel","kind":"kernel","children":[{"id":"entry","name":"Entry","kind":"adapter","meta":{"ports":[80,443],"flags":{"read_only":false}}}],"code_anchors":[{"path":"src/**/cache?.go"}]},{"id":"peer","name":"Peer"}],
		"edges":[{"from":"peer","to":"entry","layer":"trace","direction":"roundtrip","response":"Reply"},{"from":"entry","to":"peer","layer":"custom","meta":{"status":"ok"}},{"from":"external","to":"entry"}]
	}`)
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	if e := tree.Edges[2]; e.ID != "external->entry@default#2" || e.Layer != "default" || e.Direction != "oneway" {
		t.Fatalf("defaults: %+v", e)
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
		{"legacy granularity", `{"nodes":[],"granularity":"leaf"}`, "unknown field"},
		{"legacy legend", `{"nodes":[],"legend":{}}`, "unknown field"},
		{"inline dependencies", `{"nodes":[],"dependencies":[]}`, "unknown field"},
		{"inline probe", `{"nodes":[{"id":"a","name":"A","probe":{}}]}`, "unknown field"},
		{"static ranges", `{"nodes":[{"id":"a","name":"A","code_anchors":[{"path":"a.go","lines":[[1,1]]}]}]}`, "unknown field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadSource(layoutTestSource{files: []string{DirJSONFile}, data: map[string][]byte{DirJSONFile: []byte(tc.document)}})
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("read: %v, want %q", err, tc.message)
			}
		})
	}
}

func TestLegacyRootTopologyIsIgnored(t *testing.T) {
	root := t.TempDir()
	layoutFile(t, root, ".cc-topology.json", `{"nodes":[]}`)
	layoutFile(t, root, ".cc-topology.yaml", "nodes: []\n")
	if _, err := Load(root); err != ErrMissing {
		t.Fatalf("legacy topology should be absent, got %v", err)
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
			var tree Topology
			if err := decodeFile([]byte(tc.document), &tree); err != nil {
				t.Fatal(err)
			}
			if err := tree.Validate(); err != nil {
				t.Fatal(err)
			}
			if diagnostics := Diagnose(&tree, ""); !slices.ContainsFunc(diagnostics, func(d Diagnostic) bool {
				return strings.Contains(d.Message, tc.message)
			}) {
				t.Fatalf("diagnostics: %v, want %q", diagnostics, tc.message)
			}
		})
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
				if len(tree.sourceFiles) < 2 {
					t.Fatal("expected repository shards")
				}
			} else {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				tree = readDocument(t, DirJSONFile, string(data))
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
	child.Anchors = []Anchor{{Path: "src/child.go",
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
		if anchor.Path != "src/child.go" || anchor.Note != "" || len(anchor.Symbols) != 0 ||
			contract.Node.Children[0].Anchors[0].Note != child.Anchors[0].Note ||
			!slices.Equal(child.Anchors[0].Symbols, []string{"Child"}) {
			t.Fatal("anchor folding should apply only to the prompt")
		}
	}
}
