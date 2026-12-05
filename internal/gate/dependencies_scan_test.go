package gate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestScanDependenciesGoModDirectOnly(t *testing.T) {
	scan := scanDependencyTree(t, map[string]string{
		"go.mod": `module example.com/app

go 1.25.0
toolchain go1.25.1

require (
	github.com/modelcontextprotocol/go-sdk v1.8.0
	golang.org/x/sys v0.41.0 // indirect
	// a comment inside the block
	gopkg.in/yaml.v3 v3.0.1
	example.com/hidden v0.1.0 // indirect
)

require github.com/stretchr/testify v1.9.0
require "example.com/quoted" v1.2.3
require golang.org/x/time v0.15.0 // indirect
`,
	})
	if len(scan.Observations) != 5 {
		t.Fatalf("observations: %+v", scan.Observations)
	}
	runtime := findDependency(scan, "runtime", "go", "go.mod")
	if runtime == nil || runtime.Version != "1.25.0" || !slices.Contains(runtime.Evidence, "toolchain go1.25.1") {
		t.Fatalf("runtime: %+v", runtime)
	}
	direct := map[string]string{
		"github.com/modelcontextprotocol/go-sdk": "v1.8.0",
		"gopkg.in/yaml.v3":                       "v3.0.1",
		"github.com/stretchr/testify":            "v1.9.0",
		"example.com/quoted":                     "v1.2.3",
	}
	for name, version := range direct {
		observation := findDependency(scan, "library", name, "go.mod")
		if observation == nil || observation.Version != version {
			t.Fatalf("direct %s: %+v", name, observation)
		}
		if !slices.Equal(observation.Files, []string{"go.mod"}) {
			t.Fatalf("direct %s files: %+v", name, observation.Files)
		}
	}
	for _, indirect := range []string{"golang.org/x/sys", "golang.org/x/time", "example.com/hidden"} {
		if observation := findDependency(scan, "library", indirect, "go.mod"); observation != nil {
			t.Fatalf("indirect %s leaked: %+v", indirect, observation)
		}
	}
}

func TestScanDependenciesPackageJSONPhasesAndExclusions(t *testing.T) {
	scan := scanDependencyTree(t, map[string]string{
		"package.json": `{
  "engines": {"node": ">=20"},
  "dependencies": {"left-pad": "^1.3.0", "local-link": "file:../local"},
  "devDependencies": {"typescript": "~5.6.0"}
}`,
		"node_modules/left-pad/package.json": `{"dependencies": {"vendored": "1.0.0"}}`,
		"vendor/tool/package.json":           `{"dependencies": {"vendored": "1.0.0"}}`,
		"testdata/package.json":              `{"dependencies": {"testdata-pkg": "1.0.0"}}`,
		"examples/package.json":              `{"dependencies": {"example-pkg": "1.0.0"}}`,
		"fixtures/package.json":              `{"dependencies": {"fixture-pkg": "1.0.0"}}`,
	})
	if len(scan.Observations) != 4 {
		t.Fatalf("observations: %+v", scan.Observations)
	}
	node := findDependency(scan, "runtime", "node", "package.json")
	if node == nil || node.Version != ">=20" {
		t.Fatalf("node runtime: %+v", node)
	}
	checks := []struct {
		name, version, phase string
	}{
		{"left-pad", "^1.3.0", "runtime"},
		{"local-link", "file:../local", "runtime"},
		{"typescript", "~5.6.0", "dev"},
	}
	for _, check := range checks {
		observation := findDependency(scan, "library", check.name, "package.json")
		if observation == nil || observation.Version != check.version || observation.Phase != check.phase {
			t.Fatalf("dependency %s: %+v", check.name, observation)
		}
	}
	for _, excluded := range []string{"vendored", "testdata-pkg", "example-pkg", "fixture-pkg"} {
		for _, observation := range scan.Observations {
			if observation.Name == excluded {
				t.Fatalf("excluded package %s was scanned: %+v", excluded, observation)
			}
		}
	}
}

