package gate

import (
	"fmt"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
)

func TestLeafCoverageSubstantiveLineLimitsAcrossLanguages(t *testing.T) {
	for _, fixture := range []struct {
		path, comment, header, statement, footer string
	}{
		{"fixture.go", "// ignored", "func Run() {", "run()", "}"},
		{"fixture.ts", "// ignored", "export function run() {", "act();", "};"},
		{"fixture.py", "# ignored", "def run():", "act()", ""},
		{"fixture.rs", "// ignored", "pub fn run() {", "act();", "}"},
	} {
		t.Run(fixture.path, func(t *testing.T) {
			root := t.TempDir()
			tree := &topology.Topology{Granularity: "leaf", Nodes: []topology.Node{{
				ID: "owner", Anchors: []topology.Anchor{{Path: fixture.path, Symbols: []string{"searchable tag"}}},
			}}}
			anchor := &tree.Nodes[0].Anchors[0]
			writeSource := func(substantive int) {
				row := fmt.Sprintf("\t%s\n\t%s\n", fixture.comment, fixture.statement)
				writeFixture(t, root, fixture.path, fixture.header+"\n"+strings.Repeat(row, substantive-1)+fixture.footer)
			}
			gaps := func() map[string]CoverageGap {
				return coverageGapsByTarget(t, root, tree, []string{fixture.path})
			}

			writeSource(400)
			if actual := gaps(); len(actual) != 0 {
				t.Fatalf("400 substantive lines should allow a whole-file claim: %+v", actual)
			}
			writeSource(401)
			actual := gaps()
			coarse := actual["coarse_leaf_file:owner:"+fixture.path]
			if len(actual) != 1 || !strings.Contains(coarse.Message, "401 substantive lines, limit 400") ||
				!strings.Contains(coarse.Message, "Add explicit lines") {
				t.Fatalf("401 substantive lines should require ranges: %+v", actual)
			}
			tree.WholeFileLineLimit = 401
			if actual := gaps(); len(actual) != 0 {
				t.Fatalf("custom limit should allow the whole-file claim: %+v", actual)
			}
			tree.WholeFileLineLimit = 0

			anchor.Lines = [][2]int{{1, 399}, {402, 801}, {802, 900}}
			actual = gaps()
			missing := actual["unowned_lines:"+fixture.path+":401-401"]
			invalid := actual[fmt.Sprintf("anchor_lines:owner:%s:802-900", fixture.path)]
			if len(actual) != 2 || missing.Kind != "unowned_lines" || invalid.Kind != "invalid_anchor_lines" {
				t.Fatalf("expected one missing substantive line and one invalid range: %+v", actual)
			}
			anchor.Lines = [][2]int{{1, 401}, {402, 801}}
			if actual := gaps(); len(actual) != 0 {
				t.Fatalf("explicit ranges should cover the large file: %+v", actual)
			}
		})
	}
}
