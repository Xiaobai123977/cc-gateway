package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cc-gateway/internal/topology"
)

func TestGateCommand(t *testing.T) {
	mode := os.Getenv("CC_GATE_TEST_MODE")
	if mode == "" {
		return
	}
	if mode == "child" {
		time.Sleep(2 * time.Second)
		_ = os.WriteFile(os.Getenv("CC_GATE_TEST_COUNT"), []byte("child survived"), 0o600)
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	if mode == "timeout" {
		child := exec.Command(os.Args[0], "-test.run=^TestGateCommand$")
		child.Env = append(os.Environ(), "CC_GATE_TEST_MODE=child")
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		fmt.Println("child started")
		_ = child.Wait()
		os.Exit(0)
	}
	counter, err := os.OpenFile(os.Getenv("CC_GATE_TEST_COUNT"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	_, _ = counter.WriteString("run\n")
	_ = counter.Close()
	if data, _ := os.ReadFile("a.go"); strings.Contains(string(data), "return 7") {
		fmt.Fprintln(os.Stderr, "FAIL: return value 7")
		os.Exit(7)
	}
	fmt.Println("verification succeeded")
	os.Exit(0)
}

func gateFixture(t *testing.T, mode string) (*Manager, context.Context, string, string, Snapshot) {
	t.Helper()
	m, executor, ctx := fixture(t, "")
	// Git integration can take longer on busy Windows hosts.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	m.verifyLogs = filepath.Join(t.TempDir(), "verify-logs")
	count := filepath.Join(t.TempDir(), "count")
	t.Setenv("CC_GATE_TEST_MODE", mode)
	t.Setenv("CC_GATE_TEST_COUNT", count)
	dir := repoFixture(t, true)
	tree, err := topology.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	timeout := 20
	if mode == "timeout" {
		timeout = 1
	}
	tree.Verify = &topology.VerifySpec{Steps: []topology.VerifyStep{
		{Name: "test behavior", Argv: []string{executable, "-test.run=^TestGateCommand$"}, TimeoutSec: &timeout},
	}}
	switch mode {
	case "scope-distinct":
		tree.Nodes[0].Verify = &topology.VerifySpec{Steps: []topology.VerifyStep{{Name: "local smoke", Command: "echo local"}}}
	case "scope-identical":
		tree.Nodes[0].Verify = &topology.VerifySpec{Steps: tree.Verify.Steps}
	}
	content, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.JSONFile, string(content))
	gitTest(t, dir, "add", topology.JSONFile)
	gitTest(t, dir, "commit", "-m", "configure verification")
	task := isolated(t, m, ctx, dir, "alpha")
	doneRound(t, m, ctx, task, nextRun(t, ctx, executor))
	return m, ctx, dir, count, task
}

func TestStaticFailureSkipsVerification(t *testing.T) {
	m, ctx, dir, count, task := gateFixture(t, "count")
	base := gitTest(t, dir, "rev-parse", "HEAD")
	put(t, task.WorktreePath, "outside.txt", "out of scope")
	out, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{})
	if err != nil || out.Status != "gate_failed" || out.Stage != "static" || out.Gate == nil ||
		out.Gate.VerifyStatus != "skipped" || out.Gate.VerifySteps[0].Status != "skipped" {
		t.Fatalf("static result: %+v, %v", out, err)
	}
	if _, err := os.Stat(count); !os.IsNotExist(err) {
		t.Fatalf("verification command ran: %v", err)
	}
	if gitTest(t, dir, "rev-parse", "HEAD") != base || gitTest(t, task.WorktreePath, "rev-parse", "HEAD") != base {
		t.Fatal("blocked task was committed")
	}
}

func TestVerificationFailureAndCacheAcrossMerge(t *testing.T) {
	m, ctx, dir, count, task := gateFixture(t, "count")
	base := gitTest(t, dir, "rev-parse", "HEAD")
	update := func(value int) {
		put(t, task.WorktreePath, "a.go", fmt.Sprintf("package example\n\nfunc Alpha() int { return %d }\n", value))
	}
	update(7)
	blocked, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{})
	if err != nil || blocked.Status != "gate_failed" || blocked.Stage != "verify" || blocked.Gate == nil {
		t.Fatalf("dynamic result: %+v, %v", blocked, err)
	}
	step := blocked.Gate.VerifySteps[0]
	if step.Status != "failed" || step.ExitCode == nil || *step.ExitCode != 7 || !strings.Contains(step.FailureDigest, "FAIL") {
		t.Fatalf("failure detail: %+v", step)
	}
	if gitTest(t, dir, "rev-parse", "HEAD") != base || gitTest(t, dir, "status", "--porcelain") != "" {
		t.Fatal("failed verification modified the base")
	}
	update(2)
	green, err := m.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || !green.Passed || green.Cached || green.VerifySteps[0].FailureDigest != "" {
		t.Fatalf("verification: %+v, %v", green, err)
	}
	log, err := m.OpenVerifyLog(task.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(log)
	log.Close()
	if err != nil || !strings.Contains(string(raw), "verification succeeded") {
		t.Fatalf("raw log: %q, %v", raw, err)
	}
	update(3)
	diff, err := m.Diff(ctx, task.ID, 0)
	if err != nil || !diff.GateStale || diff.LastGate == nil || diff.LastGate.TreeHash != green.TreeHash {
		t.Fatalf("stale diff: %+v, %v", diff, err)
	}
	newGreen, err := m.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || !newGreen.Passed || newGreen.Cached || newGreen.TreeHash == green.TreeHash {
		t.Fatalf("updated verification: %+v, %v", newGreen, err)
	}
	merged, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{})
	if err != nil || merged.Status != "merged" || merged.Gate == nil || !merged.Gate.Cached {
		t.Fatalf("merge: %+v, %v", merged, err)
	}
	if data, err := os.ReadFile(count); err != nil || string(data) != strings.Repeat("run\n", 3) {
		t.Fatalf("command count: %q, %v", data, err)
	}
}

