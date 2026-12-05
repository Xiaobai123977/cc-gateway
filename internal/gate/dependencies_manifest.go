package gate

import (
	"encoding/json"
	"strconv"
	"strings"
)

// parseGoMod extracts the Go runtime and direct module requirements from a
// go.mod file. Requirements marked // indirect are deliberately ignored, and
// the toolchain directive is preserved as evidence on the runtime observation.
func parseGoMod(name string, data []byte) []DependencyObservation {
	var observations []DependencyObservation
	runtimeVersion, toolchain := "", ""
	inRequire := false
	for _, raw := range strings.Split(string(data), "\n") {
		line, comment := splitDependencyComment(raw, "//")
		line = strings.TrimSpace(line)
		if inRequire {
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, ")") {
				inRequire = false
				continue
			}
			if observation, ok := goModRequire(name, line, comment); ok {
				observations = append(observations, observation)
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "go":
			if len(fields) > 1 {
				runtimeVersion = dependencyToken(fields[1])
			}
		case "toolchain":
			if len(fields) > 1 {
				toolchain = dependencyToken(fields[1])
			}
		case "require":
			rest := strings.TrimSpace(strings.TrimPrefix(line, "require"))
			if rest == "(" {
				inRequire = true
				continue
			}
			if observation, ok := goModRequire(name, rest, comment); ok {
				observations = append(observations, observation)
			}
		}
	}
	evidence := []string{}
	if toolchain != "" {
		evidence = append(evidence, "toolchain "+toolchain)
		if runtimeVersion == "" {
			runtimeVersion = strings.TrimPrefix(toolchain, "go")
		}
	}
	if runtimeVersion != "" {
		observations = append(observations, manifestObservation("runtime", "go", runtimeVersion, "", name, evidence...))
	}
	return observations
}

// goModRequire parses one require statement or block entry, dropping indirect
// modules and malformed entries.
func goModRequire(manifest, line, comment string) (DependencyObservation, bool) {
	if strings.Contains(comment, "indirect") {
		return DependencyObservation{}, false
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return DependencyObservation{}, false
	}
	module, version := dependencyToken(fields[0]), dependencyToken(fields[1])
	if module == "" || version == "" {
		return DependencyObservation{}, false
	}
	return manifestObservation("library", module, version, "", manifest), true
}

// parsePackageJSON extracts the Node engine and direct runtime and development
// dependencies from a package.json file. Lock files are never scanned.
func parsePackageJSON(name string, data []byte) []DependencyObservation {
	var document struct {
		Engines         json.RawMessage `json:"engines"`
		Dependencies    json.RawMessage `json:"dependencies"`
		DevDependencies json.RawMessage `json:"devDependencies"`
	}
	if json.Unmarshal(data, &document) != nil {
		return nil
	}
	var observations []DependencyObservation
	var engines map[string]json.RawMessage
	if json.Unmarshal(document.Engines, &engines) == nil {
		if raw, ok := engines["node"]; ok {
			if version, ok := dependencyJSONString(raw); ok && strings.TrimSpace(version) != "" {
				observations = append(observations, manifestObservation("runtime", "node", version, "", name))
			}
		}
	}
	add := func(raw json.RawMessage, phase string) {
		var dependencies map[string]json.RawMessage
		if json.Unmarshal(raw, &dependencies) != nil {
			return
		}
		for key, value := range dependencies {
			version, ok := dependencyJSONString(value)
			key = strings.TrimSpace(key)
			if !ok || key == "" {
				continue
			}
			observations = append(observations, manifestObservation("library", key, version, phase, name))
		}
	}
	add(document.Dependencies, "runtime")
	add(document.DevDependencies, "dev")
	return observations
}

func dependencyJSONString(raw json.RawMessage) (string, bool) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

// tomlAssignment is one key/value pair with its enclosing table section.
type tomlAssignment struct {
	section string
	key     string
	value   string
	line    int
}

