package gate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type DebtReport struct {
	Entries []DebtEntry
	Files   []FileReachability
	owners  map[string][]string
}

type DebtEntry struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Path      string `json:"path"`
	Message   string `json:"message"`
	WarningID string `json:"warning_id"`
	goSymbol  bool
}

type DebtDelta struct {
	BaselineDebtCount  int `json:"baseline_debt_count"`
	CandidateDebtCount int `json:"candidate_debt_count"`
	ResolvedDebtCount  int `json:"resolved_debt_count"`
	NewDebtCount       int `json:"new_debt_count"`
}

type FileReachability struct {
	Path     string `json:"path"`
	Quadrant string `json:"quadrant"`
}

type debtAnchor struct {
	node, module string
	topology.Anchor
	matched, parsed, uncertain bool
	found                      map[string]bool
}

func ScanDebt(ctx context.Context, root string, tree *topology.Topology, files []string) (DebtReport, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return DebtReport{}, err
	}
	defer dir.Close()
	return scanDebt(ctx, diskTree{dir}, tree, files)
}

func ScanCommitDebt(ctx context.Context, commit *worktree.CommitTree, tree *topology.Topology) (DebtReport, error) {
	return scanDebt(ctx, commit, tree, commit.Files())
}

func scanDebt(ctx context.Context, source readTree, tree *topology.Topology, names []string) (DebtReport, error) {
	result := DebtReport{owners: make(map[string][]string)}
	entries := make(map[string]DebtEntry)
	add := func(kind, file, key, message string, goSymbol bool) {
		id := warningID(kind, key)
		entries[id] = DebtEntry{ID: id, WarningID: id, Kind: kind, Path: file, Message: message, goSymbol: goSymbol}
	}
	if tree == nil {
		tree = &topology.Topology{}
	}
	entryNodes := make(map[string]bool)
	external := map[string]bool{"external": true}
	var collectExternal func([]topology.Node)
	collectExternal = func(nodes []topology.Node) {
		for _, node := range nodes {
			if strings.EqualFold(node.Kind, "external") {
				external[node.ID] = true
			}
			entryNodes[node.ID], _ = node.Meta["entry"].(bool)
			collectExternal(node.Children)
		}
	}
	collectExternal(tree.Nodes)
	for _, edge := range tree.Edges {
		if external[edge.From] {
			entryNodes[edge.To] = true
		}
		if edge.Direction == "roundtrip" && external[edge.To] {
			entryNodes[edge.From] = true
		}
	}
	bindings := newPathBindings[*debtAnchor]()
	aux := newPathBindings[bool]()
	for _, pattern := range tree.AuxiliaryPaths {
		aux.add(pattern, true)
	}
	var anchors []*debtAnchor
	var collect func(topology.Node, string)
	collect = func(node topology.Node, module string) {
		module = debtModule(tree, node, module)
		for _, anchor := range node.Anchors {
			binding := &debtAnchor{node: node.ID, module: module, Anchor: anchor, found: make(map[string]bool)}
			if bindings.add(anchor.Path, binding) {
				anchors = append(anchors, binding)
			}
		}
		for _, child := range node.Children {
			collect(child, module)
		}
	}
	for _, node := range tree.Nodes {
		collect(node, "")
	}
	files, roots := make(map[string]bool), make(map[string]bool)
	regular := make(map[string]bool)
	graph := newReferenceGraph()
	names = slices.Clone(names)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if err := ctx.Err(); err != nil {
			return DebtReport{}, err
		}
		if !topology.ValidateRelative(name) {
			continue
		}
		info, err := source.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return DebtReport{}, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		regular[name] = true
		if module := tree.ShardParent(name); module != "" {
			result.owners[name] = []string{module}
		}
		matches := bindings.matching(name)
		auxiliary := len(aux.matching(name)) != 0
		production := !topology.IsTopologyPath(name) && !topology.IsTestPath(name) && !ignoredDirectory(name)
		var symbols *topology.Source
		needsSymbols := topology.IsSourcePath(name) && slices.ContainsFunc(matches, func(a *debtAnchor) bool { return len(a.Symbols) > 0 })
		if info.Size() <= topology.SizeLimit && (needsSymbols || graphReads(name) && production) {
			data, err := source.ReadFile(name)
			if err != nil {
				return DebtReport{}, err
			}
			if len(data) > topology.SizeLimit {
				return DebtReport{}, fmt.Errorf("%s grew past the scan limit", name)
			}
			if needsSymbols {
				symbols = topology.ParseSource(name, data)
			}
			if production {
				graph.add(name, data)
			}
		}
		for _, match := range matches {
			match.matched = true
			result.owners[name] = append(result.owners[name], match.module)
			roots[name] = roots[name] || entryNodes[match.node]
			parsed := symbols != nil && symbols.Parsed
			match.parsed = match.parsed || parsed
			// A glob proves a symbol is absent only if every match had a valid Go AST.
			match.uncertain = match.uncertain || !parsed || !strings.EqualFold(path.Ext(name), ".go")
			for _, symbol := range match.Symbols {
				if parsed && symbols.HasSymbol(symbol) {
					match.found[symbol] = true
				}
			}
		}
		modules := result.owners[name]
		slices.Sort(modules)
		result.owners[name] = slices.Compact(modules)
		if !production {
			continue
		}
		files[name] = true
		roots[name] = roots[name] || auxiliary || naturalEntry(name)
		if !auxiliary && len(modules) == 0 {
			add("unowned_file", name, name, "Assign this file to its owning module or declare it as auxiliary.", false)
		}
		if len(result.owners[name]) > 1 {
			add("overlapping_owner", name, name, "Resolve overlapping module ownership: "+strings.Join(result.owners[name], ", "), false)
		}
	}
	for _, anchor := range anchors {
		key := anchor.node + ":" + anchor.Path
		if !anchor.matched {
			add("missing_anchor_file", anchor.Path, key, "Fix the anchor in "+anchor.node+" so it matches a regular file.", false)
		}
		if !anchor.parsed {
			continue
		}
		for _, symbol := range anchor.Symbols {
			if !anchor.found[symbol] {
				add("missing_anchor_symbol", anchor.Path, key+":"+symbol, "Declaration "+symbol+" was not found for the anchor in "+anchor.node+".", !anchor.uncertain)
			}
		}
	}
	for _, dep := range tree.Dependencies {
		if dep.Manifest != "" && !regular[dep.Manifest] {
			add("missing_dep_manifest", dep.Manifest, dep.ID+":"+dep.Manifest, "Restore the regular manifest or update dependency "+dep.ID+".", false)
		}
	}
	reachable, err := graph.reachable(ctx, files, roots)
	if err != nil {
		return DebtReport{}, err
	}
	for name := range files {
		owned := len(result.owners[name]) > 0 || len(aux.matching(name)) > 0
		active := reachable[name] || !isReachabilityFile(name)
		quadrant := "healthy"
		switch {
		case !active && !owned:
			quadrant = "dead_unowned"
		case !active:
			quadrant = "dead_owned"
		case !owned:
			quadrant = "unowned_active"
		}
		if !active {
			add("unreachable_file", name, name, "Static analysis found no path from an entry point.", false)
		}
		result.Files = append(result.Files, FileReachability{Path: name, Quadrant: quadrant})
	}
	for _, entry := range entries {
		result.Entries = append(result.Entries, entry)
	}
	slices.SortFunc(result.Entries, func(a, b DebtEntry) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID))
	})
	slices.SortFunc(result.Files, func(a, b FileReachability) int { return strings.Compare(a.Path, b.Path) })
	return result, nil
}

