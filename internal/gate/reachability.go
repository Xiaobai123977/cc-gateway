package gate

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"

	"cc-gateway/internal/topology"
)

type scannedGoFile struct {
	file *ast.File
	dir  string
}

type referenceGraph struct {
	goFiles map[string]scannedGoFile
	modules map[string]string
	sources map[string][]byte
}

var (
	jsModuleRef  = regexp.MustCompile("(?:\\b(?:import|export)\\b[^;\"'\\n]*?\\sfrom\\s*|\\bimport\\s*\\(?\\s*|\\brequire\\s*\\(\\s*)[\"'](\\.[^\"'\\n]+)[\"']")
	pythonImport = regexp.MustCompile("(?m)^\\s*(?:from\\s+([.\\w]+)\\s+import\\s+([.\\w]+)|import\\s+([.\\w]+))")
	rustModule   = regexp.MustCompile("(?m)^\\s*(?:pub(?:\\([^)]*\\))?\\s+)?(?:mod\\s+(\\w+)\\s*;|use\\s+(?:crate|self|super)::([\\w:]+))")
	htmlResource = regexp.MustCompile("(?i)\\b(?:src|href)\\s*=\\s*[\"']([^\"'?#]+)[\"']")
	goEmbed      = regexp.MustCompile("(?m)^\\s*//go:embed\\s+(.+)$")
)

func newReferenceGraph() *referenceGraph {
	return &referenceGraph{goFiles: make(map[string]scannedGoFile), modules: make(map[string]string), sources: make(map[string][]byte)}
}

func isReachabilityFile(name string) bool { return topology.IsSourcePath(name) }

func graphReads(name string) bool {
	return isReachabilityFile(name) || path.Base(name) == "go.mod" || strings.EqualFold(path.Ext(name), ".html")
}

func naturalEntry(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".sh", ".ps1", ".html":
		return true
	}
	switch strings.ToLower(path.Base(name)) {
	case "__main__.py", "main.py", "manage.py", "main.rs", "lib.rs", "build.rs":
		return true
	}
	return false
}

func (g *referenceGraph) add(name string, data []byte) {
	switch {
	case path.Base(name) == "go.mod":
		for line := range strings.SplitSeq(string(data), "\n") {
			if words := strings.Fields(line); len(words) >= 2 && words[0] == "module" {
				g.modules[path.Dir(name)] = strings.Trim(words[1], "\"")
				break
			}
		}
	case strings.EqualFold(path.Ext(name), ".go"):
		f, _ := parser.ParseFile(token.NewFileSet(), name, data, parser.SkipObjectResolution)
		if f != nil {
			g.goFiles[name] = scannedGoFile{f, path.Dir(name)}
		}
		if embeds := goEmbed.FindAll(data, -1); len(embeds) > 0 {
			g.sources[name] = []byte(strings.Join(byteStrings(embeds), "\n"))
		}
	case graphReads(name):
		g.sources[name] = data
	}
}

func byteStrings(items [][]byte) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = string(item)
	}
	return out
}

func (g *referenceGraph) reachable(ctx context.Context, files, roots map[string]bool) (map[string]bool, error) {
	edges := make(map[string][]string)
	for name, data := range g.sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		extension := strings.ToLower(path.Ext(name))
		if extension == ".go" {
			for _, match := range goEmbed.FindAllSubmatch(data, -1) {
				for _, resource := range strings.Fields(string(match[1])) {
					pattern := path.Join(path.Dir(name), strings.Trim(resource, "\""+string(rune(96))))
					for file := range files {
						if matches, _ := path.Match(pattern, file); matches || strings.HasPrefix(file, pattern+"/") {
							edges[name] = append(edges[name], file)
						}
					}
				}
			}
			continue
		}
		edges[name] = textReferences(name, extension, data, files)
	}
	linkGoFiles(g.goFiles, g.modules, roots, edges)
	seen := make(map[string]bool)
	var queue []string
	for name, root := range roots {
		if root {
			seen[name] = true
			queue = append(queue, name)
		}
	}
	for i := 0; i < len(queue); i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, next := range edges[queue[i]] {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	return seen, nil
}

