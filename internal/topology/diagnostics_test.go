package topology

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestFlowDeadEnd(t *testing.T) {
	for _, tt := range []struct {
		name     string
		node     Node
		incoming Edge
		other    []Edge
		warn     bool
	}{
		{name: "oneway", incoming: Edge{Layer: "data", Direction: "oneway"}, warn: true},
		{name: "default direction and layer", warn: true},
		{name: "roundtrip", incoming: Edge{Layer: "data", Direction: "roundtrip"}},
		{name: "outgoing roundtrip", incoming: Edge{Layer: "data"}, other: []Edge{{From: "target", To: "external", Layer: "data", Direction: "roundtrip"}}},
		{name: "store", node: Node{Kind: "KV-STORE"}},
		{name: "storage", node: Node{Kind: "BlobStorage"}},
		{name: "external", node: Node{Kind: "external-client"}},
		{name: "sink kind", node: Node{Kind: "EventSink"}},
		{name: "sink metadata", node: Node{Meta: map[string]any{"sink": true}}},
		{name: "string is not a sink marker", node: Node{Meta: map[string]any{"sink": "true"}}, warn: true},
		{name: "parent", node: Node{Children: []Node{{ID: "child", Name: "Child"}}}},
		{name: "wiring excluded", incoming: Edge{Layer: "wiring"}, other: []Edge{{From: "external", To: "peer", Layer: "data"}}},
		{name: "observe excluded", incoming: Edge{Layer: "observe"}, other: []Edge{{From: "external", To: "peer", Layer: "data"}}},
		{name: "custom layer fallback", incoming: Edge{Layer: "events"}, warn: true},
		{name: "only data counts", incoming: Edge{Layer: "data"}, other: []Edge{{From: "target", To: "external", Layer: "observe"}}, warn: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.node.ID, tt.node.Name = "target", "Target"
			tt.node.Probe = &ProbeSpec{Status: "probed", Note: "test fixture"}
			tt.incoming.From, tt.incoming.To = "external", "target"
			tree := &Topology{
				Nodes: []Node{tt.node, {ID: "peer", Name: "Peer", Kind: "external"}},
				Edges: append([]Edge{tt.incoming}, tt.other...),
			}
			if err := tree.Validate(); err != nil {
				t.Fatal(err)
			}
			found := Diagnose(tree, "")
			if !tt.warn {
				if len(found) != 0 {
					t.Fatalf("unexpected diagnostics: %+v", found)
				}
				return
			}
			if len(found) != 1 || found[0].Code != "flow_dead_end" || found[0].NodeID != "target" ||
				found[0].Message == "" || len(found[0].Paths) != 0 {
				t.Fatalf("flow diagnostics: %+v", found)
			}
		})
	}
}

func TestMissingDynamicProbe(t *testing.T) {
	probed := &ProbeSpec{Status: "probed", Note: "curl returned HTTP 200"}
	unprobeable := &ProbeSpec{Status: "unprobeable", Note: "requires an interactive desktop"}
	for _, tt := range []struct {
		name     string
		node     Node
		edge     Edge
		boundary string
		warn     bool
	}{
		{name: "incoming", edge: Edge{From: "outside", To: "target", Layer: "wiring"}, boundary: "Claude CLI", warn: true},
		{name: "outgoing", edge: Edge{From: "target", To: "outside"}, boundary: "Claude CLI", warn: true},
		{name: "roundtrip", edge: Edge{From: "outside", To: "target", Direction: "roundtrip"}, boundary: "Claude CLI", warn: true},
		{name: "legacy boundary", edge: Edge{From: "target", To: "external"}, boundary: "外部", warn: true},
		{name: "explicit dynamic", node: Node{Meta: map[string]any{"dynamic": true}}, warn: true},
		{name: "boolean required", node: Node{Meta: map[string]any{"dynamic": "true"}}},
		{name: "empty note", node: Node{Probe: &ProbeSpec{Status: "unprobeable", Note: " \t \n"}}, edge: Edge{From: "target", To: "outside"}, boundary: "Claude CLI", warn: true},
		{name: "invalid status", node: Node{Probe: &ProbeSpec{Status: "pending", Note: "result"}}, edge: Edge{From: "target", To: "outside"}, boundary: "Claude CLI", warn: true},
		{name: "probed", node: Node{Probe: probed}, edge: Edge{From: "target", To: "outside"}},
		{name: "unprobeable", node: Node{Probe: unprobeable}, edge: Edge{From: "target", To: "outside"}},
		{name: "internal peer", edge: Edge{From: "target", To: "internal"}},
		{name: "external node", node: Node{Kind: "EXTERNAL-client"}, edge: Edge{From: "target", To: "outside"}},
		{name: "store node", node: Node{Kind: "KV-STORE"}, edge: Edge{From: "outside", To: "target"}},
		{name: "storage node", node: Node{Kind: "blob-STORAGE"}, edge: Edge{From: "outside", To: "target"}},
		{name: "parent", node: Node{Children: []Node{{ID: "child", Name: "Child"}}}, edge: Edge{From: "outside", To: "target"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.node.ID, tt.node.Name = "target", "Target"
			tree := &Topology{
				Nodes: []Node{tt.node, {ID: "outside", Name: "Claude CLI", Kind: "external-cli"}, {ID: "internal", Name: "Internal"}},
			}
			if tt.edge.From != "" {
				tree.Edges = []Edge{tt.edge}
			}
			if err := tree.Validate(); err != nil {
				t.Fatal(err)
			}
			matches := slices.DeleteFunc(Diagnose(tree, ""), func(d Diagnostic) bool { return d.Code != "missing_dynamic_probe" })
			if !tt.warn {
				if len(matches) != 0 {
					t.Fatalf("unexpected diagnostics: %+v", matches)
				}
				return
			}
			if len(matches) != 1 || matches[0].NodeID != "target" ||
				!strings.Contains(matches[0].Message, tt.boundary) || !strings.Contains(matches[0].Message, "probe.note") {
				t.Fatalf("missing probe diagnostics: %+v", matches)
			}
		})
	}
}

