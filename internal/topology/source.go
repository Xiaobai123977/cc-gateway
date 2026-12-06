package topology

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"strings"
)

type Source struct {
	LineCount    int
	Parsed       bool
	declarations []sourceDeclaration
}

type sourceDeclaration struct {
	name string
	span [2]int
}

func IsSourcePath(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".mts", ".cts", ".mjs", ".cjs", ".py", ".rs":
		return true
	default:
		return false
	}
}

func ParseSource(name string, data []byte) *Source {
	source := &Source{}
	if len(data) == 0 {
		return source
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	source.LineCount = len(lines)
	extension := strings.ToLower(path.Ext(name))
	switch {
	case extension == ".go":
		source.parseGo(name, data)
	case IsSourcePath(name):
		source.parseText(extension, lines)
		source.Parsed = true
	}
	return source
}

func (s *Source) SymbolSpans(name string) [][2]int {
	var spans [][2]int
	for _, declaration := range s.declarations {
		if declaration.name == name {
			spans = append(spans, declaration.span)
		}
	}
	return spans
}

func (s *Source) HasSymbol(name string) bool {
	for _, declaration := range s.declarations {
		if declaration.name == name {
			return true
		}
	}
	return false
}

func (s *Source) parseGo(name string, data []byte) {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, name, data, parser.SkipObjectResolution)
	if err != nil {
		return
	}
	s.Parsed = true
	add := func(name string, node ast.Node) {
		if name != "_" {
			s.declarations = append(s.declarations, sourceDeclaration{
				name: name,
				span: [2]int{positions.PositionFor(node.Pos(), false).Line, positions.PositionFor(node.End()-1, false).Line},
			})
		}
	}
	for _, declaration := range file.Decls {
		switch decl := declaration.(type) {
		case *ast.FuncDecl:
			name := decl.Name.Name
			add(name, decl)
			if decl.Recv != nil && len(decl.Recv.List) != 0 {
				receiver := ast.Unparen(decl.Recv.List[0].Type)
				if pointer, ok := receiver.(*ast.StarExpr); ok {
					receiver = ast.Unparen(pointer.X)
				}
				switch indexed := receiver.(type) {
				case *ast.IndexExpr:
					receiver = indexed.X
				case *ast.IndexListExpr:
					receiver = indexed.X
				}
				if identifier, ok := receiver.(*ast.Ident); ok {
					add(identifier.Name+"."+name, decl)
				}
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				var span ast.Node = spec
				if !decl.Lparen.IsValid() {
					span = decl
				}
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					add(spec.Name.Name, span)
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						add(name.Name, span)
					}
				}
			}
		}
	}
}

// SymbolAt returns a best-effort declaration hint for a physical line.
func (s *Source) SymbolAt(line int) string {
	for index := len(s.declarations) - 1; index >= 0; index-- {
		declaration := s.declarations[index]
		if declaration.span[0] <= line && line <= declaration.span[1] {
			return declaration.name
		}
	}
	return ""
}

var textDeclarations = regexp.MustCompile(`^\s*(?:(?:export|default|pub(?:\([^)]*\))?|async|unsafe|declare|abstract|public|private|protected|static|final)\s+)*(?:func\s+(?:\([^)]*\)\s*)?|(?:function|fn|def|class|struct|type|interface|enum|trait|const|let|var)\s+)([\pL_$][\pL\pN_$-]*)`)
var rustLifetime = regexp.MustCompile(`^'[\pL_][\pL\pN_]*(?:[^\pL\pN_']|$)`)

func (s *Source) parseText(extension string, lines []string) {
	mask := sourceMask{comment: "//", blockStart: "/*", blockEnd: "*/"}
	switch extension {
	case ".rs":
		mask.rust = true
	case ".py":
		mask = sourceMask{comment: "#", python: true}
	}
	code := make([]string, len(lines))
	for index, line := range lines {
		code[index] = mask.clean(strings.TrimSuffix(line, "\r"))
	}
	for index, line := range code {
		match := textDeclarations.FindStringSubmatch(line)
		if len(match) < 2 || match[1] == "_" {
			continue
		}
		end := index
		switch {
		case extension == ".py" && (strings.Contains(match[0], "def ") || strings.Contains(match[0], "class ")):
			end = indentationEnd(code, index)
		case extension != ".py":
			end = braceEnd(code, index)
		}
		s.declarations = append(s.declarations, sourceDeclaration{name: match[1], span: [2]int{index + 1, end + 1}})
	}
}

type sourceMask struct {
	comment, blockStart, blockEnd, quote string
	block, python, rust                  bool
}

func (m *sourceMask) clean(line string) string {
	var code strings.Builder
	if m.quote != "" && strings.TrimSpace(line) != "" {
		code.WriteByte('"')
	}
	for index := 0; index < len(line); {
		rest := line[index:]
		switch {
		case m.block:
			end := strings.Index(rest, m.blockEnd)
			if end < 0 {
				return code.String()
			}
			index += end + len(m.blockEnd)
			m.block = false
		case m.quote != "":
			if strings.HasPrefix(rest, m.quote) {
				index += len(m.quote)
				m.quote = ""
			} else if rest[0] == '\\' && len(rest) > 1 {
				index += 2
			} else {
				index++
			}
		case m.blockStart != "" && strings.HasPrefix(rest, m.blockStart):
			m.block = true
			code.WriteByte(' ')
			index += len(m.blockStart)
		case strings.HasPrefix(rest, m.comment):
			return code.String()
		case m.rust && rest[0] == '\'' && rustLifetime.MatchString(rest):
			code.WriteByte(rest[0])
			index++
		case rest[0] == '\'' || rest[0] == '"' || rest[0] == '`':
			m.quote = rest[:1]
			if m.python && len(rest) >= 3 && rest[0] == rest[1] && rest[0] == rest[2] {
				m.quote = rest[:3]
			}
			index += len(m.quote)
			code.WriteByte('"')
		default:
			code.WriteByte(rest[0])
			index++
		}
	}
	return code.String()
}

func braceEnd(code []string, first int) int {
	braces, grouping := 0, 0
	for index := first; index < len(code); index++ {
		line := code[index]
		if index > first && braces == 0 && grouping == 0 && !strings.HasPrefix(strings.TrimSpace(line), "{") {
			break
		}
		for _, char := range line {
			switch char {
			case '(', '[':
				grouping++
			case ')', ']':
				grouping--
			case '{':
				if braces > 0 || grouping <= 0 {
					braces++
				}
			case '}':
				if braces > 0 {
					braces--
					if braces == 0 {
						return index
					}
				}
			}
		}
	}
	return first
}

func indentationEnd(code []string, first int) int {
	width := func(line string) int {
		columns := 0
		for _, char := range line {
			switch char {
			case ' ':
				columns++
			case '\t':
				columns += 8 - columns%8
			default:
				return columns
			}
		}
		return columns
	}
	indent := width(code[first])
	body, end, grouping := false, first, 0
	for index := first; index < len(code); index++ {
		line := code[index]
		if strings.TrimSpace(line) == "" {
			continue
		}
		if body && width(line) <= indent {
			break
		}
		end = index
		if !body {
			for _, char := range line {
				switch char {
				case '(', '[', '{':
					grouping++
				case ')', ']', '}':
					grouping--
				case ':':
					body = grouping == 0
				}
				if body {
					break
				}
			}
			if !body && grouping <= 0 {
				return first
			}
		}
	}
	if !body {
		return first
	}
	return end
}