func linkGoFiles(files map[string]scannedGoFile, modules map[string]string, roots map[string]bool, edges map[string][]string) {
	packages := make(map[string]map[string][]string)
	pkgNames := make(map[string]string)
	typeFiles := make(map[string]map[string][]string)
	initializers := make(map[string][]string)
	for name, source := range files {
		pkg := source.dir
		if packages[pkg] == nil {
			packages[pkg] = make(map[string][]string)
			typeFiles[pkg] = make(map[string][]string)
		}
		pkgNames[pkg] = source.file.Name.Name
		for _, decl := range source.file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				packages[pkg][decl.Name.Name] = append(packages[pkg][decl.Name.Name], name)
				if decl.Recv == nil {
					if decl.Name.Name == "main" && source.file.Name.Name == "main" {
						roots[name] = true
					}
					if decl.Name.Name == "init" {
						initializers[pkg] = append(initializers[pkg], name)
					}
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						for _, ident := range spec.Names {
							packages[pkg][ident.Name] = append(packages[pkg][ident.Name], name)
						}
						if decl.Tok == token.VAR && len(spec.Values) > 0 {
							for _, v := range spec.Values {
								if _, call := v.(*ast.CallExpr); call {
									initializers[pkg] = append(initializers[pkg], name)
									break
								}
							}
						}
					case *ast.TypeSpec:
						packages[pkg][spec.Name.Name] = append(packages[pkg][spec.Name.Name], name)
						typeFiles[pkg][spec.Name.Name] = append(typeFiles[pkg][spec.Name.Name], name)
					}
				}
			}
		}
	}
	for name, source := range files {
		pkg := source.dir
		for _, decl := range source.file.Decls {
			if method, ok := decl.(*ast.FuncDecl); ok && method.Recv != nil && len(method.Recv.List) != 0 {
				for _, owner := range typeFiles[pkg][receiverType(method.Recv.List[0].Type)] {
					if owner != name {
						edges[owner] = append(edges[owner], name)
					}
				}
			}
		}
		edges[name] = append(edges[name], initializers[pkg]...)
		imports := make(map[string]string)
		for _, spec := range source.file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			dir, moduleLength := "", 0
			for moduleDir, module := range modules {
				if len(module) > moduleLength && (importPath == module || strings.HasPrefix(importPath, module+"/")) {
					dir, moduleLength = path.Join(moduleDir, strings.TrimPrefix(importPath, module)), len(module)
				}
			}
			if packages[dir] == nil {
				continue
			}
			alias := pkgNames[dir]
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			imports[alias] = dir
			edges[name] = append(edges[name], initializers[dir]...)
		}
		ast.Inspect(source.file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.Ident:
				edges[name] = append(edges[name], packages[pkg][node.Name]...)
				if dir, found := imports["."]; found {
					edges[name] = append(edges[name], packages[dir][node.Name]...)
				}
			case *ast.SelectorExpr:
				if ident, ok := node.X.(*ast.Ident); ok {
					if dir, ok := imports[ident.Name]; ok {
						edges[name] = append(edges[name], packages[dir][node.Sel.Name]...)
					}
				}
			}
			return true
		})
	}
}

func receiverType(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.StarExpr:
		return receiverType(expr.X)
	case *ast.IndexExpr:
		return receiverType(expr.X)
	case *ast.IndexListExpr:
		return receiverType(expr.X)
	case *ast.ParenExpr:
		return receiverType(expr.X)
	}
	return ""
}

func textReferences(name, extension string, data []byte, files map[string]bool) []string {
	var references []string
	dir := path.Dir(name)
	add := func(base string, suffixes ...string) {
		for _, suffix := range suffixes {
			if candidate := base + suffix; files[candidate] {
				references = append(references, candidate)
			}
		}
	}
	switch extension {
	case ".py":
		for _, ref := range pythonImport.FindAllSubmatch(data, -1) {
			module := string(ref[1])
			if module == "" {
				module = string(ref[3])
			}
			moduleDir := dir
			if strings.HasPrefix(module, ".") {
				module = module[1:]
				for strings.HasPrefix(module, ".") {
					moduleDir, module = path.Dir(moduleDir), module[1:]
				}
				base := path.Join(moduleDir, strings.ReplaceAll(module, ".", "/"))
				add(base, ".py", "/__init__.py")
				if member := string(ref[2]); member != "" {
					add(path.Join(base, member), ".py", "/__init__.py")
				}
			} else {
				add(path.Join(dir, strings.ReplaceAll(module, ".", "/")), ".py", "/__init__.py")
				if member := string(ref[2]); member != "" {
					add(path.Join(dir, strings.ReplaceAll(module, ".", "/"), member), ".py", "/__init__.py")
				}
				add(strings.ReplaceAll(module, ".", "/"), ".py", "/__init__.py")
			}
		}
	case ".rs":
		for _, ref := range rustModule.FindAllSubmatch(data, -1) {
			module := string(ref[1])
			if module == "" {
				module = strings.Split(string(ref[2]), "::")[0]
			}
			add(path.Join(dir, module), ".rs", "/mod.rs")
			add(path.Join(dir, strings.TrimSuffix(path.Base(name), ".rs"), module), ".rs", "/mod.rs")
		}
	case ".html":
		for _, ref := range htmlResource.FindAllSubmatch(data, -1) {
			add(path.Join(dir, string(ref[1])), "")
		}
	default:
		for _, ref := range jsModuleRef.FindAllSubmatch(data, -1) {
			add(path.Join(dir, string(ref[1])), "", ".js", ".mjs", ".cjs", ".jsx", ".ts", ".tsx", "/index.js", "/index.ts")
		}
	}
	return references
}
