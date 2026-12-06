package topology

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

type Diagnostic struct {
	Code      string   `json:"code"`
	NodeID    string   `json:"node_id"`
	Target    string   `json:"target,omitempty"`
	Message   string   `json:"message"`
	Paths     []string `json:"paths,omitempty"`
	EdgeIndex *int     `json:"-"`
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

	codeLeaves := deepCodeLeaves(t)
	diagnostics := slices.Concat(t.sourceDiagnostics, qualityDiagnostics(t, nodes, codeLeaves, repoRoot))
	for _, id := range ids {
		n := nodes[id]
		if len(n.Children) == 0 && !codeLeaves[n] && incoming[id] && !outgoing[id] && !terminal(n) {
			diagnostics = append(diagnostics, Diagnostic{
				Code: "flow_dead_end", NodeID: id,
				Message: "存在流入但无流出。请确认是否遗漏下游转发或返回连线。若确为终点，请注明终点类型或设置 meta.sink。",
			})
		}
	}
	if repoRoot != "" {
		diagnostics = append(diagnostics, siblingDiagnostics(t, nodes, ids, repoRoot)...)
	}
	return diagnostics
}

func deepCodeLeaves(t *Topology) map[*Node]bool {
	if !t.IsLeafGranularity() {
		return nil
	}
	leaves := make(map[*Node]bool)
	var walk func([]Node)
	walk = func(list []Node) {
		for index := range list {
			node := &list[index]
			if len(node.Children) != 0 {
				walk(node.Children)
				continue
			}
			kind := strings.ToLower(strings.TrimSpace(node.Kind))
			switch kind {
			case "file", "symbol", "block", "code":
				leaves[node] = true
			default:
				if slices.ContainsFunc(node.Anchors, func(anchor Anchor) bool {
					return len(anchor.Lines) != 0 || kind == "" && IsSourcePath(anchor.Path)
				}) {
					leaves[node] = true
				}
			}
		}
	}
	for _, node := range t.Nodes {
		walk(node.Children)
	}
	return leaves
}

func qualityDiagnostics(t *Topology, nodes map[string]*Node, codeLeaves map[*Node]bool, repoRoot string) []Diagnostic {
	var out []Diagnostic
	add := func(code, node, target, message string, paths ...string) {
		out = append(out, Diagnostic{Code: code, NodeID: node, Target: target, Message: message, Paths: paths})
	}
	if err := t.Verify.validate(); err != nil {
		add("invalid_verify", "", "verify", err.Error())
	}
	if limit := t.WholeFileLineLimit; limit != 0 && !validWholeFileLineLimit(limit) {
		add("invalid_whole_file_line_limit", "", "whole_file_line_limit",
			fmt.Sprintf("whole_file_line_limit %d must be between %d and %d. Using %d.", limit, MinWholeFileLineLimit, MaxWholeFileLineLimit, DefaultWholeFileLineLimit))
	}
	for _, name := range t.AuxiliaryPaths {
		if _, err := CompilePath(name); err != nil {
			add("invalid_auxiliary_path", "", name, err.Error(), name)
		}
	}
	incident, seenEdges := make(map[string]bool), make(map[string]bool)
	edgeCounts := make(map[string]int)
	for index, raw := range t.Edges {
		edgeCounts[raw.withDefaults(index).ID]++
	}
	for i, raw := range t.Edges {
		e := raw.withDefaults(i)
		target := e.ID
		if blank(e.ID) || edgeCounts[e.ID] > 1 {
			target = fmt.Sprintf("%s@edges/%d", e.ID, i)
		}
		addEdge := func(code, target, message string) {
			index := i
			out = append(out, Diagnostic{Code: code, Target: target, Message: message, EdgeIndex: &index})
		}
		if blank(e.ID) || seenEdges[e.ID] {
			addEdge("duplicate_or_blank_edge_id", target, fmt.Sprintf("blank or duplicate edge id %q", e.ID))
		}
		seenEdges[e.ID] = true
		for _, id := range slices.Compact([]string{e.From, e.To}) {
			if id != "external" && nodes[id] == nil {
				addEdge("unknown_edge_endpoint", target+":"+id, fmt.Sprintf("edge %q references unknown node %q", e.ID, id))
			}
		}
		if e.From == e.To {
			addEdge("self_loop", target, fmt.Sprintf("edge %q is a self-loop", e.ID))
		} else if (e.From == "external" || nodes[e.From] != nil) && (e.To == "external" || nodes[e.To] != nil) {
			incident[e.From], incident[e.To] = true, true
		}
		if e.Direction != "oneway" && e.Direction != "roundtrip" {
			addEdge("invalid_edge_direction", target, fmt.Sprintf("edge %q has invalid direction %q", e.ID, e.Direction))
		}
	}
	var root *os.Root
	if repoRoot != "" {
		root, _ = os.OpenRoot(repoRoot)
		if root != nil {
			defer root.Close()
		}
	}
	seen := make(map[string]bool)
	var walk func([]Node, string)
	walk = func(list []Node, parent string) {
		for i := range list {
			n := &list[i]
			location := fmt.Sprintf("%s/%d", parent, i)
			target := n.ID
			if blank(n.ID) || seen[n.ID] {
				target = location
			}
			if blank(n.ID) || blank(n.Name) {
				add("missing_node_field", n.ID, target, "node requires a nonempty id and name")
			}
			if seen[n.ID] && !blank(n.ID) {
				add("duplicate_node_id", n.ID, target, fmt.Sprintf("duplicate node id %q", n.ID))
			}
			seen[n.ID] = true
			if !codeLeaves[n] {
				switch strings.ToLower(strings.TrimSpace(n.Summary)) {
				case "", "-", "todo", "tbd", "n/a", "placeholder", "待补充", "暂无":
					add("vague_summary", n.ID, target, "describe the node's responsibility in summary")
				}
				if len(nodes) > 1 && len(n.Children) == 0 && !incident[n.ID] {
					add("isolated_node", n.ID, target, "node has no connections")
				}
			}
			if err := n.Verify.validate(); err != nil {
				add("invalid_verify", n.ID, target, err.Error())
			}
			for _, a := range n.Anchors {
				if _, err := CompilePath(a.Path); err != nil {
					add("invalid_anchor", n.ID, target, err.Error(), a.Path)
					continue
				}
				if root != nil && !strings.ContainsAny(a.Path, "*?") && !strings.HasSuffix(a.Path, "/") {
					if info, err := root.Stat(a.Path); err != nil || !info.Mode().IsRegular() {
						add("unmatched_anchor", n.ID, target, "anchor has no matching regular file", a.Path)
					}
				}
			}
			walk(n.Children, location)
		}
	}
	walk(t.Nodes, "nodes")
	return out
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
					if entry.Type().IsRegular() && !IsTopologyPath(path.Join(dir, entry.Name())) {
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
				if !covered && !IsTestPath(file) {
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