// parseCargoManifest extracts the Rust runtime version and direct dependency
// tables from a Cargo.toml file. Cargo.lock and registry indexes are never
// consulted.
func parseCargoManifest(name string, data []byte) []DependencyObservation {
	var observations []DependencyObservation
	for _, assignment := range scanTOMLAssignments(data) {
		key := tomlKey(assignment.key)
		var phase string
		switch assignment.section {
		case "package":
			if key != "rust-version" {
				continue
			}
			if version, ok := tomlString(assignment.value); ok && version != "" {
				observations = append(observations, manifestObservation("runtime", "rust", version, "", name))
			}
			continue
		case "dependencies":
			phase = "runtime"
		case "dev-dependencies":
			phase = "dev"
		case "build-dependencies":
			phase = "build"
		default:
			continue
		}
		if key == "" {
			continue
		}
		version := ""
		if strings.HasPrefix(strings.TrimSpace(assignment.value), "{") {
			version, _ = tomlInlineVersion(assignment.value)
		} else if literal, ok := tomlString(assignment.value); ok {
			version = literal
		} else {
			continue
		}
		observations = append(observations, manifestObservation("library", key, version, phase, name))
	}
	return observations
}

// tomlInlineVersion returns the version field of a Cargo inline dependency
// table. Dependencies without a version (path, git or workspace) yield "".
func tomlInlineVersion(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[0] != '{' || value[len(value)-1] != '}' {
		return "", false
	}
	for _, part := range dependencyTOMLParts(value[1 : len(value)-1]) {
		key, raw, ok := splitTOMLAssignment(part)
		if !ok || tomlKey(key) != "version" {
			continue
		}
		if version, ok := tomlString(raw); ok {
			return version, true
		}
	}
	return "", false
}

// parsePyproject extracts requires-python and the PEP 621 direct dependency
// array from the [project] table.
func parsePyproject(name string, data []byte) []DependencyObservation {
	var observations []DependencyObservation
	for _, assignment := range scanTOMLAssignments(data) {
		if assignment.section != "project" {
			continue
		}
		switch tomlKey(assignment.key) {
		case "requires-python":
			if version, ok := tomlString(assignment.value); ok && version != "" {
				observations = append(observations, manifestObservation("runtime", "python", version, "", name))
			}
		case "dependencies":
			requirements, ok := tomlStringArray(assignment.value)
			if !ok {
				continue
			}
			for _, requirement := range requirements {
				if observation, ok := dependencyPythonRequirement(name, requirement); ok {
					observations = append(observations, observation)
				}
			}
		}
	}
	return observations
}

// parseRequirements extracts direct packages from the root requirements.txt.
// Options, nested requirement includes and direct URLs without a package name
// are skipped.
func parseRequirements(name string, data []byte) []DependencyObservation {
	text := strings.ReplaceAll(strings.ReplaceAll(string(data), "\\\r\n", " "), "\\\n", " ")
	var observations []DependencyObservation
	for _, raw := range strings.Split(text, "\n") {
		line, _ := splitDependencyComment(raw, "#")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "-") {
			continue
		}
		if strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://") || strings.HasPrefix(line, "git+") {
			continue
		}
		if observation, ok := dependencyPythonRequirement(name, line); ok {
			observations = append(observations, observation)
		}
	}
	return observations
}

