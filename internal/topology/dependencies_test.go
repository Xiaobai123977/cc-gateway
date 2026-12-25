package topology

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const dependencyFixture = `{"dependencies":[
 {"id":"go-runtime","kind":"runtime","name":"go","version":"1.25.0","manifest":"go.mod"},
 {"id":"yaml","kind":"library","name":"gopkg.in/yaml.v3","version":"v3.0.1","manifest":"go.mod","consumers":["mcp"]},
 {"id":"sdk","kind":"library","name":"github.com/modelcontextprotocol/go-sdk","version":"v1.8.0","consumers":["stdio"]},
 {"id":"user32","kind":"native_lib","name":"user32.dll","platforms":["windows"],"probeability":"platform_only","consumers":["tray"]},
 {"id":"git","kind":"cli","name":"git","probeability":"local","consumers":["gateway"]}
]}`

func dependencyRepository(test *testing.T) string {
	test.Helper()
	root := test.TempDir()
	layoutFile(test, root, DirJSONFile, `{"nodes":[{"id":"gateway","name":"Gateway","children":[{"id":"mcp","name":"MCP"},{"id":"tray","name":"Tray"}]}]}`)
	layoutFile(test, root, LeavesDir+"/mcp.json", `{"parent":"mcp","nodes":[{"id":"stdio","name":"Stdio"}]}`)
	layoutFile(test, root, DirDepsJSONFile, dependencyFixture)
	return root
}

func dependencyIDs(deps []Dependency) []string {
	out := make([]string, len(deps))
	for i, dep := range deps {
		out[i] = dep.ID
	}
	return out
}

func TestDirectoryDependenciesLoadAndQuery(test *testing.T) {
	root := dependencyRepository(test)
	var cache IndexCache
	index := loadIndexForTest(test, &cache, root)
	tree := index.Tree()
	if len(tree.Dependencies) != 5 ||
		!slices.Contains(tree.sourceFiles, DirDepsJSONFile) {
		test.Fatalf("dependency document was not assembled: %+v", tree.Dependencies)
	}
	stats := index.Stats()
	if stats.DepsFile != DirDepsJSONFile || stats.DependencyCount != 5 || stats.ShardCount != 1 {
		test.Fatalf("stats: %+v", stats)
	}
	if index.ByDepID["user32"] == nil || index.ByDepID["user32"].Name != "user32.dll" ||
		!slices.Equal(index.DepsByNode["tray"], []int{3}) {
		test.Fatalf("dependency indexes: %+v, %+v", index.ByDepID, index.DepsByNode)
	}
	for _, testCase := range []struct {
		node string
		want []string
	}{
		{"", []string{"go-runtime", "user32", "sdk", "yaml", "git"}},
		{"gateway", []string{"go-runtime", "user32", "sdk", "yaml", "git"}},
		{"mcp", []string{"go-runtime", "sdk", "yaml", "git"}},
		{"stdio", []string{"go-runtime", "sdk", "yaml", "git"}},
		{"tray", []string{"go-runtime", "user32", "git"}},
		{"missing", nil},
	} {
		if got := dependencyIDs(index.SubtreeDeps(testCase.node)); !slices.Equal(got, testCase.want) {
			test.Errorf("subtree deps for %q: %v, want %v", testCase.node, got, testCase.want)
		}
	}

	all := runIndexQuery(test, index, QueryOptions{Mode: "deps"}, nil, nil)
	if all.Total != 5 || !slices.Equal(dependencyIDsFromViews(all.Dependencies), []string{"go-runtime", "user32", "sdk", "yaml", "git"}) ||
		!maps.Equal(all.DepsByKind, map[string]int{"runtime": 1, "native_lib": 1, "library": 2, "cli": 1}) {
		test.Fatalf("deps query: %+v", all)
	}
	if all.Dependencies[0].SourceFile != DirDepsJSONFile {
		test.Fatalf("dependency source: %+v", all.Dependencies[0])
	}
	scoped := runIndexQuery(test, index, QueryOptions{Mode: "deps", NodeID: "stdio"}, nil, nil)
	if scoped.Total != 4 || !slices.Equal(dependencyIDsFromViews(scoped.Dependencies), []string{"go-runtime", "sdk", "yaml", "git"}) {
		test.Fatalf("node-scoped deps: %+v", scoped)
	}
	libraries := runIndexQuery(test, index, QueryOptions{Mode: "deps", Kind: "library"}, nil, nil)
	if libraries.Total != 2 || !slices.Equal(dependencyIDsFromViews(libraries.Dependencies), []string{"sdk", "yaml"}) ||
		libraries.DepsByKind["runtime"] != 1 || libraries.DepsByKind["library"] != 2 {
		test.Fatalf("kind filter: %+v", libraries)
	}
	keyword := runIndexQuery(test, index, QueryOptions{Mode: "deps", Query: "windows"}, nil, nil)
	if keyword.Total != 1 || keyword.Dependencies[0].ID != "user32" ||
		len(keyword.Dependencies[0].ConsumerNodes) != 1 || keyword.Dependencies[0].ConsumerNodes[0].ID != "tray" ||
		keyword.Dependencies[0].ConsumerNodes[0].Name != "Tray" {
		test.Fatalf("keyword filter and consumers: %+v", keyword)
	}
	page := runIndexQuery(test, index, QueryOptions{Mode: "deps", Limit: 2, Offset: 1}, nil, nil)
	if page.Total != 5 || page.NextOffset != 3 || !page.Truncated ||
		!slices.Equal(dependencyIDsFromViews(page.Dependencies), []string{"user32", "sdk"}) {
		test.Fatalf("deps page: %+v", page)
	}
	empty := runIndexQuery(test, index, QueryOptions{Mode: "deps", Query: "yaml", Kind: "cli"}, nil, nil)
	if empty.Total != 0 || len(empty.Dependencies) != 0 || empty.DepsByKind["library"] != 1 {
		test.Fatalf("combined filters: %+v", empty)
	}

	node := runIndexQuery(test, index, QueryOptions{Mode: "node", NodeID: "stdio", Limit: 2}, nil, nil)
	if node.Node == nil || len(node.Node.Dependencies) != 2 || !node.Node.DependenciesTruncated ||
		node.Node.Dependencies[0].ID != "go-runtime" {
		test.Fatalf("node dependencies: %+v", node.Node)
	}
	tray := runIndexQuery(test, index, QueryOptions{Mode: "node", NodeID: "tray"}, nil, nil)
	if tray.Node == nil || len(tray.Node.Dependencies) != 3 || tray.Node.Dependencies[0].ID != "go-runtime" ||
		tray.Node.Dependencies[1].ID != "user32" || tray.Node.Dependencies[2].ID != "git" || tray.Node.DependenciesTruncated {
		test.Fatalf("inherited node dependencies: %+v", tray.Node)
	}
}

