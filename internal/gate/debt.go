package gate

import (
	"cmp"
	"context"
	"path"
	"regexp"
	"slices"
	"strings"

	"cc-gateway/internal/topology"
)

type compiledAnchor struct {
	node    string
	module  string
	path    string
	isGlob  bool
	pattern *regexp.Regexp
	prefix  string
}

type topologyMatcher struct {
	bindings pathBindings[*compiledAnchor]
	aux      pathBindings[bool]
	anchors  []*compiledAnchor
}

func buildMatcher(tree *topology.Topology) topologyMatcher {
	m := topologyMatcher{
		bindings: newPathBindings[*compiledAnchor](),
		aux:      newPathBindings[bool](),
	}
	if tree == nil {
		return m
	}
	for _, pattern := range tree.AuxiliaryPaths {
		m.aux.add(pattern, true)
	}
	var collect func(topology.Node, string)
	collect = func(node topology.Node, parent string) {
		module := ownerModule(tree, node, parent)
		for _, anchor := range node.Anchors {
			item := &compiledAnchor{
				node:   node.ID,
				module: module,
				path:   anchor.Path,
				isGlob: isGlobPattern(anchor.Path),
			}
			if item.isGlob {
				re, err := topology.CompilePath(anchor.Path)
				if err != nil {
					continue
				}
				item.pattern = re
				item.prefix = globPrefix(anchor.Path)
			}
			if m.bindings.add(anchor.Path, item) {
				m.anchors = append(m.anchors, item)
			}
		}
		for _, child := range node.Children {
			collect(child, module)
		}
	}
	for _, node := range tree.Nodes {
		collect(node, "")
	}
	return m
}

func (m topologyMatcher) modulesForPath(tree *topology.Topology, name string) []string {
	var modules []string
	if tree != nil {
		if shardMod := tree.ShardParent(name); shardMod != "" {
			modules = append(modules, shardMod)
		}
	}
	for _, anchor := range m.bindings.matching(name) {
		modules = append(modules, anchor.module)
	}
	return modules
}

func (a *compiledAnchor) matchesAny(fileSet map[string]bool, files []string) bool {
	if !a.isGlob {
		return fileSet[a.path]
	}
	for _, name := range files {
		if a.prefix != "" && !strings.HasPrefix(name, a.prefix) {
			continue
		}
		if a.pattern.MatchString(name) {
			return true
		}
	}
	return false
}

func (a *compiledAnchor) matchesSet(set map[string]bool) bool {
	if !a.isGlob {
		return set[a.path]
	}
	for name := range set {
		if a.prefix != "" && !strings.HasPrefix(name, a.prefix) {
			continue
		}
		if a.pattern.MatchString(name) {
			return true
		}
	}
	return false
}

func ownerModule(tree *topology.Topology, node topology.Node, parent string) string {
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

func isProductionFile(name string) bool {
	return !topology.IsTopologyPath(name) && !topology.IsTestPath(name) && !ignoredDirectory(name)
}

func normalizeFiles(files []string) (map[string]bool, []string) {
	fileSet := make(map[string]bool, len(files))
	clean := make([]string, 0, len(files))
	for _, name := range files {
		if !topology.ValidateRelative(name) || fileSet[name] {
			continue
		}
		fileSet[name] = true
		clean = append(clean, name)
	}
	slices.Sort(clean)
	return fileSet, clean
}

func matchPass(probes topology.ProbeDocument, f Finding) (string, bool) {
	if len(probes.Passes) == 0 {
		return "", false
	}
	for _, key := range []string{f.Target, f.Path} {
		if key == "" {
			continue
		}
		if p := probes.Passes[key]; p.Valid() && (p.Kind == "" || p.Kind == f.Kind) {
			return strings.TrimSpace(p.Note), true
		}
	}
	return "", false
}

func sortFindings(items []Finding) {
	slices.SortFunc(items, func(a, b Finding) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID))
	})
}

// ScanCoverage computes language-agnostic file-ownership coverage purely in
// memory from the repository file list, without reading source file contents.
func ScanCoverage(ctx context.Context, tree *topology.Topology, probes topology.ProbeDocument, files []string) CoverageReport {
	var report CoverageReport
	fileSet, clean := normalizeFiles(files)
	matcher := buildMatcher(tree)

	findings := make(map[string]Finding)
	addFinding := func(kind, file, target, message string) {
		id := findingID(kind, target)
		findings[id] = Finding{ID: id, Kind: kind, Path: file, Target: target, Message: message}
	}

	for _, name := range clean {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if !isProductionFile(name) {
			continue
		}
		report.TotalFiles++
		if matcher.aux.matches(name) || len(matcher.bindings.matching(name)) > 0 {
			report.OwnedFiles++
		} else {
			report.UnownedFiles++
			report.Unowned = append(report.Unowned, name)
			addFinding("unowned_file", name, name, "Assign this file to an owning module, add it to auxiliary_paths, or explain it in .cc-topology/probe.json passes.")
		}
	}

	for _, anchor := range matcher.anchors {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if !anchor.matchesAny(fileSet, clean) {
			target := anchor.node + ":" + anchor.path
			addFinding("missing_anchor_file", anchor.path, target, "Fix the anchor in "+anchor.node+" so it matches an existing file, or explain it in .cc-topology/probe.json passes.")
		}
	}

	if tree != nil {
		for _, dep := range tree.Dependencies {
			if dep.Manifest != "" && !fileSet[dep.Manifest] {
				target := dep.ID + ":" + dep.Manifest
				addFinding("missing_dep_manifest", dep.Manifest, target, "Restore manifest "+dep.Manifest+" or update dependency "+dep.ID+", or explain it in .cc-topology/probe.json passes.")
			}
		}
	}

	for _, f := range findings {
		if note, ok := matchPass(probes, f); ok {
			f.PassNote = note
			report.Passed = append(report.Passed, f)
		} else {
			report.Gaps = append(report.Gaps, f)
		}
	}
	sortFindings(report.Gaps)
	sortFindings(report.Passed)
	return report
}
