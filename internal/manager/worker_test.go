package manager

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
)

func TestWorkerEditsAcrossShardsWithoutHooks(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	repo := repoFixture(t, false)
	excludes := filepath.Join(repo, ".git", "info", "exclude")
	before, err := os.ReadFile(excludes)
	if err != nil {
		t.Fatal(err)
	}
	own, other := topology.LeavesDir+"/alpha.json", topology.LeavesDir+"/alpha-other.json"
	if err := os.MkdirAll(filepath.Join(repo, topology.LeavesDir), 0700); err != nil {
		t.Fatal(err)
	}
	put(t, repo, topology.DirJSONFile, `{"nodes":[{"id":"alpha","name":"Alpha","summary":"Alpha module"},{"id":"beta","name":"Beta","summary":"Beta module"}],"edges":[{"from":"alpha-code","to":"beta-code","direction":"roundtrip"}]}`)
	put(t, repo, own, `{"parent":"alpha","nodes":[{"id":"alpha-code","name":"Alpha code","summary":"Alpha implementation","code_anchors":[{"path":"a.go"}]}]}`)
	const otherDoc = `{"parent":"beta","nodes":[{"id":"beta-code","name":"Beta code","summary":"Beta implementation","code_anchors":[{"path":"b.go"}]}]}`
	put(t, repo, other, otherDoc)
	gitTest(t, repo, "add", "-A")
	gitTest(t, repo, "commit", "-m", "sharded topology")
	task, err := m.Start(ctx, StartRequest{Workdir: repo, Prompt: "Scope fixture", Isolate: true, Nodes: []string{"alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(task.WorktreePath); err == nil {
			gitTest(t, repo, "worktree", "remove", "--force", task.WorktreePath)
		}
	})
	run := nextRun(t, ctx, executor)
	if _, err := os.Lstat(filepath.Join(task.WorktreePath, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("unexpected worktree settings: %v", err)
	}
	if after, err := os.ReadFile(excludes); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("Git excludes changed: %q, %v", after, err)
	}
	put(t, task.WorktreePath, other, otherDoc+"\n")
	put(t, task.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 45 }\n")
	report, submission, err := m.SubmitWorker(ctx, task.ID, run.req.WorkerToken)
	if err != nil || !report.TopologyChanged || submission == nil || !submission.Submitted {
		t.Fatalf("shard review: %+v %v", report, err)
	}
	doneRound(t, m, ctx, task, run)
	if err := m.Cleanup(ctx, task.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerSubmissionDecoupledFromBaseAdvance(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	repo := repoFixture(t, true)

	a := isolated(t, m, ctx, repo, "alpha")
	ra := nextRun(t, ctx, executor)
	b := isolated(t, m, ctx, repo, "beta")
	rb := nextRun(t, ctx, executor)

	// Task A edits a.go, submits, finishes, and merges into main (advancing main!).
	put(t, a.WorktreePath, "a.go", "package example\nfunc Alpha() int { return 21 }\n")
	if _, sub, err := m.SubmitWorker(ctx, a.ID, ra.req.WorkerToken); err != nil || sub == nil || !sub.Submitted {
		t.Fatalf("task A submit: %+v, %v", sub, err)
	}
	doneRound(t, m, ctx, a, ra)
	if out, err := m.Merge(ctx, a.ID, "", MergeOptions{Cleanup: true}); err != nil || out.Status != "merged" {
		t.Fatalf("task A merge: %+v, %v", out, err)
	}

	// Task B edits b.go (WITHOUT rebasing onto the advanced main) and submits -> MUST SUCCEED!
	put(t, b.WorktreePath, "b.go", "package example\nfunc Beta() int { return 22 }\n")
	put(t, b.WorktreePath, topology.DirProbeJSONFile, `{"checks":[{"name":"go test","status":"passed","note":"beta green"}]}`)
	report, sub, err := m.SubmitWorker(ctx, b.ID, rb.req.WorkerToken)
	if err != nil || sub == nil || !sub.Submitted || !report.Passed || len(sub.Checks) != 1 || !sub.ProbeUpdated {
		t.Fatalf("task B decoupled submit failed after main advanced: report=%+v sub=%+v err=%v", report, sub, err)
	}
	doneRound(t, m, ctx, b, rb)

	// Task B now merges cleanly onto the advanced main via 20ms zero-checkout merge-tree!
	out, err := m.Merge(ctx, b.ID, "", MergeOptions{Cleanup: true})
	if err != nil || out.Status != "merged" || out.Gate == nil || len(out.Gate.Checks) != 1 {
		t.Fatalf("task B merge onto advanced main: %+v, %v", out, err)
	}
	if !strings.Contains(gitTest(t, repo, "show", "HEAD:a.go"), "return 21") ||
		!strings.Contains(gitTest(t, repo, "show", "HEAD:b.go"), "return 22") {
		t.Fatal("merged main missing changes from A or B")
	}
}

func TestWorkerSubmissionBlocksUnownedAndAllowsPassLedger(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	repo := repoFixture(t, true)
	task := isolated(t, m, ctx, repo, "alpha")
	run := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "extra.txt", "unowned content")

	report, submission, err := m.SubmitWorker(ctx, task.ID, run.req.WorkerToken)
	if err != nil || submission != nil || report.Passed || len(report.Findings) != 1 || report.Findings[0].Kind != "unowned_file" {
		t.Fatalf("expected unowned_file block: report=%+v sub=%+v err=%v", report, submission, err)
	}

	// Responsibility choice: explain why extra.txt is unowned in .cc-topology/probe.json passes!
	put(t, task.WorktreePath, topology.DirProbeJSONFile, `{"checks":[{"name":"smoke","status":"passed","note":"verified"}],"passes":{"extra.txt":{"kind":"unowned_file","note":"Temporary migration note"}}}`)
	report, submission, err = m.SubmitWorker(ctx, task.ID, run.req.WorkerToken)
	if err != nil || submission == nil || !submission.Submitted || !report.Passed ||
		len(submission.PassedFindings) != 1 || submission.PassedFindings[0].PassNote != "Temporary migration note" ||
		len(submission.Checks) != 1 {
		t.Fatalf("expected pass ledger to unblock submit: report=%+v sub=%+v err=%v", report, submission, err)
	}
	doneRound(t, m, ctx, task, run)
	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{Cleanup: true})
	if err != nil || merged.Status != "merged" || merged.Gate == nil || len(merged.Gate.PassedFindings) != 1 {
		t.Fatalf("expected pass ledger to unblock merge: %+v, %v", merged, err)
	}
}

