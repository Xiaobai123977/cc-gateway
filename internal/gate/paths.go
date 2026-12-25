package gate

import (
	"regexp"
	"slices"
	"strings"

	"cc-gateway/internal/topology"
)

type pathBindings[T any] struct {
	exact map[string][]T
	globs map[string][]*globBinding[T]
	byPat map[string]*globBinding[T]
}

type globBinding[T any] struct {
	pattern *regexp.Regexp
	values  []T
}

func newPathBindings[T any]() pathBindings[T] {
	return pathBindings[T]{
		exact: make(map[string][]T),
		globs: make(map[string][]*globBinding[T]),
		byPat: make(map[string]*globBinding[T]),
	}
}

func isGlobPattern(name string) bool {
	return strings.ContainsAny(name, "*?") || strings.HasSuffix(name, "/")
}

func globPrefix(name string) string {
	prefix := name
	if wildcard := strings.IndexAny(prefix, "*?"); wildcard >= 0 {
		prefix = prefix[:wildcard]
	}
	return prefix[:strings.LastIndexByte(prefix, '/')+1]
}

func (paths pathBindings[T]) add(name string, value T) bool {
	if !isGlobPattern(name) {
		if _, exists := paths.exact[name]; exists {
			paths.exact[name] = append(paths.exact[name], value)
			return true
		}
		if _, err := topology.CompilePath(name); err != nil {
			return false
		}
		paths.exact[name] = []T{value}
		return true
	}
	if glob := paths.byPat[name]; glob != nil {
		glob.values = append(glob.values, value)
		return true
	}
	pattern, err := topology.CompilePath(name)
	if err != nil {
		return false
	}
	glob := &globBinding[T]{pattern: pattern, values: []T{value}}
	paths.byPat[name] = glob
	prefix := globPrefix(name)
	paths.globs[prefix] = append(paths.globs[prefix], glob)
	return true
}

func (paths pathBindings[T]) matching(name string) []T {
	values := slices.Clip(paths.exact[name])
	visit := func(prefix string) {
		for _, glob := range paths.globs[prefix] {
			if glob.pattern.MatchString(name) {
				values = append(values, glob.values...)
			}
		}
	}
	visit("")
	for i := 0; i < len(name); i++ {
		if name[i] == '/' {
			visit(name[:i+1])
		}
	}
	return values
}

func (paths pathBindings[T]) matches(name string) bool {
	if len(paths.exact[name]) > 0 {
		return true
	}
	check := func(prefix string) bool {
		for _, glob := range paths.globs[prefix] {
			if glob.pattern.MatchString(name) {
				return true
			}
		}
		return false
	}
	if check("") {
		return true
	}
	for i := 0; i < len(name); i++ {
		if name[i] == '/' && check(name[:i+1]) {
			return true
		}
	}
	return false
}
