package gate

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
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

	target      string
	fingerprint string
}

type coverageOwner struct {
	id          string
	leaf        bool
	fingerprint string
}

type coverageBinding struct {
	owner  *coverageOwner
	anchor topology.Anchor
}

func (binding *coverageBinding) fine() bool {
	return len(binding.anchor.Symbols) != 0 || len(binding.anchor.Lines) != 0
}

type directoryBindings map[string]map[*coverageBinding]struct{}

func (dirs directoryBindings) add(dir string, bindings ...*coverageBinding) {
	if dirs[dir] == nil {
		dirs[dir] = make(map[*coverageBinding]struct{})
	}
	for _, binding := range bindings {
		dirs[dir][binding] = struct{}{}
	}
}

func collectCoverageBindings(nodes []topology.Node) (pathBindings[*coverageBinding], directoryBindings) {
	paths := newPathBindings[*coverageBinding]()
	dirs := make(directoryBindings)
	seen := make(map[string]bool)
	var collect func([]topology.Node, string)
	collect = func(nodes []topology.Node, parent string) {
		for index, node := range nodes {
			location := fmt.Sprintf("%s/%d", parent, index)
			id := anchorOwnerID(node.ID, location, seen)
			if len(node.Anchors) > 0 {
				anchors := normalizedAnchors(node.Anchors)
				owner := &coverageOwner{id, len(node.Children) == 0, localFingerprint(node.ID, anchors)}
				for _, anchor := range anchors {
					binding := &coverageBinding{owner: owner, anchor: anchor}
					if paths.add(anchor.Path, binding) {
						dir, directoryPattern := strings.CutSuffix(anchor.Path, "/")
						if !directoryPattern {
							dir = path.Dir(anchor.Path)
						}
						if !strings.ContainsAny(dir, "*?") {
							dirs.add(dir, binding)
						}
					}
				}
			}
			collect(node.Children, location)
		}
	}
	collect(nodes, "nodes")
	return paths, dirs
}

func coverageBindingsFingerprint(bindings []*coverageBinding) string {
	type entry struct {
		NodeID string
		Anchor topology.Anchor
	}
	anchors := make([]entry, 0, len(bindings))
	for _, binding := range bindings {
		anchors = append(anchors, entry{binding.owner.id, binding.anchor})
	}
	return localFingerprint(sortJSON(anchors))
}

type coverageFile struct {
	name     string
	bindings []*coverageBinding
	source   bool
}

