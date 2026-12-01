package topology

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLintRules(t *testing.T) {
	tests := []struct {
		text, code, excerpt string
	}{
		{"通过旧版 SSE 接入", "non_as_is_history", "旧版"},
		{"重构后提供接口", "non_as_is_history", "重构后"},
		{"阶段三提供工具", "non_as_is_history", "阶段三"},
		{"LEGACY adapter", "non_as_is_history", "LEGACY"},
		{"Phase 2 output", "historical-drift-copy", "Phase 2"},
		{"不再调用旧入口", "historical-drift-copy", "不再调用"},
		{"P9 adapter", "historical-drift-copy", "P9"},
		{"P10 identifier", "", ""},
		{"v1.2 模块", "non_as_is_history", "v1.2"},
		{"TODO: accept tasks", "non_as_is_history", "TODO"},
		{"migrated from a file", "non_as_is_history", "migrated from"},
		{"最多 720 字节", "implementation_trivia", "720 字节"},
		{"1 秒计时", "implementation_trivia", "1 秒"},
		{"重试 3 次", "implementation_trivia", "重试 3 次"},
		{"提供十一项工具", "implementation_trivia", "十一项工具"},
		{"缓冲大小 2 MiB", "implementation_trivia", "2 MiB"},
		{"buffer flush at 12.5ms", "implementation_trivia", "12.5ms"},
		{"UTF-8、SHA-256、SHA-1、HTTP/1.1、HTTP/2、TLS 1.2、TLS 1.3", "", ""},
		{"IPv4、IPv6、JSON-RPC 2.0、Win32、amd64、arm64、x86_64、Base64", "", ""},
		{"传入 0 表示不设上限，1 表示启用", "", ""},
		{"0 秒表示不限制，0ms 表示禁用", "", ""},
		{"本地任务历史，提供一项任务查询", "", ""},
		{"legacyMode myTODO v1beta openspec 500msLimit", "", ""},
		{"通过 HTTP/2 接收数据，缓冲 720 字节", "implementation_trivia", "720 字节"},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			tree := &Topology{Nodes: []Node{{ID: "test", Description: tt.text}}}
			got := Lint(tree)
			if tt.code == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected warnings: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Code != tt.code || got[0].Excerpt != tt.excerpt ||
				got[0].NodeID != "test" || got[0].Field != "description" || got[0].Message == "" {
				t.Fatalf("wanted %s for %q, got %+v", tt.code, tt.excerpt, got)
			}
		})
	}
}

