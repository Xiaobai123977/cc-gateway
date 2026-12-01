package topology

import (
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

type Diagnostic struct {
	Code    string   `json:"code"`
	NodeID  string   `json:"node_id"`
	Message string   `json:"message"`
	Paths   []string `json:"paths,omitempty"`
}

// Diagnose reports advisory findings independently of graph validation.
func Diagnose(t *Topology, repoRoot string) []Diagnostic {
	if t == nil {
		return nil
	}
	nodes := t.index()
	ids := slices.Sorted(maps.Keys(nodes))
	incoming, outgoing := make(map[string]bool), make(map[string]bool)
	dataOnly := slices.ContainsFunc(t.Edges, func(e Edge) bool { return e.Layer == "data" })
	for _, e := range t.Edges {
		if dataOnly && e.Layer != "data" {
			continue
		}
		incoming[e.To], outgoing[e.From] = true, true
		if e.Direction == "roundtrip" {
			incoming[e.From], outgoing[e.To] = true, true
		}
	}

	var diagnostics []Diagnostic
	for _, id := range ids {
		n := nodes[id]
		if len(n.Children) == 0 && incoming[id] && !outgoing[id] && !terminal(n) {
			diagnostics = append(diagnostics, Diagnostic{
				Code: "flow_dead_end", NodeID: id,
				Message: "存在流入但无流出。请确认是否遗漏下游转发或返回连线。若确为终点，请注明终点类型或设置 meta.sink。",
			})
		}
	}
	if repoRoot != "" {
		diagnostics = append(diagnostics, siblingDiagnostics(t, nodes, ids, repoRoot)...)
	}
	diagnostics = append(diagnostics, probeDiagnostics(t.Edges, nodes, ids)...)
	return diagnostics
}

func probeDiagnostics(edges []Edge, nodes map[string]*Node, ids []string) []Diagnostic {
	boundaries := make(map[string]map[string]bool)
	add := func(id, peer string) {
		if name, ok := externalBoundaryName(nodes, peer); ok {
			if boundaries[id] == nil {
				boundaries[id] = make(map[string]bool)
			}
			boundaries[id][name] = true
		}
	}
	for _, e := range edges {
		add(e.From, e.To)
		add(e.To, e.From)
	}

	var diagnostics []Diagnostic
	for _, id := range ids {
		n := nodes[id]
		kind := strings.ToLower(n.Kind)
		if len(n.Children) != 0 || strings.Contains(kind, "external") ||
			strings.Contains(kind, "store") || strings.Contains(kind, "storage") {
			continue
		}
		dynamic, _ := n.Meta["dynamic"].(bool)
		if (!dynamic && len(boundaries[id]) == 0) || n.Probe.valid() {
			continue
		}
		message := "动态模块需声明探测状态。"
		if names := slices.Sorted(maps.Keys(boundaries[id])); len(names) != 0 {
			message = "关联外部边界：" + strings.Join(names, "、") + "。"
		}
		diagnostics = append(diagnostics, Diagnostic{
			Code: "missing_dynamic_probe", NodeID: id,
			Message: message + "请设置 probe.status 为 probed 或 unprobeable，并在 probe.note 中填写实测证据或未实测原因。",
		})
	}
	return diagnostics
}

func (p *ProbeSpec) valid() bool {
	return p != nil && (p.Status == "probed" || p.Status == "unprobeable") && !blank(p.Note)
}

func terminal(n *Node) bool {
	sink, _ := n.Meta["sink"].(bool)
	kind := strings.ToLower(n.Kind)
	return sink || strings.Contains(kind, "store") || strings.Contains(kind, "storage") ||
		strings.Contains(kind, "sink") || strings.Contains(kind, "external")
}

func siblingDiagnostics(t *Topology, nodes map[string]*Node, ids []string, repoRoot string) []Diagnostic {
	root, err := os.OpenRoot(repoRoot)
	if err != nil {
		return nil
	}
	defer root.Close()

	seen := make(map[string]bool)
	filesClaimed := make(map[string]bool)
	var globs []*regexp.Regexp
	index := func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		matcher, err := CompilePath(name)
		if err != nil {
			return
		}
		if strings.ContainsAny(name, "*?") || strings.HasSuffix(name, "/") {
			globs = append(globs, matcher)
		} else {
			filesClaimed[name] = true
		}
	}
	for _, name := range t.AuxiliaryPaths {
		index(name)
	}
	for _, n := range nodes {
		for _, a := range n.Anchors {
			index(a.Path)
		}
	}
	coverage := make(map[string]bool)
	directories := make(map[string]map[string]bool)
	var diagnostics []Diagnostic
	for _, id := range ids {
		missing := make(map[string]bool)
		for _, a := range nodes[id].Anchors {
			if strings.ContainsAny(a.Path, "*?[") || !ValidateRelative(a.Path) {
				continue
			}
			dir, base := path.Dir(a.Path), path.Base(a.Path)
			if _, loaded := directories[dir]; !loaded {
				entries, _ := fs.ReadDir(root.FS(), dir)
				files := make(map[string]bool)
				for _, entry := range entries {
					if entry.Type().IsRegular() {
						files[entry.Name()] = true
					}
				}
				directories[dir] = files
			}
			files := directories[dir]
			if !files[base] {
				continue
			}
			stem := strings.TrimSuffix(base, path.Ext(base))
			if stem == "" {
				continue
			}
			for name := range files {
				if name == base || !strings.HasPrefix(name, stem+"_") && !strings.HasPrefix(name, stem+".") {
					continue
				}
				file := path.Join(dir, name)
				covered, indexed := coverage[file]
				if !indexed {
					covered = filesClaimed[file] || slices.ContainsFunc(globs, func(re *regexp.Regexp) bool { return re.MatchString(file) })
					coverage[file] = covered
				}
				if !covered {
					missing[file] = true
				}
			}
		}
		if len(missing) != 0 {
			diagnostics = append(diagnostics, Diagnostic{
				Code: "unclaimed_sibling_file", NodeID: id,
				Message: "同目录的配套文件尚未认领。请添加精确锚点，或用同名前缀通配符覆盖这些文件。",
				Paths:   slices.Sorted(maps.Keys(missing)),
			})
		}
	}
	return diagnostics
}