func TestScanDependenciesPackageJSONToleratesBadEngines(t *testing.T) {
	scan := scanDependencyTree(t, map[string]string{
		"package.json": `{"engines": "node", "dependencies": {"left-pad": "1.0.0"}, "devDependencies": {"jest": "29"}}`,
	})
	if len(scan.Observations) != 2 {
		t.Fatalf("observations: %+v", scan.Observations)
	}
	if observation := findDependency(scan, "library", "left-pad", "package.json"); observation == nil || observation.Phase != "runtime" {
		t.Fatalf("left-pad: %+v", observation)
	}
	if observation := findDependency(scan, "library", "jest", "package.json"); observation == nil || observation.Phase != "dev" {
		t.Fatalf("jest: %+v", observation)
	}
}

func TestScanDependenciesCargoPhasesAndInlineTables(t *testing.T) {
	scan := scanDependencyTree(t, map[string]string{
		"Cargo.toml": `[package]
name = "fixture"
rust-version = '1.80'

[dependencies]
serde = "1.0"
tokio = { version = "1.40", features = [
  "rt",
  "macros",
] }
local = { path = "../local" }

[dev-dependencies]
proptest = { version = "1.5" }

[build-dependencies]
cc = "1.1"
`,
	})
	if len(scan.Observations) != 6 {
		t.Fatalf("observations: %+v", scan.Observations)
	}
	rust := findDependency(scan, "runtime", "rust", "Cargo.toml")
	if rust == nil || rust.Version != "1.80" {
		t.Fatalf("rust runtime: %+v", rust)
	}
	checks := []struct {
		name, version, phase string
	}{
		{"serde", "1.0", "runtime"},
		{"tokio", "1.40", "runtime"},
		{"local", "", "runtime"},
		{"proptest", "1.5", "dev"},
		{"cc", "1.1", "build"},
	}
	for _, check := range checks {
		observation := findDependency(scan, "library", check.name, "Cargo.toml")
		if observation == nil || observation.Version != check.version || observation.Phase != check.phase {
			t.Fatalf("dependency %s: %+v", check.name, observation)
		}
	}
}

func TestScanDependenciesPythonTOMLAndRootRequirements(t *testing.T) {
	scan := scanDependencyTree(t, map[string]string{
		"pyproject.toml": `[project]
name = "fixture"
requires-python = ">=3.10"
dependencies = [
  "requests[socks]>=2.31 ; python_version < '3.12'",
  "Some.Package>=1.0",
  "plainpkg",
  "direct @ https://example.invalid/pkg.whl",
]
`,
		"requirements.txt": `# comment
-r other.txt
requests[security]==2.31.0
Django>=4.2,<5 ; python_version > "3.9"
some_pkg --hash=sha256:abcd
-e ./local
https://example.invalid/pkg.whl
`,
		"tools/requirements.txt": "nestedpkg==9.9\n",
	})
	if len(scan.Observations) != 8 {
		t.Fatalf("observations: %+v", scan.Observations)
	}
	python := findDependency(scan, "runtime", "python", "pyproject.toml")
	if python == nil || python.Version != ">=3.10" {
		t.Fatalf("python runtime: %+v", python)
	}
	pyproject := []struct{ name, version string }{
		{"requests", ">=2.31"},
		{"some-package", ">=1.0"},
		{"plainpkg", ""},
		{"direct", ""},
	}
	for _, check := range pyproject {
		observation := findDependency(scan, "library", check.name, "pyproject.toml")
		if observation == nil || observation.Version != check.version || observation.Phase != "runtime" {
			t.Fatalf("pyproject dependency %s: %+v", check.name, observation)
		}
	}
	requirements := []struct{ name, version string }{
		{"requests", "==2.31.0"},
		{"django", ">=4.2,<5"},
		{"some-pkg", ""},
	}
	for _, check := range requirements {
		observation := findDependency(scan, "library", check.name, "requirements.txt")
		if observation == nil || observation.Version != check.version {
			t.Fatalf("requirements dependency %s: %+v", check.name, observation)
		}
	}
	for _, observation := range scan.Observations {
		if observation.Name == "nestedpkg" {
			t.Fatalf("nested requirements.txt was scanned: %+v", observation)
		}
	}
}

