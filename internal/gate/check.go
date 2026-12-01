package gate

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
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
	var observe func(string)
	var signatureTime time.Duration
	if id != "" {
		observe = func(line string) {
			start := time.Now()
			signatures.line(line)
			signatureTime += time.Since(start)
		}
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
	if id != "" {
		elapsed := (signatureTime + time.Since(start)).Milliseconds()
		report.StaticChecks[3].DurationMS = &elapsed
	}
	report.SetStaticChecks(id != "")
	return diff, report, err
}

func check(ctx context.Context, w worktree.Workspace, original *topology.Topology, id string, diff worktree.Diff) (Report, error) {
	report := Report{Passed: true}
	report.SetStaticChecks(id != "")
	scopeStart := time.Now()
	var scope []*regexp.Regexp
	if id != "" {
		if original == nil {
			return report, errors.New("bound task has no original topology")
		}
		n, err := original.Node(id)
		if err != nil {
			return report, err
		}
		seen := make(map[string]bool)
		for _, anchor := range topology.Anchors(n) {
			key := anchorPath(anchor.Path)
			if seen[key] {
				continue
			}
			seen[key] = true
			re, err := topology.CompilePath(key)
			if err != nil {
				return report, err
			}
			scope = append(scope, re)
		}

	}
	for _, change := range diff.Files {
		if topology.IsFile(change.Path) {
			report.TopologyChanged = true
			continue
		}
		matches := func(re *regexp.Regexp) bool { return re.MatchString(change.Path) }
		if slices.ContainsFunc(w.LinkedPaths, func(path string) bool { return change.Path == path || strings.HasPrefix(change.Path, path+"/") }) ||
			id != "" && !slices.ContainsFunc(scope, matches) {
			report.OutOfBounds = append(report.OutOfBounds, change.Path)
		}
	}
	scopeMS := time.Since(scopeStart).Milliseconds()
	report.StaticChecks[0].DurationMS = &scopeMS
	schemaStart := time.Now()
	candidate := original
	if report.TopologyChanged {
		t, err := ReadTopology(w.Path)
		if err != nil {
			report.TopologyErrors = append(report.TopologyErrors, runner.Clip(err.Error(), 512))
			candidate = nil
		} else {
			candidate = t
		}
	}
	var candidateNode topology.Node
	if candidate != nil && id != "" {
		n, err := candidate.Node(id)
		if err != nil {
			report.TopologyErrors = append(report.TopologyErrors, err.Error())
		} else {
			candidateNode = n
		}
	}
	schemaMS := time.Since(schemaStart).Milliseconds()
	report.StaticChecks[1].DurationMS = &schemaMS
	if candidate == nil && !report.TopologyChanged {
		// An unbound diff has no tracked topology loaded.
		if current, err := ReadTopology(w.Path); err == nil {
			candidate = current
		}
	}
	report.Diagnostics = topology.Diagnose(candidate, w.Path)
	if candidateNode.ID != "" {
		start := time.Now()
		var err error
		report.AnchorErrors, err = checkAnchors(ctx, w, topology.Anchors(candidateNode), diff.Tracked)
		elapsed := time.Since(start).Milliseconds()
		report.StaticChecks[2].DurationMS = &elapsed
		if err != nil {
			return report, err
		}
	} else {
		report.StaticChecks[2].Status = "skipped"
	}
	report.Passed = len(report.OutOfBounds)+len(report.TopologyErrors)+len(report.AnchorErrors) == 0
	return report, nil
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
	filename := filepath.Join(root, filepath.FromSlash(name))
	resolved, err := filepath.EvalSymlinks(filename)
	if err != nil {
		return nil, err
	}
	if resolved != filename && resolved != filepath.Clean(filename) {
		return nil, fmt.Errorf("%s must resolve to its path inside the worktree", name)
	}
	info, err := os.Lstat(filename)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", name)
	}
	return os.Open(filename)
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
				return nil, err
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
			declared = goDeclarations(name, source)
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

func goDeclarations(name string, source []byte) map[string]bool {
	declared := make(map[string]bool)
	file, _ := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if file == nil {
		return declared
	}
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			declared[d.Name.Name] = true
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
