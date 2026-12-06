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
	_, args, ok := strings.Cut(strings.Join(os.Args[1:], "\x00"), "--\x00")
	if !ok {
		return
	}
	mode, count, _ := strings.Cut(args, "\x00")
	if mode == "combined" {
		alpha, _ := os.ReadFile("a.go")
		beta, _ := os.ReadFile("b.go")
		if strings.Contains(string(alpha), "return 21") && strings.Contains(string(beta), "return 22") {
			fmt.Fprintln(os.Stderr, "FAIL: conflicting values in combined tree")
			os.Exit(9)
		}
		os.Exit(0)
	}
	if mode == "barrier" {
		if err := os.WriteFile(count+".ready", nil, 0600); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
			if _, err := os.Stat(count + ".release"); err == nil {
				os.Exit(0)
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("verification barrier timed out")
	}
	if mode == "supplemental" {
		if _, err := os.Stat(count); err == nil {
			fmt.Println("FAIL supplemental")
			os.Exit(9)
		}
		os.Exit(0)
	}
	if mode == "child" {
		time.Sleep(2 * time.Second)
		_ = os.WriteFile(count, []byte("child survived"), 0o600)
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	if mode == "timeout" {
		child := exec.Command(os.Args[0], "-test.run=^TestGateCommand$", "--", "child", count)
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		fmt.Println("child started")
		_ = child.Wait()
		os.Exit(0)
	}
	counter, err := os.OpenFile(count, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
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

func TestFirstTopologyVerificationRequiresTreeApproval(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	repo := repoFixture(t, false)
	task := isolated(t, m, ctx, repo, "")
	run := nextRun(t, ctx, executor)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	count := filepath.Join(t.TempDir(), "count")
	tree := topology.Topology{
		Nodes: []topology.Node{{ID: "repo", Name: "Repository", Summary: "Fixture", Meta: map[string]any{"entry": true}, Anchors: []topology.Anchor{{Path: "*.go"}}}},
		Verify: &topology.VerifySpec{Steps: []topology.VerifyStep{
			{Name: "candidate check", Argv: []string{executable, "-test.run=^TestGateCommand$", "--", "candidate", count}},
		}},
	}
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, task.WorktreePath, topology.DirJSONFile, string(data))
	report, submission, err := m.SubmitWorker(ctx, task.ID, run.req.WorkerToken)
	if err != nil || submission == nil || submission.Submitted || report.VerifyStatus != "approval_required" || report.VerifySource != "candidate" {
		t.Fatalf("candidate submission: %+v, %+v, %v", report, submission, err)
	}
	doneRound(t, m, ctx, task, run)
	if _, err := os.Stat(count); !os.IsNotExist(err) {
		t.Fatalf("candidate ran at submission: %v", err)
	}
	rejected, err := m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || rejected.Commit != "" {
		t.Fatalf("unapproved merge: %+v, %v", rejected, err)
	}
	if wrong, err := m.Verify(ctx, task.ID, VerifyOptions{ApproveVerifyChange: "wrong"}); err != nil || wrong.VerifyStatus != "approval_required" {
		t.Fatalf("wrong tree approval: %+v, %v", wrong, err)
	}
	verified, err := m.Verify(ctx, task.ID, VerifyOptions{ApproveVerifyChange: report.TreeHash})
	if err != nil || verified.VerifyStatus != "passed" || verified.VerifySource != "candidate" {
		t.Fatalf("approved candidate: %+v, %v", verified, err)
	}
	rejected, err = m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || rejected.Status != "approval_required" {
		t.Fatalf("verify receipt replaced explicit merge approval: %+v, %v", rejected, err)
	}
	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{Cleanup: true, ApproveVerifyChange: report.TreeHash})
	if err != nil || !merged.Cleaned || merged.ReusedVerify == nil {
		t.Fatalf("candidate merge: %+v, %v", merged, err)
	}
	if got, err := os.ReadFile(count); err != nil || string(got) != "run\n" {
		t.Fatalf("candidate run count: %q, %v", got, err)
	}
}

func TestCandidateCannotReplaceBaselineVerification(t *testing.T) {
	t.Parallel()
	m, ctx, _, count, task := gateFixture(t, "baseline")
	tree, err := topology.Load(task.WorktreePath)
	if err != nil {
		t.Fatal(err)
	}
	candidateCount := filepath.Join(t.TempDir(), "candidate-counter")
	args := tree.Nodes[0].Verify.Steps[0].Argv
	args[len(args)-1] = candidateCount
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, task.WorktreePath, topology.DirJSONFile, string(data))
	report, err := m.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || report.VerifyStatus != "approval_required" || report.VerifySource != "candidate" {
		t.Fatalf("baseline verification: %+v, %v", report, err)
	}
	for _, counter := range []string{count, candidateCount} {
		if _, err := os.Stat(counter); !os.IsNotExist(err) {
			t.Fatalf("checks ran despite pending policy approval: %s: %v", counter, err)
		}
	}
	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{ApproveVerifyChange: report.TreeHash})
	if err != nil || merged.Status != "merged" || merged.Gate == nil ||
		!merged.Gate.VerifyApproved || merged.Gate.VerifyStatus != "passed" {
		t.Fatalf("approved topology-only policy change: %+v, %v", merged, err)
	}
	if got, err := os.ReadFile(candidateCount); err != nil || string(got) != "run\n" {
		t.Fatalf("approved check runs: %q, %v", got, err)
	}
}

