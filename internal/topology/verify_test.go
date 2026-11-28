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
