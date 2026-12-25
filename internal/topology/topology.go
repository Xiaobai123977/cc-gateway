package topology

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
)

const SizeLimit = 16 << 20
const MaxDepth = 32
const MaxNodes = 655360

var ErrMissing = errors.New("repository has no topology file")

func decodeFile(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("topology must contain one document")
	}
	return nil
}

func (t *Topology) index() map[string]*Node {
	nodes := make(map[string]*Node)
	if t == nil {
		return nodes
	}
	var walk func([]Node)
	walk = func(list []Node) {
		for i := range list {
			n := &list[i]
			if _, exists := nodes[n.ID]; !exists && !blank(n.ID) {
				nodes[n.ID] = n
			}
			walk(n.Children)
		}
	}
	walk(t.Nodes)
	return nodes
}

func (e Edge) withDefaults(index int) Edge {
	if e.Layer == "" {
		e.Layer = "default"
	}
	if e.Direction == "" {
		e.Direction = "oneway"
	}
	if e.ID == "" {
		e.ID = fmt.Sprintf("%s->%s@%s#%d", e.From, e.To, e.Layer, index)
	}
	return e
}

func (t *Topology) Validate() error {
	if err := t.validateStructure(); err != nil {
		return err
	}
	return t.validateDependencyConsumers()
}

// validateStructure checks the skeleton and dependency fields, but not
// consumer node references that only resolve after shard assembly.
func (t *Topology) validateStructure() error {
	if t.Nodes == nil {
		return errors.New("nodes must be an array")
	}
	count := 0
	var walk func([]Node, int) error
	walk = func(list []Node, depth int) error {
		for _, n := range list {
			count++
			if depth > MaxDepth || count > MaxNodes {
				return fmt.Errorf("topology exceeds %d levels or %d nodes", MaxDepth, MaxNodes)
			}
			if err := walk(n.Children, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(t.Nodes, 1); err != nil {
		return err
	}
	return t.validateDependencies()
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// CompilePath uses Git-style slash-separated paths. * and ? stay inside a
// segment, while ** as a whole segment spans zero or more directories.
func CompilePath(pattern string) (*regexp.Regexp, error) {
	if pattern == "" || len(pattern) > 512 || strings.ContainsAny(pattern, "\\:\x00\r\n") {
		return nil, fmt.Errorf("invalid anchor path %q", pattern)
	}
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	parts := strings.Split(pattern, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") || (part != "**" && strings.Contains(part, "**")) {
			return nil, fmt.Errorf("invalid anchor path %q", pattern)
		}
	}
	var re strings.Builder
	re.WriteByte('^')
	for i, part := range parts {
		if part == "**" {
			if i == len(parts)-1 {
				re.WriteString(".+")
			} else {
				re.WriteString("(?:[^/]+/)*")
			}
			continue
		}
		part = regexp.QuoteMeta(part)
		part = strings.ReplaceAll(part, `\*`, "[^/]*")
		part = strings.ReplaceAll(part, `\?`, "[^/]")
		re.WriteString(part)
		if i < len(parts)-1 {
			re.WriteByte('/')
		}
	}
	re.WriteByte('$')
	return regexp.Compile(re.String())
}

func (t *Topology) Node(id string) (Node, error) {
	n := t.index()[id]
	if n == nil {
		return Node{}, fmt.Errorf("unknown node %q", id)
	}
	return *n, nil
}

// ValidateRelative checks literal paths used for topology anchors and lookups.
func ValidateRelative(name string) bool {
	if name == "" || name == "." || path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\:\x00\r\n") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || strings.EqualFold(strings.TrimRight(part, " ."), ".git") || strings.TrimRight(part, " .") != part {
			return false
		}
	}
	return true
}
