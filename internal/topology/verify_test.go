package topology

import (
	"reflect"
	"strings"
	"testing"
)

func TestVerifyPlansChanged(t *testing.T) {
	plan := func(command string) *VerifySpec {
		return &VerifySpec{Steps: []VerifyStep{{Name: "tests", Command: command}}}
	}
	makeTree := func(root, child *VerifySpec) *Topology {
		return &Topology{Verify: root, Nodes: []Node{{ID: "module", Children: []Node{{ID: "leaf", Verify: child}}}}}
	}
	original := makeTree(plan("go test ./..."), plan("go vet ./..."))
	if VerifyPlansChanged(original, makeTree(plan("go test ./..."), plan("go vet ./..."))) {
		t.Fatal("identical definitions differ")
	}
	for _, candidate := range []*Topology{
		nil,
		makeTree(nil, plan("go vet ./...")),
		makeTree(plan("go test ./..."), nil),
		makeTree(plan("go test ./..."), plan("go build ./...")),
		makeTree(plan("go build ./..."), plan("go vet ./...")),
	} {
		if !VerifyPlansChanged(original, candidate) || !VerifyPlansChanged(candidate, original) {
			t.Fatalf("missed a verification change: %+v", candidate)
		}
	}
	if err := ValidateVerifySteps(plan("echo ok\nexit 0").Steps); err != nil {
		t.Fatalf("rejected multiline command: %v", err)
	}
	if err := ValidateVerifySteps(plan("echo ok\x00exit").Steps); err == nil {
		t.Fatal("accepted NUL in command")
	}
}

func TestVerifyInheritance(t *testing.T) {
	files := map[string]string{
		DirJSONFile: `{"verify":{"steps":[{"name":"global","argv":["go","build"]},{"name":"test","command":"root"}]},"nodes":[{"id":"parent","name":"Parent","kind":"process","summary":"Parent","verify":{"steps":[{"name":"parent","command":"parent"}]},"children":[{"id":"leaf","name":"Leaf","kind":"process","summary":"Leaf","verify":{"steps":[{"name":"test","command":"local"},{"name":"lint","argv":["go","vet"],"workdir_rel":"pkg","required":false}]}}]}]}`,
	}
	tree := readDocument(t, DirJSONFile, files[DirJSONFile])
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

func TestVerifyPlansChangedChecksInheritanceAndDefaults(t *testing.T) {
	on, off, timeout := true, false, 60
	root := &VerifySpec{Steps: []VerifyStep{{Name: "root", Command: "go test ./..."}}}
	tree := func(child *VerifySpec) *Topology {
		return &Topology{Verify: root, Nodes: []Node{{ID: "leaf", Verify: child}}}
	}
	local := []VerifyStep{{Name: "local", Command: "go vet ./..."}}
	for _, test := range []struct {
		before, after *VerifySpec
	}{
		{nil, &VerifySpec{InheritRoot: &off, Steps: []VerifyStep{}}},
		{&VerifySpec{Steps: local}, &VerifySpec{InheritRoot: &off, Steps: local}},
	} {
		if !VerifyPlansChanged(tree(test.before), tree(test.after)) {
			t.Fatal("missed change disabling inherited checks")
		}
	}
	equivalent := []VerifyStep{{Name: "local", Command: "go vet ./...", WorkdirRel: ".", TimeoutSec: &timeout, Required: &on}}
	if VerifyPlansChanged(tree(&VerifySpec{Steps: local}), tree(&VerifySpec{InheritRoot: &on, Steps: equivalent})) {
		t.Fatal("explicit defaults changed the verification policy")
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
	longTimeout, tooLongTimeout := 3600, 3601
	if err := ValidateVerifySteps([]VerifyStep{{Name: "long", Command: "go test", TimeoutSec: &longTimeout}}); err != nil {
		t.Errorf("rejected 3600s timeout: %v", err)
	}
	if err := ValidateVerifySteps([]VerifyStep{{Name: "too-long", Command: "go test", TimeoutSec: &tooLongTimeout}}); err == nil {
		t.Error("accepted 3601s timeout")
	}
}
