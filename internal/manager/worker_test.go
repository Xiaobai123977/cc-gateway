package manager

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/gate"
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
	const otherDoc = `{"parent":"beta","nodes":[{"id":"beta-code","name":"Beta code","summary":"Beta implementation","meta":{"entry":true},"code_anchors":[{"path":"b.go"}]}]}`
	put(t, repo, other, otherDoc)
	gitTest(t, repo, "add", "-A")
	gitTest(t, repo, "commit", "-m", "sharded topology")
	task, err := m.Start(ctx, StartRequest{Workdir: repo, Prompt: "Scope fixture", NodeID: "alpha"})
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

func TestWorkerSubmissionBlocksNewDebt(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	repo := repoFixture(t, true)
	task := isolated(t, m, ctx, repo, "alpha")
	run := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "extra.txt", "unowned content")
	put(t, task.WorktreePath, "a.go", "package example\nfunc Renamed() int { return 1 }\n")
	put(t, task.WorktreePath, "dead/file.go", "package dead\nfunc Unused() {}\n")
	report, submission, err := m.SubmitWorker(ctx, task.ID, run.req.WorkerToken)
	if err != nil || submission != nil || report.Passed {
		t.Fatalf("submission: %+v %v %v", report, submission, err)
	}
	for _, want := range []struct{ path, kind string }{
		{"extra.txt", "unowned_file"}, {"a.go", "missing_anchor_symbol"}, {"dead/file.go", "unowned_file"},
	} {
		found := false
		for _, finding := range report.BlockingDebt {
			found = found || finding.Path == want.path && finding.Kind == want.kind
		}
		if !found {
			t.Errorf("missing %s for %s: %+v", want.kind, want.path, report.BlockingDebt)
		}
	}
	if len(report.BlockingDebt) != 3 || !slices.ContainsFunc(report.Warnings, func(w gate.Warning) bool {
		return w.Code == "unreachable_file" && w.Target == "dead/file.go"
	}) {
		t.Fatalf("unowned dead file: %+v", report)
	}
	for _, name := range []string{"extra.txt", "dead/file.go"} {
		if err := os.Remove(filepath.Join(task.WorktreePath, name)); err != nil {
			t.Fatal(err)
		}
	}
	put(t, task.WorktreePath, "a.go", "package example\nfunc Alpha() int { return 8 }\n")
	report, submission, err = m.SubmitWorker(ctx, task.ID, run.req.WorkerToken)
	if err != nil || submission == nil || !submission.Submitted {
		t.Fatalf("fixed submission: %+v %v %v", report, submission, err)
	}
	doneRound(t, m, ctx, task, run)
	put(t, task.WorktreePath, "a.go", "package example\nfunc Renamed() int { return 1 }\n")
	put(t, task.WorktreePath, "dead/file.go", "package dead\nfunc Unused() {}\n")
	base := gitTest(t, repo, "rev-parse", "HEAD")
	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{})
	if err != nil || merged.Commit != "" || merged.Gate == nil || !slices.EqualFunc(
		merged.Gate.BlockingDebt, []gate.DebtEntry{{Path: "a.go", Kind: "missing_anchor_symbol"}, {Path: "dead/file.go", Kind: "unowned_file"}},
		func(got, want gate.DebtEntry) bool { return got.Path == want.Path && got.Kind == want.Kind },
	) || gitTest(t, repo, "rev-parse", "HEAD") != base {
		t.Fatalf("merge after renewed blocking debt: %+v, %v", merged, err)
	}
}