func TestDisablingInheritedVerificationRequiresTreeApproval(t *testing.T) {
	t.Parallel()
	m, ctx, dir, counter, task := gateFixture(t, "count")
	tree, err := topology.Load(task.WorktreePath)
	if err != nil {
		t.Fatal(err)
	}
	inherit := false
	tree.Nodes[0].Verify = &topology.VerifySpec{InheritRoot: &inherit, Steps: []topology.VerifyStep{}}
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, task.WorktreePath, topology.DirJSONFile, string(data))
	before := gitTest(t, dir, "rev-parse", "HEAD")
	pending, err := m.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || pending.Passed || pending.VerifyStatus != "approval_required" || len(pending.VerifySteps) != 0 {
		t.Fatalf("expected approval even with an empty plan: %+v, %v", pending, err)
	}
	rejected, err := m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || rejected.Commit != "" || rejected.Gate == nil || rejected.Gate.VerifyStatus != "approval_required" ||
		gitTest(t, dir, "rev-parse", "HEAD") != before {
		t.Fatalf("merge bypassed approval: %+v, %v", rejected, err)
	}
	rejected, err = m.Merge(ctx, task.ID, "", MergeOptions{ApproveVerifyChange: before})
	if err != nil || rejected.Status != "approval_required" || rejected.Gate.TreeHash != pending.TreeHash {
		t.Fatalf("stale approval: %+v, %v", rejected, err)
	}
	approved, err := m.Verify(ctx, task.ID, VerifyOptions{ApproveVerifyChange: pending.TreeHash})
	if err != nil || !approved.Passed || !approved.VerifyApproved {
		t.Fatalf("tree approval: %+v, %v", approved, err)
	}
	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{Cleanup: true, ApproveVerifyChange: pending.TreeHash})
	if err != nil || merged.Status != "merged" {
		t.Fatalf("approved merge: %+v, %v", merged, err)
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatalf("removed step ran: %v", err)
	}
}

func gateFixture(t *testing.T, mode string) (*Manager, context.Context, string, string, Snapshot) {
	t.Helper()
	m, executor, ctx := fixture(t, "")
	// Git integration can take longer on busy Windows hosts.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	m.verifyLogs = filepath.Join(t.TempDir(), "verify-logs")
	count := filepath.Join(t.TempDir(), "count")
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
	tree.Nodes[0].Verify = &topology.VerifySpec{Steps: []topology.VerifyStep{
		{Name: "test behavior", Argv: []string{executable, "-test.run=^TestGateCommand$", "--", mode, count}, TimeoutSec: &timeout},
	}}
	content, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.DirJSONFile, string(content))
	gitTest(t, dir, "add", topology.DirJSONFile)
	gitTest(t, dir, "commit", "-m", "configure verification")
	task := isolated(t, m, ctx, dir, "alpha")
	doneRound(t, m, ctx, task, nextRun(t, ctx, executor))
	return m, ctx, dir, count, task
}

