package gate

import (
	"context"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type Gate struct{ Git worktree.Engine }

var signature = regexp.MustCompile(`^(func\s+(?:\([^)]*\)\s*)?[A-Z]\w*\s*[([]|type\s+[A-Z]\w*\b|export\s+|(?:async\s+)?(?:def|class)\s+[A-Za-z_]\w*|pub(?:\([^)]*\))?\s+(?:async\s+)?(?:fn|struct|enum|trait|type)\s+)`)

type signatureKey struct{ file, line string }

type signatures struct {
	file   string
	hunk   bool
	counts map[signatureKey]int
}

func (s *signatures) line(line string) {
	if strings.HasPrefix(line, "diff --git ") {
		s.file, s.hunk = strings.TrimPrefix(line, "diff --git "), false
		return
	}
	if strings.HasPrefix(line, "@@ ") {
		s.hunk = true
		return
	}
	if !s.hunk || len(line) < 2 || line[0] != '-' && line[0] != '+' {
		return
	}
	body := strings.TrimSpace(line[1:])
	if !signature.MatchString(body) {
		return
	}
	if before, _, ok := strings.Cut(body, "{"); ok {
		body = strings.TrimSpace(before)
	}
	key := signatureKey{s.file, body}
	if line[0] == '+' {
		s.counts[key]++
	} else {
		s.counts[key]--
	}
}

func (s *signatures) lines() []string {
	var out []string
	for key, count := range s.counts {
		if count == 0 {
			continue
		}
		prefix := "+ "
		if count < 0 {
			prefix = "- "
		}
		out = append(out, runner.Clip(prefix+key.line+" ("+key.file+")", 320))
	}
	slices.Sort(out)
	return out[:min(len(out), 24)]
}

// Review checks the complete diff even when the display patch is truncated.
func (g Gate) Review(ctx context.Context, w worktree.Workspace, original *topology.Topology, id string, maxBytes int, confirmed bool) (worktree.Diff, Report, error) {
	var ids []string
	if id != "" {
		ids = []string{id}
	}
	return g.ReviewNodes(ctx, w, original, ids, maxBytes, confirmed)
}

func (g Gate) ReviewNodes(ctx context.Context, w worktree.Workspace, original *topology.Topology, ids []string, maxBytes int, confirmed bool) (worktree.Diff, Report, error) {
	signatures := signatures{counts: make(map[signatureKey]int)}
	var signatureTime time.Duration
	observe := func(line string) {
		start := time.Now()
		signatures.line(line)
		signatureTime += time.Since(start)
	}
	diff, err := g.Git.Diff(ctx, w, maxBytes, observe)
	if err != nil {
		return diff, Report{}, err
	}
	report, err := check(ctx, w, original, ids, diff)
	start := time.Now()
	report.SignatureLines = signatures.lines()
	report.SignatureDrift = len(report.SignatureLines) > 0 && !report.TopologyChanged
	report.Confirmed = report.SignatureDrift && confirmed
	report.Advisories = report.SignatureLines
	if report.SignatureDrift {
		report.Warn("signature_drift", "medium", reviewTarget(ids), "Exported signatures changed without a topology update.", report.SignatureLines...)
	}
	elapsed := (signatureTime + time.Since(start)).Milliseconds()
	report.StaticChecks[3].DurationMS = &elapsed
	report.SetStaticChecks()
	report.ApplyDispositions(nil)
	return diff, report, err
}

func reviewTarget(ids []string) string {
	if len(ids) == 0 {
		return "repository"
	}
	return strings.Join(ids, ", ")
}

func check(ctx context.Context, w worktree.Workspace, original *topology.Topology, ids []string, diff worktree.Diff) (Report, error) {
	report := Report{TreeHash: diff.TreeHash, probeWarnings: topology.LoadProbeDocument(w.Path).Warnings}
	report.HardErrors = slices.Clone(diff.PathErrors)
	report.SetStaticChecks()
	scopeStart := time.Now()
	scope, err := original.TaskScope(ids)
	if err != nil {
		return report, err
	}
	for _, change := range diff.Files {
		if topology.IsFile(change.Path) {
			report.TopologyChanged = true
		}
		if !scope.Contains(change.Path) {
			report.OutOfBounds = append(report.OutOfBounds, change.Path)
			report.Warn("out_of_scope_edit", "medium", change.Path, "This file is outside the planned scope. Explain why the change belongs in this task.", change.Path)
		}
	}
	scopeMS := time.Since(scopeStart).Milliseconds()
	report.StaticChecks[0].DurationMS = &scopeMS
	candidate, err := inspectTopology(ctx, &report, w.Path, original, ids, diff.Tracked)
	if err != nil {
		return report, err
	}
	var anchors []topology.Anchor
	var auxiliary []*regexp.Regexp
	leaf := candidate.IsLeafGranularity()
	if candidate != nil {
		if !leaf {
			for _, n := range candidate.Nodes {
				anchors = append(anchors, topology.Anchors(n)...)
			}
		}
		for _, name := range candidate.AuxiliaryPaths {
			if re, err := topology.CompilePath(name); err == nil {
				auxiliary = append(auxiliary, re)
			}
		}
	}
	coverage := topology.AnchoredScope(anchors)
	tracked := make(map[string]bool, len(diff.Tracked))
	for _, name := range diff.Tracked {
		tracked[name] = true
	}
	var substantive []string
	for _, change := range diff.Files {
		name := change.Path
		matches := func(re *regexp.Regexp) bool { return re.MatchString(name) }
		if topology.IsFile(name) || topology.IsProbeFile(name) || slices.ContainsFunc(auxiliary, matches) {
			continue
		}
		substantive = append(substantive, name)
		if !leaf && tracked[name] && !coverage.Contains(name) && !topology.IsTestPath(name) {
			evidence := []string{name}
			if strings.EqualFold(filepath.Ext(name), ".go") {
				if f, err := openRegular(w.Path, name); err == nil {
					source, _ := io.ReadAll(io.LimitReader(f, 4<<20))
					f.Close()
					for _, symbol := range slices.Sorted(maps.Keys(goDeclarations(name, source, false))) {
						if ast.IsExported(symbol) {
							evidence = append(evidence, symbol)
						}
					}
				}
			}
			report.Warn("orphan_code", "high", name, "No candidate topology node covers this changed file.", evidence...)
		}
	}
	if len(substantive) > 0 && !report.TopologyChanged {
		report.Warn("topology_stale", "medium", reviewTarget(ids), "Substantive files changed without an accompanying topology update.", substantive...)
	}
	report.AddConflict(diff.Conflict)
	return report, nil
}

func (r *Report) AddConflict(conflict *worktree.MergeResult) {
	if conflict == nil {
		return
	}
	for _, name := range conflict.ConflictingFiles {
		r.Warn("git_merge_conflict", "high", name, "Git found conflicting changes on the base branch.", conflict.ConflictSummary)
	}
}

func ReadTopology(root string) (*topology.Topology, error) {
	return topology.Load(root)
}

func openRegular(root, name string) (*os.File, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return openRootRegular(dir, name)
}

func openRootRegular(dir *os.Root, name string) (*os.File, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", name)
	}
	return dir.Open(name)
}