func TestScanDependenciesGoDLLCalls(t *testing.T) {
	scan := scanDependencyTree(t, map[string]string{
		"internal/subprocess/tree_windows.go": `package subprocess

import (
	"golang.org/x/sys/windows"
	"syscall"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	kernel = syscall.NewLazyDLL(` + "`" + `C:\Windows\System32\KERNEL32.DLL` + "`" + `)
	shell  = windows.LoadDLL("Shell32.dll")
	nt     = windows.MustLoadDLL("ntdll.dll")
	paren  = windows.NewLazyDLL(("comctl32.dll"))
)
`,
		"internal/subprocess/tree_windows_test.go": `package subprocess

import "golang.org/x/sys/windows"

var _ = windows.NewLazyDLL("testonly.dll")
`,
		"internal/other/other.go": `package other

type loader struct{}

func (loader) LoadDLL(string) {}

func load() {
	var l loader
	l.LoadDLL("evil.dll")
	NewLazyDLL("dotted.dll")
}
`,
		"internal/alias/alias.go": `package alias

import win "golang.org/x/sys/windows"

var _ = win.NewLazyDLL("advapi32.dll")
`,
		"internal/dot/dot.go": `package dot

import . "golang.org/x/sys/windows"

var _ = NewLazyDLL("dot.dll")
`,
		"internal/dynamic/dynamic.go": `package dynamic

import "golang.org/x/sys/windows"

func load(name string) {
	windows.NewLazyDLL(name)
	_ = windows.NewLazyDLL("a" + "b.dll")
}
`,
		"vendor/evil/evil.go": `package evil

import "golang.org/x/sys/windows"

var _ = windows.NewLazyDLL("vendored.dll")
`,
	})
	expected := []string{"advapi32.dll", "comctl32.dll", "dot.dll", "kernel32.dll", "ntdll.dll", "shell32.dll", "user32.dll"}
	var names []string
	for _, observation := range scan.Observations {
		if observation.Kind != "native_lib" {
			t.Fatalf("unexpected observation: %+v", observation)
		}
		if !slices.Equal(observation.Platforms, []string{"windows"}) {
			t.Fatalf("platforms: %+v", observation)
		}
		names = append(names, observation.Name)
	}
	if !slices.Equal(names, expected) {
		t.Fatalf("DLL names: %v", names)
	}
	user32 := findDependency(scan, "native_lib", "user32.dll", "")
	if user32 == nil || !slices.Contains(user32.Files, "internal/subprocess/tree_windows.go") {
		t.Fatalf("user32 evidence: %+v", user32)
	}
	if !slices.ContainsFunc(user32.Evidence, func(item string) bool {
		return strings.Contains(item, "internal/subprocess/tree_windows.go:") && strings.Contains(item, "windows.NewLazySystemDLL")
	}) {
		t.Fatalf("user32 call site: %+v", user32.Evidence)
	}
	for _, unwanted := range []string{"testonly.dll", "evil.dll", "dotted.dll", "vendored.dll", "b.dll"} {
		if observation := findDependency(scan, "native_lib", unwanted, ""); observation != nil {
			t.Fatalf("unexpected DLL %s: %+v", unwanted, observation)
		}
	}
}

