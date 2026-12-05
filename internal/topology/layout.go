package topology

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	TotalSizeLimit = 32 << 20
	MaxShards      = 2048
)

func IsShardFile(name string) bool {
	rel, ok := strings.CutPrefix(name, LeavesDir+"/")
	if !ok || !ValidateRelative(name) || strings.ContainsAny(rel, "*?") || path.Ext(rel) != ".json" && path.Ext(rel) != ".yaml" {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".tmp") || strings.HasSuffix(part, ".tmp.json") || strings.HasSuffix(part, ".tmp.yaml") {
			return false
		}
	}
	return true
}

func IsDepsFile(name string) bool {
	return name == DirDepsJSONFile || name == DirDepsYAMLFile
}

func IsFile(name string) bool {
	return name == JSONFile || name == YAMLFile || name == DirJSONFile || name == DirYAMLFile || IsDepsFile(name) || IsShardFile(name)
}

func IsProbeFile(name string) bool {
	return name == ProbeJSONFile || name == ProbeYAMLFile || name == DirProbeJSONFile || name == DirProbeYAMLFile
}

func IsTopologyPath(name string) bool {
	return name == Dir || strings.HasPrefix(name, Dir+"/") || IsFile(name) || IsProbeFile(name)
}

func (t *Topology) Layout() string {
	if t.IsDirectoryLayout() {
		return "directory"
	}
	return "single_file"
}

func (t *Topology) IsDirectoryLayout() bool {
	return t != nil && (t.rootFile == DirJSONFile || t.rootFile == DirYAMLFile)
}

func (t *Topology) RootFile() string      { return t.rootFile }
func (t *Topology) SourceFiles() []string { return slices.Clone(t.sourceFiles) }
func (t *Topology) SourceFile(id string) string {
	if t.IsDirectoryLayout() {
		return t.nodeSources[id]
	}
	return t.rootFile
}
func (t *Topology) SubtreeShards(id string) []string { return slices.Clone(t.subtreeShards[id]) }

func (t *Topology) ShardParent(file string) string { return t.shardParents[file] }

// dependencyPath is the dependency document a directory layout writes, using
// the loaded file when present and otherwise following the skeleton format.
func (t *Topology) dependencyPath() string {
	if t == nil || !t.IsDirectoryLayout() {
		return ""
	}
	if t.depsFile != "" {
		return t.depsFile
	}
	if t.rootFile == DirYAMLFile {
		return DirDepsYAMLFile
	}
	return DirDepsJSONFile
}

type FileSource interface {
	ReadFile(name string) ([]byte, error)
	ListDir(prefix string) ([]string, error)
}

type diskSource struct{ root *os.Root }

func (src diskSource) ReadFile(name string) ([]byte, error) {
	root := src.root
	parts := strings.Split(name, "/")
	for _, part := range parts[:len(parts)-1] {
		info, err := root.Lstat(part)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s contains a non-directory or symlink at %s", name, part)
		}
		sub, err := root.OpenRoot(part)
		if err != nil {
			return nil, err
		}
		defer sub.Close()
		opened, err := sub.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			return nil, fmt.Errorf("%s changed while opening %s", name, part)
		}
		root = sub
	}
	return readIndexFile(root, parts[len(parts)-1])
}

func (src diskSource) ListDir(prefix string) ([]string, error) {
	info, err := src.root.Lstat(prefix)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s must be a directory without symlinks", prefix)
	}
	var files []string
	err = fs.WalkDir(src.root.FS(), prefix, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s must be a regular file without symlinks", name)
		}
		files = append(files, name)
		return nil
	})
	return files, err
}

func Load(root string) (*Topology, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return ReadSource(diskSource{dir})
}

type topologyDocuments struct {
	data   map[string][]byte
	shards []string
}

