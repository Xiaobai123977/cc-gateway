package topology

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
			found := slices.DeleteFunc(Diagnose(tree, ""), func(d Diagnostic) bool { return d.Code != "flow_dead_end" })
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

func TestLeafGranularityArchitectureAndCodeDiagnostics(t *testing.T) {
	for _, granularity := range []string{"leaf", "standard", ""} {
		t.Run(granularity, func(t *testing.T) {
			tree := &Topology{
				Granularity: granularity,
				Nodes: []Node{
					{ID: "root-code", Name: "Root", Kind: "code"},
					{ID: "root-flow", Name: "Receiver.Listen", Anchors: []Anchor{{Path: "receiver.go", Symbols: []string{"Receiver.Listen"}}}},
					{ID: "container", Name: "网关模块", Kind: "file", Children: []Node{
						{ID: "method", Name: "Receiver.Listen", Anchors: []Anchor{{Path: "receiver.go", Symbols: []string{"Receiver.Listen"}}}},
						{ID: "block", Name: "script.sh:2-7", Anchors: []Anchor{{Path: "script.sh", Lines: [][2]int{{2, 7}}}}},
						{ID: "small-file", Name: "helper.go", Kind: "file", Anchors: []Anchor{{Path: "helper.go"}}},
						{ID: "business", Name: "登录", Kind: "service", Anchors: []Anchor{{Path: "login.go"}}},
					}},
				},
				Edges: []Edge{{From: "external", To: "root-flow"}, {From: "external", To: "method"}},
			}
			want := []string{
				"business:isolated_node", "business:vague_summary", "container:vague_summary",
				"root-code:isolated_node", "root-code:vague_summary", "root-flow:flow_dead_end", "root-flow:vague_summary",
			}
			if granularity != "leaf" {
				want = append(want, "block:isolated_node", "block:vague_summary", "method:flow_dead_end", "method:vague_summary", "small-file:isolated_node", "small-file:vague_summary")
			}
			var got []string
			for _, diagnostic := range Diagnose(tree, "") {
				got = append(got, diagnostic.NodeID+":"+diagnostic.Code)
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("diagnostics = %v; want %v", got, want)
			}
		})
	}
}

func TestOptionalDynamicProbe(t *testing.T) {
	probed := &ProbeSpec{Status: "probed", Note: "curl returned HTTP 200"}
	unprobeable := &ProbeSpec{Status: "unprobeable", Note: "requires an interactive desktop"}
	for _, tt := range []struct {
		name string
		node Node
		edge Edge
	}{
		{name: "incoming", edge: Edge{From: "outside", To: "target", Layer: "wiring"}},
		{name: "outgoing", edge: Edge{From: "target", To: "outside"}},
		{name: "roundtrip", edge: Edge{From: "outside", To: "target", Direction: "roundtrip"}},
		{name: "legacy boundary", edge: Edge{From: "target", To: "external"}},
		{name: "explicit dynamic", node: Node{Meta: map[string]any{"dynamic": true}}},
		{name: "boolean required", node: Node{Meta: map[string]any{"dynamic": "true"}}},
		{name: "empty note", node: Node{Probe: &ProbeSpec{Status: "unprobeable", Note: " \t \n"}}, edge: Edge{From: "target", To: "outside"}},
		{name: "invalid status", node: Node{Probe: &ProbeSpec{Status: "pending", Note: "result"}}, edge: Edge{From: "target", To: "outside"}},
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
			matches := slices.DeleteFunc(Diagnose(tree, ""), func(d Diagnostic) bool { return d.Code != "invalid_probe" })
			if len(matches) != 0 {
				t.Fatalf("presentation data produced diagnostics: %+v", matches)
			}
		})
	}
}

func TestWholeFileLineLimitDocumentsAndDiagnostics(t *testing.T) {
	for _, fixture := range []struct {
		name, document string
		want           int
		invalid        bool
	}{
		{JSONFile, `{"nodes":[]}`, 400, false},
		{DirJSONFile, `{"nodes":[],"whole_file_line_limit":80}`, 80, false},
		{DirYAMLFile, "nodes: []\nwhole_file_line_limit: 2000\n", 2000, false},
		{JSONFile, `{"nodes":[],"whole_file_line_limit":79}`, 400, true},
		{YAMLFile, "nodes: []\nwhole_file_line_limit: 2001\n", 400, true},
	} {
		tree, err := readDocumentTopology(fixture.name, []byte(fixture.document))
		if err != nil || tree.EffectiveWholeFileLineLimit() != fixture.want {
			t.Fatalf("decode %s %q: tree=%+v, error=%v", fixture.name, fixture.document, tree, err)
		}
		got := Diagnose(tree, "")
		if fixture.invalid {
			if len(got) != 1 || got[0].Code != "invalid_whole_file_line_limit" {
				t.Fatalf("invalid limit should be diagnosed: %+v", got)
			}
		} else if len(got) != 0 {
			t.Fatalf("valid limit should produce no diagnostics: %+v", got)
		}
	}
}

func TestProbeDecoding(t *testing.T) {
	for _, tt := range []struct{ file, document string }{
		{JSONFile, `{"nodes":[{"id":"cli","name":"CLI","probe":{"status":"probed","note":"help exited 0"}}]}`},
		{YAMLFile, "nodes:\n  - id: cli\n    name: CLI\n    probe: {status: probed, note: help exited 0}\n"},
	} {
		tree := readDocument(t, tt.file, tt.document)
		if got := tree.Nodes[0].Probe; !got.Valid() || got.Note != "help exited 0" {
			t.Fatalf("decoded probe: %+v", got)
		}
	}
}

func TestSelfTopologyDiagnostics(t *testing.T) {
	tree, err := Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	if diagnostics := Diagnose(tree, "../.."); len(diagnostics) != 0 {
		t.Fatalf("self topology produced diagnostics: %+v", diagnostics)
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
		got := slices.DeleteFunc(Diagnose(tree, repo), func(d Diagnostic) bool { return d.Code != "unclaimed_sibling_file" })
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
	check(root, "src/pkg/foo_linux.go")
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