func dependencyIDsFromViews(views []DependencyView) []string {
	out := make([]string, len(views))
	for i, view := range views {
		out[i] = view.ID
	}
	return out
}

func TestDependencyQueryValidation(test *testing.T) {
	for name, opts := range map[string]QueryOptions{
		"unknown kind":      {Mode: "deps", Kind: "binary"},
		"long query":        {Mode: "deps", Query: strings.Repeat("x", 513)},
		"long lookup query": {Mode: "lookup", Query: strings.Repeat("x", 513)},
	} {
		test.Run(name, func(test *testing.T) {
			if _, err := opts.Normalized(); err == nil {
				test.Fatalf("accepted invalid options: %+v", opts)
			}
		})
	}
	for name, crossMode := range map[string]QueryOptions{
		"kind outside deps":  {Kind: "library"},
		"depth":              {Mode: "deps", Depth: 2},
		"path":               {Mode: "deps", Path: "go.mod"},
		"symbol":             {Mode: "deps", Symbol: "Topology"},
		"line":               {Mode: "deps", Line: 1},
		"shallow selector":   {Query: "x"},
		"coverage with node": {Mode: "coverage", NodeID: "a"},
	} {
		test.Run("ignore/"+name, func(test *testing.T) {
			if _, err := crossMode.Normalized(); err != nil {
				test.Fatalf("rejected cross-mode optional field: %+v, %v", crossMode, err)
			}
		})
	}
	opts, err := (QueryOptions{Mode: " DEPS ", Kind: " Library ", Query: " sdk ", NodeID: " stdio "}).Normalized()
	if err != nil || opts.Mode != "deps" || opts.Kind != "library" || opts.Query != "sdk" || opts.Depth != 1 || opts.Limit != 20 {
		test.Fatalf("normalized deps options: %+v, %v", opts, err)
	}
}

