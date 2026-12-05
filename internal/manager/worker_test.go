package manager

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
)

func TestDirectoryShardWorkerScope(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	repo := repoFixture(t, false)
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
	for name, want := range map[string]string{own: "", other: other} {
		if got, err := m.CheckWorkerPath(task.ID, run.req.WorkerToken, run.req.Workdir, name); err != nil || got != want {
			t.Fatalf("scope %s: %q %v", name, got, err)
		}
	}
	put(t, task.WorktreePath, other, otherDoc+"\n")
	report, _, err := m.SubmitWorker(ctx, task.ID, run.req.WorkerToken, nil)
	if err != nil || !report.TopologyChanged || !slices.Contains(report.OutOfBounds, other) || report.SignatureDrift {
		t.Fatalf("shard review: %+v %v", report, err)
	}
	doneRound(t, m, ctx, task, run)
	if err := m.Cleanup(ctx, task.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerHistoryRestoresScopeAndRejectsStaleSubmission(t *testing.T) {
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
			!strings.Contains(prompt, `& $env:CC_GATEWAY_BIN worker`) || !strings.Contains(prompt, "installation, source, or data directories") ||
			!strings.Contains(prompt, "worker topology --mode deps") || !strings.Contains(prompt, ".cc-topology/dependencies.json") {
			t.Fatalf("worker prompt: %s", prompt)
		}
	}
	checkProtocol(first.req.SystemPrompt)
	const reason = "The fixture tracks a cross-scope update."
	if err := m.ExplainWorker(task.ID, first.req.WorkerToken, "b.go", "", reason); err != nil {
		t.Fatal(err)
	}
	doneRound(t, m, ctx, task, first)
	m.Close()

	reopened, executor, ctx := fixture(t, history)
	reopened.ConfigureWorker("http://127.0.0.1:8000", bin)
	if _, err := reopened.Continue(task.ID, "continue after restart", nil); err != nil {
		t.Fatal(err)
	}
	second := nextRun(t, ctx, executor)
	checkProtocol(second.req.SystemPrompt)
	check := func(token, file, want string) {
		t.Helper()
		if got, err := reopened.CheckWorkerPath(task.ID, token, second.req.Workdir, file); err != nil || got != want {
			t.Fatalf("check %s: %q, %v", file, got, err)
		}
	}
	token := second.req.WorkerToken
	check(token, "b.go", "")
	check(token, "a_test.go", "")
	check(token, "unrelated.md", "unrelated.md")
	if _, err := reopened.CheckWorkerPath(task.ID, first.req.WorkerToken, second.req.Workdir, "a.go"); !errors.Is(err, ErrWorkerAccess) {
		t.Fatalf("old token: %v", err)
	}
	if _, submission, err := reopened.SubmitWorker(ctx, task.ID, token, nil); err != nil || submission == nil || !submission.Submitted {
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

func TestNonIsolatedSubmissionBecomesStaleAfterEdit(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	dir := t.TempDir()
	snapshot := startTask(t, m, dir)
	run := nextRun(t, ctx, executor)
	put(t, dir, "main.go", "package fixture\n")
	put(t, dir, topology.JSONFile, `{"nodes":[{"id":"main","name":"Main","summary":"Fixture","code_anchors":[{"path":"main.go"}]}]}`)
	if _, submitted, err := m.SubmitWorker(ctx, snapshot.ID, run.req.WorkerToken, nil); err != nil || submitted == nil || !submitted.Submitted {
		t.Fatalf("expected plain directory submission: %+v, %v", submitted, err)
	}
	put(t, dir, "main.go", "package fixture\n\nfunc Changed() {}\n")
	doneRound(t, m, ctx, snapshot, run)
	result, err := m.Wait(ctx, []string{snapshot.ID}, 0)
	if err != nil || result.Submitted || result.Submission != nil || result.PRStatus == "submitted" {
		t.Fatalf("stale non-isolated submission still visible: %+v, %v", result, err)
	}
}

func TestNonIsolatedSettingsCleanupDoesNotFailRound(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name  string
		block bool
	}{{name: "already removed"}, {name: "removal fails", block: true}} {
		t.Run(scenario.name, func(t *testing.T) {
			m, executor, ctx := fixture(t, "")
			m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
			snapshot := startTask(t, m, t.TempDir())
			run := nextRun(t, ctx, executor)
			settings := run.req.SettingsPath
			if err := os.Remove(settings); err != nil {
				t.Fatalf("remove temporary settings %q: %v", settings, err)
			}
			if scenario.block {
				if err := os.Mkdir(settings, 0700); err != nil {
					t.Fatal(err)
				}
				const blocker = "keep"
				t.Cleanup(func() {
					_ = os.Remove(filepath.Join(settings, blocker))
					_ = os.Remove(settings)
				})
				put(t, settings, blocker, "prevent removing a nonempty directory")
			}
			doneRound(t, m, ctx, snapshot, run)
		})
	}
}
