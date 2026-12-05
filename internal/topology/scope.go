package topology

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

type Scope struct {
	bound         bool
	paths         []*regexp.Regexp
	tests         []*regexp.Regexp
	directory     bool
	topologyPaths []*regexp.Regexp
	otherShards   map[string]bool
}

func AnchoredScope(anchors []Anchor) Scope {
	s := Scope{bound: true}
	for _, a := range anchors {
		re, err := CompilePath(a.Path)
		if err != nil {
			continue
		}
		s.paths = append(s.paths, re)
		if IsTestPath(a.Path) {
			continue
		}
		pattern := a.Path
		if !strings.HasSuffix(pattern, "/") && path.Base(pattern) != "**" {
			pattern = path.Join(path.Dir(pattern), "__cc_test__")
		}
		if dir, err := CompilePath(pattern); err == nil {
			s.tests = append(s.tests, dir)
		}
	}
	return s
}

func (t *Topology) TaskScope(ids []string) (Scope, error) {
	if len(ids) == 0 {
		return Scope{}, nil
	}
	if t == nil {
		return Scope{}, ErrMissing
	}
	var anchors []Anchor
	for _, id := range ids {
		n, err := t.Node(id)
		if err != nil {
			return Scope{}, err
		}
		anchors = append(anchors, Anchors(n)...)
	}
	s := AnchoredScope(anchors)
	s.allow(t.AuxiliaryPaths)
	if t.IsDirectoryLayout() {
		paths, shards := t.taskTopologyPaths(ids)
		s.allowTopology(paths, t.otherShards(paths, shards))
	}
	return s, nil
}

func (c Contract) Scope() Scope {
	nodes := c.Nodes
	if len(nodes) == 0 {
		nodes = []Node{c.Node}
	}
	var anchors []Anchor
	for _, n := range nodes {
		anchors = append(anchors, Anchors(n)...)
	}
	s := AnchoredScope(anchors)
	s.allow(c.AllowedPaths)
	if c.TopologyLayout == "directory" {
		s.allowTopology(c.TopologyPaths, c.OtherShards)
	}
	return s
}

func (s *Scope) allow(paths []string) {
	for _, name := range paths {
		if re, err := CompilePath(name); err == nil {
			s.paths = append(s.paths, re)
		}
	}
}

func (s Scope) Contains(name string) bool {
	if !s.bound || IsProbeFile(name) {
		return true
	}
	if IsTopologyPath(strings.ToLower(name)) && !IsTopologyPath(name) {
		return false
	}
	if s.directory && IsTopologyPath(name) {
		return IsFile(name) && !s.otherShards[strings.ToLower(name)] &&
			slices.ContainsFunc(s.topologyPaths, func(re *regexp.Regexp) bool { return re.MatchString(name) })
	}
	return name == JSONFile || name == YAMLFile || s.matches(name)
}

func (s *Scope) allowTopology(paths, blocked []string) {
	s.directory = true
	s.otherShards = make(map[string]bool, len(blocked))
	for _, file := range blocked {
		s.otherShards[strings.ToLower(file)] = true
	}
	for _, name := range paths {
		if name == DirJSONFile || name == DirYAMLFile || IsDepsFile(name) || IsShardFile(strings.ReplaceAll(name, "*", "placeholder")) {
			if re, err := CompilePath(name); err == nil {
				s.topologyPaths = append(s.topologyPaths, re)
			}
		}
	}
}

func (t *Topology) otherShards(paths, shards []string) []string {
	var blocked []string
	for _, file := range t.sourceFiles {
		if !IsShardFile(file) || slices.Contains(shards, file) {
			continue
		}
		for _, pattern := range paths {
			if re, err := CompilePath(pattern); err == nil && re.MatchString(file) {
				blocked = append(blocked, file)
				break
			}
		}
	}
	return blocked
}

func (t *Topology) taskTopologyPaths(ids []string) (paths, shards []string) {
	paths = []string{t.RootFile()}
	if deps := t.dependencyPath(); deps != "" {
		paths = append(paths, deps)
	}
	for _, id := range ids {
		shards = append(shards, t.SubtreeShards(id)...)
		if file := t.SourceFile(id); IsShardFile(file) {
			shards = append(shards, file)
		}
		if ValidateRelative(id) && !strings.ContainsAny(id, "/*?") && (t.ShardParent(t.SourceFile(id)) == "" || len(t.SubtreeShards(id)) == 0) {
			for _, ext := range []string{".json", ".yaml"} {
				// New conventional names are allowed without granting another
				// container's already-owned files that share this prefix.
				paths = append(paths, LeavesDir+"/"+id+ext, LeavesDir+"/"+id+"-*"+ext)
			}
		}
	}
	slices.Sort(shards)
	shards = slices.Compact(shards)
	return append(paths, shards...), shards
}

func (s Scope) matches(name string) bool {
	if slices.ContainsFunc(s.paths, func(re *regexp.Regexp) bool { return re.MatchString(name) }) {
		return true
	}
	return s.ContainsPackageTest(name)
}

// PathOwners returns the owners of the changed paths and whether any path has no node.
func PathOwners(paths []string, trees ...*Topology) ([]string, bool) {
	owners, covered := make(map[string]bool), make(map[string]bool)
	for _, tree := range trees {
		if tree == nil {
			continue
		}
		for id, node := range tree.index() {
			scope := AnchoredScope(node.Anchors)
			for _, name := range paths {
				if scope.matches(name) {
					owners[id], covered[name] = true, true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(owners)), slices.ContainsFunc(paths, func(path string) bool { return !covered[path] })
}

func BoundNodes(t *Topology, ids []string) map[string]bool {
	bound := make(map[string]bool)
	for _, id := range ids {
		if n, err := t.Node(id); err == nil {
			maps.Copy(bound, subtreeIDs(n))
		}
	}
	return bound
}

// DownstreamNodes expands the seed set by one outgoing business or control edge.
func DownstreamNodes(ids []string, trees ...*Topology) []string {
	seeds := make(map[string]bool)
	for _, id := range ids {
		seeds[id] = true
	}
	affected := maps.Clone(seeds)
	for _, tree := range trees {
		if tree == nil {
			continue
		}
		nodes := tree.index()
		for i, raw := range tree.Edges {
			e := raw.withDefaults(i)
			if (e.Layer == "default" || e.Layer == "data" || e.Layer == "control") &&
				seeds[e.From] && nodes[e.To] != nil {
				affected[e.To] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(affected))
}

func (s Scope) ContainsPackageTest(name string) bool {
	if !IsTestPath(name) {
		return false
	}
	file := path.Join(path.Dir(name), "__cc_test__")
	return slices.ContainsFunc(s.tests, func(re *regexp.Regexp) bool { return re.MatchString(file) })
}

func IsTestPath(name string) bool {
	base := strings.ToLower(path.Base(name))
	switch path.Ext(base) {
	case ".go":
		return strings.HasSuffix(base, "_test.go")
	case ".py":
		return strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py")
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		stem := strings.TrimSuffix(base, path.Ext(base))
		return strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec")
	}
	return false
}

func NormalizeNodeIDs(id string, ids []string) ([]string, error) {
	out := make([]string, 0, len(ids)+1)
	if id != "" {
		ids = append([]string{id}, ids...)
	}
	for _, value := range ids {
		if blank(value) || len(value) > 512 || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("invalid node ID %q", value)
		}
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	if len(out) > 32 {
		return nil, fmt.Errorf("node_ids accepts at most 32 entries")
	}
	return out, nil
}
