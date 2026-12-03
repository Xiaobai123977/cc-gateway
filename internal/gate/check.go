package gate

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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
	report, err := check(ctx, w, original, id, diff)
	start := time.Now()
	report.SignatureLines = signatures.lines()
	report.SignatureDrift = len(report.SignatureLines) > 0 && !report.TopologyChanged
	report.Confirmed = report.SignatureDrift && confirmed
	report.Advisories = report.SignatureLines
	if report.SignatureDrift {
		report.Warn("signature_drift", "medium", reviewTarget(id), "Exported signatures changed without a topology update.", report.SignatureLines...)
	}
	elapsed := (signatureTime + time.Since(start)).Milliseconds()
	report.StaticChecks[3].DurationMS = &elapsed
	report.SetStaticChecks()
	report.ApplyDispositions(nil)
	return diff, report, err
}

func reviewTarget(id string) string {
	if id == "" {
		return "repository"
	}
	return id
}

func check(ctx context.Context, w worktree.Workspace, original *topology.Topology, id string, diff worktree.Diff) (Report, error) {
	report := Report{TreeHash: diff.TreeHash}
	report.HardErrors = diff.PathErrors
	report.SetStaticChecks()
	scopeStart := time.Now()
	var scope []*regexp.Regexp
	if id != "" && original != nil {
		n, _ := original.Node(id)
		for _, anchor := range topology.Anchors(n) {
			if re, err := topology.CompilePath(anchor.Path); err == nil {
				scope = append(scope, re)
			}
		}
	}
	for _, change := range diff.Files {
		if topology.IsFile(change.Path) {
			report.TopologyChanged = true
			continue
		}
		matches := func(re *regexp.Regexp) bool { return re.MatchString(change.Path) }
		if id != "" && !slices.ContainsFunc(scope, matches) {
			report.OutOfBounds = append(report.OutOfBounds, change.Path)
			report.Warn("out_of_scope_edit", "medium", change.Path, "This file is outside the planned scope. Explain why the change belongs in this task.", change.Path)
		}
	}
	scopeMS := time.Since(scopeStart).Milliseconds()
	report.StaticChecks[0].DurationMS = &scopeMS
	schemaStart := time.Now()
	candidate, err := ReadTopology(w.Path)
	if err != nil && !errors.Is(err, topology.ErrMissing) {
		message := runner.Clip(err.Error(), 512)
		report.TopologyErrors = append(report.TopologyErrors, message)
		report.HardErrors = append(report.HardErrors, message)
	} else if candidate == nil && (original != nil || report.TopologyChanged) {
		report.Warn("topology_quality", "medium", topology.JSONFile, "The candidate removes the repository topology.")
	}
	if candidate != nil && id != "" {
		if _, err := candidate.Node(id); err != nil {
			report.TopologyErrors = append(report.TopologyErrors, err.Error())
			report.Warn("topology_quality", "medium", id, "The task node is absent from the candidate topology.", err.Error())
		}
	}
	schemaMS := time.Since(schemaStart).Milliseconds()
	report.StaticChecks[1].DurationMS = &schemaMS
	report.AddDiagnostics(topology.Diagnose(candidate, w.Path))
	var anchors []topology.Anchor
	var auxiliary []*regexp.Regexp
	if candidate != nil {
		start := time.Now()
		for _, n := range candidate.Nodes {
			anchors = append(anchors, topology.Anchors(n)...)
		}
		for _, name := range candidate.AuxiliaryPaths {
			if re, err := topology.CompilePath(name); err == nil {
				auxiliary = append(auxiliary, re)
			}
		}
		failures, err := checkAnchors(ctx, w, anchors, diff.Tracked)
		report.AnchorErrors = failures
		elapsed := time.Since(start).Milliseconds()
		report.StaticChecks[2].DurationMS = &elapsed
		if err != nil {
			return report, err
		}
		for _, failure := range failures {
			report.Warn("topology_quality", "medium", topology.JSONFile, "Code anchors need attention.", failure)
		}
	}
	var coverage []*regexp.Regexp
	for _, a := range anchors {
		if re, err := topology.CompilePath(a.Path); err == nil {
			coverage = append(coverage, re)
		}
	}
	tracked := make(map[string]bool, len(diff.Tracked))
	for _, name := range diff.Tracked {
		tracked[name] = true
	}
	var substantive []string
	for _, change := range diff.Files {
		name := change.Path
		matches := func(re *regexp.Regexp) bool { return re.MatchString(name) }
		if topology.IsFile(name) || slices.ContainsFunc(auxiliary, matches) {
			continue
		}
		substantive = append(substantive, name)
		if tracked[name] && !slices.ContainsFunc(coverage, matches) {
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
		report.Warn("topology_stale", "medium", reviewTarget(id), "Substantive files changed without an accompanying topology update.", substantive...)
	}
	report.AddConflict(diff.Conflict)
	return report, nil
}

func (r *Report) AddDiagnostics(diagnostics []topology.Diagnostic) {
	r.Diagnostics = diagnostics
	for _, d := range diagnostics {
		target := d.Target
		if target == "" {
			target = d.NodeID
		}
		r.Warn("topology_quality", "medium", target, d.Message, append([]string{d.Code}, d.Paths...)...)
	}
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
	t, err := topology.Read(func(name string) ([]byte, error) {
		f, err := openRegular(root, name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return io.ReadAll(io.LimitReader(f, topology.SizeLimit+1))
	})
	if err == nil {
		err = t.Validate()
	}
	return t, err
}

func openRegular(root, name string) (*os.File, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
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
	anchor  topology.Anchor
	path    *regexp.Regexp
	symbols map[string]*regexp.Regexp
	found   bool
}

func anchorPath(name string) string {
	if strings.HasSuffix(name, "/") {
		return name + "**"
	}
	return name
}

func checkAnchors(ctx context.Context, w worktree.Workspace, anchors []topology.Anchor, tracked []string) ([]string, error) {
	checks := make(map[string]*anchorCheck, len(anchors))
	for _, a := range anchors {
		key := anchorPath(a.Path)
		c := checks[key]
		if c == nil {
			re, err := topology.CompilePath(key)
			if err != nil {
				continue
			}
			c = &anchorCheck{anchor: a, path: re, symbols: make(map[string]*regexp.Regexp)}
			checks[key] = c
		}
		for _, symbol := range a.Symbols {
			c.symbols[symbol] = regexp.MustCompile(`(?m)^\s*(?:(?:(?:export|default|pub(?:\([^)]*\))?|async|unsafe|declare|abstract)\s+)*(?:(?:func|function|fn|def|class|struct|type|interface|enum|trait|const|let|var)\s+)(?:\([^)]*\)\s*)?)` + regexp.QuoteMeta(symbol) + `(?:[^\pL\pN_]|$)`)
		}
	}
	if len(checks) == 0 {
		return nil, nil
	}
	for _, name := range tracked {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var matching []*anchorCheck
		needSymbols := false
		for _, check := range checks {
			if check.path.MatchString(name) {
				matching = append(matching, check)
				needSymbols = needSymbols || len(check.symbols) > 0
			}
		}
		if len(matching) == 0 {
			continue
		}
		f, err := openRegular(w.Path, name)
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
		var declared map[string]bool
		if needSymbols && isGo {
			declared = goDeclarations(name, source, true)
		}
		for _, check := range matching {
			check.found = true
			for symbol, re := range check.symbols {
				if isGo && declared[symbol] || !isGo && re.Match(source) {
					delete(check.symbols, symbol)
				}
			}
		}
	}
	var failures []string
	for _, check := range checks {
		if !check.found {
			failures = append(failures, "anchor has no matching file: "+check.anchor.Path)
			continue
		}
		for symbol := range check.symbols {
			failures = append(failures, fmt.Sprintf("anchor %s missing symbol %s", check.anchor.Path, symbol))
		}
	}
	slices.Sort(failures)
	return failures, nil
}

func goDeclarations(name string, source []byte, includeMethods bool) map[string]bool {
	declared := make(map[string]bool)
	file, _ := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if file == nil {
		return declared
	}
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if includeMethods || d.Recv == nil {
				declared[d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					declared[spec.Name.Name] = true
				case *ast.ValueSpec:
					for _, id := range spec.Names {
						declared[id.Name] = true
					}
				}
			}
		}
	}
	return declared
}

var _ Checker = Gate{}
