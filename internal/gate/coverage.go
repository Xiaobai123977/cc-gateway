package gate

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
)

const (
	topologyQualityCode = "topology_quality"
	wholeFileLineLimit  = 80
)

type CoverageResult struct {
	UnownedFiles  int           `json:"unowned_files"`
	UnownedBlocks int           `json:"unowned_blocks"`
	Gaps          []CoverageGap `json:"gaps"`
}

type CoverageGap struct {
	Kind            string `json:"kind"`
	Path            string `json:"path"`
	Start           int    `json:"start,omitempty"`
	End             int    `json:"end,omitempty"`
	Symbol          string `json:"symbol,omitempty"`
	Message         string `json:"message"`
	WarningID       string `json:"warning_id"`
	SuggestedParent string `json:"suggested_parent,omitempty"`
	SuggestedShard  string `json:"suggested_shard,omitempty"`

	target string
}

type coverageOwner struct {
	id   string
	leaf bool
}

type coverageBinding struct {
	owner  *coverageOwner
	anchor topology.Anchor
}

func (binding *coverageBinding) fine() bool {
	return len(binding.anchor.Symbols) != 0 || len(binding.anchor.Lines) != 0
}

func collectCoverageBindings(nodes []topology.Node) pathBindings[*coverageBinding] {
	paths := newPathBindings[*coverageBinding]()
	seen := make(map[string]bool)
	var collect func([]topology.Node, string)
	collect = func(nodes []topology.Node, parent string) {
		for index, node := range nodes {
			location := fmt.Sprintf("%s/%d", parent, index)
			id := anchorOwnerID(node.ID, location, seen)
			if len(node.Anchors) > 0 {
				owner := &coverageOwner{id, len(node.Children) == 0}
				for _, anchor := range node.Anchors {
					binding := &coverageBinding{owner: owner, anchor: anchor}
					paths.add(anchor.Path, binding)
				}
			}
			collect(node.Children, location)
		}
	}
	collect(nodes, "nodes")
	return paths
}

type coverageFile struct {
	name     string
	bindings []*coverageBinding
	source   bool
}

// ScanLeafCoverage checks tracked paths without running the topology verification plan.
func ScanLeafCoverage(ctx context.Context, root string, tree *topology.Topology, tracked []string) (CoverageResult, error) {
	if !tree.IsLeafGranularity() || len(tracked) == 0 || ctx.Err() != nil {
		return scanLeafCoverage(ctx, nil, tree, tracked)
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return CoverageResult{Gaps: []CoverageGap{}}, err
	}
	defer dir.Close()
	return scanLeafCoverage(ctx, newSourceScan(dir), tree, tracked)
}