func TestVerificationTimeoutKillsProcessTree(t *testing.T) {
	m, ctx, _, count, task := gateFixture(t, "timeout")
	start := time.Now()
	out, err := m.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || out.Passed || len(out.VerifySteps) != 1 || !strings.Contains(out.VerifySteps[0].FailureDigest, "timed out") ||
		!strings.Contains(out.VerifySteps[0].FailureDigest, "child started") || time.Since(start) > 6*time.Second {
		t.Fatalf("timeout: %+v, %v, wall %v", out, err, time.Since(start))
	}
	if err := m.Cleanup(ctx, task.ID, true); err != nil {
		t.Fatal(err)
	}
	if wait := time.Until(start.Add(2500 * time.Millisecond)); wait > 0 {
		time.Sleep(wait)
	}
	if _, err := os.Stat(count); !os.IsNotExist(err) {
		t.Fatalf("descendant survived timeout: %v", err)
	}
}

func TestOptionalShellChecksAndForceRerun(t *testing.T) {
	m, ctx, _, count, task := gateFixture(t, "count")
	optional := false
	options := VerifyOptions{
		Steps:         []topology.VerifyStep{{Name: "optional shell", Command: "echo ERROR optional && exit 9", Required: &optional}},
		ExtraCommands: []string{"echo second check"},
	}
	check := func(wantCached bool) {
		t.Helper()
		report, err := m.Verify(ctx, task.ID, options)
		if err != nil || !report.Passed || report.Cached != wantCached || len(report.VerifySteps) != 2 {
			t.Fatalf("verification: %+v, %v", report, err)
		}
		first := report.VerifySteps[0]
		if first.Status != "warning" || first.ExitCode == nil || *first.ExitCode != 9 ||
			!strings.Contains(first.FailureDigest, "ERROR optional") || report.VerifySteps[1].Status != "passed" {
			t.Fatalf("steps: %+v", report.VerifySteps)
		}
	}
	check(false)
	check(true)
	options.ForceRerun = true
	check(false)
	if _, err := os.Stat(count); !os.IsNotExist(err) {
		t.Fatalf("override executed the declared plan: %v", err)
	}
	merged, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{SkipVerify: true})
	if err != nil || merged.Status != "merged" || !merged.VerifySkipped ||
		merged.Gate.VerifyStatus != "skipped" || merged.Gate.Cached {
		t.Fatalf("skip verification: %+v, %v", merged, err)
	}
}

func TestLocalVerificationCannotSatisfyMerge(t *testing.T) {
	t.Run("local excludes an inherited failing step", func(t *testing.T) {
		m, ctx, dir, count, task := gateFixture(t, "scope-distinct")
		base := gitTest(t, dir, "rev-parse", "HEAD")
		put(t, task.WorktreePath, "a.go", "package example\n\nfunc Alpha() int { return 7 }\n")
		local, err := m.Verify(ctx, task.ID, VerifyOptions{Scope: topology.VerifyLocal})
		if err != nil || !local.Passed || local.Scope != topology.VerifyLocal || len(local.VerifySteps) != 1 || local.VerifySteps[0].Name != "local smoke" {
			t.Fatalf("local verify: %+v, %v", local, err)
		}
		if _, err := os.Stat(count); !os.IsNotExist(err) {
			t.Fatalf("local verify ran the root command: %v", err)
		}
		merged, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{})
		if err != nil || merged.Status != "gate_failed" || merged.Stage != "verify" || merged.Gate == nil ||
			merged.Gate.Scope != topology.VerifyFull || merged.Gate.Cached || len(merged.Gate.VerifySteps) != 2 ||
			merged.Gate.VerifySteps[1].Status != "failed" || gitTest(t, dir, "rev-parse", "HEAD") != base {
			t.Fatalf("merge: %+v, %v", merged, err)
		}
	})
	t.Run("identical plan still runs again for full verification", func(t *testing.T) {
		m, ctx, _, count, task := gateFixture(t, "scope-identical")
		put(t, task.WorktreePath, "a.go", "package example\n\nfunc Alpha() int { return 2 }\n")
		local, err := m.Verify(ctx, task.ID, VerifyOptions{Scope: topology.VerifyLocal})
		if err != nil || !local.Passed || local.Cached {
			t.Fatalf("local verify: %+v, %v", local, err)
		}
		merged, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{})
		if err != nil || merged.Status != "merged" || merged.Gate == nil || merged.Gate.Scope != topology.VerifyFull ||
			merged.Gate.Cached || merged.Gate.PlanHash != local.PlanHash || merged.Gate.TreeHash != local.TreeHash {
			t.Fatalf("merge: %+v, %v", merged, err)
		}
		if data, err := os.ReadFile(count); err != nil || string(data) != "run\nrun\n" {
			t.Fatalf("expected both scopes to execute: %q, %v", data, err)
		}
	})
}
