package gate

import (
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
)

func TestGoMethodAndLineSpanExtraction(t *testing.T) {
	data := []byte(strings.Join([]string{
		"package fixture",
		"",
		"import (",
		`    "fmt"`,
		")",
		"",
		"// Plain prints a message.",
		"func Plain() {",
		"    fmt.Println(`// literal`)",
		"}",
		"// Simple is a receiver.",
		"type Simple struct{}",
		"func (Simple) Value() {}",
		"// Pointer works on a pointer.",
		"func (*Simple) Pointer() {}",
		"type Box[A, B any] struct{}",
		"func (*Box[A, B]) Generic() {}",
		"func (Box[A, B]) Value() {}",
		"// Limit is useful.",
		"const Limit = 3",
		"var (",
		"    // State is shared.",
		"    State, Other = 1, 2",
		")",
		"//line generated.go:200",
		"var Adjusted = 4",
		"",
	}, "\r\n"))
	source := topology.ParseSource("fixture.go", data)
	for name, spans := range map[string][][2]int{
		"Plain": {{7, 10}}, "Simple": {{11, 12}}, "Simple.Value": {{13, 13}}, "Simple.Pointer": {{14, 15}},
		"Box": {{16, 16}}, "Box.Generic": {{17, 17}}, "Box.Value": {{18, 18}}, "Value": {{13, 13}, {18, 18}},
		"Limit": {{19, 20}}, "State": {{22, 23}}, "Other": {{22, 23}}, "Adjusted": {{25, 26}},
	} {
		if got := source.SymbolSpans(name); !slices.Equal(got, spans) {
			t.Errorf("symbol %s: spans=%v, want %v", name, got, spans)
		}
	}
	for _, line := range []int{1, 2, 3, 4, 5, 7, 10, 14, 22, 24, 25} {
		if source.Substantive[line-1] {
			t.Errorf("line %d unexpectedly substantive", line)
		}
	}
	if len(source.Lines) != 26 || !source.Substantive[25] || source.SymbolAt(17) != "Box.Generic" {
		t.Fatalf("physical line mapping incorrect: %d lines, symbol %q", len(source.Lines), source.SymbolAt(17))
	}
	if declarations := topology.GoDeclarations("fixture.go", data, false); !declarations["Plain"] || declarations["Box.Generic"] || declarations["Value"] {
		t.Fatalf("package-level declaration map includes methods: %v", declarations)
	}
}