func TestScanDependenciesDeterministic(t *testing.T) {
	root, tracked := writeDependencyTree(t, map[string]string{
		"go.mod":       "module example.com/app\n\ngo 1.25.0\n\nrequire (\n\tgopkg.in/yaml.v3 v3.0.1\n\tgithub.com/modelcontextprotocol/go-sdk v1.8.0\n)\n",
		"package.json": `{"dependencies": {"b": "2", "a": "1"}}`,
		"internal/a.go": `package a

import "syscall"

var _ = syscall.NewLazyDLL("user32.dll")
var _ = syscall.NewLazyDLL("user32.dll")
`,
	})
	first, err := ScanDependencies(context.Background(), root, tracked)
	if err != nil {
		t.Fatal(err)
	}
	reversed := slices.Clone(tracked)
	slices.Reverse(reversed)
	reversed = append(reversed, "package.json")
	second, err := ScanDependencies(context.Background(), root, reversed)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("nondeterministic scan:\n%+v\n%+v", first, second)
	}
	var names []string
	for _, observation := range first.Observations {
		names = append(names, observation.Kind+":"+observation.Name)
	}
	want := []string{"library:github.com/modelcontextprotocol/go-sdk", "library:gopkg.in/yaml.v3",
		"library:a", "library:b", "native_lib:user32.dll", "runtime:go"}
	if !slices.Equal(names, want) {
		t.Fatalf("order: %v", names)
	}
	user32 := findDependency(first, "native_lib", "user32.dll", "")
	if user32 == nil || len(user32.Evidence) != 2 {
		t.Fatalf("duplicate call sites were not preserved: %+v", user32)
	}
}

func TestScanDependenciesSkipsMalformedAndOversizedFiles(t *testing.T) {
	oversized := "// " + strings.Repeat("x", dependencySourceSizeLimit) + "\nrequire example.com/huge v1.0.0\n"
	scan := scanDependencyTree(t, map[string]string{
		"go.mod":         oversized,
		"package.json":   "{not json",
		"Cargo.toml":     "[dependencies\nbroken =",
		"pyproject.toml": "[project\ndependencies = [",
	})
	if len(scan.Observations) != 0 {
		t.Fatalf("malformed or oversized files produced observations: %+v", scan.Observations)
	}
}

func TestScanDependenciesContextCancellation(t *testing.T) {
	root, tracked := writeDependencyTree(t, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25.0\n"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ScanDependencies(ctx, root, tracked); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled scan error: %v", err)
	}
}

func TestScanTOMLAssignmentsSectionsAndContinuations(t *testing.T) {
	assignments := scanTOMLAssignments([]byte(`[project]
name = "fixture" # trailing
dependencies = [
  "a", # one
  "b",
]

[project.urls]
Home = 'https://example.invalid/#frag'
`))
	if len(assignments) != 3 {
		t.Fatalf("assignments: %+v", assignments)
	}
	if assignments[0].section != "project" || assignments[0].key != "name" || assignments[0].value != `"fixture"` {
		t.Fatalf("name assignment: %+v", assignments[0])
	}
	if assignments[1].section != "project" || assignments[1].key != "dependencies" {
		t.Fatalf("dependencies assignment: %+v", assignments[1])
	}
	values, ok := tomlStringArray(assignments[1].value)
	if !ok || !slices.Equal(values, []string{"a", "b"}) {
		t.Fatalf("dependency array: %v, %v", values, ok)
	}
	if assignments[2].section != "project.urls" || assignments[2].value != `'https://example.invalid/#frag'` {
		t.Fatalf("url assignment: %+v", assignments[2])
	}
}

func writeDependencyTree(t *testing.T, files map[string]string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	names := make([]string, 0, len(files))
	for name, content := range files {
		absolute := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if err := os.WriteFile(absolute, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return root, names
}

func scanDependencyTree(t *testing.T, files map[string]string) DependencyScan {
	t.Helper()
	root, tracked := writeDependencyTree(t, files)
	scan, err := ScanDependencies(context.Background(), root, tracked)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return scan
}

func findDependency(scan DependencyScan, kind, name, manifest string) *DependencyObservation {
	for index := range scan.Observations {
		observation := &scan.Observations[index]
		if observation.Kind == kind && observation.Name == name && observation.Manifest == manifest {
			return observation
		}
	}
	return nil
}