func snapshotTopology(src FileSource) (topologyDocuments, error) {
	docs := topologyDocuments{data: make(map[string][]byte)}
	files, err := src.ListDir(Dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return docs, err
	}
	names := []string{JSONFile, YAMLFile}
	for _, name := range files {
		switch {
		case IsShardFile(name):
			docs.shards = append(docs.shards, name)
		case name == DirJSONFile || name == DirYAMLFile || IsDepsFile(name):
			names = append(names, name)
		case name == LeavesDir || strings.HasPrefix(name, LeavesDir+"/"):
			return docs, fmt.Errorf("unrecognized topology shard %s", name)
		}
	}
	if len(docs.shards) > MaxShards {
		return docs, fmt.Errorf("topology exceeds %d shards", MaxShards)
	}
	slices.Sort(docs.shards)
	total := 0
	for _, name := range append(names, docs.shards...) {
		data, err := src.ReadFile(name)
		if errors.Is(err, os.ErrNotExist) && (name == JSONFile || name == YAMLFile) {
			continue
		}
		if err != nil {
			return docs, err
		}
		if len(data) > SizeLimit {
			return docs, fmt.Errorf("%s exceeds the %d MiB topology size limit", name, SizeLimit>>20)
		}
		if name != JSONFile && name != YAMLFile {
			total += len(data)
			if total > TotalSizeLimit {
				return docs, fmt.Errorf("directory topology exceeds %d MiB", TotalSizeLimit>>20)
			}
		}
		docs.data[name] = data
	}
	_, hasJSON := docs.data[DirJSONFile]
	_, hasYAML := docs.data[DirYAMLFile]
	if hasJSON || hasYAML {
		for _, name := range []string{ProbeJSONFile, ProbeYAMLFile} {
			_, err := src.ReadFile(name)
			if err == nil {
				docs.data[name] = nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return docs, err
			}
		}
	}
	return docs, nil
}

// loadDependencies merges a directory dependency document into the skeleton.
// An explicitly empty inline list is still a declaration, so double writing
// either form is rejected instead of silently drifting.
func (t *Topology) loadDependencies(docs topologyDocuments) error {
	inline := t.Dependencies != nil
	name := ""
	if _, exists := docs.data[DirDepsJSONFile]; exists {
		name = DirDepsJSONFile
	}
	if _, exists := docs.data[DirDepsYAMLFile]; exists {
		if name != "" {
			t.sourceDiagnostics = append(t.sourceDiagnostics, Diagnostic{
				Code: "multiple_dependencies_files", Target: DirDepsYAMLFile,
				Message: "Both dependency files exist. The JSON dependency list is in use.",
				Paths:   []string{DirDepsJSONFile, DirDepsYAMLFile},
			})
		} else {
			name = DirDepsYAMLFile
		}
	}
	if name == "" {
		t.depsDeclared = inline
		return nil
	}
	if inline {
		return fmt.Errorf("%s cannot be combined with inline dependencies in %s", name, t.rootFile)
	}
	var doc DependencyDocument
	if err := decodeFile(name, docs.data[name], &doc); err != nil {
		return fmt.Errorf("parse %s: %w", name, err)
	}
	if doc.Dependencies == nil {
		return fmt.Errorf("parse %s: dependencies must be an array", name)
	}
	t.Dependencies, t.depsFile = doc.Dependencies, name
	t.sourceFiles = append(t.sourceFiles, name)
	return nil
}

func ReadSource(src FileSource) (*Topology, error) {
	docs, err := snapshotTopology(src)
	if err != nil {
		return nil, err
	}
	return docs.assemble()
}