// ScanLeafCoverage checks tracked paths without running the topology verification plan.
func ScanLeafCoverage(ctx context.Context, root string, tree *topology.Topology, tracked []string) (CoverageResult, error) {
	result := CoverageResult{Gaps: []CoverageGap{}}
	if !tree.IsLeafGranularity() {
		return result, nil
	}
	if err := ctx.Err(); err != nil || len(tracked) == 0 {
		return result, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return result, err
	}
	defer dir.Close()

	paths, dirs := collectCoverageBindings(tree.Nodes)
	aux := slices.Clone(tree.AuxiliaryPaths)
	slices.Sort(aux)
	auxiliary := newPathBindings[struct{}]()
	for _, name := range aux {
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
		info, err := dir.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		bindings := paths.matching(name)
		isSource := topology.IsSourcePath(name)
		if len(bindings) > 0 {
			parent := path.Dir(name)
			dirs.add(parent, bindings...)
			if isSource && !topology.IsTestPath(name) {
				productionDirs[parent] = true
			}
		}
		files = append(files, coverageFile{name, bindings, isSource})
	}

	dirFingerprints := make(map[string]string)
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
		lineAnchors := slices.ContainsFunc(file.bindings, func(binding *coverageBinding) bool { return len(binding.anchor.Lines) > 0 })
		if !unowned && !file.source && !lineAnchors {
			continue
		}
		source, totalLines, digest, err := readCoverageFile(dir, name, file.source && !unowned, lineAnchors)
		if err != nil {
			return CoverageResult{}, fmt.Errorf("scan leaf coverage for %q: %w", name, err)
		}
		if unowned {
			fingerprint, ok := dirFingerprints[parent]
			if !ok {
				fingerprint = coverageBindingsFingerprint(slices.Collect(maps.Keys(dirs[parent])))
				dirFingerprints[parent] = fingerprint
			}
			result.UnownedFiles++
			result.addGap(CoverageGap{Kind: "unowned_file", Path: name,
				Message: "File has no owning topology node; attach it to a leaf node or declare it in auxiliary_paths."},
				"unowned_file:"+name, localFingerprint(name, digest, aux, fingerprint))
			continue
		}
		invalidLines.collect(file, totalLines, digest)
		if source != nil {
			result.checkSourceCoverage(file, source, digest)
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

func (result *CoverageResult) addGap(gap CoverageGap, target, fingerprint string) {
	gap.target, gap.fingerprint = target, fingerprint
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
	anchorFile
	totalLines int
}

type invalidLineGroups map[string]*invalidLineGroup

func (groups invalidLineGroups) collect(file coverageFile, total int, digest [sha256.Size]byte) {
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
			if last := len(group.files) - 1; last < 0 || group.files[last].Path != file.name {
				group.files = append(group.files, invalidLineFile{anchorFile{Path: file.name, Hash: digest}, total})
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
			gap.Path = file.Path
			gap.Message = fmt.Sprintf("%s for %s (%d physical lines).", prefix, file.Path, file.totalLines)
			result.addGap(gap, target, localFingerprint(group.owner.fingerprint, file.Path, file.Hash))
			continue
		}
		slices.SortFunc(group.files, func(left, right invalidLineFile) int { return strings.Compare(left.Path, right.Path) })
		files := make([]anchorFile, 0, len(group.files))
		var examples []string
		for _, file := range group.files {
			files = append(files, file.anchorFile)
			if len(examples) < 5 {
				examples = append(examples, fmt.Sprintf("%s (%d physical lines)", file.Path, file.totalLines))
			}
		}
		if remaining := len(files) - len(examples); remaining > 0 {
			examples = append(examples, fmt.Sprintf("%d more", remaining))
		}
		gap.Message = fmt.Sprintf("%s for %d files: %s.", prefix, len(files), strings.Join(examples, ", "))
		result.addGap(gap, target, localFingerprint(group.owner.fingerprint, files))
	}
}

func (result *CoverageResult) checkSourceCoverage(file coverageFile, source *topology.Source, digest [sha256.Size]byte) {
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
					Message: fmt.Sprintf("Node %q claims %s by path alone (%d substantive lines, limit %d). Split it into functions or code blocks, or explain why it must remain whole in .cc-probe.json.",
						owner.id, file.name, substantive, wholeFileLineLimit)},
					"coarse_leaf_file:"+owner.id+":"+file.name, localFingerprint(owner.fingerprint, digest))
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
	fingerprint := ""
	flush := func() {
		if start == 0 {
			return
		}
		if fingerprint == "" {
			fingerprint = localFingerprint(file.name, digest, coverageBindingsFingerprint(file.bindings))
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
			fmt.Sprintf("unowned_lines:%s:%d-%d", file.name, start, end), fingerprint)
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

func readCoverageFile(root *os.Root, name string, parse, countLines bool) (*topology.Source, int, [sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := openRootRegular(root, name)
	if err != nil {
		return nil, 0, digest, err
	}
	defer file.Close()
	if parse {
		data, err := io.ReadAll(file)
		if err != nil {
			return nil, 0, digest, err
		}
		source := topology.ParseSource(name, data)
		return source, len(source.Lines), sha256.Sum256(data), nil
	}
	hash := sha256.New()
	var writer io.Writer = hash
	var lines physicalLineCounter
	if countLines {
		writer = io.MultiWriter(hash, &lines)
	}
	if _, err := io.Copy(writer, file); err != nil {
		return nil, 0, digest, err
	}
	copy(digest[:], hash.Sum(nil))
	if lines.unterminated {
		lines.newlines++
	}
	return nil, lines.newlines, digest, nil
}
