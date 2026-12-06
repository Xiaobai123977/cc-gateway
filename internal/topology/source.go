package topology

import (
	"path"
	"regexp"
	"strings"
)

type Source struct {
	Lines        []string
	Substantive  []bool
	declarations []sourceDeclaration
}

type sourceDeclaration struct {
	name string
	span [2]int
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
	source := &Source{}
	if len(data) == 0 {
		return source
	}
	source.Lines = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for index, line := range source.Lines {
		source.Lines[index] = strings.TrimSuffix(line, "\r")
	}
	source.Substantive = make([]bool, len(source.Lines))
	if IsSourcePath(name) {
		source.classifyText(strings.ToLower(path.Ext(name)))
	}
	return source
}

func (s *Source) SubstantiveLineCount() int {
	count := 0
	for _, substantive := range s.Substantive {
		if substantive {
			count++
		}
	}
	return count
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
var shellFunction = regexp.MustCompile(`^\s*([\pL_][\pL\pN_-]*)\s*\(\s*\)`)
var typedFunction = regexp.MustCompile(`^\s*(?:[\pL_][\pL\pN_:<>,*&\[\]]*\s+)+([\pL_][\pL\pN_]*)\s*\(`)
var structureLine = regexp.MustCompile(`^(?:[({\[]|(?:[)}\]]\s*)+[;,]?|;)$`)
var goPackageLine = regexp.MustCompile(`^package\s+[\pL_][\pL\pN_]*\s*;?$`)
var goImportLine = regexp.MustCompile(`^import\b\s*(?:(?:[\pL_][\pL\pN_]*|\.)\s*)?"\s*;?$`)
var goImportBlock = regexp.MustCompile(`^import\s*\(`)
var rustLifetime = regexp.MustCompile(`^'[\pL_][\pL\pN_]*(?:[^\pL\pN_']|$)`)

func (s *Source) classifyText(extension string) {
	mask := sourceMask{comment: "//", blockStart: "/*", blockEnd: "*/"}
	switch extension {
	case ".go":
		mask.rawBacktick = true
	case ".rs":
		mask.rust = true
	case ".py", ".sh":
		mask = sourceMask{comment: "#", python: extension == ".py", shell: extension == ".sh"}
	case ".ps1":
		mask = sourceMask{comment: "#", blockStart: "<#", blockEnd: "#>"}
	}
	code := make([]string, len(s.Lines))
	inImportBlock := false
	for index, line := range s.Lines {
		cleaned := mask.clean(line)
		trimmed := strings.TrimSpace(cleaned)
		if extension == ".go" {
			switch {
			case inImportBlock || goImportBlock.MatchString(trimmed):
				_, suffix, closed := strings.Cut(trimmed, ")")
				inImportBlock = !closed
				cleaned = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(suffix), ";"))
			case goPackageLine.MatchString(trimmed), goImportLine.MatchString(trimmed):
				cleaned = ""
			}
			trimmed = strings.TrimSpace(cleaned)
		}
		code[index] = cleaned
		s.Substantive[index] = trimmed != "" && !structureLine.MatchString(trimmed)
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
	block, python, shell                 bool
	rawBacktick, rust                    bool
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
			} else if rest[0] == '\\' && len(rest) > 1 && !(m.rawBacktick && m.quote == "`") {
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
