package topology

import (
	"slices"
	"testing"
)

func TestGoSymbolSpansUsePhysicalLines(t *testing.T) {
	const code = `package demo

type Box[T any] struct{}
const (
	first = 1
	second = 2
)
var _, value = 1, 2
//line hidden.go:100
func (b *Box[T]) Get() int {
	return value
}
`
	source := ParseSource("box.go", []byte(code))
	for symbol, interval := range map[string][2]int{
		"Box": {3, 3}, "first": {5, 5}, "second": {6, 6}, "value": {8, 8}, "Box.Get": {10, 12},
	} {
		if spans := source.SymbolSpans(symbol); !slices.Equal(spans, [][2]int{interval}) {
			t.Errorf("%s: %v, want %v", symbol, spans, interval)
		}
	}
	if spans := source.SymbolSpans("_"); len(spans) != 0 {
		t.Fatalf("blank identifier projected: %v", spans)
	}
	if got := source.SymbolAt(11); got != "Box.Get" {
		t.Fatalf("qualified method: %q", got)
	}
}

func TestTextSymbolSpansIgnoreCommentsAndStrings(t *testing.T) {
	for _, test := range []struct {
		name, code, symbol string
	}{
		{"code.ts", "// function fake() {}\nexport function Handler() {\n  return \"}\";\n}\n", "Handler"},
		{"code.py", "# def fake():\ndef handler():\n    return '}'\n\nprint(handler())\n", "handler"},
		{"code.rs", "// fn fake() {}\npub fn handler<'a>(value: &'a str) {\n  println!(\"{}\", value);\n}\n", "handler"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := ParseSource(test.name, []byte(test.code))
			end := 4
			if test.name == "code.py" {
				end = 3
			}
			if spans := source.SymbolSpans(test.symbol); !slices.Equal(spans, [][2]int{{2, end}}) {
				t.Fatalf("%s: %v", test.symbol, spans)
			}
			if spans := source.SymbolSpans("fake"); len(spans) != 0 {
				t.Fatalf("comment projected: %v", spans)
			}
		})
	}
}

func TestQueryProjectsSymbolsFromCurrentSource(t *testing.T) {
	index := NewIndex(&Topology{Nodes: []Node{{
		ID: "entry", Name: "Entry",
		Anchors: []Anchor{{Path: "main.go", Symbols: []string{"run"}}},
	}}})
	for _, move := range []int{0, 1} {
		code := "package main\n" + []string{"", "\n"}[move] + "func run() {\n}\n"
		load := func(string) (*Source, error) { return ParseSource("main.go", []byte(code)), nil }
		detail, err := index.Query(QueryOptions{Mode: "node", NodeID: "entry"}, nil, load, ProbeDocument{})
		want := SymbolLocation{Symbol: "run", StartLine: 2 + move, EndLine: 3 + move}
		if err != nil || detail.Node == nil || len(detail.Node.Anchors) != 1 ||
			!slices.Equal(detail.Node.Anchors[0].SymbolLocations, []SymbolLocation{want}) {
			t.Fatalf("node projection: %+v, %v", detail.Node, err)
		}
		for _, options := range []QueryOptions{
			{Mode: "lookup", Symbol: "run"},
			{Mode: "lookup", Path: "main.go", Line: want.EndLine},
		} {
			result, err := index.Query(options, nil, load, ProbeDocument{})
			if err != nil || len(result.Matches) != 1 || result.Matches[0].MatchedLines != [2]int{want.StartLine, want.EndLine} {
				t.Fatalf("lookup projection: %+v, %v", result.Matches, err)
			}
		}
	}
}

func TestLookupProjectsGlobAnchorForConcretePath(t *testing.T) {
	index := NewIndex(&Topology{Nodes: []Node{{
		ID: "routes", Name: "Routes",
		Anchors: []Anchor{{Path: "api/*.go", Symbols: []string{"route"}}},
	}}})
	var reads int
	load := func(name string) (*Source, error) {
		reads++
		if name != "api/routes.go" {
			t.Fatalf("unexpected source read %q", name)
		}
		return ParseSource(name, []byte("package api\n\nfunc route() {}\n")), nil
	}
	result, err := index.Query(QueryOptions{Mode: "lookup", Path: "api/routes.go", Line: 3}, nil, load, ProbeDocument{})
	want := SymbolLocation{Symbol: "route", StartLine: 3, EndLine: 3}
	if err != nil || len(result.Matches) != 1 || result.Matches[0].Anchor == nil ||
		!slices.Equal(result.Matches[0].Anchor.SymbolLocations, []SymbolLocation{want}) || reads != 1 {
		t.Fatalf("glob projection: %+v, %d source reads, %v", result.Matches, reads, err)
	}
}