func debtModule(tree *topology.Topology, node topology.Node, parent string) string {
	if module := tree.ShardParent(tree.SourceFile(node.ID)); module != "" {
		return module
	}
	if parent == "" {
		return node.ID
	}
	switch strings.ToLower(strings.TrimSpace(node.Kind)) {
	case "file", "symbol", "block", "code":
		return parent
	case "":
		if len(node.Children) == 0 && slices.ContainsFunc(node.Anchors, func(anchor topology.Anchor) bool {
			return len(anchor.Symbols) > 0 || topology.IsSourcePath(anchor.Path)
		}) {
			return parent
		}
	}
	return node.ID
}

func ignoredDirectory(name string) bool {
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		switch strings.ToLower(path.Base(dir)) {
		case "vendor", "node_modules", "test", "tests", "__tests__", "testdata", "examples", "fixtures", ".git":
			return true
		}
	}
	return false
}

func (r *Report) applyDebt(base, candidate DebtReport, changed []worktree.Change) {
	r.BlockingDebt = nil
	r.Warnings = slices.DeleteFunc(r.Warnings, func(w Warning) bool {
		return w.Code == "unreachable_file" || w.Code == "missing_anchor_symbol"
	})
	r.TouchedModules = nil
	baseline := make(map[string]bool, len(base.Entries))
	for _, entry := range base.Entries {
		baseline[entry.ID] = true
	}
	touched := make(map[string]bool)
	modules := make(map[string]bool)
	for _, change := range changed {
		if !topology.IsTestPath(change.Path) && !topology.IsTopologyPath(change.Path) {
			touched[change.Path] = true
		}
		for _, owners := range [][]string{base.owners[change.Path], candidate.owners[change.Path]} {
			for _, module := range owners {
				modules[module] = true
			}
		}
	}
	r.DebtDelta = DebtDelta{BaselineDebtCount: len(base.Entries), CandidateDebtCount: len(candidate.Entries)}
	for _, entry := range candidate.Entries {
		isNew := !baseline[entry.ID]
		if isNew {
			r.DebtDelta.NewDebtCount++
		}
		delete(baseline, entry.ID)
		matchesChanged := touched[entry.Path]
		if !matchesChanged && (strings.ContainsAny(entry.Path, "*?") || strings.HasSuffix(entry.Path, "/")) {
			if pattern, err := topology.CompilePath(entry.Path); err == nil {
				for name := range touched {
					if pattern.MatchString(name) {
						matchesChanged = true
						break
					}
				}
			}
		}
		if isNew || matchesChanged {
			switch entry.Kind {
			case "unowned_file", "overlapping_owner", "missing_anchor_file", "missing_dep_manifest":
				r.BlockingDebt = append(r.BlockingDebt, entry)
			case "missing_anchor_symbol":
				if entry.goSymbol {
					r.BlockingDebt = append(r.BlockingDebt, entry)
				} else {
					r.Warn(entry.Kind, "low", entry.Path, entry.Message)
				}
			case "unreachable_file":
				r.Warn(entry.Kind, "low", entry.Path, entry.Message)
			}
		}
	}
	r.DebtDelta.ResolvedDebtCount = len(baseline)
	for module := range modules {
		r.TouchedModules = append(r.TouchedModules, module)
	}
	slices.Sort(r.TouchedModules)
}
