package gate

import (
	"regexp"
	"slices"
	"strings"

	"cc-gateway/internal/topology"
)

type pathBindings[T any] struct {
	exact map[string][]T
	globs map[string]*globBinding[T]
}

type globBinding[T any] struct {
	pattern *regexp.Regexp
	values  []T
}

func newPathBindings[T any]() pathBindings[T] {
	return pathBindings[T]{exact: make(map[string][]T), globs: make(map[string]*globBinding[T])}
}

func (paths pathBindings[T]) add(name string, value T) bool {
	if values, exists := paths.exact[name]; exists {
		paths.exact[name] = append(values, value)
		return true
	}
	if glob := paths.globs[name]; glob != nil {
		glob.values = append(glob.values, value)
		return true
	}
	pattern, err := topology.CompilePath(name)
	if err != nil {
		return false
	}
	if strings.ContainsAny(name, "*?") || strings.HasSuffix(name, "/") {
		paths.globs[name] = &globBinding[T]{pattern, []T{value}}
	} else {
		paths.exact[name] = []T{value}
	}
	return true
}

func (paths pathBindings[T]) matching(name string) []T {
	values := slices.Clip(paths.exact[name])
	for _, glob := range paths.globs {
		if glob.pattern.MatchString(name) {
			values = append(values, glob.values...)
		}
	}
	return values
}
