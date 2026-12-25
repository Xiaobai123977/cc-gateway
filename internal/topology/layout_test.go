package topology

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func layoutFile(t *testing.T, root, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0700); err != nil {
		t.Fatal(err)
	}
	writeIndexTestFile(t, root, name, text)
}

func TestQuerySchemaExample(t *testing.T) {
	result := QuerySchema()
	if result.Mode != "schema" || !json.Valid(result.Schema) {
		t.Fatal("invalid schema result")
	}
	var schema struct {
		WorkerSubmit string                     `json:"worker submit"`
		Example      map[string]json.RawMessage `json:"example"`
	}
	if err := json.Unmarshal(result.Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.WorkerSubmit == "" {
		t.Fatal("schema is missing worker submit usage")
	}
	root := t.TempDir()
	const shard = LeavesDir + "/cli.json"
	for _, file := range []string{DirJSONFile, shard, DirDepsJSONFile, DirProbeJSONFile} {
		data, ok := schema.Example[strings.TrimPrefix(file, Dir+"/")]
		if !ok {
			t.Fatalf("schema example is missing %s", file)
		}
		layoutFile(t, root, file, string(data))
	}
	tree, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if tree.SourceFile("cli") != DirJSONFile || tree.SourceFile("main") != shard ||
		len(tree.Dependencies) != 1 || len(tree.AuxiliaryPaths) == 0 {
		t.Fatalf("incomplete schema example: %+v", tree)
	}
	if steps, err := tree.ResolveVerifyPlan("main"); err != nil || len(steps) == 0 {
		t.Fatalf("example verification: %v, %v", steps, err)
	}
	if probe := LoadProbeDocument(root).Nodes["main"]; !probe.Valid() {
		t.Fatalf("invalid example probe: %+v", probe)
	}
}

func TestDirectoryTopologyIndexAndContract(t *testing.T) {
	root := t.TempDir()
	var cache IndexCache
	const a = LeavesDir + "/a.json"
	const b = LeavesDir + "/a-other.json"
	const nested = LeavesDir + "/nested/second.json"
	layoutFile(t, root, DirJSONFile, `{"auxiliary_paths":[".cc-topology/**"],"nodes":[{"id":"a","name":"A"},{"id":"b","name":"B"}]}`)
	layoutFile(t, root, a, `{"parent":"a","nodes":[{"id":"first","name":"First","code_anchors":[{"path":"a.go","symbols":["Helper1","Helper2","Helper3","Helper4","Helper5","Helper6","Helper7","Helper8","First"]}]}],"edges":[{"from":"first","to":"second","direction":"roundtrip"}]}`)
	layoutFile(t, root, b, `{"parent":"b","nodes":[{"id":"other","name":"Other"}]}`)
	layoutFile(t, root, nested, `{"parent":"a","nodes":[{"id":"second","name":"Second"}]}`)
	layoutFile(t, root, LeavesDir+"/.DS_Store", "mac metadata")
	layoutFile(t, root, LeavesDir+"/a.json.swp", "vim swap")
	layoutFile(t, root, LeavesDir+"/README.md", "notes")
	idx := loadIndexForTest(t, &cache, root)
	tree := idx.Tree()
	if idx.Stats().ShardCount != 3 || idx.Stats().Layout != "directory" || tree.SourceFile("first") != a ||
		!slices.Equal(tree.SubtreeShards("a"), []string{a, nested}) || idx.Node("a").Children[1].ID != "second" {
		t.Fatalf("unexpected topology: %+v", idx.Stats())
	}
	q := runIndexQuery(t, idx, QueryOptions{Mode: "lookup", Symbol: "First"}, nil, nil)
	if len(q.Matches) != 1 || q.Matches[0].SourceFile != a {
		t.Fatalf("lookup: %+v", q)
	}
	q = runIndexQuery(t, idx, QueryOptions{Mode: "lookup", Query: "First"}, nil, nil)
	if len(q.Matches) != 1 || q.Matches[0].Anchor == nil || len(q.Matches[0].Anchor.Symbols) == 0 || q.Matches[0].Anchor.Symbols[0] != "First" {
		t.Fatalf("keyword lookup omitted the matching symbol: %+v", q)
	}
	if loadIndexForTest(t, &cache, root) != idx {
		t.Fatal("unchanged directory should hit cache")
	}
	projection := runIndexQuery(t, idx, QueryOptions{NodeID: "a", Depth: 1}, nil, nil)
	if len(projection.Edges) != 1 || projection.Edges[0].From != "first" || projection.Edges[0].To != "second" {
		t.Fatalf("projection across shards: %+v", projection)
	}
	contract, _, _, err := tree.BuildTaskContext([]string{"a"}, 64)
	if err != nil || !slices.Equal(contract.TopologyShards, []string{a, nested}) ||
		!slices.Equal(contract.TopologyPaths, []string{DirJSONFile, DirDepsJSONFile, DirProbeJSONFile, a, nested}) {
		t.Fatalf("contract shard guidance: %+v, %v", contract, err)
	}
	layoutFile(t, root, nested, `{"parent":"a","nodes":[{"id":"second","name":"Edited"}]}`)
	if next := loadIndexForTest(t, &cache, root); next == idx || next.Node("second").Name != "Edited" {
		t.Fatal("shard edit did not invalidate cache")
	}
	next := loadIndexForTest(t, &cache, root)
	if err := os.Remove(filepath.Join(root, b)); err != nil {
		t.Fatal(err)
	}
	if removed := loadIndexForTest(t, &cache, root); removed == next || removed.Node("other") != nil || removed.Stats().ShardCount != 2 {
		t.Fatal("shard removal did not invalidate cache")
	}
}

func TestDirectoryTopologyRejectsInvalidShards(t *testing.T) {
	for _, test := range []struct{ name, shard, want string }{
		{"missing skeleton", `{"parent":"a","nodes":[]}`, "requires .cc-topology/topology.json"},
		{"missing parent", `{"parent":"missing","nodes":[]}`, "requires a skeleton parent"},
		{"duplicate ID", `{"parent":"a","nodes":[{"id":"a","name":"duplicate"}]}`, "duplicate node"},
		{"strict keys", `{"parent":"a","nodes":[],"unknown":true}`, "unknown field"},
		{"dangling edge", `{"parent":"a","nodes":[],"edges":[{"from":"a","to":"missing"}]}`, "unknown node"},
		{"line shape", `{"parent":"a","nodes":[{"id":"b","name":"B","code_anchors":[{"path":"b","lines":[[1,2,3]]}]}]}`, "unknown field"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if test.name != "missing skeleton" {
				layoutFile(t, root, DirJSONFile, `{"nodes":[{"id":"a","name":"A"}]}`)
			}
			layoutFile(t, root, LeavesDir+"/a.json", test.shard)
			if _, err := Load(root); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("load: %v", err)
			}
		})
	}
}