func scanLeafCoverage(ctx context.Context, scan *sourceScan, tree *topology.Topology, tracked []string) (CoverageResult, error) {
	result := CoverageResult{Gaps: []CoverageGap{}}
	if !tree.IsLeafGranularity() {
		return result, nil
	}
	if err := ctx.Err(); err != nil || len(tracked) == 0 {
		return result, err
	}
	paths := collectCoverageBindings(tree.Nodes)
	auxiliary := newPathBindings[struct{}]()
	for _, name := range tree.AuxiliaryPaths {
		auxiliary.add(name, struct{}{})
	}
	productionDirs := make(map[string]bool)
	var files []coverageFile
	names := slices.Clone(tracked)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if err := ctx.Err(); err != nil {
			return CoverageResult{}, err
		}
		if topology.IsFile(name) || topology.IsProbeFile(name) || len(auxiliary.matching(name)) > 0 {
			continue
		}
		file := scan.file(name)
		if file.err != nil || !file.info.Mode().IsRegular() {
			continue
		}
		bindings := paths.matching(name)
		isSource := topology.IsSourcePath(name)
		if len(bindings) > 0 {
			parent := path.Dir(name)
			if isSource && !topology.IsTestPath(name) {
				productionDirs[parent] = true
			}
		}
		files = append(files, coverageFile{name, bindings, isSource})
	}

	sourceNeighbors := make(map[string][]*coverageBinding)
	if tree.IsDirectoryLayout() {
		for _, file := range files {
			if file.source && !topology.IsTestPath(file.name) {
				parent := path.Dir(file.name)
				sourceNeighbors[parent] = append(sourceNeighbors[parent], file.bindings...)
			}
		}
	}
	invalidLines := make(invalidLineGroups)
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return CoverageResult{}, err
		}
		name := file.name
		parent := path.Dir(name)
		unowned := len(file.bindings) == 0
		if unowned && topology.IsTestPath(name) && productionDirs[parent] {
			continue
		}
		if unowned {
			result.UnownedFiles++
			result.addGap(CoverageGap{Kind: "unowned_file", Path: name,
				Message: "File has no owning topology node; attach it to a leaf node or declare it in auxiliary_paths."},
				"unowned_file:"+name)
			continue
		}
		lineAnchors := slices.ContainsFunc(file.bindings, func(binding *coverageBinding) bool { return len(binding.anchor.Lines) > 0 })
		if !file.source && !lineAnchors {
			continue
		}
		source, totalLines, err := readCoverageFile(scan, name, file.source)
		if err != nil {
			return CoverageResult{}, fmt.Errorf("scan leaf coverage for %q: %w", name, err)
		}
		invalidLines.collect(file, totalLines)
		if source != nil {
			result.checkSourceCoverage(file, source)
		}
	}
	if err := ctx.Err(); err != nil {
		return CoverageResult{}, err
	}
	invalidLines.addGaps(&result)
	for i := range result.Gaps {
		gap := &result.Gaps[i]
		var bindings []*coverageBinding
		switch gap.Kind {
		case "unowned_file":
			bindings = sourceNeighbors[path.Dir(gap.Path)]
		case "unowned_lines", "coarse_leaf_file":
			bindings = paths.matching(gap.Path)
		}
		if len(bindings) == 0 {
			continue
		}
		file := tree.SourceFile(bindings[0].owner.id)
		parent := tree.ShardParent(file)
		if parent != "" && !slices.ContainsFunc(bindings, func(b *coverageBinding) bool { return tree.SourceFile(b.owner.id) != file }) {
			gap.SuggestedParent, gap.SuggestedShard = parent, file
		}
	}
	slices.SortFunc(result.Gaps, func(left, right CoverageGap) int {
		return cmp.Or(strings.Compare(left.Path, right.Path), cmp.Compare(left.Start, right.Start),
			cmp.Compare(left.End, right.End), strings.Compare(left.Kind, right.Kind), strings.Compare(left.target, right.target))
	})
	return result, nil
}

func (result *CoverageResult) addGap(gap CoverageGap, target string) {
	gap.target = target
	gap.WarningID = warningID(topologyQualityCode, target)
	result.Gaps = append(result.Gaps, gap)
}

func validLineSpan(span [2]int, total int) bool {
	return span[0] >= 1 && span[1] >= span[0] && span[1] <= total
}

type invalidLineGroup struct {
	owner *coverageOwner
	path  string
	span  [2]int
	files []invalidLineFile
}

type invalidLineFile struct {
	path       string
	totalLines int
}

type invalidLineGroups map[string]*invalidLineGroup

func (groups invalidLineGroups) collect(file coverageFile, total int) {
	for _, binding := range file.bindings {
		for _, span := range binding.anchor.Lines {
			if validLineSpan(span, total) {
				continue
			}
			target := fmt.Sprintf("anchor_lines:%s:%s:%d-%d", binding.owner.id, binding.anchor.Path, span[0], span[1])
			group := groups[target]
			if group == nil {
				group = &invalidLineGroup{owner: binding.owner, path: binding.anchor.Path, span: span}
				groups[target] = group
			}
			if last := len(group.files) - 1; last < 0 || group.files[last].path != file.name {
				group.files = append(group.files, invalidLineFile{file.name, total})
			}
		}
	}
}

func (groups invalidLineGroups) addGaps(result *CoverageResult) {
	for target, group := range groups {
		gap := CoverageGap{Kind: "invalid_anchor_lines", Path: group.path, Start: group.span[0], End: group.span[1]}
		prefix := fmt.Sprintf("Node %q anchor %q has invalid lines %d-%d", group.owner.id, group.path, gap.Start, gap.End)
		if len(group.files) == 1 {
			file := group.files[0]
			gap.Path = file.path
			gap.Message = fmt.Sprintf("%s for %s (%d physical lines).", prefix, file.path, file.totalLines)
			result.addGap(gap, target)
			continue
		}
		slices.SortFunc(group.files, func(left, right invalidLineFile) int { return strings.Compare(left.path, right.path) })
		var examples []string
		for _, file := range group.files {
			if len(examples) < 5 {
				examples = append(examples, fmt.Sprintf("%s (%d physical lines)", file.path, file.totalLines))
			}
		}
		if remaining := len(group.files) - len(examples); remaining > 0 {
			examples = append(examples, fmt.Sprintf("%d more", remaining))
		}
		gap.Message = fmt.Sprintf("%s for %d files: %s.", prefix, len(group.files), strings.Join(examples, ", "))
		result.addGap(gap, target)
	}
}