func TestDependencyDocumentValidation(test *testing.T) {
	for name, document := range map[string]string{
		"missing array":      `{}`,
		"duplicate id":       `{"dependencies":[{"id":"same","kind":"library","name":"a"},{"id":"same","kind":"cli","name":"b"}]}`,
		"blank id":           `{"dependencies":[{"id":" ","kind":"library","name":"a"}]}`,
		"control id":         "{\"dependencies\":[{\"id\":\"a\\u0001\",\"kind\":\"library\",\"name\":\"a\"}]}",
		"invalid kind":       `{"dependencies":[{"id":"a","kind":"binary","name":"a"}]}`,
		"invalid phase":      `{"dependencies":[{"id":"a","kind":"library","name":"a","phase":"test"}]}`,
		"invalid probe":      `{"dependencies":[{"id":"a","kind":"library","name":"a","probeability":"sometimes"}]}`,
		"invalid manifest":   `{"dependencies":[{"id":"a","kind":"library","name":"a","manifest":"../go.mod"}]}`,
		"invalid platform":   `{"dependencies":[{"id":"a","kind":"native_lib","name":"a","platforms":["Windows"]}]}`,
		"duplicate platform": `{"dependencies":[{"id":"a","kind":"native_lib","name":"a","platforms":["windows","windows"]}]}`,
		"dangling consumer":  `{"dependencies":[{"id":"a","kind":"library","name":"a","consumers":["ghost"]}]}`,
		"blank consumer":     `{"dependencies":[{"id":"a","kind":"library","name":"a","consumers":[" "]}]}`,
		"unknown field":      `{"dependencies":[{"id":"a","kind":"library","name":"a","extra":true}]}`,
	} {
		test.Run(name, func(test *testing.T) {
			root := test.TempDir()
			layoutFile(test, root, DirJSONFile, `{"nodes":[{"id":"gateway","name":"Gateway"}]}`)
			layoutFile(test, root, DirDepsJSONFile, document)
			if _, err := Load(root); err == nil {
				test.Fatalf("accepted invalid dependency document: %s", document)
			}
		})
	}
}

func TestDirectoryDependenciesRejectSymlink(test *testing.T) {
	root, outside := test.TempDir(), test.TempDir()
	layoutFile(test, root, DirJSONFile, `{"nodes":[{"id":"a","name":"A"}]}`)
	layoutFile(test, outside, "deps.json", `{"dependencies":[]}`)
	if err := os.Symlink(filepath.Join(outside, "deps.json"), filepath.Join(root, DirDepsJSONFile)); err != nil {
		test.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "without symlinks") && !strings.Contains(err.Error(), "regular file") {
		test.Fatalf("symlink dependency file: %v", err)
	}
}

func TestDependencySourceAdapterAndCache(test *testing.T) {
	const rootFile, shardFile = DirJSONFile, LeavesDir + "/gateway.json"
	source := layoutTestSource{
		files: []string{rootFile, shardFile, DirDepsJSONFile},
		data: map[string][]byte{
			rootFile:        []byte(`{"nodes":[{"id":"gateway","name":"Gateway"}]}`),
			shardFile:       []byte(`{"parent":"gateway","nodes":[{"id":"child","name":"Child"}]}`),
			DirDepsJSONFile: []byte(`{"dependencies":[{"id":"git","kind":"cli","name":"git","consumers":["child"]}]}`),
		},
	}
	tree, err := ReadSource(source)
	if err != nil || len(tree.Dependencies) != 1 ||
		len(tree.sourceFiles) != 3 || !slices.Contains(tree.sourceFiles, DirDepsJSONFile) {
		test.Fatalf("file source deps: %+v, %v", tree, err)
	}

	root := test.TempDir()
	layoutFile(test, root, DirJSONFile, `{"nodes":[{"id":"a","name":"A"}]}`)
	layoutFile(test, root, DirDepsJSONFile, `{"dependencies":[{"id":"git","kind":"cli","name":"git"}]}`)
	var cache IndexCache
	first := loadIndexForTest(test, &cache, root)
	if first.Stats().DependencyCount != 1 {
		test.Fatalf("initial dependency count: %+v", first.Stats())
	}
	info, err := os.Stat(filepath.Join(root, DirDepsJSONFile))
	if err != nil {
		test.Fatal(err)
	}
	layoutFile(test, root, DirDepsJSONFile, `{"dependencies":[{"id":"go","kind":"runtime","name":"go"}]}`)
	if err := os.Chtimes(filepath.Join(root, DirDepsJSONFile), info.ModTime(), info.ModTime()); err != nil {
		test.Fatal(err)
	}
	second := loadIndexForTest(test, &cache, root)
	if second == first || second.ByDepID["go"] == nil || second.ByDepID["git"] != nil {
		test.Fatal("dependency edit did not invalidate the cached index")
	}
}

