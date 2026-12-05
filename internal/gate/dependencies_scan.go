package gate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"cc-gateway/internal/topology"
)

// dependencySourceSizeLimit bounds every file the dependency scanner reads so
// generated or hostile inputs cannot exhaust memory during repository review.
const dependencySourceSizeLimit = 4 << 20

// dependencySkippedDirs lists directory names that contain vendored,
// generated, example or fixture manifests and sources. They never produce
// dependency observations.
var dependencySkippedDirs = []string{"vendor", "node_modules", "testdata", "examples", "fixtures"}

// DependencyObservation is one direct dependency discovered in a tracked
// manifest or Go source file. It deliberately stays independent from the
// persisted topology.Dependency model so the scanner can ship before that
// model exists; the drift matcher maps observations onto declared dependencies
// in a later stage.
type DependencyObservation struct {
	Kind      string   `json:"kind"`                // runtime | native_lib | library | cli | service | env
	Name      string   `json:"name"`                // canonical module, package, DLL or runtime name
	Version   string   `json:"version,omitempty"`   // version text exactly as written in the manifest
	Phase     string   `json:"phase,omitempty"`     // runtime | build | dev; empty means the default runtime phase
	Manifest  string   `json:"manifest,omitempty"`  // repository-relative manifest; empty for source scans
	Platforms []string `json:"platforms,omitempty"` // platform hints such as windows for DLL loads
	Files     []string `json:"files,omitempty"`     // repository-relative evidence files
	Evidence  []string `json:"evidence,omitempty"`  // deterministic call-site and directive notes
}

// DependencyScan is the deterministic result of ScanDependencies. Observations
// are sorted by kind, manifest, name, version, phase and platforms, and their
// nested slices are sorted and compacted before they are returned.
type DependencyScan struct {
	Observations []DependencyObservation `json:"observations"`
}

// ScanDependencies statically discovers direct dependencies in the tracked
// files of root. It reads go.mod, package.json, Cargo.toml, pyproject.toml and
// the root requirements.txt, and inspects non-test Go files for Windows DLL
// constructors. Vendored, generated, example and fixture trees are skipped,
// indirect Go modules are ignored, symlinks are never followed and every file
// is size bounded. Malformed manifests are skipped so repository review stays
// read-only and non-fatal; only an unreadable root or a cancelled context is
// reported as an error.
func ScanDependencies(ctx context.Context, root string, tracked []string) (DependencyScan, error) {
	result := DependencyScan{Observations: []DependencyObservation{}}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return result, err
	}
	defer dir.Close()
	names := slices.Clone(tracked)
	slices.Sort(names)
	collector := newDependencyCollector()
	for _, name := range slices.Compact(names) {
		if err := ctx.Err(); err != nil {
			return DependencyScan{}, err
		}
		if !dependencyTrackedFile(name) {
			continue
		}
		observations, err := dependencyScanFile(dir, name)
		if err != nil {
			return DependencyScan{}, fmt.Errorf("scan dependency file %q: %w", name, err)
		}
		for _, observation := range observations {
			collector.add(observation)
		}
	}
	result.Observations = collector.observations()
	return result, nil
}

// dependencyTrackedFile reports whether a tracked path can contain a direct
// dependency signal handled by this stage.
func dependencyTrackedFile(name string) bool {
	if !topology.ValidateRelative(name) || dependencyExcluded(name) {
		return false
	}
	switch path.Base(name) {
	case "go.mod", "package.json", "Cargo.toml", "pyproject.toml":
		return true
	case "requirements.txt":
		return name == "requirements.txt"
	}
	return strings.EqualFold(path.Ext(name), ".go")
}

// dependencyExcluded rejects manifests and sources below vendored, generated,
// example and fixture directories. The file name itself is never excluded.
func dependencyExcluded(name string) bool {
	parts := strings.Split(name, "/")
	for _, part := range parts[:len(parts)-1] {
		if slices.ContainsFunc(dependencySkippedDirs, func(skipped string) bool {
			return strings.EqualFold(part, skipped)
		}) {
			return true
		}
	}
	return false
}