// dependencyPythonRequirement normalises one PEP 508 requirement: extras,
// environment markers, direct reference URLs and whitespace separated hashes
// are stripped, and the package name is PEP 503 normalised.
func dependencyPythonRequirement(manifest, requirement string) (DependencyObservation, bool) {
	requirement = strings.TrimSpace(requirement)
	if requirement == "" || strings.HasPrefix(requirement, "-") || strings.HasPrefix(requirement, "#") {
		return DependencyObservation{}, false
	}
	if index := strings.IndexByte(requirement, ';'); index >= 0 {
		requirement = strings.TrimSpace(requirement[:index])
	}
	var fields []string
	for _, field := range strings.Fields(requirement) {
		if strings.HasPrefix(field, "-") {
			continue // pip options and --hash suffixes are not part of the requirement
		}
		fields = append(fields, field)
	}
	requirement = strings.Join(fields, "")
	nameEnd := strings.IndexFunc(requirement, func(char rune) bool {
		return char == '[' || char == '(' || char == '@' || char == '<' || char == '>' || char == '=' ||
			char == '!' || char == '~'
	})
	name, rest := requirement, ""
	if nameEnd >= 0 {
		name, rest = requirement[:nameEnd], requirement[nameEnd:]
	}
	name = dependencyPythonName(name)
	if name == "" {
		return DependencyObservation{}, false
	}
	if strings.HasPrefix(rest, "[") {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return DependencyObservation{}, false
		}
		rest = rest[end+1:]
	}
	if strings.HasPrefix(rest, "@") {
		rest = ""
	}
	if strings.HasPrefix(rest, "(") && strings.HasSuffix(rest, ")") {
		rest = rest[1 : len(rest)-1]
	}
	return manifestObservation("library", name, rest, "runtime", manifest), true
}

// dependencyPythonName applies PEP 503 normalisation: lower case with runs of
// dash, underscore and dot collapsed into a single dash.
func dependencyPythonName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var builder strings.Builder
	separator := false
	for _, char := range name {
		switch char {
		case '-', '_', '.':
			separator = true
		default:
			if separator && builder.Len() > 0 {
				builder.WriteByte('-')
			}
			separator = false
			builder.WriteRune(char)
		}
	}
	return builder.String()
}

// splitDependencyComment splits a line at marker, returning the content and
// the trailing comment without the marker.
func splitDependencyComment(line, marker string) (string, string) {
	if index := strings.Index(line, marker); index >= 0 {
		return line[:index], strings.TrimSpace(line[index+len(marker):])
	}
	return line, ""
}

// dependencyToken unquotes a go.mod token when it is quoted.
func dependencyToken(token string) string {
	token = strings.TrimSpace(token)
	if unquoted, err := strconv.Unquote(token); err == nil {
		return unquoted
	}
	return token
}

// scanTOMLAssignments is a small line-oriented TOML reader that is sufficient
// for Cargo and PEP 621 manifests: table headers, scalar values, multi-line
// arrays and multi-line inline tables. Unknown syntax is skipped rather than
// treated as fatal.
func scanTOMLAssignments(data []byte) []tomlAssignment {
	lines := strings.Split(string(data), "\n")
	assignments := []tomlAssignment{}
	section := ""
	for index := 0; index < len(lines); index++ {
		line := strings.TrimSpace(stripTOMLComment(lines[index]))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[[") {
			section = ""
			continue
		}
		if strings.HasPrefix(line, "[") {
			if end := strings.LastIndexByte(line, ']'); end > 0 {
				section = strings.TrimSpace(line[1:end])
			} else {
				section = ""
			}
			continue
		}
		key, value, ok := splitTOMLAssignment(line)
		if !ok {
			continue
		}
		start := index + 1
		for dependencyTOMLContinues(value) && index+1 < len(lines) {
			index++
			value += "\n" + stripTOMLComment(lines[index])
		}
		assignments = append(assignments, tomlAssignment{section: section, key: key, value: value, line: start})
	}
	return assignments
}

// dependencyTOMLContinues reports whether a value starts an unbalanced array
// or inline table that continues on following lines.
func dependencyTOMLContinues(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || value[0] != '[' && value[0] != '{' {
		return false
	}
	depth := 0
	for index := 0; index < len(value); index++ {
		switch value[index] {
		case '"', '\'':
			end, ok := dependencyTOMLStringEnd(value, index)
			if !ok {
				return false
			}
			index = end - 1
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		}
	}
	return depth > 0
}

// stripTOMLComment removes an unquoted trailing # comment from one line.
func stripTOMLComment(line string) string {
	for index := 0; index < len(line); index++ {
		switch line[index] {
		case '"', '\'':
			end, ok := dependencyTOMLStringEnd(line, index)
			if !ok {
				return line
			}
			index = end - 1
		case '#':
			return line[:index]
		}
	}
	return line
}

// splitTOMLAssignment splits a TOML key/value pair at the first unquoted =.
func splitTOMLAssignment(line string) (string, string, bool) {
	for index := 0; index < len(line); index++ {
		switch line[index] {
		case '"', '\'':
			end, ok := dependencyTOMLStringEnd(line, index)
			if !ok {
				return "", "", false
			}
			index = end - 1
		case '=':
			if index == 0 {
				return "", "", false
			}
			return strings.TrimSpace(line[:index]), strings.TrimSpace(line[index+1:]), true
		}
	}
	return "", "", false
}

// dependencyTOMLParts splits comma separated inline table fields while
// respecting nested arrays, inline tables and strings.
func dependencyTOMLParts(value string) []string {
	parts := []string{}
	depth, start := 0, 0
	for index := 0; index < len(value); index++ {
		switch value[index] {
		case '"', '\'':
			end, ok := dependencyTOMLStringEnd(value, index)
			if !ok {
				return []string{value}
			}
			index = end - 1
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, value[start:index])
				start = index + 1
			}
		}
	}
	return append(parts, value[start:])
}