func TestBuildTaskContextDependenciesBudgetLevels(test *testing.T) {
	tree := &Topology{
		Nodes: []Node{
			{ID: "parent", Name: "Parent", Children: []Node{{ID: "child", Name: "Child"}}},
			{ID: "peer", Name: "Peer"},
		},
		Dependencies: []Dependency{
			{ID: "go", Kind: "runtime", Name: "go", Version: "1.25.0"},
			{ID: "child-dll", Kind: "native_lib", Name: "child.dll", Platforms: []string{"windows"}, Probeability: "platform_only", Consumers: []string{"child"}, Note: "only on windows desktops"},
			{ID: "parent-lib", Kind: "library", Name: "parent-lib", Version: "v1.2.3", Consumers: []string{"parent"}, Manifest: "go.mod", Note: "pinned for the parent"},
			{ID: "peer-cli", Kind: "cli", Name: "peer-cli", Consumers: []string{"peer"}, Note: "not inherited"},
		},
	}
	if err := tree.Validate(); err != nil {
		test.Fatal(err)
	}
	contract, prompt, trimmed, err := tree.BuildTaskContext([]string{"child"}, 0)
	if err != nil || trimmed || !slices.Equal(dependencyIDs(contract.Dependencies), []string{"go", "child-dll", "parent-lib"}) {
		test.Fatalf("contract dependencies: %+v, trimmed=%v, %v", contract.Dependencies, trimmed, err)
	}
	for _, marker := range []string{`"go"`, `"parent-lib"`, `"child.dll"`, "only on windows desktops", "pinned for the parent"} {
		if !strings.Contains(prompt, marker) {
			test.Fatalf("level 0 prompt lacks %q: %s", marker, prompt)
		}
	}
	level1, prompt, trimmed, err := tree.BuildTaskContext([]string{"child"}, len(prompt)-1)
	if err != nil || !trimmed || !slices.Equal(dependencyIDs(level1.Dependencies), []string{"go", "child-dll", "parent-lib"}) {
		test.Fatalf("level 1 contract: %+v, trimmed=%v, %v", level1.Dependencies, trimmed, err)
	}
	if strings.Contains(prompt, "only on windows desktops") || strings.Contains(prompt, `"manifest"`) ||
		!strings.Contains(prompt, `"child.dll"`) || !strings.Contains(prompt, `"1.25.0"`) {
		test.Fatalf("level 1 trimming: %s", prompt)
	}
	level2Prompt := ""
	for budget := len(prompt) - 1; budget > 0; budget-- {
		_, candidate, _, err := tree.BuildTaskContext([]string{"child"}, budget)
		if err != nil {
			test.Fatal(err)
		}
		if strings.Contains(candidate, "worker topology --mode deps") {
			level2Prompt = candidate
			break
		}
	}
	if level2Prompt == "" || strings.Contains(level2Prompt, `"child.dll"`) || strings.Contains(level2Prompt, `"dependencies"`) {
		test.Fatalf("level 2 prompt: %s", level2Prompt)
	}
}

func TestDependencyQueryPagination(test *testing.T) {
	deps := make([]Dependency, 0, maxQueryLimit+5)
	for i := 0; i < maxQueryLimit+5; i++ {
		deps = append(deps, Dependency{
			ID: fmt.Sprintf("dep-%02d", i), Kind: "library",
			Name: "package", Note: strings.Repeat("note ", 200),
		})
	}
	tree := &Topology{Nodes: []Node{{ID: "root", Name: "Root"}}, Dependencies: deps}
	index := NewIndex(tree)
	result := runIndexQuery(test, index, QueryOptions{Mode: "deps", Limit: 20}, nil, nil)
	if !result.Truncated || len(result.Dependencies) != 20 || result.NextOffset != 20 || len(result.Dependencies[0].Note) > 512 {
		test.Fatalf("expected a paginated dependency page: len=%d, next=%d, truncated=%v", len(result.Dependencies), result.NextOffset, result.Truncated)
	}
}

func TestDependencyJSONShape(test *testing.T) {
	view := DependencyView{
		Dependency:    Dependency{ID: "go", Kind: "runtime", Name: "go", Version: "1.25.0"},
		ConsumerNodes: []NodeRef{{ID: "gateway", Name: "Gateway"}},
		SourceFile:    DirDepsJSONFile,
	}
	data, err := json.Marshal(view)
	if err != nil {
		test.Fatal(err)
	}
	for _, marker := range []string{`"id":"go"`, `"kind":"runtime"`, `"consumer_nodes":[{"id":"gateway","name":"Gateway"}]`, `"source_file":".cc-topology/dependencies.json"`} {
		if !strings.Contains(string(data), marker) {
			test.Fatalf("dependency view %s lacks %s", data, marker)
		}
	}
}
