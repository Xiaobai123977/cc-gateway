package manager

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func TestIncrementalCommand(t *testing.T) {
	counter := os.Getenv("CCG_INCREMENTAL_COUNTER")
	if counter == "" {
		return
	}
	name := os.Args[len(os.Args)-1]
	f, err := os.OpenFile(counter, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(name + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if name == "downstream" {
		a, aErr := os.ReadFile("a.txt")
		b, bErr := os.ReadFile("b.txt")
		if aErr != nil || bErr != nil || string(a) != "new a\n" || string(b) != "new b\n" {
			t.Fatalf("check ran on the wrong tree: %q, %q, %v, %v", a, b, aErr, bErr)
		}
		if _, err := os.Stat(os.Getenv("CCG_INCREMENTAL_REJECT")); err == nil {
			t.Fatal("candidate intentionally rejected")
		}
	}
}

func incrementalFixture(t *testing.T) (*Manager, mockRunner, context.Context, string, string, string) {
	t.Helper()
	m, executor, ctx := fixture(t, filepath.Join(t.TempDir(), "history.jsonl"))
	m.verifyLogs = filepath.Join(t.TempDir(), "logs")
	dir := repoFixture(t, false)
	counter := filepath.Join(t.TempDir(), "count")
	reject := filepath.Join(t.TempDir(), "reject")
	t.Setenv("CCG_INCREMENTAL_COUNTER", counter)
	t.Setenv("CCG_INCREMENTAL_REJECT", reject)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m.ConfigureWorker("http://127.0.0.1:8000", exe)
	step := func(name, invocation string) topology.VerifyStep {
		return topology.VerifyStep{Name: name, Argv: []string{exe, "-test.run=^TestIncrementalCommand$", "--", invocation}}
	}
	nodes := []topology.Node{
		{ID: "alpha", Name: "Alpha", Summary: "Writes a", Anchors: []topology.Anchor{{Path: "a.txt"}},
			Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{step("alpha", "alpha")}}},
		{ID: "beta", Name: "Beta", Summary: "Writes b", Anchors: []topology.Anchor{{Path: "b.txt"}},
			Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{step("shared under a different name", "alpha"), step("beta", "beta")}}},
		{ID: "downstream", Name: "Downstream", Summary: "Reads a and b",
			Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{step("downstream", "downstream")}}},
		{ID: "unrelated", Name: "Unrelated", Summary: "Two outgoing hops from Beta",
			Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{step("unrelated", "unrelated")}}},
	}
	tree := topology.Topology{Nodes: nodes, AuxiliaryPaths: []string{"a.go", "b.go"}, Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{step("root", "root")}},
		Edges: []topology.Edge{{From: "alpha", To: "beta", Layer: "data", Direction: "roundtrip"},
			{From: "beta", To: "downstream", Layer: "control", Direction: "roundtrip"},
			{From: "downstream", To: "unrelated", Layer: "data", Direction: "roundtrip"}}}
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.JSONFile, string(data))
	put(t, dir, "a.txt", "old a\n")
	put(t, dir, "b.txt", "old b\n")
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-m", "configure incremental plans")
	return m, executor, ctx, dir, counter, reject
}

func submitIncrementalFixture(t *testing.T, m *Manager, ctx context.Context, executor mockRunner, dir string, cross bool) Snapshot {
	t.Helper()
	task := isolated(t, m, ctx, dir, "alpha")
	run := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "a.txt", "new a\n")
	if cross {
		if err := m.ExplainWorker(task.ID, run.req.WorkerToken, "b.txt", "", "Changes the second fixture with the first."); err != nil {
			t.Fatal(err)
		}
		put(t, task.WorktreePath, "b.txt", "new b\n")
	}
	syncTopology(t, task.WorktreePath, "Writes the revised fixture")
	if report, submission, err := m.SubmitWorker(ctx, task.ID, run.req.WorkerToken, nil); err != nil || submission == nil || !submission.Submitted {
		t.Fatalf("submit: %+v, %+v, %v", report, submission, err)
	}
	doneRound(t, m, ctx, task, run)
	return task
}

func TestMergeIncrementalSerial(t *testing.T) {
	for _, cross := range []bool{false, true} {
		name := "bound only"
		if cross {
			name = "new node"
		}
		t.Run(name, func(t *testing.T) {
			m, executor, ctx, dir, counter, _ := incrementalFixture(t)
			task := submitIncrementalFixture(t, m, ctx, executor, dir, cross)
			merged, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{Cleanup: true, ApproveWorkerReasons: true})
			if err != nil || merged.Status != "merged" || merged.ReusedVerify == nil || merged.IncrementalVerify == nil ||
				!slices.Equal(merged.ReusedVerify.Steps, []string{"alpha", "root"}) {
				t.Fatalf("merge: %+v, %v", merged, err)
			}
			inc := merged.IncrementalVerify
			want := "alpha\nroot\n"
			if cross {
				want += "beta\n"
				if inc.Status != "passed" || inc.Reason != "cross_node_delta" ||
					!slices.Equal(inc.AffectedNodes, []string{"beta"}) || len(inc.Steps) != 1 || inc.Steps[0].Name != "beta" {
					t.Fatalf("cross-node verification: %+v", inc)
				}
			} else if inc.Status != "skipped" || inc.Reason != "base_unchanged_in_scope" || len(inc.Steps) != 0 {
				t.Fatalf("in-scope verification: %+v", inc)
			}
			if got, err := os.ReadFile(counter); err != nil || string(got) != want {
				t.Fatalf("executions: %q, want %q, %v", got, want, err)
			}
			if !slices.ContainsFunc(merged.Files, func(f worktree.MergedFile) bool {
				return f.Path == "a.txt" && f.Status == "M" && f.Added == 1 && f.Deleted == 1
			}) {
				t.Fatalf("merge statistics: %+v", merged.Files)
			}
		})
	}
}