type anchorCheck struct {
	node    topology.Node
	symbols map[string]*regexp.Regexp
	files   []anchorFile
	found   bool
}

type anchorFile struct {
	Path string
	Hash [sha256.Size]byte
}

type anchorKey struct{ node, path string }

type anchorFailure struct {
	NodeID, AnchorPath, Symbol, Kind, Message string
	fingerprint                               string
}

func (f anchorFailure) target() string {
	base := "anchor:" + f.NodeID + ":" + f.AnchorPath
	if f.Kind == "missing_symbol" {
		return base + "#" + f.Symbol
	}
	return base
}

func anchorOwnerID(id, location string, seen map[string]bool) string {
	owner := id
	if strings.TrimSpace(id) == "" || seen[id] {
		owner = location
	}
	seen[id] = true
	return owner
}

func checkAnchors(ctx context.Context, root string, tree *topology.Topology, tracked []string) ([]anchorFailure, error) {
	checks := make(map[anchorKey]*anchorCheck)
	paths := newPathBindings[*anchorCheck]()
	seen := make(map[string]bool)
	var collect func([]topology.Node, string)
	collect = func(nodes []topology.Node, parent string) {
		for index, node := range nodes {
			location := fmt.Sprintf("%s/%d", parent, index)
			owner := anchorOwnerID(node.ID, location, seen)
			for _, anchor := range node.Anchors {
				key := anchorKey{owner, anchor.Path}
				check := checks[key]
				if check == nil {
					check = &anchorCheck{node: node, symbols: make(map[string]*regexp.Regexp)}
					if !paths.add(anchor.Path, check) {
						continue
					}
					checks[key] = check
				}
				for _, symbol := range anchor.Symbols {
					if strings.TrimSpace(symbol) != "" {
						check.symbols[symbol] = regexp.MustCompile(`(?m)^\s*(?:(?:(?:export|default|pub(?:\([^)]*\))?|async|unsafe|declare|abstract)\s+)*(?:(?:func|function|fn|def|class|struct|type|interface|enum|trait|const|let|var)\s+)(?:\([^)]*\)\s*)?)` + regexp.QuoteMeta(symbol) + `(?:[^\pL\pN_]|$)`)
					}
				}
			}
			collect(node.Children, location)
		}
	}
	collect(tree.Nodes, "nodes")
	if len(checks) == 0 {
		return nil, nil
	}
	names := slices.Clone(tracked)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		matching := paths.matching(name)
		if len(matching) == 0 {
			continue
		}
		needSymbols := slices.ContainsFunc(matching, func(check *anchorCheck) bool { return len(check.symbols) > 0 })
		f, err := openRegular(root, name)
		if err != nil {
			continue
		}
		var source []byte
		if needSymbols {
			source, err = io.ReadAll(f)
		}
		f.Close()
		if err != nil {
			return nil, err
		}
		isGo := strings.EqualFold(filepath.Ext(name), ".go")
		checkSource := !isGo && tree.IsLeafGranularity() && topology.IsSourcePath(name)
		var parsed *topology.Source
		var declared map[string]bool
		if needSymbols && isGo {
			declared = goDeclarations(name, source, true)
		}
		var digest [sha256.Size]byte
		if needSymbols {
			digest = sha256.Sum256(source)
		}
		for _, check := range matching {
			check.found = true
			if len(check.symbols) > 0 && !topology.IsProbeFile(name) {
				check.files = append(check.files, anchorFile{Path: name, Hash: digest})
			}
			for symbol, re := range check.symbols {
				if isGo && declared[symbol] || !isGo && re.Match(source) {
					delete(check.symbols, symbol)
				} else if checkSource {
					if parsed == nil {
						parsed = topology.ParseSource(name, source)
					}
					if len(parsed.SymbolSpans(symbol)) > 0 {
						delete(check.symbols, symbol)
					}
				}
			}
		}
	}
	var failures []anchorFailure
	for key, check := range checks {
		if !check.found {
			failures = append(failures, anchorFailure{NodeID: key.node, AnchorPath: key.path, Kind: "missing_file",
				Message: "anchor has no matching file: " + key.path, fingerprint: localFingerprint(check.node.ID, normalizedAnchors(check.node.Anchors), "<missing>")})
			continue
		}
		if len(check.symbols) == 0 {
			continue
		}
		fingerprint := localFingerprint(check.node.ID, normalizedAnchors(check.node.Anchors), check.files)
		for symbol := range check.symbols {
			failures = append(failures, anchorFailure{NodeID: key.node, AnchorPath: key.path, Symbol: symbol, Kind: "missing_symbol",
				Message: fmt.Sprintf("anchor %s missing symbol %s", key.path, symbol), fingerprint: fingerprint})
		}
	}
	slices.SortFunc(failures, func(left, right anchorFailure) int { return strings.Compare(left.target(), right.target()) })
	return failures, nil
}

func goDeclarations(name string, source []byte, includeMethods bool) map[string]bool {
	return topology.GoDeclarations(name, source, includeMethods)
}

var _ Checker = Gate{}