// dependencyScanFile dispatches one tracked file to the matching parser.
func dependencyScanFile(root *os.Root, name string) ([]DependencyObservation, error) {
	data, ok, err := readDependencySource(root, name)
	if err != nil || !ok {
		return nil, err
	}
	switch path.Base(name) {
	case "go.mod":
		return parseGoMod(name, data), nil
	case "package.json":
		return parsePackageJSON(name, data), nil
	case "Cargo.toml":
		return parseCargoManifest(name, data), nil
	case "pyproject.toml":
		return parsePyproject(name, data), nil
	case "requirements.txt":
		if name == "requirements.txt" {
			return parseRequirements(name, data), nil
		}
		return nil, nil
	}
	if strings.EqualFold(path.Ext(name), ".go") && !topology.IsTestPath(name) {
		return scanGoDLLCalls(name, data), nil
	}
	return nil, nil
}

// readDependencySource reads a regular tracked file under the repository root.
// Missing, non-regular and oversized files are skipped without an error.
func readDependencySource(root *os.Root, name string) ([]byte, bool, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > dependencySourceSizeLimit {
		return nil, false, nil
	}
	file, err := openRootRegular(root, name)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, dependencySourceSizeLimit+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > dependencySourceSizeLimit {
		return nil, false, nil
	}
	return data, true, nil
}

// manifestObservation builds an observation whose evidence lives in a manifest
// file. Phase is left empty for declarations that use the default runtime
// phase.
func manifestObservation(kind, name, version, phase, manifest string, evidence ...string) DependencyObservation {
	return DependencyObservation{
		Kind: kind, Name: name, Version: version, Phase: phase, Manifest: manifest,
		Files: []string{manifest}, Evidence: evidence,
	}
}

// dependencyKey identifies one logical dependency declaration so duplicate
// call sites and repeated declarations merge deterministically.
type dependencyKey struct {
	kind, name, version, phase, manifest, platforms string
}

type dependencyCollector struct {
	order []dependencyKey
	byKey map[dependencyKey]*DependencyObservation
}

func newDependencyCollector() *dependencyCollector {
	return &dependencyCollector{byKey: make(map[dependencyKey]*DependencyObservation)}
}

// add merges observations that share kind, name, version, phase, manifest and
// platforms while preserving every evidence file and call site.
func (c *dependencyCollector) add(observation DependencyObservation) {
	observation.Kind = strings.TrimSpace(observation.Kind)
	observation.Name = strings.TrimSpace(observation.Name)
	observation.Version = strings.TrimSpace(observation.Version)
	observation.Phase = strings.TrimSpace(observation.Phase)
	observation.Manifest = strings.TrimSpace(observation.Manifest)
	if observation.Kind == "" || observation.Name == "" {
		return
	}
	platforms := slices.Clone(observation.Platforms)
	slices.Sort(platforms)
	platforms = slices.Compact(platforms)
	key := dependencyKey{observation.Kind, observation.Name, observation.Version, observation.Phase, observation.Manifest,
		strings.Join(platforms, "\x00")}
	entry := c.byKey[key]
	if entry == nil {
		observation.Platforms = platforms
		observation.Files = slices.Clone(observation.Files)
		observation.Evidence = slices.Clone(observation.Evidence)
		c.byKey[key] = &observation
		c.order = append(c.order, key)
		return
	}
	entry.Files = append(entry.Files, observation.Files...)
	entry.Evidence = append(entry.Evidence, observation.Evidence...)
}

// observations returns the deterministic, deduplicated result.
func (c *dependencyCollector) observations() []DependencyObservation {
	out := make([]DependencyObservation, 0, len(c.order))
	for _, key := range c.order {
		observation := *c.byKey[key]
		slices.Sort(observation.Files)
		observation.Files = slices.Compact(observation.Files)
		slices.Sort(observation.Evidence)
		observation.Evidence = slices.Compact(observation.Evidence)
		out = append(out, observation)
	}
	slices.SortFunc(out, compareDependencyObservations)
	return out
}

