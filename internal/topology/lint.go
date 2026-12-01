package topology

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

type LintWarning struct {
	Code        string    `json:"code"`
	NodeID      string    `json:"node_id"`
	Field       string    `json:"field"`
	Excerpt     string    `json:"excerpt"`
	Message     string    `json:"message"`
	Edge        *LintEdge `json:"edge,omitempty"`
	DerivedFrom *LintEdge `json:"derived_from,omitempty"`
}

type LintEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

var (
	historyLanguage = regexp.MustCompile(`旧版|新版|此前|原来|曾经|已重构|重构后|已迁移|已废弃|替代了|原方案|兼容历史|阶段[一二三四五六七八九十]+|后续计划|待实现|(?i:\b(?:legacy|deprecated|refactored|migrated\s+from|phase\s+[0-9]+|v[0-9]+(?:\.[0-9]+)*|TODO|FIXME)\b)`)
	historicalDrift = regexp.MustCompile(`替代原|已删除|不再调用|不再推送|复刻原|旧五栈|(?i:\b(?:phase\s+[0-9]+|p[1-9])\b)`)
	testAnchor      = regexp.MustCompile(`(?:_test\.go|\.test\.(?:[cm]?[jt]s|[jt]sx)|\.spec\.[^/]+)$`)
	internalTuning  = regexp.MustCompile(`重试[ \t]*[0-9]+[ \t]*次|[零〇一二两三四五六七八九十百千万]+[ \t]*(?:项|个)[ \t]*(?:工具|组件|接口)|(?i:\b[0-9]+(?:\.[0-9]+)?[ \t]*(?:(?:bytes?|KiB|MiB|KB|MB|ms|retries)\b|字节|毫秒|秒|分钟|次[ \t]*重试|条|行|项|个[ \t]*(?:工具|组件|接口)))`)
	standardNames   = regexp.MustCompile(`(?i:\b(?:UTF-8|SHA-(?:1|256)|HTTP/(?:1\.1|2)|TLS[ \t]+1\.[23]|IPv[46]|JSON-RPC[ \t]+2\.0|Win32|amd64|arm64|x86_64|Base64)\b)`)
	sentinelValue   = regexp.MustCompile(`\b0[ \t]*(?:(?i:ms\b|bytes?\b)|毫秒|秒|分钟|字节|次)?[ \t]*(?:表示|代表|即为?)[ \t]*(?:不设(?:网关)?上限|不(?:设限|限制|限)|无限制|禁用|关闭)`)
)

// Lint reports advisory findings in document order, at most one per rule per field.
func Lint(t *Topology) []LintWarning {
	if t == nil {
		return nil
	}
	var warnings []LintWarning
	inspect := func(id, field, value string, checkTuning bool, edge *LintEdge) {
		// Keep byte offsets aligned with the original field for the excerpt.
		mask := func(match string) string { return strings.Repeat("\x00", len(match)) }
		text := sentinelValue.ReplaceAllStringFunc(standardNames.ReplaceAllStringFunc(value, mask), mask)
		code, match := "non_as_is_history", historyLanguage.FindStringIndex(text)
		if field != "name" && !strings.HasSuffix(field, ".schema") {
			if drift := historicalDrift.FindStringIndex(text); drift != nil {
				code, match = "historical-drift-copy", drift
			}
		}
		if match != nil {
			warnings = append(warnings, LintWarning{Code: code, NodeID: id, Field: field, Excerpt: lintExcerpt(value[match[0]:match[1]]), Message: "请描述当前架构和数据流，把演进记录留在提交或 ADR 中。", Edge: edge})
		}
		if checkTuning {
			if match := internalTuning.FindStringIndex(text); match != nil {
				warnings = append(warnings, LintWarning{Code: "implementation_trivia", NodeID: id, Field: field, Excerpt: lintExcerpt(value[match[0]:match[1]]), Message: "请保留架构约束和协议语义，把内部参数与数量留在实现中。", Edge: edge})
			}
		}
	}
	var walk func([]Node)
	walk = func(nodes []Node) {
		for _, node := range nodes {
			inspect(node.ID, "name", node.Name, false, nil)
			inspect(node.ID, "description", node.Description, true, nil)
			if tr := node.Transform; tr != nil {
				inspect(node.ID, "transform.summary", tr.Summary, true, nil)
				for i, constraint := range tr.Constraints {
					inspect(node.ID, fmt.Sprintf("transform.constraints[%d]", i), constraint, true, nil)
				}
			}
			for i, input := range node.Inputs {
				edge := &LintEdge{From: input.From, To: node.ID}
				inspect(node.ID, fmt.Sprintf("inputs[%d].schema", i), input.Schema, true, edge)
				inspect(node.ID, fmt.Sprintf("inputs[%d].description", i), input.Description, false, edge)
			}
			for i, output := range node.Outputs {
				edge := &LintEdge{From: node.ID, To: output.To}
				inspect(node.ID, fmt.Sprintf("outputs[%d].schema", i), output.Schema, true, edge)
				inspect(node.ID, fmt.Sprintf("outputs[%d].description", i), output.Description, false, edge)
			}
			warnings = append(warnings, lintNode(node)...)
			walk(node.Children)
		}
	}
	walk(t.Nodes)
	return append(warnings, lintEdges(t.Nodes)...)
}