func (result *CoverageResult) checkSourceCoverage(file coverageFile, source *topology.Source) {
	wholeFile := func(binding *coverageBinding) bool { return binding.owner.leaf && !binding.fine() }
	if slices.ContainsFunc(file.bindings, wholeFile) {
		substantive := 0
		for _, line := range source.Substantive {
			if line {
				substantive++
			}
		}
		if substantive <= wholeFileLineLimit {
			return
		}
		if !slices.ContainsFunc(file.bindings, (*coverageBinding).fine) {
			seen := make(map[string]bool)
			for _, binding := range file.bindings {
				owner := binding.owner
				if !wholeFile(binding) || seen[owner.id] {
					continue
				}
				seen[owner.id] = true
				result.addGap(CoverageGap{Kind: "coarse_leaf_file", Path: file.name,
					Message: fmt.Sprintf("Node %q claims %s by path alone (%d substantive lines, limit %d). Split it into functions or code blocks, or explain why it must remain whole.",
						owner.id, file.name, substantive, wholeFileLineLimit)},
					"coarse_leaf_file:"+owner.id+":"+file.name)
			}
			return
		}
	}

	deltas := make([]int, len(source.Lines)+1)
	cover := func(span [2]int) {
		if validLineSpan(span, len(source.Lines)) {
			deltas[span[0]-1]++
			deltas[span[1]]--
		}
	}
	isGo := strings.EqualFold(path.Ext(file.name), ".go")
	declarationOnly := false
	for _, binding := range file.bindings {
		for _, span := range binding.anchor.Lines {
			cover(span)
		}
		for _, symbol := range binding.anchor.Symbols {
			for _, span := range source.SymbolSpans(symbol) {
				cover(span)
				declarationOnly = declarationOnly || !isGo && span[0] == span[1]
			}
		}
	}
	var active, start, end int
	flush := func() {
		if start == 0 {
			return
		}
		symbol := source.SymbolAt(start)
		location := file.name
		if symbol != "" {
			location += " (" + symbol + ")"
		}
		preview := runner.Clip(strings.TrimSpace(source.Lines[start-1]), 120)
		message := fmt.Sprintf("Substantive lines %d-%d in %s have no owner: %q. Add a symbol or explicit lines range.", start, end, location, preview)
		if declarationOnly {
			message += " A non-Go symbol resolved to its declaration line only; use explicit lines to cover its body."
		}
		result.UnownedBlocks++
		result.addGap(CoverageGap{Kind: "unowned_lines", Path: file.name, Start: start, End: end, Symbol: symbol, Message: message},
			fmt.Sprintf("unowned_lines:%s:%d-%d", file.name, start, end))
		start = 0
	}
	for index, substantive := range source.Substantive {
		active += deltas[index]
		if !substantive {
			continue
		}
		if active > 0 {
			flush()
			continue
		}
		if start == 0 {
			start = index + 1
		}
		end = index + 1
	}
	flush()
}

type physicalLineCounter struct {
	newlines     int
	unterminated bool
}

func (counter *physicalLineCounter) Write(data []byte) (int, error) {
	if len(data) > 0 {
		counter.newlines += bytes.Count(data, []byte{'\n'})
		counter.unterminated = data[len(data)-1] != '\n'
	}
	return len(data), nil
}

func readCoverageFile(scan *sourceScan, name string, parse bool) (*topology.Source, int, error) {
	entry := scan.file(name)
	if parse {
		data, err := scan.read(name, entry, 0)
		if err != nil {
			return nil, 0, err
		}
		source := entry.parse(name, data)
		return source, len(source.Lines), nil
	}
	var lines physicalLineCounter
	if entry.loaded {
		_, _ = lines.Write(entry.data)
	} else {
		file, err := scan.open(name, entry)
		if err != nil {
			return nil, 0, err
		}
		defer file.Close()
		if _, err := io.Copy(&lines, file); err != nil {
			return nil, 0, err
		}
	}
	if lines.unterminated {
		lines.newlines++
	}
	return nil, lines.newlines, nil
}