func TestProbeDecoding(t *testing.T) {
	for _, tt := range []struct{ file, document string }{
		{JSONFile, `{"nodes":[{"id":"cli","name":"CLI","probe":{"status":"probed","note":"help exited 0"}}]}`},
		{YAMLFile, "nodes:\n  - id: cli\n    name: CLI\n    probe: {status: probed, note: help exited 0}\n"},
		{YAMLFile, "nodes:\n  - id: cli\n    type: process\n    name: CLI\n    probe: {status: probed, note: help exited 0}\n"},
	} {
		tree := readDocument(t, tt.file, tt.document)
		if got := tree.Nodes[0].Probe; !got.valid() || got.Note != "help exited 0" {
			t.Fatalf("decoded probe: %+v", got)
		}
	}
}

func TestRepositoryProbeDeclarations(t *testing.T) {
	tree, err := Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, d := range Diagnose(tree, "../..") {
		if d.Code == "missing_dynamic_probe" {
			t.Errorf("%s: %s", d.NodeID, d.Message)
		}
	}
}

func TestUnclaimedSiblingFile(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "src", "pkg")
	if err := os.MkdirAll(filepath.Join(pkg, "foo_directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"foo.go", "foo_linux.go", "foo_test.go", "foo.spec.js", "foobar.go"} {
		if err := os.WriteFile(filepath.Join(pkg, file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	tree := &Topology{Nodes: []Node{
		{ID: "group", Name: "Group", Children: []Node{
			{ID: "foo", Name: "Foo", Anchors: []Anchor{{Path: "src/pkg/foo.go"}, {Path: "src/pkg/foo.go"}}},
		}},
		{ID: "peer", Name: "Peer"},
	}}
	check := func(repo string, want ...string) {
		t.Helper()
		if err := tree.Validate(); err != nil {
			t.Fatal(err)
		}
		got := Diagnose(tree, repo)
		if len(want) == 0 {
			if len(got) != 0 {
				t.Fatalf("unexpected diagnostics: %+v", got)
			}
			return
		}
		if len(got) != 1 || got[0].Code != "unclaimed_sibling_file" || got[0].NodeID != "foo" ||
			got[0].Message == "" || !reflect.DeepEqual(got[0].Paths, want) {
			t.Fatalf("got %+v, want %v", got, want)
		}
	}
	check(root, "src/pkg/foo.spec.js", "src/pkg/foo_linux.go", "src/pkg/foo_test.go")
	check("")
	check(filepath.Join(root, "missing"))

	tree.Nodes[1].Anchors = []Anchor{{Path: "src/pkg/foo_test.go"}}
	tree.AuxiliaryPaths = []string{"src/**/foo_*.go", "src/pkg/foo.spec.js"}
	check(root)

	tree.AuxiliaryPaths = []string{"src/pkg/foo.spec.js", "src/pkg/foo_linux.go"}
	check(root)
	tree.AuxiliaryPaths = nil
	tree.Nodes[1].Anchors = nil
	tree.Nodes[0].Children[0].Anchors = []Anchor{{Path: "src/pkg/foo*.go"}}
	check(root)
}
