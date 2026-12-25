package topology

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func (t *Topology) ResolveTaskVerifyPlan(ids []string) ([]VerifyStep, error) {
	if len(ids) == 0 {
		return t.ResolveVerifyPlan("")
	}
	var plans [][]VerifyStep
	var findings error
	for _, id := range ids {
		steps, err := t.ResolveVerifyPlan(id)
		findings = errors.Join(findings, err)
		plans = append(plans, steps)
	}
	out, err := CombineVerifyPlans(plans...)
	return out, errors.Join(findings, err)
}

func CombineVerifyPlans(plans ...[]VerifyStep) ([]VerifyStep, error) {
	positions := make(map[string]int)
	names := make(map[string]int)
	var out []VerifyStep
	for _, steps := range plans {
		for _, step := range steps {
			key := step.CommandKey()
			if i, ok := positions[key]; ok {
				if step.IsRequired() {
					out[i].Required = nil
				}
				if step.Timeout() > out[i].Timeout() {
					out[i].TimeoutSec = step.TimeoutSec
				}
				continue
			}
			positions[key] = len(out)
			name := step.Name
			for names[step.Name] > 0 && !blank(name) && len(name) < 140 {
				step.Name = fmt.Sprintf("%s (%d)", name, names[name]+1)
				names[name]++
			}
			names[step.Name]++
			out = append(out, step)
		}
	}
	return out, ValidateVerifySteps(out)
}

const MaxVerifySteps = 24

// VerifyPlansChanged compares normalized verification policy at the root and by node ID.
func VerifyPlansChanged(original, candidate *Topology) bool {
	type policy struct {
		inherit bool
		steps   []VerifyStep
	}
	plans := func(tree *Topology) map[string]policy {
		out := make(map[string]policy)
		add := func(id string, spec *VerifySpec) {
			if spec == nil {
				return
			}
			inherit := spec.InheritRoot == nil || *spec.InheritRoot
			if !inherit || len(spec.Steps) != 0 {
				out[id] = policy{inherit, spec.Steps}
			}
		}
		if tree != nil {
			add("", tree.Verify)
			for id, node := range tree.index() {
				add(id, node.Verify)
			}
		}
		return out
	}
	before, after := plans(original), plans(candidate)
	if len(before) != len(after) {
		return true
	}
	for id, old := range before {
		next, exists := after[id]
		if !exists || old.inherit != next.inherit || !slices.EqualFunc(old.steps, next.steps, func(a, b VerifyStep) bool {
			return a.Name == b.Name && a.CommandKey() == b.CommandKey() &&
				a.Timeout() == b.Timeout() && a.IsRequired() == b.IsRequired()
		}) {
			return true
		}
	}
	return false
}

type VerifySpec struct {
	InheritRoot *bool        `json:"inherit_root,omitempty"`
	Steps       []VerifyStep `json:"steps"`
}

type VerifyStep struct {
	Name       string   `json:"name"`
	Command    string   `json:"command,omitempty"`
	Argv       []string `json:"argv,omitempty"`
	WorkdirRel string   `json:"workdir_rel,omitempty"`
	TimeoutSec *int     `json:"timeout_sec,omitempty"`
	Required   *bool    `json:"required,omitempty"`
}

// CommandKey identifies the exact invocation independent of its display name.
func (s VerifyStep) CommandKey() string {
	dir := s.WorkdirRel
	if dir == "" {
		dir = "."
	}
	data, _ := json.Marshal([]any{dir, s.Command, s.Argv})
	return string(data)
}

func (s VerifyStep) Timeout() int {
	if s.TimeoutSec != nil {
		return *s.TimeoutSec
	}
	return 60
}

func (s VerifyStep) IsRequired() bool { return s.Required == nil || *s.Required }

func (s *VerifySpec) validate() error {
	if s == nil {
		return nil
	}
	if s.Steps == nil {
		return errors.New("steps must be an array")
	}
	return ValidateVerifySteps(s.Steps)
}

func ValidateVerifySteps(steps []VerifyStep) error {
	if len(steps) > MaxVerifySteps {
		return fmt.Errorf("plan exceeds %d steps", MaxVerifySteps)
	}
	for i, s := range steps {
		prefix := fmt.Sprintf("step %d", i+1)
		if blank(s.Name) || len(s.Name) > 160 || strings.ContainsAny(s.Name, "\x00\r\n") {
			return fmt.Errorf("%s requires a nonempty single-line name of at most 160 bytes", prefix)
		}
		if (s.Command != "") == (s.Argv != nil) || s.Command != "" && (blank(s.Command) || strings.ContainsRune(s.Command, 0)) {
			return fmt.Errorf("%s requires exactly one valid command or argv", prefix)
		}
		if s.Argv != nil {
			if len(s.Argv) == 0 || blank(s.Argv[0]) {
				return fmt.Errorf("%s argv requires an executable", prefix)
			}
			for _, arg := range s.Argv {
				if strings.ContainsRune(arg, 0) {
					return fmt.Errorf("%s argv contains a NUL character", prefix)
				}
			}
		}
		if s.WorkdirRel != "" && s.WorkdirRel != "." && !ValidateRelative(s.WorkdirRel) {
			return fmt.Errorf("%s workdir_rel must stay within the workspace", prefix)
		}
		if n := s.Timeout(); n < 1 || n > 3600 {
			return fmt.Errorf("%s timeout_sec must be between 1 and 3600", prefix)
		}
	}
	return nil
}

// ResolveVerifyPlan visits the selected node and then its ancestors. An
// unbound task uses the document plan and a sole top-level node's plan.
func (t *Topology) ResolveVerifyPlan(nodeID string) ([]VerifyStep, error) {
	if t == nil {
		return nil, nil
	}
	var path []*VerifySpec
	if nodeID == "" {
		if len(t.Nodes) == 1 {
			path = append(path, t.Nodes[0].Verify)
		}
	} else {
		var walk func([]Node) bool
		walk = func(nodes []Node) bool {
			for _, n := range nodes {
				if n.ID == nodeID || walk(n.Children) {
					path = append(path, n.Verify)
					return true
				}
			}
			return false
		}
		if !walk(t.Nodes) {
			return nil, fmt.Errorf("unknown node %q", nodeID)
		}
	}
	path = append(path, t.Verify)
	return resolveVerifySpecs(path)
}

func resolveVerifySpecs(path []*VerifySpec) ([]VerifyStep, error) {
	seen := make(map[string]bool)
	var out []VerifyStep
	for _, spec := range path {
		if spec == nil {
			continue
		}
		for _, step := range spec.Steps {
			name := strings.TrimSpace(step.Name)
			if !seen[name] {
				seen[name] = true
				out = append(out, step)
			}
		}
		if spec.InheritRoot != nil && !*spec.InheritRoot {
			break
		}
	}
	return out, ValidateVerifySteps(out)
}
