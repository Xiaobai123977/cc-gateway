package topology

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestVerifyInheritance(t *testing.T) {
	files := map[string]string{
		JSONFile: `{"verify":{"steps":[{"name":"global","argv":["go","build"]},{"name":"test","command":"root"}]},"nodes":[{"id":"parent","name":"Parent","type":"process","description":"Parent","transform":{"summary":"Parent"},"verify":{"steps":[{"name":"parent","command":"parent"}]},"children":[{"id":"leaf","name":"Leaf","type":"process","description":"Leaf","transform":{"summary":"Leaf"},"verify":{"steps":[{"name":"test","command":"local"},{"name":"lint","argv":["go","vet"],"workdir_rel":"pkg","required":false}]}}]}]}`,
	}
	tree, err := Read(func(name string) ([]byte, error) {
		if data, ok := files[name]; ok {
			return []byte(data), nil
		}
		return nil, os.ErrNotExist
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	plan, err := tree.ResolveVerifyPlan("leaf")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, step := range plan {
		names = append(names, step.Name)
	}
	if !reflect.DeepEqual(names, []string{"test", "lint", "parent", "global"}) || plan[0].Command != "local" ||
		!plan[0].IsRequired() || plan[0].Timeout() != 60 || plan[1].IsRequired() {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	inherit := false
	tree.Nodes[0].Children[0].Verify.InheritRoot = &inherit
	plan, err = tree.ResolveVerifyPlan("leaf")
	if err != nil || len(plan) != 2 {
		t.Fatalf("inherit_root=false: %+v, %v", plan, err)
	}
}

func TestVerifyValidation(t *testing.T) {
	for _, dir := range []string{"../other", "pkg/../other", `..\other`, "/other", "C:/other", ".git/data"} {
		if err := ValidateVerifySteps([]VerifyStep{{Name: "test", Argv: []string{"go", "test"}, WorkdirRel: dir}}); err == nil || !strings.Contains(err.Error(), "workdir_rel") {
			t.Errorf("accepted workdir %q: %v", dir, err)
		}
	}
	for _, step := range []VerifyStep{
		{Name: "missing"}, {Name: "blank argv", Argv: []string{" "}}, {Name: "both", Command: "echo", Argv: []string{"go"}},
	} {
		if err := ValidateVerifySteps([]VerifyStep{step}); err == nil {
			t.Errorf("accepted invalid step %+v", step)
		}
	}
}

func TestVerifyScopesAndExecutionDeduplication(t *testing.T) {
	optional := false
	timeout := 30
	tree := &Topology{
		Verify: &VerifySpec{Steps: []VerifyStep{
			{Name: "same command", Argv: []string{"go", "test", "./pkg"}, WorkdirRel: ".", TimeoutSec: &timeout},
			{Name: "in another directory", Argv: []string{"go", "test", "./pkg"}, WorkdirRel: "tools"},
			{Name: "full suite", Argv: []string{"go", "test", "./..."}},
			{Name: "different literal argument", Argv: []string{"go", "test", "./pkg "}},
		}},
		Nodes: []Node{
			{ID: "leaf", Verify: &VerifySpec{Steps: []VerifyStep{{Name: "focused", Argv: []string{"go", "test", "./pkg"}, Required: &optional}}}},
			{ID: "no-checks"},
		},
	}
	local, err := tree.ResolveVerifyPlanForScope("leaf", VerifyLocal)
	if err != nil || len(local) != 1 || local[0].Name != "focused" || local[0].IsRequired() {
		t.Fatalf("local plan: %+v, %v", local, err)
	}
	full, err := tree.ResolveVerifyPlanForScope("leaf", "")
	if err != nil || len(full) != 4 || full[0].Name != "focused" || !full[0].IsRequired() || full[0].Timeout() != timeout ||
		full[1].Name != "in another directory" || full[2].Name != "full suite" || full[3].Name != "different literal argument" {
		t.Fatalf("full plan: %+v, %v", full, err)
	}
	for _, id := range []string{"", "no-checks"} {
		if plan, err := tree.ResolveVerifyPlanForScope(id, VerifyLocal); err != nil || len(plan) != 0 {
			t.Fatalf("local scope for %q must not fall back: %+v, %v", id, plan, err)
		}
	}
	if _, err := tree.ResolveVerifyPlanForScope("leaf", "invalid"); err == nil {
		t.Fatal("accepted an invalid scope")
	}
}
