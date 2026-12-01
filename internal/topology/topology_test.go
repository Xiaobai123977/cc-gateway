package topology

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func example(t *testing.T) *Topology {
	t.Helper()
	tree, err := Read(func(name string) ([]byte, error) {
		if name != JSONFile {
			return nil, os.ErrNotExist
		}
		return os.ReadFile("../../examples/topology.example.json")
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestTopologyValidationAndSlice(t *testing.T) {
	tree := example(t)
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	root, err := tree.View("", 1, nil)
	if err != nil || len(root) != 1 || !root[0].HasChildren || len(root[0].Children) != 0 {
		t.Fatalf("root: %+v %v", root, err)
	}
	view, err := tree.View("runner", 2, func(id string) bool { return id == "parser" })
	if err != nil || len(view) != 1 || len(view[0].Children) != 1 || !view[0].Children[0].Occupied || len(view[0].Upstream) != 2 || view[0].Downstream[0].ID != "history" {
		t.Fatalf("slice: %+v %v", view, err)
	}
	contract, prompt, err := tree.BuildNodeContext("runner")
	if err != nil || len(contract.AllowedPaths) != 4 || len(contract.Neighbors) != 3 || strings.Contains(prompt, "StreamJSON") {
		t.Fatalf("contract: %+v %v", contract, err)
	}
}

func TestInvalidTopology(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		edit          func(*Topology)
	}{
		{"dangling", "unknown node", func(t *Topology) { t.Nodes[0].Outputs[0].To = "missing" }},
		{"duplicate", "duplicate node", func(t *Topology) { t.Nodes[0].Children[0].ID = "gateway" }},
		{"store process descendant", "cannot contain process descendant", func(t *Topology) {
			t.Nodes[0].Children[1].Children = []Node{{ID: "group", Type: "store", Name: "Group", Description: "Storage", Children: []Node{{ID: "new", Type: "process", Name: "New", Description: "Process"}}}}
		}},
		{"invalid edge kind", "invalid kind", func(t *Topology) { t.Nodes[0].Inputs[0].Kind = "other" }},
		{"invalid auxiliary", "auxiliary_paths[0]", func(t *Topology) { t.AuxiliaryPaths = []string{"../go.sum"} }},
		{"process transform", "requires transform", func(t *Topology) { t.Nodes[0].Transform = nil }},
		{"path traversal", "invalid anchor path", func(t *Topology) { t.Nodes[0].Anchors = []Anchor{{Path: "src/../.git"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := example(t)
			tc.edit(tree)
			if err := tree.Validate(); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("validate: %v", err)
			}
		})
	}
}

func TestStoreGroupingAndWiring(t *testing.T) {
	tree := example(t)
	root := &tree.Nodes[0]
	history := &root.Children[1]
	history.Children = []Node{{ID: "archive", Name: "Archive", Type: "store", Description: "Archived events", Anchors: []Anchor{{Path: "archive.json"}}}}
	history.Children[0].Verify = &VerifySpec{Steps: []VerifyStep{{Name: "archive fixture", Argv: []string{"go", "test"}}}}
	root.Outputs = append(root.Outputs, Output{To: "archive", Schema: "Handle", Description: "Inject storage handle", Kind: EdgeWiring})
	history.Children[0].Inputs = []Input{{From: root.ID, Schema: "Handle", Description: "Receive storage handle", Kind: EdgeWiring}}
	tree.AuxiliaryPaths = []string{"go.sum", "docs/**"}
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	view, err := tree.View("archive", 1, nil)
	if err != nil || len(view) != 1 || len(view[0].Upstream) != 0 || len(view[0].Inputs) != 1 {
		t.Fatalf("wiring visibility: %+v, %v", view, err)
	}
	contract, prompt, err := tree.BuildNodeContext("history")
	if err != nil || strings.Contains(prompt, "go.sum") || !strings.Contains(prompt, "archive.json") || len(contract.Neighbors) == 0 {
		t.Fatalf("group contract: %+v %v", contract, err)
	}
	if paths := tree.UndeclaredStores(*history); len(paths) != 0 {
		t.Fatalf("selected group should permit its stores: %v", paths)
	}
	for _, warning := range Lint(tree) {
		if warning.Edge != nil && (warning.Edge.From == "archive" || warning.Edge.To == "archive") {
			t.Fatalf("wiring must not imply a data edge: %+v", warning)
		}
	}
	history.Verify = history.Children[0].Verify
	if err := tree.Validate(); err == nil || !strings.Contains(err.Error(), "store group") {
		t.Fatalf("accepted a verification plan on a store group: %v", err)
	}
}

func TestYAMLAndGlob(t *testing.T) {
	dir := t.TempDir()
	input := "nodes:\n  - id: cache\n    type: store\n    name: Cache\n    description: Cached values\n    code_anchors:\n      - path: src/**/cache?.go\n"
	if err := os.WriteFile(filepath.Join(dir, YAMLFile), []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	tree, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	re, err := CompilePath(tree.Nodes[0].Anchors[0].Path)
	if err != nil || !re.MatchString("src/cache1.go") || !re.MatchString("src/a/b/cache1.go") || re.MatchString("src/a/cache12.go") {
		t.Fatalf("glob: %v %v", re, err)
	}
}