func TestWorkerHistoryAndRoundCredentials(t *testing.T) {
	t.Parallel()
	history := filepath.Join(t.TempDir(), "history.jsonl")
	m, executor, ctx := fixture(t, history)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m.ConfigureWorker("http://127.0.0.1:8000", bin)
	repo := repoFixture(t, true)
	task, err := m.Start(ctx, StartRequest{Workdir: repo, Prompt: "Bound text", Isolate: true, Nodes: []string{"alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(task.WorktreePath); err == nil {
			gitTest(t, repo, "worktree", "remove", "--force", task.WorktreePath)
		}
	})
	first := nextRun(t, ctx, executor)
	checkProtocol := func(prompt string) {
		t.Helper()
		if strings.Contains(prompt, bin) || !strings.Contains(prompt, `"$CC_GATEWAY_BIN" worker`) ||
			!strings.Contains(prompt, `& $env:CC_GATEWAY_BIN worker`) || !strings.Contains(prompt, "worker submit") ||
			!strings.Contains(prompt, "probe.json") {
			t.Fatalf("worker prompt: %s", prompt)
		}
	}
	checkProtocol(first.req.SystemPrompt)
	put(t, task.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 2 }\n")
	if _, submitted, err := m.SubmitWorker(ctx, task.ID, first.req.WorkerToken); err != nil || submitted == nil || !submitted.Submitted {
		t.Fatalf("first receipt: %+v, %v", submitted, err)
	}
	doneRound(t, m, ctx, task, first)
	m.Close()

	reopened, executor, ctx := fixture(t, history)
	restored, err := reopened.Wait(ctx, []string{task.ID}, 0)
	if err != nil || !restored.Submitted || restored.Submission == nil {
		t.Fatalf("restored submission: %+v, %v", restored, err)
	}
	reopened.ConfigureWorker("http://127.0.0.1:8000", bin)
	if _, err := reopened.Continue(task.ID, "continue after restart", nil); err != nil {
		t.Fatal(err)
	}
	second := nextRun(t, ctx, executor)
	checkProtocol(second.req.SystemPrompt)
	token := second.req.WorkerToken
	if _, _, err := reopened.SubmitWorker(ctx, task.ID, first.req.WorkerToken); !errors.Is(err, ErrWorkerAccess) {
		t.Fatalf("old token: %v", err)
	}
	if _, submission, err := reopened.SubmitWorker(ctx, task.ID, token); err != nil || submission == nil || !submission.Submitted {
		t.Fatalf("submission: %+v, %v", submission, err)
	}
	put(t, task.WorktreePath, "a_test.go", "package example\n")
	doneRound(t, reopened, ctx, task, second)
	wait, err := reopened.Wait(ctx, []string{task.ID}, 0)
	if err != nil || wait.Submitted || wait.Submission != nil || wait.PRStatus == "submitted" {
		t.Fatalf("stale submission still visible: %+v, %v", wait, err)
	}
	if err := reopened.Cleanup(ctx, task.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyReviewFieldsDoNotRestoreAnUnverifiedSubmission(t *testing.T) {
	history := filepath.Join(t.TempDir(), "legacy.jsonl")
	record := `{"task_id":"legacy","event":{"sequence":1},"task":{"task_id":"legacy","status":"idle","submitted":true,"pr_status":"submitted"},"workspace":{"worker_hook":true},"warning_dispositions":{"x":{"reason":"old"}},"worker_explanations":{"x":"old"},"worker_submission":{"submitted":true,"verify_status":"approval_required","worker_reasons":[]},"worker_receipt":{"verify_status":"skipped"}}`
	if err := os.WriteFile(history, []byte(record+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m, _, ctx := fixture(t, history)
	view, err := m.Wait(ctx, []string{"legacy"}, 0)
	if err != nil || view.Submitted || view.Submission != nil || view.PRStatus != "unmerged" {
		t.Fatalf("legacy replay: %+v, %v", view, err)
	}
}

func TestNonIsolatedSubmissionBecomesStaleAfterEdit(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	dir := t.TempDir()
	snapshot := startTask(t, m, dir)
	run := nextRun(t, ctx, executor)
	put(t, dir, "main.go", "package fixture\n")
	put(t, dir, topology.DirJSONFile, `{"nodes":[{"id":"main","name":"Main","summary":"Fixture","code_anchors":[{"path":"main.go"}]}]}`)
	if _, submitted, err := m.SubmitWorker(ctx, snapshot.ID, run.req.WorkerToken); err != nil || submitted == nil || !submitted.Submitted {
		t.Fatalf("expected plain directory submission: %+v, %v", submitted, err)
	}
	put(t, dir, "main.go", "package fixture\n\nfunc Changed() {}\n")
	doneRound(t, m, ctx, snapshot, run)
	result, err := m.Wait(ctx, []string{snapshot.ID}, 0)
	if err != nil || result.Submitted || result.Submission != nil || result.PRStatus == "submitted" {
		t.Fatalf("stale non-isolated submission still visible: %+v, %v", result, err)
	}
}

func TestRoundFilesReadCountsUniqueReadTargets(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	task := startTask(t, m, t.TempDir())
	run := nextRun(t, ctx, executor)
	emitEvents(t, ctx, run,
		runner.Event{Kind: runner.ToolStart, ToolID: "1", ReadPath: "a.go"},
		runner.Event{Kind: runner.ToolUpdate, ToolID: "1", ReadPath: "./a.go"},
		runner.Event{Kind: runner.ToolStart, ToolID: "2", ReadPath: "b.go"},
		runner.Event{Kind: runner.ToolStart, ToolID: "3", ReadPath: "a.go"})
	doneRound(t, m, ctx, task, run)
	view, err := m.Inspect(task.ID, 0)
	if err != nil || view.Task.FilesRead != 2 {
		t.Fatalf("first round: %+v, %v", view.Task, err)
	}
	continued, err := m.Continue(task.ID, "next round", nil)
	if err != nil || continued.FilesRead != 0 {
		t.Fatalf("next round: %+v, %v", continued, err)
	}
	doneRound(t, m, ctx, task, nextRun(t, ctx, executor))
}

func TestScanDirectoryIgnoresGeneratedDirectories(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "src/a.go", "package example\n")
	before, err := scanDirectory(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{".git", "node_modules", "target", "dist", "build", ".venv", "__pycache__", ".cache"} {
		put(t, dir, "src/"+folder+"/generated.txt", "ignored")
	}
	after, err := scanDirectory(t.Context(), dir)
	if err != nil || before.hash != after.hash || len(after.files) != 1 || after.files[0] != "src/a.go" {
		t.Fatalf("generated directories changed the snapshot: %+v, %v", after, err)
	}
}

func TestWorkerTopologySeesSiblingOccupancy(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	repo1 := repoFixture(t, true)
	repo2 := repoFixture(t, true)

	a := isolated(t, m, ctx, repo1, "alpha")
	ra := nextRun(t, ctx, executor)
	b := isolated(t, m, ctx, repo1, "beta")
	rb := nextRun(t, ctx, executor)
	c := isolated(t, m, ctx, repo2, "beta")
	rc := nextRun(t, ctx, executor)

	view, err := m.QueryWorkerTopology(ctx, a.ID, ra.req.WorkerToken, topology.QueryOptions{Mode: "shallow"})
	if err != nil {
		t.Fatal(err)
	}
	occupied := make(map[string]bool, len(view.Nodes))
	for _, n := range view.Nodes {
		occupied[n.ID] = n.Occupied
	}
	if !occupied["alpha"] || !occupied["beta"] {
		t.Fatalf("worker A did not see sibling occupancy: %+v", occupied)
	}

	byTask, err := m.QueryTopology(ctx, topology.QueryOptions{TaskID: a.ID, Mode: "shallow"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range byTask.Nodes {
		if !n.Occupied {
			t.Fatalf("task_id query missed occupied node %q: %+v", n.ID, byTask.Nodes)
		}
	}

	doneRound(t, m, ctx, b, rb)
	afterB, err := m.QueryWorkerTopology(ctx, a.ID, ra.req.WorkerToken, topology.QueryOptions{Mode: "shallow"})
	if err != nil {
		t.Fatal(err)
	}
	occupied = make(map[string]bool, len(afterB.Nodes))
	for _, n := range afterB.Nodes {
		occupied[n.ID] = n.Occupied
	}
	if !occupied["alpha"] || occupied["beta"] {
		t.Fatalf("occupancy leaked across repos or did not clear after B finished: %+v", occupied)
	}

	doneRound(t, m, ctx, a, ra)
	doneRound(t, m, ctx, c, rc)
}