func syncTopology(t *testing.T, root, summary string) {
	t.Helper()
	name := filepath.Join(root, topology.DirJSONFile)
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var tree topology.Topology
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatal(err)
	}
	tree.Nodes[0].Summary = summary
	data, err = json.MarshalIndent(tree, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, topology.DirJSONFile, string(data)+"\n")
}

func TestTopologyOnlyVerificationSkipsUnlessForced(t *testing.T) {
	t.Parallel()
	m, ctx, _, count, task := gateFixture(t, "count")
	syncTopology(t, task.WorktreePath, "Returns the fixture value")
	report, err := m.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || !report.Passed || report.VerifyStatus != "skipped" || report.LogRun != "" {
		t.Fatalf("topology-only verification: %+v, %v", report, err)
	}
	if _, err := os.Stat(count); !os.IsNotExist(err) {
		t.Fatalf("declared check ran without an override: %v", err)
	}
	report, err = m.Verify(ctx, task.ID, VerifyOptions{ForceRerun: true})
	if err != nil || !report.Passed || report.VerifyStatus != "passed" || report.Cached {
		t.Fatalf("forced topology-only verification: %+v, %v", report, err)
	}
	if got, err := os.ReadFile(count); err != nil || string(got) != "run\n" {
		t.Fatalf("forced check runs: %q, %v", got, err)
	}
}

func TestVerificationFailureAndCacheAcrossMerge(t *testing.T) {
	t.Parallel()
	m, ctx, dir, count, task := gateFixture(t, "count")
	base := gitTest(t, dir, "rev-parse", "HEAD")
	update := func(value int) {
		put(t, task.WorktreePath, "a.go", fmt.Sprintf("package example\n\nfunc Alpha() int { return %d }\n", value))
		syncTopology(t, task.WorktreePath, fmt.Sprintf("Returns %d", value))
	}
	update(7)
	blocked, err := m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || blocked.Status != "gate_failed" || blocked.Gate == nil ||
		len(blocked.OpenWarnings) != 1 || blocked.OpenWarnings[0].Code != "verify_failed" || len(blocked.OpenWarnings[0].Evidence) != 2 {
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
	newGreen, err := m.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || !newGreen.Passed || newGreen.Cached || newGreen.TreeHash == green.TreeHash {
		t.Fatalf("updated verification: %+v, %v", newGreen, err)
	}
	put(t, dir, "b.go", "package example\n\nfunc Beta() int { return 5 }\n")
	gitTest(t, dir, "commit", "-am", "advance base on another node")
	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || merged.Status != "merged" || merged.Gate == nil || merged.Gate.Cached ||
		merged.ReusedVerify != nil || merged.Gate.TreeHash == newGreen.TreeHash ||
		!strings.Contains(gitTest(t, dir, "show", "HEAD:b.go"), "return 5") {
		t.Fatalf("merge: %+v, %v", merged, err)
	}
	if data, err := os.ReadFile(count); err != nil || string(data) != strings.Repeat("run\n", 4) {
		t.Fatalf("command count: %q, %v", data, err)
	}
}

func TestAdvancedBaseReceiptSurvivesPublishRetry(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	dir := repoFixture(t, true)
	count := filepath.Join(t.TempDir(), "runs")
	setStage3Plan(t, dir, "count", count)
	task := isolated(t, m, ctx, dir, "alpha")
	run := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "a.go", "package example\nfunc Alpha() int { return 2 }\n")
	put(t, dir, "b.go", "package example\nfunc Beta() int { return 3 }\n")
	gitTest(t, dir, "commit", "-am", "advance base")
	report, submission, err := m.SubmitWorker(ctx, task.ID, run.req.WorkerToken)
	if err != nil || submission == nil || !submission.Submitted || report.Cached {
		t.Fatalf("submit: %+v %v %v", report, submission, err)
	}
	doneRound(t, m, ctx, task, run)
	put(t, dir, "local.txt", "local")
	if _, err := m.Merge(ctx, task.ID, "", MergeOptions{}); err == nil {
		t.Fatal("merged into a dirty checkout")
	}
	if err := os.Remove(filepath.Join(dir, "local.txt")); err != nil {
		t.Fatal(err)
	}
	out, err := m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || out.Status != "merged" || out.ReusedVerify == nil || out.ReusedVerify.TreeHash != report.TreeHash {
		t.Fatalf("retry: %+v %v", out, err)
	}
	if data, err := os.ReadFile(count); err != nil || string(data) != "run\n" {
		t.Fatalf("verification runs: %q %v", data, err)
	}
}