func TestDirectoryTopologyAndProbeRejectSymlink(t *testing.T) {
	root, target := t.TempDir(), t.TempDir()
	if err := os.Symlink(target, filepath.Join(root, Dir)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Load(root); err == nil {
		t.Fatal("loaded a symlink as directory")
	}
	layoutFile(t, target, DirProbeJSONFile[len(Dir)+1:], `{"nodes":{"sample":{"status":"probed","note":"outside"}}}`)
	if len(LoadProbeDocument(root).Nodes) != 0 {
		t.Fatal("read probe notes through symlink")
	}
	root = t.TempDir()
	layoutFile(t, root, DirJSONFile, `{"nodes":[{"id":"a","name":"A"}]}`)
	layoutFile(t, target, "external.json", `{"parent":"a","nodes":[]}`)
	for _, test := range []struct{ target, name string }{
		{target, LeavesDir + "/nested"},
		{filepath.Join(target, "external.json"), LeavesDir + "/external.json"},
	} {
		name := filepath.Join(root, test.name)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(test.target, name); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "without symlinks") {
			t.Fatalf("accepted symlink %s: %v", test.name, err)
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
}

type layoutTestSource struct {
	files []string
	data  map[string][]byte
}

func (s layoutTestSource) ListDir(string) ([]string, error) { return s.files, nil }
func (s layoutTestSource) ReadFile(name string) ([]byte, error) {
	if data, ok := s.data[name]; ok {
		return data, nil
	}
	return nil, os.ErrNotExist
}

func TestDirectoryTopologyLimits(t *testing.T) {
	tooMany := layoutTestSource{}
	for i := 0; i <= MaxShards; i++ {
		tooMany.files = append(tooMany.files, fmt.Sprintf("%s/%04d.json", LeavesDir, i))
	}
	if _, err := ReadSource(tooMany); err == nil || !strings.Contains(err.Error(), "shards") {
		t.Fatalf("shard count: %v", err)
	}
	files := []string{DirJSONFile}
	large := make([]byte, SizeLimit)
	data := map[string][]byte{DirJSONFile: []byte(`{"nodes":[]}`)}
	count := TotalSizeLimit/SizeLimit + 1
	for i := range count {
		name := fmt.Sprintf("%s/large-%02d.json", LeavesDir, i)
		files = append(files, name)
		data[name] = large
	}
	s := layoutTestSource{files: files, data: data}
	if _, err := ReadSource(s); err == nil || !strings.Contains(err.Error(), "directory topology exceeds") {
		t.Fatalf("total size: %v", err)
	}
	s.data[files[1]] = make([]byte, SizeLimit+1)
	if _, err := ReadSource(s); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("per-file size: %v", err)
	}
}