func TestMergeIncrementalAdvancedBase(t *testing.T) {
	m, executor, ctx, dir, counter, reject := incrementalFixture(t)
	task := submitIncrementalFixture(t, m, ctx, executor, dir, false)
	put(t, dir, "b.txt", "new b\n")
	put(t, dir, "unowned.md", "root plan fallback\n")
	gitTest(t, dir, "add", "-A")
	gitTest(t, dir, "commit", "-m", "advance base")
	base := gitTest(t, dir, "rev-parse", "HEAD")
	put(t, filepath.Dir(reject), filepath.Base(reject), "")
	out, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{})
	inc := out.IncrementalVerify
	if err != nil || inc == nil || inc.Status != "failed" || inc.Reason != "base_advanced" || out.Stage != "verify" ||
		out.Status != "warnings_open" || !slices.Equal(inc.AffectedNodes, []string{"alpha", "beta", "downstream"}) ||
		len(inc.Steps) != 4 || !strings.Contains(inc.Steps[3].FailureDigest, "candidate intentionally rejected") ||
		m.VerifyLogPath(task.ID, inc.LogRun, 3) == "" {
		t.Fatalf("advanced rejection: %+v, %+v, %v", out, inc, err)
	}
	if gitTest(t, dir, "rev-parse", "HEAD") != base || gitTest(t, dir, "status", "--porcelain") != "" ||
		strings.Contains(gitTest(t, dir, "worktree", "list", "--porcelain"), "cc-gateway-candidate-") {
		t.Fatal("failed candidate changed the base or left a registered worktree")
	}
	if err := os.Remove(reject); err != nil {
		t.Fatal(err)
	}
	out, err = m.MergeWithOptions(ctx, task.ID, "", MergeOptions{Cleanup: true})
	inc = out.IncrementalVerify
	if err != nil || out.Status != "merged" || !out.Cleaned || inc == nil || inc.Status != "passed" || len(inc.Steps) != 1 ||
		inc.Steps[0].Name != "downstream" || out.ReusedVerify == nil || len(out.ReusedVerify.Steps) != 3 {
		t.Fatalf("advanced retry: %+v, %+v, %v", out, inc, err)
	}
	if got, err := os.ReadFile(counter); err != nil || string(got) != "alpha\nroot\nalpha\nroot\nbeta\ndownstream\ndownstream\n" {
		t.Fatalf("advanced executions: %q, %v", got, err)
	}
	if gitTest(t, dir, "rev-parse", "HEAD^1") != base || gitTest(t, dir, "status", "--porcelain") != "" {
		t.Fatal("successful candidate did not advance from the verified base")
	}
}

func TestAdvancedMergePlanIgnoresProbeSidecars(t *testing.T) {
	m, _, ctx := fixture(t, "")
	dir := repoFixture(t, false)
	inheritRoot := false
	tree := topology.Topology{
		Nodes: []topology.Node{{ID: "alpha", Name: "Alpha", Summary: "Checks Alpha", Anchors: []topology.Anchor{{Path: "a.go"}},
			Verify: &topology.VerifySpec{InheritRoot: &inheritRoot, Steps: []topology.VerifyStep{{Name: "alpha", Argv: []string{"check-alpha"}}}}}},
		Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{{Name: "root", Argv: []string{"check-root"}}}},
	}
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.JSONFile, string(data))
	gitTest(t, dir, "add", topology.JSONFile)
	gitTest(t, dir, "commit", "-m", "configure a node that does not inherit the root plan")
	workspace := worktree.Workspace{Repo: worktree.Repo{Root: dir, BaseBranch: "main"}, BaseCommit: gitTest(t, dir, "rev-parse", "HEAD")}
	put(t, dir, topology.ProbeJSONFile, `{"nodes":{}}`)
	gitTest(t, dir, "add", topology.ProbeJSONFile)
	gitTest(t, dir, "commit", "-m", "update upstream probe notes")
	plan, err := m.loadMergePlan(ctx, workspace, []string{"alpha"}, worktree.Diff{
		BaseHead: gitTest(t, dir, "rev-parse", "HEAD"),
		Files:    []worktree.Change{{Path: "a.go"}, {Path: topology.ProbeYAMLFile}},
	}, false)
	if err != nil || plan.reason != "base_advanced" || !slices.Equal(plan.affected, []string{"alpha"}) ||
		len(plan.steps) != 1 || plan.steps[0].Name != "alpha" {
		t.Fatalf("probe sidecars should not trigger the root plan: %+v, %v", plan, err)
	}
}
