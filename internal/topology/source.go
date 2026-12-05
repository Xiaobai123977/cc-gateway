package topology

import (
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strings"
)

type Source struct {
	Lines        []string
	Substantive  []bool
	spans        map[string][][2]int
	declarations []sourceDeclaration
}

type sourceDeclaration struct {
	name, alias string
	span        [2]int
}

func IsSourcePath(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".py", ".rs", ".java", ".c", ".cc", ".cpp", ".h", ".hpp", ".sh", ".ps1":
		return true
	default:
		return false
	}
}

func ParseSource(name string, data []byte) *Source {
	extension := strings.ToLower(path.Ext(name))
	if extension == ".go" {
		source, _, _, _ := ParseGoSource(name, data)
		return source
	}
	source := newSource(data)
	if IsSourcePath(name) {
		source.classifyText(extension)
	}
	source.indexDeclarations()
	return source
}

// ParseGoSource returns the source index and the syntax tree from the same parse.
func ParseGoSource(name string, data []byte) (*Source, *token.FileSet, *ast.File, error) {
	source := newSource(data)
	positions, file, err := parseGo(name, data)
	source.declarations = goSymbolSpans(positions, file, true)
	source.classifyGo(name, data, positions, file)
	source.indexDeclarations()
	return source, positions, file, err
}

func newSource(data []byte) *Source {
	source := &Source{spans: make(map[string][][2]int)}
	if len(data) == 0 {
		return source
	}
	source.Lines = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for index, line := range source.Lines {
		source.Lines[index] = strings.TrimSuffix(line, "\r")
	}
	source.Substantive = make([]bool, len(source.Lines))
	return source
}

func (s *Source) indexDeclarations() {
	for _, declaration := range s.declarations {
		s.spans[declaration.name] = append(s.spans[declaration.name], declaration.span)
		if declaration.alias != "" {
			s.spans[declaration.alias] = append(s.spans[declaration.alias], declaration.span)
		}
	}
}

func (s *Source) SymbolSpans(symbol string) [][2]int { return s.spans[symbol] }

func (s *Source) SymbolAt(line int) string {
	for index := len(s.declarations) - 1; index >= 0; index-- {
		declaration := s.declarations[index]
		if declaration.span[0] <= line && line <= declaration.span[1] {
			return declaration.name
		}
	}
	return ""
}

func GoDeclarations(name string, data []byte, includeMethods bool) map[string]bool {
	positions, file, _ := parseGo(name, data)
	declared := make(map[string]bool)
	for _, declaration := range goSymbolSpans(positions, file, includeMethods) {
		declared[declaration.name] = true
		if declaration.alias != "" {
			declared[declaration.alias] = true
		}
	}
	return declared
}

func parseGo(name string, data []byte) (*token.FileSet, *ast.File, error) {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, name, data, parser.ParseComments|parser.SkipObjectResolution)
	return positions, file, err
}

func goSymbolSpans(positions *token.FileSet, file *ast.File, includeMethods bool) []sourceDeclaration {
	if file == nil {
		return nil
	}
	var declarations []sourceDeclaration
	add := func(name, alias string, start, end token.Pos, doc *ast.CommentGroup) {
		if name == "_" || alias == "_" {
			return
		}
		if doc != nil {
			start = doc.Pos()
		}
		first := positions.PositionFor(start, false).Line
		last := positions.PositionFor(end-1, false).Line
		if first > 0 && last >= first {
			declarations = append(declarations, sourceDeclaration{name, alias, [2]int{first, last}})
		}
	}
	for _, declaration := range file.Decls {
		switch item := declaration.(type) {
		case *ast.FuncDecl:
			if item.Recv == nil {
				add(item.Name.Name, "", item.Pos(), item.End(), item.Doc)
			} else if includeMethods {
				name, alias := item.Name.Name, ""
				if len(item.Recv.List) > 0 {
					if receiver := receiverName(item.Recv.List[0].Type); receiver != "" {
						name, alias = receiver+"."+name, name
					}
				}
				add(name, alias, item.Pos(), item.End(), item.Doc)
			}
		case *ast.GenDecl:
			for _, spec := range item.Specs {
				start := spec.Pos()
				if !item.Lparen.IsValid() {
					start = item.Pos()
				}
				switch part := spec.(type) {
				case *ast.TypeSpec:
					add(part.Name.Name, "", start, part.End(), specDoc(item, part.Doc))
				case *ast.ValueSpec:
					for _, name := range part.Names {
						add(name.Name, "", start, part.End(), specDoc(item, part.Doc))
					}
				}
			}
		}
	}
	return declarations
}

func specDoc(group *ast.GenDecl, doc *ast.CommentGroup) *ast.CommentGroup {
	if !group.Lparen.IsValid() && doc == nil {
		return group.Doc
	}
	return doc
}