func (docs topologyDocuments) assemble() (*Topology, error) {
	root := DirJSONFile
	if _, exists := docs.data[root]; !exists {
		root = DirYAMLFile
	}
	data, exists := docs.data[root]
	if !exists {
		if len(docs.shards) != 0 {
			return nil, errors.New(LeavesDir + " contains shards without a topology skeleton")
		}
		return Read(func(name string) ([]byte, error) {
			data, ok := docs.data[name]
			if !ok {
				return nil, os.ErrNotExist
			}
			return data, nil
		})
	}
	t := &Topology{rootFile: root, sourceFiles: []string{root}, nodeSources: make(map[string]string), subtreeShards: make(map[string][]string), shardParents: make(map[string]string)}
	if err := decodeFile(root, data, t); err != nil {
		return nil, fmt.Errorf("parse %s: %w", root, err)
	}
	if err := validateAnchorLineShape(root, data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", root, err)
	}
	if err := t.loadDependencies(docs); err != nil {
		return nil, err
	}
	if err := t.validateStructure(); err != nil {
		return nil, err
	}
	// Group shards before modifying any skeleton slice.
	skeleton := t.index()
	attachments := make(map[string][]Node)
	if err := t.recordSources(t.Nodes, root); err != nil {
		return nil, err
	}
	for _, name := range docs.shards {
		var shard LeafShard
		data := docs.data[name]
		if err := decodeFile(name, data, &shard); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		if err := validateAnchorLineShape(name, data); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		if blank(shard.Parent) || skeleton[shard.Parent] == nil || shard.Nodes == nil {
			return nil, fmt.Errorf("%s requires a skeleton parent and a nodes array (parent %q)", name, shard.Parent)
		}
		if err := (&Topology{Nodes: shard.Nodes}).Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if err := t.recordSources(shard.Nodes, name); err != nil {
			return nil, err
		}
		attachments[shard.Parent] = append(attachments[shard.Parent], shard.Nodes...)
		t.shardParents[name] = shard.Parent
		t.Edges = append(t.Edges, shard.Edges...)
		t.sourceFiles = append(t.sourceFiles, name)
	}
	var attach func([]Node) []string
	attach = func(nodes []Node) []string {
		var all []string
		for i := range nodes {
			n := &nodes[i]
			n.Children = append(n.Children, attachments[n.ID]...)
			shards := attach(n.Children)
			if file := t.nodeSources[n.ID]; IsShardFile(file) {
				shards = append(shards, file)
			}
			slices.Sort(shards)
			shards = slices.Compact(shards)
			t.subtreeShards[n.ID] = shards
			all = append(all, shards...)
		}
		return all
	}
	attach(t.Nodes)
	if err := t.Validate(); err != nil {
		return nil, err
	}
	for i, raw := range t.Edges {
		e := raw.withDefaults(i)
		for _, id := range []string{e.From, e.To} {
			if _, ok := t.nodeSources[id]; id != "external" && !ok {
				return nil, fmt.Errorf("edge %q references unknown node %q", e.ID, id)
			}
		}
		t.Edges[i] = e
	}
	for _, names := range [][]string{{DirJSONFile, DirYAMLFile, JSONFile, YAMLFile}, {ProbeJSONFile, ProbeYAMLFile}} {
		var ignored []string
		for _, name := range names {
			if _, ok := docs.data[name]; ok && name != root {
				ignored = append(ignored, name)
			}
		}
		if len(ignored) == 0 {
			continue
		}
		diagnostic := Diagnostic{Code: "multiple_topology_files", Target: ignored[0], Paths: append([]string{root}, ignored...),
			Message: "The directory skeleton takes precedence. Remove the ignored topology files."}
		if IsProbeFile(ignored[0]) {
			diagnostic.Code = "legacy_probe_file"
			diagnostic.Paths = ignored
			diagnostic.Message = "Move the legacy probe ledger into " + DirProbeJSONFile + " and remove the legacy files."
		}
		t.sourceDiagnostics = append(t.sourceDiagnostics, diagnostic)
	}
	return t, nil
}

func (t *Topology) recordSources(nodes []Node, file string) error {
	for _, node := range nodes {
		if blank(node.ID) || t.nodeSources[node.ID] != "" {
			return fmt.Errorf("%s: blank or duplicate node ID %q", file, node.ID)
		}
		if len(t.nodeSources) == MaxNodes {
			return fmt.Errorf("topology exceeds %d nodes", MaxNodes)
		}
		t.nodeSources[node.ID] = file
		if err := t.recordSources(node.Children, file); err != nil {
			return err
		}
	}
	return nil
}
