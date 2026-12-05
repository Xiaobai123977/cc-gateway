package topology

import (
	"slices"
	"strings"
	"testing"
)

func TestTextSourceSpansIgnoreCommentAndQuotedDelimiters(t *testing.T) {
	for _, example := range []struct {
		path, source, symbol string
		span                 [2]int
		ignored              []int
	}{
		{"fixture.ts", "// header\nexport function ready() {\n  /* }\n    unused */\n  return '}';\n}\nconst fallback = 1;\n", "ready", [2]int{2, 6}, []int{1, 3, 4, 6}},
		{"fixture.py", "# header\nasync def ready(\n    value: int,\n):\n    # ignored\n    return value\n\nother = 1\n", "ready", [2]int{2, 6}, []int{1, 5, 7}},
		{"fixture.sh", "#!/bin/sh\nready() {\n  echo \"${value#prefix}\"\n}\n", "ready", [2]int{2, 4}, []int{1, 4}},
		{"fixture.ps1", "<# header\nunused #>\nfunction Test-Ready {\n  Write-Output '}'\n}\n", "Test-Ready", [2]int{3, 5}, []int{1, 2, 5}},
		{"fixture.js", "function unresolved() {\n  action();\n", "unresolved", [2]int{1, 1}, nil},
	} {
		t.Run(example.path, func(t *testing.T) {
			source := ParseSource(example.path, []byte(example.source))
			if got := source.SymbolSpans(example.symbol); !slices.Equal(got, [][2]int{example.span}) {
				t.Errorf("span=%v, want %v", got, example.span)
			}
			for _, line := range example.ignored {
				if source.Substantive[line-1] {
					t.Errorf("line %d unexpectedly substantive", line)
				}
			}
		})
	}
}

func TestGranularityAndAnchorLineDocuments(t *testing.T) {
	for _, document := range []struct{ name, data string }{
		{JSONFile, `{"granularity":"leaf","nodes":[{"id":"leaf","code_anchors":[{"path":"source.go","lines":[[1,2],[9,4]]}]}]}`},
		{YAMLFile, "granularity: leaf\nnodes:\n- id: leaf\n  code_anchors:\n  - path: source.go\n    lines: [[1, 2], [9, 4]]\n"},
	} {
		t.Run(document.name, func(t *testing.T) {
			tree, err := readDocumentTopology(document.name, []byte(document.data))
			if err != nil || !tree.IsLeafGranularity() {
				t.Fatalf("decode leaf topology: %v", err)
			}
			if lines := tree.Nodes[0].Anchors[0].Lines; !slices.Equal(lines, [][2]int{{1, 2}, {9, 4}}) {
				t.Fatalf("want line spans preserved including range for soft diagnostics; got %v", lines)
			}
			if _, err := readDocumentTopology(document.name, []byte(strings.Replace(document.data, "leaf", "invalid", 1))); err == nil {
				t.Fatal("recognized an invalid granularity")
			}
		})
	}
	for _, interval := range []string{`[]`, `[1]`, `[1,2,3]`, `[1,null]`, `null`} {
		document := `{"nodes":[{"id":"leaf","code_anchors":[{"path":"foo.go","lines":[` + interval + `]}]}]}`
		if _, err := readDocumentTopology(JSONFile, []byte(document)); err == nil {
			t.Errorf("accepted malformed interval %s", interval)
		}
	}
	for _, interval := range []string{`[]`, `[1]`, `[1,2,3]`, `[1,null]`} {
		document := "nodes:\n- id: leaf\n  code_anchors:\n  - path: foo.go\n    lines: [" + interval + "]\n"
		if _, err := readDocumentTopology(YAMLFile, []byte(document)); err == nil {
			t.Errorf("accepted malformed YAML interval %s", interval)
		}
	}
}

func TestAnchorFieldsDoNotBypassLegacyDecoder(t *testing.T) {
	document := `{"nodes":[{"id":"old","name":"Old","type":"process","inputs":[{"from":"external"}],"code_anchors":[{"path":"old.go"%s}]}]}`
	for _, test := range []struct {
		extra  string
		legacy bool
	}{
		{legacy: true},
		{extra: `,"lines":[[1,2]]`, legacy: true},
		{extra: `,"custom-field":"permissive-fallback"`},
	} {
		tree, err := readDocumentTopology(JSONFile, []byte(strings.Replace(document, "%s", test.extra, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if legacy := tree.Nodes[0].Kind == "process" && len(tree.Edges) == 1; legacy != test.legacy {
			t.Errorf("anchor fields %q: legacy=%v, want %v", test.extra, legacy, test.legacy)
		}
	}
}