// tomlKey unquotes a TOML key when it is a quoted string.
func tomlKey(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') {
		if unquoted, ok := tomlString(value); ok {
			return unquoted
		}
	}
	return value
}

// tomlString decodes a single-line TOML basic or literal string.
func tomlString(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if len(value) < 2 {
		return "", false
	}
	switch {
	case value[0] == '"' && value[len(value)-1] == '"':
		unquoted, err := strconv.Unquote(value)
		return unquoted, err == nil
	case value[0] == '\'' && value[len(value)-1] == '\'':
		inner := value[1 : len(value)-1]
		if strings.ContainsRune(inner, '\'') {
			return "", false
		}
		return inner, true
	}
	return "", false
}

// tomlStringArray decodes a TOML array of strings, skipping whitespace and
// comments between elements.
func tomlStringArray(value string) ([]string, bool) {
	index := dependencyTOMLSkipSpace(value, 0)
	if index >= len(value) || value[index] != '[' {
		return nil, false
	}
	index++
	var values []string
	for {
		index = dependencyTOMLSkipSpace(value, index)
		if index >= len(value) {
			return nil, false
		}
		switch value[index] {
		case ']':
			return values, true
		case ',':
			index++
			continue
		}
		end, ok := dependencyTOMLStringEnd(value, index)
		if !ok {
			return nil, false
		}
		text, ok := tomlString(value[index:end])
		if !ok {
			return nil, false
		}
		values = append(values, text)
		index = end
	}
}

// dependencyTOMLSkipSpace advances over whitespace and # comments.
func dependencyTOMLSkipSpace(value string, index int) int {
	for index < len(value) {
		switch value[index] {
		case ' ', '\t', '\r', '\n':
			index++
		case '#':
			for index < len(value) && value[index] != '\n' {
				index++
			}
		default:
			return index
		}
	}
	return index
}

// dependencyTOMLStringEnd returns the offset just past a quoted TOML string.
func dependencyTOMLStringEnd(value string, start int) (int, bool) {
	if start >= len(value) {
		return 0, false
	}
	switch value[start] {
	case '"':
		for index := start + 1; index < len(value); index++ {
			switch value[index] {
			case '\\':
				index++
			case '"':
				return index + 1, true
			}
		}
	case '\'':
		if end := strings.IndexByte(value[start+1:], '\''); end >= 0 {
			return start + 2 + end, true
		}
	}
	return 0, false
}
