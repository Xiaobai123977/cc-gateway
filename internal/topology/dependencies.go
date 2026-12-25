package topology

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// MaxDependencies bounds one dependency document.
const MaxDependencies = 4096

var dependencyKinds = map[string]bool{
	"runtime": true, "native_lib": true, "library": true,
	"cli": true, "service": true, "env": true,
}

var dependencyPhases = map[string]bool{
	"runtime": true, "build": true, "dev": true, "both": true,
}

var dependencyProbeabilities = map[string]bool{
	"local": true, "platform_only": true, "external_required": true, "mock_only": true,
}

// The order is also the stable presentation order of dependency kinds.
var dependencyKindRank = map[string]int{
	"runtime": 0, "native_lib": 1, "library": 2,
	"cli": 3, "service": 4, "env": 5,
}

var dependencyPlatform = regexp.MustCompile(`^[a-z][a-z0-9_.-]*$`)

func (d Dependency) validate() error {
	switch {
	case blank(d.ID):
		return errors.New("dependency requires a nonempty id")
	case len(d.ID) > 512 || hasControl(d.ID):
		return fmt.Errorf("dependency id %q contains control characters or exceeds 512 bytes", d.ID)
	}
	if blank(d.Name) {
		return fmt.Errorf("dependency %q requires a nonempty name", d.ID)
	}
	if len(d.Name) > 512 || hasControl(d.Name) {
		return fmt.Errorf("dependency %q has an invalid name", d.ID)
	}
	if !dependencyKinds[d.Kind] {
		return fmt.Errorf("dependency %q has invalid kind %q", d.ID, d.Kind)
	}
	if d.Phase != "" && !dependencyPhases[d.Phase] {
		return fmt.Errorf("dependency %q has invalid phase %q", d.ID, d.Phase)
	}
	if d.Probeability != "" && !dependencyProbeabilities[d.Probeability] {
		return fmt.Errorf("dependency %q has invalid probeability %q", d.ID, d.Probeability)
	}
	platforms := make(map[string]bool, len(d.Platforms))
	for _, platform := range d.Platforms {
		if len(platform) > 32 || !dependencyPlatform.MatchString(platform) {
			return fmt.Errorf("dependency %q has invalid platform %q", d.ID, platform)
		}
		if platforms[platform] {
			return fmt.Errorf("dependency %q lists platform %q more than once", d.ID, platform)
		}
		platforms[platform] = true
	}
	if d.Manifest != "" && !ValidateRelative(d.Manifest) {
		return fmt.Errorf("dependency %q has invalid manifest path %q", d.ID, d.Manifest)
	}
	for _, consumer := range d.Consumers {
		if blank(consumer) || len(consumer) > 512 || hasControl(consumer) {
			return fmt.Errorf("dependency %q has invalid consumer node ID %q", d.ID, consumer)
		}
	}
	return nil
}

func hasControl(text string) bool { return strings.ContainsFunc(text, unicode.IsControl) }

func (t *Topology) validateDependencies() error {
	if len(t.Dependencies) > MaxDependencies {
		return fmt.Errorf("topology exceeds %d dependencies", MaxDependencies)
	}
	ids := make(map[string]bool, len(t.Dependencies))
	for index := range t.Dependencies {
		dep := &t.Dependencies[index]
		if err := dep.validate(); err != nil {
			return fmt.Errorf("dependency %d: %w", index, err)
		}
		if ids[dep.ID] {
			return fmt.Errorf("duplicate dependency id %q", dep.ID)
		}
		ids[dep.ID] = true
	}
	return nil
}

// validateDependencyConsumers runs after shards are attached so consumer node
// IDs are checked against the assembled tree.
func (t *Topology) validateDependencyConsumers() error {
	if len(t.Dependencies) == 0 {
		return nil
	}
	nodes := t.index()
	for index := range t.Dependencies {
		dep := &t.Dependencies[index]
		for _, consumer := range dep.Consumers {
			if nodes[consumer] == nil {
				return fmt.Errorf("dependency %q references unknown consumer node %q", dep.ID, consumer)
			}
		}
	}
	return nil
}

func dependencyKindOrder(kind string) int {
	if rank, ok := dependencyKindRank[kind]; ok {
		return rank
	}
	return len(dependencyKindRank)
}

func compareDependencies(left, right Dependency) int {
	if rank := dependencyKindOrder(left.Kind) - dependencyKindOrder(right.Kind); rank != 0 {
		return rank
	}
	return strings.Compare(left.ID, right.ID)
}

// sortedDependencies returns a stable kind-then-id ordering suitable for
// contracts, node details, and deps queries.
func sortedDependencies(deps []Dependency) []Dependency {
	out := slices.Clone(deps)
	slices.SortStableFunc(out, compareDependencies)
	return out
}

func (t *Topology) allDependencies() []Dependency {
	if t == nil {
		return nil
	}
	return sortedDependencies(t.Dependencies)
}