func TestLintFieldsAndOrder(t *testing.T) {
	tree := &Topology{Nodes: []Node{{
		ID: "parent", Name: "Legacy gateway", Type: "process", Description: "新版使用 2 MB",
		Transform: &Transform{Summary: "phase 2 adapter", Constraints: []string{"重试 3 次"}},
		Inputs:    []Input{{From: "external", Schema: "v2 request", Description: "已迁移"}},
		Outputs:   []Output{{To: "child", Schema: "2 KB response", Description: "refactored result"}},
		Children:  []Node{{ID: "child", Type: "store", Name: "History", Description: "旧版 SSE 记录"}},
	}}}
	if err := tree.Validate(); err != nil {
		t.Fatalf("lint language must remain structurally valid: %v", err)
	}
	type finding struct{ node, field, code string }
	var got []finding
	for _, w := range Lint(tree) {
		got = append(got, finding{w.NodeID, w.Field, w.Code})
	}
	want := []finding{
		{"parent", "name", "non_as_is_history"},
		{"parent", "description", "non_as_is_history"},
		{"parent", "description", "implementation_trivia"},
		{"parent", "transform.summary", "historical-drift-copy"},
		{"parent", "transform.constraints[0]", "implementation_trivia"},
		{"parent", "inputs[0].schema", "non_as_is_history"},
		{"parent", "inputs[0].description", "non_as_is_history"},
		{"parent", "outputs[0].schema", "implementation_trivia"},
		{"parent", "outputs[0].description", "non_as_is_history"},
		{"child", "description", "non_as_is_history"},
		{"parent", "outputs[0]", "edge-asymmetry"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("want %+v, got %+v", want, got)
	}
}

func TestRepositoryTopologiesLintClean(t *testing.T) {
	for _, name := range []string{JSONFile, "examples/topology.example.json"} {
		t.Run(name, func(t *testing.T) {
			tree, err := Read(func(candidate string) ([]byte, error) {
				if candidate != JSONFile {
					return nil, os.ErrNotExist
				}
				return os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(name)))
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := tree.Validate(); err != nil {
				t.Fatal(err)
			}
			for _, warning := range Lint(tree) {
				t.Errorf("%s %s %s: %s", warning.Code, warning.NodeID, warning.Field, warning.Excerpt)
			}
		})
	}
}

func TestLintCrossHierarchyEdges(t *testing.T) {
	const schema = "Event"
	connect := func(a, b *Node) {
		a.Outputs = append(a.Outputs, Output{To: b.ID, Schema: schema, Description: schema})
		b.Inputs = append(b.Inputs, Input{From: a.ID, Schema: schema, Description: schema})
	}
	tree := &Topology{Nodes: []Node{
		{ID: "a", Children: []Node{{ID: "a1", Children: []Node{{ID: "a2"}}}}},
		{ID: "b", Children: []Node{{ID: "b1", Children: []Node{{ID: "b2"}}}}},
	}}
	a, b := &tree.Nodes[0], &tree.Nodes[1]
	a1, b1 := &a.Children[0], &b.Children[0]
	a2, b2 := &a1.Children[0], &b1.Children[0]
	connect(a2, b2)
	connect(a, a2)
	connect(b2, b1)
	connect(b, a)
	warnings := Lint(tree)
	missingRoot, missingGroup, phantom := false, false, false
	for _, w := range warnings {
		switch w.Code {
		case "hierarchy-edge-missing":
			if w.DerivedFrom == nil || *w.DerivedFrom != (LintEdge{"a2", "b2"}) {
				t.Fatalf("incorrect triggering edge for %+v", w)
			}
			missingRoot = missingRoot || *w.Edge == (LintEdge{"a", "b"})
			missingGroup = missingGroup || *w.Edge == (LintEdge{"a1", "b1"})
		case "hierarchy-edge-phantom":
			phantom = *w.Edge == (LintEdge{"b", "a"})
		default:
			t.Fatalf("unexpected warning: %+v", w)
		}
	}
	if len(warnings) != 3 || !missingRoot || !missingGroup || !phantom {
		t.Fatalf("unexpected hierarchy warnings: %+v", warnings)
	}
	connect(a, b)
	connect(a1, b1)
	connect(b, a1)
	if warnings := Lint(tree); len(warnings) != 0 {
		t.Fatalf("expected declared, refined edges: %+v", warnings)
	}
}

func TestLintNodeRules(t *testing.T) {
	tree := &Topology{Nodes: []Node{
		{ID: "leaf", Type: "process", Inputs: []Input{{From: "external"}},
			Anchors: []Anchor{{Path: "nested/package-lock.json"}, {Path: "internal/**/*_test.go"}, {Path: "case.spec.mjs"}}},
		{ID: "store", Type: "store", Inputs: []Input{{From: "external"}}},
		{ID: "container", Type: "process", Inputs: []Input{{From: "external"}}, Children: []Node{{ID: "virtual", Type: "store"}}},
	}}
	var codes []string
	for _, w := range Lint(tree) {
		if w.NodeID != "leaf" {
			t.Fatalf("unexpected warning: %+v", w)
		}
		codes = append(codes, w.Code)
	}
	if !reflect.DeepEqual(codes, []string{"dead-end-process", "noisy-anchor", "missing-local-verify"}) {
		t.Fatalf("unexpected warnings: %v", codes)
	}
	tree.Nodes[0].Verify = &VerifySpec{Steps: []VerifyStep{{Name: "unit", Argv: []string{"go", "test"}}}}
	tree.Nodes[0].Outputs = []Output{{To: "external"}}
	if warnings := Lint(tree); len(warnings) != 1 || warnings[0].Code != "noisy-anchor" {
		t.Fatalf("unexpected warnings: %+v", warnings)
	}
}
