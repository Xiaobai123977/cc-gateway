package topology

import (
	"errors"
	"fmt"
	"strings"
)

const MaxVerifySteps = 24

type VerifySpec struct {
	InheritRoot *bool        `json:"inherit_root,omitempty" yaml:"inherit_root"`
	Steps       []VerifyStep `json:"steps" yaml:"steps"`
}

type VerifyStep struct {
	Name       string   `json:"name" yaml:"name"`
	Command    string   `json:"command,omitempty" yaml:"command"`
	Argv       []string `json:"argv,omitempty" yaml:"argv"`
	WorkdirRel string   `json:"workdir_rel,omitempty" yaml:"workdir_rel"`
	TimeoutSec *int     `json:"timeout_sec,omitempty" yaml:"timeout_sec"`
	Required   *bool    `json:"required,omitempty" yaml:"required"`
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
		if n := s.Timeout(); n < 1 || n > 300 {
			return fmt.Errorf("%s timeout_sec must be between 1 and 300", prefix)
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
