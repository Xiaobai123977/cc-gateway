package topology

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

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
			if diagnostics := Diagnose(&tree); !slices.ContainsFunc(diagnostics, func(d Diagnostic) bool {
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
			level := index.Overview(nil, ProbeDocument{})
			if len(level.Nodes) == 0 || len(level.Edges) == 0 {
				t.Fatalf("overview: %+v", level)
			}
			for _, edge := range level.Edges {
				if edge.Count > 1 {
					return
				}
			}
			t.Fatal("expected an aggregated parent edge")
		})
	}
}