func receiverName(expr ast.Expr) string {
	switch receiver := expr.(type) {
	case *ast.StarExpr:
		return receiverName(receiver.X)
	case *ast.ParenExpr:
		return receiverName(receiver.X)
	case *ast.IndexExpr:
		return receiverName(receiver.X)
	case *ast.IndexListExpr:
		return receiverName(receiver.X)
	case *ast.Ident:
		return receiver.Name
	default:
		return ""
	}
}

func (s *Source) classifyGo(name string, data []byte, positions *token.FileSet, file *ast.File) {
	var header [][2]int
	if file != nil {
		offsets := func(first, last token.Pos) [2]int {
			return [2]int{positions.PositionFor(first, false).Offset, positions.PositionFor(last, false).Offset}
		}
		if file.Package.IsValid() && file.Name != nil {
			header = append(header, offsets(file.Package, file.Name.End()))
		}
		for _, item := range file.Decls {
			declaration, ok := item.(*ast.GenDecl)
			if !ok {
				continue
			}
			if declaration.Tok == token.IMPORT {
				header = append(header, offsets(declaration.Pos(), declaration.End()))
				continue
			}
			if declaration.Lparen.IsValid() {
				header = append(header, offsets(declaration.Pos(), declaration.Lparen+1))
			}
			if declaration.Tok != token.VAR {
				continue
			}
			for _, spec := range declaration.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || value.Type == nil || len(value.Values) == 0 || slices.ContainsFunc(value.Names, func(name *ast.Ident) bool {
					return name.Name != "_"
				}) {
					continue
				}
				start := value.Pos()
				if !declaration.Lparen.IsValid() {
					start = declaration.Pos()
				}
				header = append(header, offsets(start, value.End()))
			}
		}
	}
	var lexer scanner.Scanner
	physical := token.NewFileSet().AddFile(name, -1, len(data))
	lexer.Init(physical, data, nil, 0)
	for {
		position, kind, literal := lexer.Scan()
		if kind == token.EOF {
			break
		}
		if kind == token.SEMICOLON || kind == token.RBRACE || kind == token.RPAREN {
			continue
		}
		offset := physical.Offset(position)
		for len(header) > 0 && header[0][1] <= offset {
			header = header[1:]
		}
		if len(header) > 0 && offset >= header[0][0] {
			continue
		}
		first := physical.PositionFor(position, false).Line - 1
		last := min(first+strings.Count(literal, "\n"), len(s.Lines)-1)
		for index := first; index <= last; index++ {
			s.Substantive[index] = strings.TrimSpace(s.Lines[index]) != ""
		}
	}
}

var textDeclarations = regexp.MustCompile(`^\s*(?:(?:export|default|pub(?:\([^)]*\))?|async|unsafe|declare|abstract|public|private|protected|static|final)\s+)*(?:func|function|fn|def|class|struct|type|interface|enum|trait|const|let|var)\s+([\pL_$][\pL\pN_$-]*)`)
var shellFunction = regexp.MustCompile(`^\s*([\pL_][\pL\pN_-]*)\s*\(\s*\)`)
var typedFunction = regexp.MustCompile(`^\s*(?:[\pL_][\pL\pN_:<>,*&\[\]]*\s+)+([\pL_][\pL\pN_]*)\s*\(`)

func (s *Source) classifyText(extension string) {
	mask := sourceMask{comment: "//", blockStart: "/*", blockEnd: "*/"}
	switch extension {
	case ".py", ".sh":
		mask = sourceMask{comment: "#", python: extension == ".py", shell: extension == ".sh"}
	case ".ps1":
		mask = sourceMask{comment: "#", blockStart: "<#", blockEnd: "#>"}
	}
	code := make([]string, len(s.Lines))
	for index, line := range s.Lines {
		code[index] = mask.clean(line)
		trimmed := strings.TrimSpace(code[index])
		s.Substantive[index] = trimmed != "" && trimmed != ")" && trimmed != "}"
	}
	for index, line := range code {
		match := textDeclarations.FindStringSubmatch(line)
		if match == nil {
			switch extension {
			case ".sh":
				match = shellFunction.FindStringSubmatch(line)
			case ".c", ".cc", ".cpp", ".h", ".hpp", ".java":
				match = typedFunction.FindStringSubmatch(line)
			}
		}
		if len(match) < 2 {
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
	block, python, shell                 bool
}

func (m *sourceMask) clean(line string) string {
	var code strings.Builder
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
		case strings.HasPrefix(rest, m.comment) && (!m.shell || index == 0 || strings.ContainsRune(" \t;|&()", rune(line[index-1]))):
			return code.String()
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
	if m.quote != "" && strings.TrimSpace(line) != "" {
		code.WriteByte('"')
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