func TestWorkerSubmissionAndMergeAllowAdvisoryDebt(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	repo := repoFixture(t, true)
	task := isolated(t, m, ctx, repo, "alpha")
	run := nextRun(t, ctx, executor)
	put(t, task.WorktreePath, "owned.go", "package example\nfunc OwnedUnused() {}\n")
	put(t, task.WorktreePath, "Panel.vue", "<script setup>\nfunction render() {}\n</script>\n")
	put(t, task.WorktreePath, "ui.js", "export const {render} = {render() {}};\n")
	tree, err := topology.Load(task.WorktreePath)
	if err != nil {
		t.Fatal(err)
	}
	tree.Nodes[0].Children = []topology.Node{{
		ID: "alpha-files", Name: "Additional files", Kind: "file",
		Anchors: []topology.Anchor{
			{Path: "owned.go", Symbols: []string{"OwnedUnused"}},
			{Path: "Panel.vue", Symbols: []string{"render"}},
			{Path: "ui.js", Symbols: []string{"render"}},
		},
	}}
	writeStage3Topology(t, task.WorktreePath, tree)
	report, submission, err := m.SubmitWorker(ctx, task.ID, run.req.WorkerToken)
	if err != nil || submission == nil || !submission.Submitted {
		t.Fatalf("submit: %+v, %+v, %v", report, submission, err)
	}
	checkWarnings := func(report gate.Report) {
		t.Helper()
		if !report.Passed || len(report.BlockingDebt) != 0 ||
			!slices.ContainsFunc(report.Warnings, func(w gate.Warning) bool {
				return w.Code == "unreachable_file" && w.Target == "owned.go"
			}) ||
			!slices.ContainsFunc(report.Warnings, func(w gate.Warning) bool {
				return w.Code == "missing_anchor_symbol" && w.Target == "ui.js"
			}) ||
			slices.ContainsFunc(report.Warnings, func(w gate.Warning) bool { return w.Target == "Panel.vue" }) {
			t.Fatalf("advisory diagnostics: %+v", report)
		}
	}
	checkWarnings(report)
	doneRound(t, m, ctx, task, run)
	merged, err := m.Merge(ctx, task.ID, "", MergeOptions{Cleanup: true})
	if err != nil || merged.Commit == "" || merged.Gate == nil {
		t.Fatalf("merge: %+v, %v", merged, err)
	}
	checkWarnings(*merged.Gate)
	result, err := m.QueryTopology(ctx, topology.QueryOptions{Workdir: repo, Mode: "coverage", Quadrant: "dead_owned"})
	if err != nil || result.Coverage == nil ||
		!slices.ContainsFunc(result.Coverage.Files, func(f gate.FileReachability) bool { return f.Path == "owned.go" }) ||
		!slices.ContainsFunc(result.Coverage.Gaps, func(d gate.DebtEntry) bool {
			return d.Path == "owned.go" && d.Kind == "unreachable_file"
		}) {
		t.Fatalf("dead_owned coverage: %+v, %v", result.Coverage, err)
	}
}

func TestTopologyOnlySubmissionAndMergeSkipVerification(t *testing.T) {
	for _, mode := range []string{"unchanged base", "advanced base"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			m, executor, ctx := fixture(t, "")
			m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
			repo := repoFixture(t, true)
			count := filepath.Join(t.TempDir(), "count")
			setStage3Plan(t, repo, "count", count)
			task := isolated(t, m, ctx, repo, "alpha")
			run := nextRun(t, ctx, executor)
			syncTopology(t, task.WorktreePath, "Returns the fixture value")
			if mode == "advanced base" {
				// Both branches make the same code change, so it disappears from the final diff.
				const code = "package example\nfunc Alpha() int { return 2 }\n"
				put(t, task.WorktreePath, "a.go", code)
				put(t, repo, "a.go", code)
				gitTest(t, repo, "commit", "-am", "advance base with equivalent code")
			}
			base := gitTest(t, repo, "rev-parse", "HEAD")
			report, submission, err := m.SubmitWorker(ctx, task.ID, run.req.WorkerToken)
			if err != nil || submission == nil || !submission.Submitted || report.VerifyStatus != "skipped" {
				t.Fatalf("topology-only submission: %+v, %+v, %v", report, submission, err)
			}
			doneRound(t, m, ctx, task, run)
			merged, err := m.Merge(ctx, task.ID, "", MergeOptions{Cleanup: true})
			if err != nil || merged.Status != "merged" || merged.Gate == nil || merged.Gate.VerifyStatus != "skipped" ||
				gitTest(t, repo, "diff", "--name-only", base, "HEAD") != topology.DirJSONFile {
				t.Fatalf("topology-only merge: %+v, %v", merged, err)
			}
			if _, err := os.Stat(count); !os.IsNotExist(err) {
				t.Fatalf("declared check ran on topology-only change: %v", err)
			}
		})
	}
}