func lintNode(node Node) []LintWarning {
	var warnings []LintWarning
	add := func(code, field, excerpt, message string) {
		warnings = append(warnings, LintWarning{Code: code, NodeID: node.ID, Field: field, Excerpt: excerpt, Message: message})
	}
	leaf := len(node.Children) == 0
	if leaf && node.Type == "process" && len(node.Inputs) > 0 && len(node.Outputs) == 0 {
		add("dead-end-process", "outputs", "", "记录处理结果的去向，例如写入共享状态或产生对外副作用。")
	}
	needsVerify := leaf && (node.Verify == nil || len(node.Verify.Steps) == 0)
	for i, anchor := range node.Anchors {
		switch strings.ToLower(path.Base(anchor.Path)) {
		case "package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb",
			"go.sum", "cargo.lock", "poetry.lock", "uv.lock", "pipfile.lock", "composer.lock", "gemfile.lock",
			"makefile", "cmakelists.txt", "build.ninja":
			add("noisy-anchor", fmt.Sprintf("code_anchors[%d].path", i), anchor.Path, "将依赖锁文件和通用构建清单移到根级 auxiliary_paths。")
		}
		if needsVerify && testAnchor.MatchString(anchor.Path) {
			add("missing-local-verify", "verify.steps", anchor.Path, "为该叶子节点配置只运行相关测试的局部验收步骤。")
			needsVerify = false
		}
	}
	return warnings
}

func lintEdges(roots []Node) []LintWarning {
	type declarations struct{ input, output string }
	type typedEdge struct {
		LintEdge
		kind string
	}
	paths := make(map[string][]string)
	groups := make(map[string]bool)
	declared := make(map[typedEdge]declarations)
	var edges []typedEdge
	record := func(edge typedEdge, field string, input bool) {
		if edge.From == "external" || edge.To == "external" {
			return
		}
		d, ok := declared[edge]
		if !ok {
			edges = append(edges, edge)
		}
		if input && d.input == "" {
			d.input = field
		}
		if !input && d.output == "" {
			d.output = field
		}
		declared[edge] = d
	}
	var index func([]Node, []string)
	index = func(nodes []Node, parent []string) {
		for _, node := range nodes {
			line := append(parent[:len(parent):len(parent)], node.ID)
			paths[node.ID] = line
			groups[node.ID] = len(node.Children) > 0
			for i, input := range node.Inputs {
				record(typedEdge{LintEdge{input.From, node.ID}, edgeKind(input.Kind)}, fmt.Sprintf("inputs[%d]", i), true)
			}
			for i, output := range node.Outputs {
				record(typedEdge{LintEdge{node.ID, output.To}, edgeKind(output.Kind)}, fmt.Sprintf("outputs[%d]", i), false)
			}
			index(node.Children, line)
		}
	}
	index(roots, nil)

	var warnings []LintWarning
	add := func(code, node, field string, edge LintEdge, cause *LintEdge, message string) {
		warnings = append(warnings, LintWarning{Code: code, NodeID: node, Field: field, Excerpt: edge.From + " → " + edge.To, Message: message, Edge: &edge, DerivedFrom: cause})
	}
	refined := make(map[LintEdge]bool)
	for _, edge := range edges {
		from, to := paths[edge.From], paths[edge.To]
		if len(from) == 0 || len(to) == 0 {
			continue
		}
		d := declared[edge]
		switch {
		case d.input == "":
			add("edge-asymmetry", edge.From, d.output, edge.LintEdge, nil, "在目标节点的 inputs 中补写同类型的边。")
		case d.output == "":
			add("edge-asymmetry", edge.To, d.input, edge.LintEdge, nil, "在源节点的 outputs 中补写同类型的边。")
		}
		if edge.kind != EdgeData {
			continue
		}
		for i := 0; i < min(len(from), len(to)); i++ {
			parentEdge := LintEdge{From: from[i], To: to[i]}
			if parentEdge.From == parentEdge.To || parentEdge == edge.LintEdge {
				continue
			}
			if refined[parentEdge] {
				continue
			}
			refined[parentEdge] = true
			if _, ok := declared[typedEdge{parentEdge, EdgeData}]; !ok {
				add("hierarchy-edge-missing", parentEdge.From, "outputs", parentEdge, &edge.LintEdge, "为细化数据流补写箭头所示的上层边，并在两端声明。")
			}
		}
	}
	for _, edge := range edges {
		if edge.kind == EdgeData && edge.From != edge.To && groups[edge.From] && groups[edge.To] &&
			len(paths[edge.From]) == len(paths[edge.To]) && !refined[edge.LintEdge] {
			add("hierarchy-edge-phantom", edge.From, "outputs", edge.LintEdge, nil, "补写对应的细化数据流，或移除缺少细化依据的上层边。")
		}
	}
	return warnings
}

func lintExcerpt(match string) string {
	excerpt := strings.Join(strings.Fields(match), " ")
	runes := []rune(excerpt)
	if len(runes) > 72 {
		return string(runes[:72]) + "…"
	}
	return excerpt
}