func TestSupplementalFailureDoesNotBlockDeclaredChecks(t *testing.T) {
	t.Parallel()
	m, ctx, _, _, task := gateFixture(t, "count")
	syncTopology(t, task.WorktreePath, "Returns the verified fixture value")
	flag := filepath.Join(t.TempDir(), "fail")
	if err := os.WriteFile(flag, nil, 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	options := VerifyOptions{Steps: []topology.VerifyStep{
		{Name: "Extra command 1", Argv: []string{executable, "-test.run=^TestGateCommand$", "--", "supplemental", flag}},
	}}
	failed, err := m.Verify(ctx, task.ID, options)
	if err != nil || len(failed.Warnings) != 1 || failed.Warnings[0].Code != "verify_failed" {
		t.Fatalf("supplemental check: %+v, %v", failed, err)
	}
	other, err := m.Verify(ctx, task.ID, VerifyOptions{ExtraCommands: []string{"echo another check"}})
	if err != nil || !other.Passed || len(other.Warnings) != 0 {
		t.Fatalf("supplemental failure persisted: %+v, %v", other, err)
	}
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	rechecked, err := m.Verify(ctx, task.ID, options)
	if err != nil || !rechecked.Passed || rechecked.VerifyStatus != "passed" || len(rechecked.Warnings) != 0 {
		t.Fatalf("matching check succeeded: %+v, %v", rechecked, err)
	}
	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || merged.Status != "merged" || merged.Gate == nil || merged.Gate.VerifyStatus != "skipped" {
		t.Fatalf("topology-only merge after supplemental checks: %+v, %v", merged, err)
	}
}

func TestVerificationTimeoutKillsProcessTree(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	m, ctx, _, count, task := gateFixture(t, "count")
	optional := false
	options := VerifyOptions{
		Steps:         []topology.VerifyStep{{Name: "optional shell", Command: "echo ERROR optional && exit 9", Required: &optional}},
		ExtraCommands: []string{"echo second check"},
	}
	check := func(wantCached bool) {
		t.Helper()
		report, err := m.Verify(ctx, task.ID, options)
		if err != nil || !report.Passed || report.VerifyStatus != "passed" || report.OpenWarningCount != 1 ||
			report.Warnings[0].Code != "verify_failed" || report.Cached != wantCached || len(report.VerifySteps) != 2 {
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
	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || merged.Status != "merged" || merged.Gate.VerifyStatus != "passed" || merged.Gate.Cached {
		t.Fatalf("declared verification: %+v, %v", merged, err)
	}
}

func TestUnparseableTopologyPreventsVerification(t *testing.T) {
	t.Parallel()
	m, ctx, _, count, task := gateFixture(t, "count")
	put(t, task.WorktreePath, topology.DirJSONFile, `{"nodes": [`)
	report, err := m.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || report.Passed || len(report.HardErrors) == 0 ||
		len(report.VerifySteps) != 1 || report.VerifySteps[0].Status != "skipped" {
		t.Fatalf("hard error: %+v, %v", report, err)
	}
	if _, err := os.Stat(count); !os.IsNotExist(err) {
		t.Fatalf("verification ran against a malformed topology: %v", err)
	}
}