func TestWorkerSubmissionValidatesAdvancedBase(t *testing.T) {
	for _, mode := range []string{"conflict", "combined", "anchor"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			m, executor, ctx := fixture(t, "")
			m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
			repo := repoFixture(t, true)
			if mode == "combined" {
				setStage3Plan(t, repo, "combined", "-")
			} else if mode == "anchor" {
				put(t, repo, "b.go", "package example\nfunc Beta() int { return 1 }\nfunc Extra() {}\n")
				gitTest(t, repo, "commit", "-am", "add unanchored declaration")
			}
			a := isolated(t, m, ctx, repo, "alpha")
			ra := nextRun(t, ctx, executor)
			b := isolated(t, m, ctx, repo, "beta")
			rb := nextRun(t, ctx, executor)
			switch mode {
			case "conflict", "combined":
				put(t, a.WorktreePath, "a.go", "package example\nfunc Alpha() int { return 21 }\n")
				if mode == "conflict" {
					put(t, b.WorktreePath, "a.go", "package example\nfunc Alpha() int { return 22 }\n")
				} else {
					put(t, b.WorktreePath, "b.go", "package example\nfunc Beta() int { return 22 }\n")
				}
			case "anchor":
				tree, err := topology.Load(a.WorktreePath)
				if err != nil {
					t.Fatal(err)
				}
				tree.Nodes[1].Anchors[0].Symbols = append(tree.Nodes[1].Anchors[0].Symbols, "Extra")
				writeStage3Topology(t, a.WorktreePath, tree)
				put(t, b.WorktreePath, "b.go", "package example\nfunc Beta() int { return 22 }\n")
			}
			if report, submission, err := m.SubmitWorker(ctx, b.ID, rb.req.WorkerToken); err != nil || submission == nil || !submission.Submitted {
				t.Fatalf("pre-advance submit: %+v %v %v", report, submission, err)
			}
			doneRound(t, m, ctx, a, ra)
			if out, err := m.Merge(ctx, a.ID, "", MergeOptions{}); err != nil || out.Status != "merged" {
				t.Fatalf("advance base: %+v %v", out, err)
			}
			base := gitTest(t, repo, "rev-parse", "HEAD")
			report, submission, err := m.SubmitWorker(ctx, b.ID, rb.req.WorkerToken)
			if err != nil || submission != nil || report.Passed {
				t.Fatalf("advanced submit: %+v %v %v", report, submission, err)
			}
			check := func(report gate.Report) bool {
				if mode == "conflict" {
					return len(report.HardErrors) > 0 && strings.Contains(strings.Join(report.HardErrors, " "), "Git merge conflict")
				}
				if mode == "anchor" {
					return len(report.BlockingDebt) == 1 && report.BlockingDebt[0].Kind == "missing_anchor_symbol" &&
						strings.Contains(report.BlockingDebt[0].Message, "Extra")
				}
				return report.VerifyStatus == "failed" && len(report.VerifySteps) == 1 &&
					strings.Contains(report.VerifySteps[0].FailureDigest, "conflicting values in combined tree")
			}
			if !check(report) || !strings.Contains(strings.Join(report.HardErrors, " "), "Integrate the latest base") {
				t.Fatalf("missing worker diagnostic: %+v", report)
			}
			doneRound(t, m, ctx, b, rb)
			out, err := m.Merge(ctx, b.ID, "", MergeOptions{})
			if err != nil || out.Gate == nil || !check(*out.Gate) || out.Commit != "" || gitTest(t, repo, "rev-parse", "HEAD") != base {
				t.Fatalf("merge of rejected combined tree: %+v %v", out, err)
			}
			if mode == "combined" {
				if _, err := m.Continue(b.ID, "Integrate the base and resolve the failing check", nil); err != nil {
					t.Fatal(err)
				}
				resumed := nextRun(t, ctx, executor)
				gitTest(t, b.WorktreePath, "rebase", "main")
				put(t, b.WorktreePath, "b.go", "package example\nfunc Beta() int { return 23 }\n")
				report, submission, err := m.SubmitWorker(ctx, b.ID, resumed.req.WorkerToken)
				if err != nil || submission == nil || !submission.Submitted || report.VerifyStatus != "passed" {
					t.Fatalf("submission after rebase: %+v %v %v", report, submission, err)
				}
				doneRound(t, m, ctx, b, resumed)
			}
		})
	}
}

func writeStage3Topology(t *testing.T, dir string, tree *topology.Topology) {
	t.Helper()
	data, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, topology.DirJSONFile, string(data)+"\n")
}

func setStage3Plan(t *testing.T, repo, mode, path string) {
	t.Helper()
	tree, err := topology.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tree.Verify = &topology.VerifySpec{Steps: []topology.VerifyStep{
		{Name: mode, Argv: []string{exe, "-test.run=^TestGateCommand$", "--", mode, path}},
	}}
	writeStage3Topology(t, repo, tree)
	gitTest(t, repo, "commit", "-am", "declare verification")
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
	task, err := m.Start(ctx, StartRequest{Workdir: repo, Prompt: "Bound text", NodeID: "alpha"})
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
			!strings.Contains(prompt, `& $env:CC_GATEWAY_BIN worker`) || !strings.Contains(prompt, "worker submit") {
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
	put(t, dir, topology.DirJSONFile, `{"nodes":[{"id":"main","name":"Main","summary":"Fixture","meta":{"entry":true},"code_anchors":[{"path":"main.go"}]}]}`)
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

	// Worker A in repo1 must see BOTH its own node (alpha) and sibling B's node (beta) as occupied.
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

	// Main-agent query by TaskID should also see sibling occupancy.
	byTask, err := m.QueryTopology(ctx, topology.QueryOptions{TaskID: a.ID, Mode: "shallow"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range byTask.Nodes {
		if !n.Occupied {
			t.Fatalf("task_id query missed occupied node %q: %+v", n.ID, byTask.Nodes)
		}
	}

	// Once B finishes in repo1, A should see beta become unoccupied even though C occupies beta in repo2.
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
