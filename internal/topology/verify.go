package topology

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const MaxVerifySteps = 24

const (
	VerifyLocal = "local"
	VerifyFull  = "full"
)

func NormalizeVerifyScope(scope string) (string, error) {
	switch scope {
	case "", VerifyFull:
		return VerifyFull, nil
	case VerifyLocal:
		return VerifyLocal, nil
	default:
		return "", fmt.Errorf("scope must be local or full, got %q", scope)
	}
}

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
	return t.ResolveVerifyPlanForScope(nodeID, VerifyFull)
}

func (t *Topology) ResolveVerifyPlanForScope(nodeID, scope string) ([]VerifyStep, error) {
	scope, err := NormalizeVerifyScope(scope)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, nil
	}
	if scope == VerifyLocal {
		if nodeID == "" {
			return nil, nil
		}
		node, err := t.Node(nodeID)
		if err != nil || node.Verify == nil {
			return nil, err
		}
		return node.Verify.Steps, ValidateVerifySteps(node.Verify.Steps)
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
	seenNames := make(map[string]bool)
	executions := make(map[string]int)
	var out []VerifyStep
	for _, spec := range path {
		if spec == nil {
			continue
		}
		for _, step := range spec.Steps {
			name := strings.TrimSpace(step.Name)
			key := step.executionKey()
			if previous, ok := executions[key]; ok {
				// A shared command still needs to satisfy the inherited gate.
				if step.IsRequired() {
					out[previous].Required = nil
					if step.Timeout() < out[previous].Timeout() {
						out[previous].TimeoutSec = step.TimeoutSec
					}
				}
				seenNames[name] = true
				continue
			}
			if seenNames[name] {
				continue
			}
			seenNames[name] = true
			executions[key] = len(out)
			out = append(out, step)
		}
		if spec.InheritRoot != nil && !*spec.InheritRoot {
			break
		}
	}
	return out, ValidateVerifySteps(out)
}

func (s VerifyStep) executionKey() string {
	dir := s.WorkdirRel
	if dir == "." {
		dir = ""
	}
	// Arguments and shell text are literal. Inherited environment is common to the whole plan.
	key, _ := json.Marshal(struct {
		Argv         []string
		Command, Dir string
	}{s.Argv, s.Command, dir})
	return string(key)
}