func compareDependencyObservations(left, right DependencyObservation) int {
	return cmp.Or(
		strings.Compare(left.Kind, right.Kind),
		strings.Compare(left.Manifest, right.Manifest),
		strings.Compare(left.Name, right.Name),
		strings.Compare(left.Version, right.Version),
		strings.Compare(left.Phase, right.Phase),
		slices.Compare(left.Platforms, right.Platforms),
	)
}

// dependencyDLLConstructors are the documented DLL loaders of syscall and
// golang.org/x/sys/windows.
var dependencyDLLConstructors = map[string]bool{
	"NewLazyDLL": true, "NewLazySystemDLL": true, "LoadDLL": true, "MustLoadDLL": true,
}

// dependencyDLLImport reports whether an import path exposes the DLL loaders
// this scanner recognises.
func dependencyDLLImport(importPath string) bool {
	return importPath == "syscall" || importPath == "golang.org/x/sys/windows"
}

// scanGoDLLCalls finds string-literal DLL loads in one Go file. Only calls on
// the syscall or golang.org/x/sys/windows packages (including aliases and dot
// imports) are accepted, so unrelated LoadDLL-shaped methods are ignored.
func scanGoDLLCalls(name string, data []byte) []DependencyObservation {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, name, data, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	imports := make(map[string]string)
	dotImport := ""
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !dependencyDLLImport(importPath) {
			continue
		}
		local := path.Base(importPath)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		switch local {
		case "_":
		case ".":
			dotImport = importPath
		default:
			imports[local] = importPath
		}
	}
	var observations []DependencyObservation
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		importPath, function, ok := dependencyDLLCall(imports, dotImport, call)
		if !ok {
			return true
		}
		literal, ok := dependencyStringLiteral(call.Args[0])
		if !ok {
			return true
		}
		dll := dependencyDLLName(literal)
		if dll == "" {
			return true
		}
		line := positions.Position(call.Pos()).Line
		observations = append(observations, DependencyObservation{
			Kind: "native_lib", Name: dll, Platforms: []string{"windows"}, Files: []string{name},
			Evidence: []string{fmt.Sprintf("%s:%d %s.%s", name, line, path.Base(importPath), function)},
		})
		return true
	})
	return observations
}

// dependencyDLLCall resolves a call to a known DLL loader through the file's
// import table, covering qualified, aliased and dot imports.
func dependencyDLLCall(imports map[string]string, dotImport string, call *ast.CallExpr) (string, string, bool) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		ident, ok := fun.X.(*ast.Ident)
		if !ok || !dependencyDLLConstructors[fun.Sel.Name] {
			return "", "", false
		}
		importPath, ok := imports[ident.Name]
		if !ok {
			return "", "", false
		}
		return importPath, fun.Sel.Name, true
	case *ast.Ident:
		if dotImport == "" || !dependencyDLLConstructors[fun.Name] {
			return "", "", false
		}
		return dotImport, fun.Name, true
	}
	return "", "", false
}

// dependencyStringLiteral unwraps parentheses around a basic string literal.
func dependencyStringLiteral(expr ast.Expr) (string, bool) {
	for {
		paren, ok := expr.(*ast.ParenExpr)
		if !ok {
			break
		}
		expr = paren.X
	}
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		return "", false
	}
	return value, true
}

// dependencyDLLName normalises a DLL argument to its lower-case base name so
// full Windows paths and case variants collapse to one observation.
func dependencyDLLName(value string) string {
	value = strings.ReplaceAll(strings.TrimSpace(value), "\\", "/")
	value = strings.ToLower(strings.TrimSpace(path.Base(value)))
	if value == "" || value == "." || value == "/" {
		return ""
	}
	return value
}
