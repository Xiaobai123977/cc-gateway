package topology

import "testing"

func TestProbeDocumentRejectsUnknownFields(t *testing.T) {
	for _, data := range []string{
		`{"nodes":{"worker":{"status":"probed","note":"ok"}},"warnings":{}}`,
		`{"nodes":{"worker":{"status":"probed","note":"ok","extra":true}}}`,
		`{"checks":[{"name":"test","status":"passed","extra":1}]}`,
		`{"passes":{"a.go":{"note":"ok","extra":true}}}`,
	} {
		if got := DecodeProbeDocument([]byte(data)); got.Nodes != nil || got.Checks != nil || got.Passes != nil {
			t.Errorf("accepted unknown field in %s", data)
		}
		if _, err := DecodeProbeDocumentStrict([]byte(data)); err == nil {
			t.Errorf("strict decode accepted unknown field in %s", data)
		}
	}
}

func TestProbeDocumentChecksAndPasses(t *testing.T) {
	raw := `{
		"nodes": {"worker": {"status": "probed", "note": "checked locally"}},
		"checks": [
			{"name": "go test", "status": "passed", "note": "all green"},
			{"name": "e2e", "status": "untested", "note": "no docker"},
			{"name": "lint", "status": "failed", "note": "1 warning"}
		],
		"passes": {
			"legacy.txt": {"kind": "unowned_file", "note": "Owned externally"},
			"blank.txt": {"note": "   "}
		}
	}`
	doc, err := DecodeProbeDocumentStrict([]byte(raw))
	if err != nil {
		t.Fatalf("strict decode: %v", err)
	}
	if !doc.Nodes["worker"].Valid() || len(doc.Checks) != 3 {
		t.Fatalf("unexpected probe doc: %+v", doc)
	}
	for _, c := range doc.Checks {
		if !c.Valid() {
			t.Fatalf("expected valid check: %+v", c)
		}
	}
	if (CheckEntry{Name: "", Status: "passed"}).Valid() || (CheckEntry{Name: "x", Status: "skipped"}).Valid() {
		t.Fatal("accepted invalid check entry")
	}
	if !doc.Passes["legacy.txt"].Valid() || doc.Passes["blank.txt"].Valid() || (*PassEntry)(nil).Valid() {
		t.Fatalf("pass validation mismatch: %+v", doc.Passes)
	}
}

func TestMergeProbeDocuments(t *testing.T) {
	base := ProbeDocument{
		Nodes:  map[string]*ProbeSpec{"a": {Status: "probed", Note: "base-a"}},
		Checks: []CheckEntry{{Name: "base-test", Status: "passed", Note: "ok"}},
		Passes: map[string]*PassEntry{"x.go": {Note: "base-pass"}},
	}
	ours := ProbeDocument{
		Nodes: map[string]*ProbeSpec{
			"a": {Status: "probed", Note: "base-a"},
			"b": {Status: "probed", Note: "ours-b"},
		},
		Checks: []CheckEntry{
			{Name: "base-test", Status: "passed", Note: "ok"},
			{Name: "ours-test", Status: "passed", Note: "green"},
		},
		Passes: map[string]*PassEntry{"x.go": {Note: "base-pass"}, "y.go": {Note: "ours-pass"}},
	}
	theirs := ProbeDocument{
		Nodes: map[string]*ProbeSpec{
			"a": {Status: "probed", Note: "base-a"},
			"c": {Status: "unprobeable", Note: "theirs-c"},
		},
		Checks: []CheckEntry{
			{Name: "base-test", Status: "passed", Note: "ok"},
			{Name: "theirs-test", Status: "passed", Note: "green"},
		},
		Passes: map[string]*PassEntry{"x.go": {Note: "base-pass"}, "z.go": {Note: "theirs-pass"}},
	}
	merged, ok := MergeProbeDocuments(base, ours, theirs)
	if !ok {
		t.Fatal("expected disjoint probe documents to merge cleanly")
	}
	if len(merged.Nodes) != 3 || merged.Nodes["b"].Note != "ours-b" || merged.Nodes["c"].Note != "theirs-c" {
		t.Fatalf("unexpected merged nodes: %+v", merged.Nodes)
	}
	if len(merged.Passes) != 3 || merged.Passes["y.go"].Note != "ours-pass" || merged.Passes["z.go"].Note != "theirs-pass" {
		t.Fatalf("unexpected merged passes: %+v", merged.Passes)
	}
	if len(merged.Checks) != 3 || merged.Checks[1].Name != "ours-test" || merged.Checks[2].Name != "theirs-test" {
		t.Fatalf("unexpected merged checks: %+v", merged.Checks)
	}

	// Conflicting edits to the same node must fail and fall back to conflict.
	theirs.Nodes["b"] = &ProbeSpec{Status: "probed", Note: "theirs-conflict-b"}
	if _, ok := MergeProbeDocuments(base, ours, theirs); ok {
		t.Fatal("expected conflicting edits to the same node key to fail merge")
	}
}

func TestNavigationCard(t *testing.T) {
	tree := &Topology{
		Nodes: []Node{{
			ID: "mod", Name: "模块A", Summary: "核心模块", Constraints: []string{"不可持锁调用外部命令"},
			Children: []Node{{
				ID: "mod-leaf", Name: "叶子",
				Anchors: []Anchor{{Path: "pkg/a.go", Symbols: []string{"Hello"}}},
			}},
		}},
		Edges: []Edge{{From: "mod-leaf", To: "ext", Direction: "out"}},
		Dependencies: []Dependency{{ID: "dep-1", Kind: "cli", Name: "git", Consumers: []string{"mod"}}},
	}
	idx := NewIndex(tree)
	probes := ProbeDocument{Nodes: map[string]*ProbeSpec{"mod": {Status: "probed", Note: "ok"}}}
	card := idx.NavigationCard([]string{"mod"}, probes, func(id string) bool { return id == "mod" })
	for _, want := range []string{
		"- mod (模块A) [occupied by another task]: 核心模块",
		"constraints: 不可持锁调用外部命令",
		"assets: 1 files, 1 edges, 1 deps, probe: probed",
		"inspect: worker topology --mode node --node-id mod",
	} {
		if !contains(card, want) {
			t.Fatalf("NavigationCard missing %q:\n%s", want, card)
		}
	}
	if got := idx.NavigationCard([]string{"missing"}, ProbeDocument{}, nil); got != "" {
		t.Fatalf("expected empty card for missing node, got %q", got)
	}
}

func TestDecodeProbeDocumentStrictShowsFormatExample(t *testing.T) {
	_, err := DecodeProbeDocumentStrict([]byte(`{"passes":["bad"]}`))
	if err == nil || !contains(err.Error(), `"passes":{"<target>":{"note":"..."}}`) {
		t.Fatalf("expected format hint in error, got: %v", err)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || len(s) >= len(sub) && indexOf(s, sub) >= 0
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
