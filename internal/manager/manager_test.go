package manager

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type mockRun struct {
	req       runner.Request
	events    chan runner.Event
	exit      chan error
	cancelled chan struct{}
}

type mockRunner chan *mockRun

func TestInspectReturnsDetachedSnapshots(t *testing.T) {
	m, _, _ := fixture(t, "")
	duration := int64(12)
	m.tasks["fixture"] = &task{
		Snapshot: Snapshot{ID: "fixture", NodeIDs: []string{"module"}},
		contract: &topology.Contract{Node: topology.Node{Meta: map[string]any{
			"tags": []any{map[string]any{"owner": "original"}},
		}, Anchors: []topology.Anchor{{Path: "a.go", Symbols: []string{"Alpha"}}}}},
		report:       &gate.Report{WarningSummary: gate.WarningSummary{HardErrors: []string{"original"}}},
		verification: &gate.Report{VerifySteps: []gate.StepResult{{Name: "test", DurationMS: &duration}}},
		conflict:     &worktree.MergeResult{ConflictingFiles: []string{"a.go"}},
	}
	first, err := m.Inspect("fixture", 0)
	if err != nil {
		t.Fatal(err)
	}
	first.Task.NodeIDs[0] = "changed"
	first.Gate.HardErrors[0] = "changed"
	*first.Verification.VerifySteps[0].DurationMS = 20
	first.Conflict.ConflictingFiles[0] = "changed"
	next, err := m.Inspect("fixture", 0)
	if err != nil || next.Task.NodeIDs[0] != "module" ||
		next.Contract != first.Contract || next.Gate.HardErrors[0] != "original" ||
		*next.Verification.VerifySteps[0].DurationMS != 12 || next.Conflict.ConflictingFiles[0] != "a.go" {
		t.Fatalf("inspection exposed live state: %+v, %v", next, err)
	}
}

func (mock mockRunner) Run(ctx context.Context, req runner.Request, emit func(runner.Event)) error {
	r := &mockRun{req: req, events: make(chan runner.Event), exit: make(chan error, 1), cancelled: make(chan struct{})}
	select {
	case mock <- r:
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		select {
		case event := <-r.events:
			emit(event)
		case err := <-r.exit:
			return err
		case <-ctx.Done():
			emit(runner.Event{Kind: runner.Session, SessionID: "session-on-stop"})
			emit(runner.Event{Kind: runner.Result, Summary: "[ede_diagnostic] result_type=user last_content_type=n/a stop_reason=tool_use",
				Stats: runner.Stats{Turns: 3}})
			close(r.cancelled)
			return ctx.Err()
		}
	}
}

func fixture(t *testing.T, history string) (*Manager, mockRunner, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	executor := make(mockRunner, 4)
	m, err := New(executor, history, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m, executor, ctx
}

func nextRun(t *testing.T, ctx context.Context, executor mockRunner) *mockRun {
	t.Helper()
	select {
	case r := <-executor:
		return r
	case <-ctx.Done():
		t.Fatal("runner did not start")
		return nil
	}
}

func emitEvents(t *testing.T, ctx context.Context, r *mockRun, events ...runner.Event) {
	t.Helper()
	for _, event := range events {
		select {
		case r.events <- event:
		case <-ctx.Done():
			t.Fatal("runner did not receive event")
		}
	}
}

func startTask(t *testing.T, m *Manager, dir string) Snapshot {
	t.Helper()
	task, err := m.Start(context.Background(), StartRequest{Workdir: dir, Prompt: "Do work"})
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != Queued || task.ID == "" {
		t.Fatalf("bad start: %+v", task)
	}
	return task
}

func TestRejectInteractivePermissionMode(t *testing.T) {
	m, _, ctx := fixture(t, "")
	task, err := m.Start(ctx, StartRequest{Workdir: t.TempDir(), Prompt: "Do work", PermissionMode: "default"})
	const want = `headless workers cannot use interactive permission_mode "default"; omit permission_mode to use "bypassPermissions"`
	if err == nil || err.Error() != want || task.ID != "" || len(m.List()) != 0 {
		t.Fatalf("start with interactive mode: %+v, %v", task, err)
	}
}

func TestResumeLegacyInteractivePermissionMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.jsonl")
	task := Snapshot{ID: "legacy", Workdir: dir, Status: Idle, SessionID: "saved"}
	record := historyRecord{ID: task.ID, Task: &task, PermissionMode: "default"}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	m, executor, ctx := fixture(t, path)
	if _, err := m.Continue(task.ID, "Resume", nil); err != nil {
		t.Fatal(err)
	}
	if got := nextRun(t, ctx, executor).req.PermissionMode; got != "auto" {
		t.Fatalf("legacy task resumed with permission mode %q", got)
	}
}

func TestLifecycleAndWorkdirWarning(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := t.TempDir()
	first := startTask(t, m, dir)
	a := nextRun(t, ctx, executor)
	if first.Concurrent || a.req.Workdir != first.Workdir || a.req.MaxTurns != 0 || a.req.PermissionMode != "bypassPermissions" {
		t.Fatalf("bad state: %+v, request %+v", first, a.req)
	}
	second := startTask(t, m, dir+string(os.PathSeparator)+".")
	b := nextRun(t, ctx, executor)
	listed := m.List()
	if !second.Concurrent || len(listed) != 2 || listed[0].CreatedAt.Before(listed[1].CreatedAt) ||
		listed[0].ID == listed[1].ID {
		t.Fatalf("concurrent start: %+v, list: %+v", second, listed)
	}
	emitEvents(t, ctx, a, runner.Event{Kind: runner.Session, SessionID: "saved"},
		runner.Event{Kind: runner.Result, Summary: "done", Stats: runner.Stats{Turns: 2}})
	a.exit <- nil
	b.exit <- errors.New("unexpected exit")
	done, err := m.Wait(ctx, []string{first.ID}, time.Second)
	if err != nil || done.Status != Idle || done.FinalResult != "done" || done.Turns != 2 || !done.Concurrent {
		t.Fatalf("success: %+v, %v", done, err)
	}
	failed, err := m.Wait(ctx, []string{second.ID}, time.Second)
	if err != nil || failed.Status != Failed || failed.Error != "unexpected exit" {
		t.Fatalf("failure: %+v, %v", failed, err)
	}
	if _, err := m.Continue(second.ID, "resume", nil); err == nil {
		t.Fatal("resumed task without session")
	}
	limit := 8
	resumed, err := m.Continue(first.ID, "follow-up", &limit)
	if err != nil || resumed.Status != Running || resumed.Round != 2 || resumed.Concurrent || resumed.FinalResult != "" {
		t.Fatalf("continue: %+v, %v", resumed, err)
	}
	c := nextRun(t, ctx, executor)
	if c.req.SessionID != "saved" || c.req.MaxTurns != 8 || c.req.Prompt != "follow-up" {
		t.Fatalf("resume: %+v", c.req)
	}
	if _, err := m.Continue(first.ID, "overlap", nil); err == nil {
		t.Fatal("resumed running task")
	}
	emitEvents(t, ctx, c, runner.Event{Kind: runner.Result})
	c.exit <- nil
	if wait, err := m.Wait(ctx, []string{first.ID}, time.Second); err != nil || wait.Status != Idle {
		t.Fatalf("finish limited round: %+v, %v", wait, err)
	}
	if _, err := m.Continue(first.ID, "unlimited follow-up", nil); err != nil {
		t.Fatal(err)
	}
	d := nextRun(t, ctx, executor)
	if d.req.SessionID != "saved" || d.req.MaxTurns != 0 || d.req.PermissionMode != "bypassPermissions" {
		t.Fatalf("unlimited follow-up: %+v", d.req)
	}
}

func TestWaitReturnsFirstCompletedTask(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	a := startTask(t, m, t.TempDir())
	ra := nextRun(t, ctx, executor)
	b := startTask(t, m, t.TempDir())
	rb := nextRun(t, ctx, executor)
	type response struct {
		result WaitResult
		err    error
	}
	wait := make(chan response, 1)
	go func() {
		out, err := m.Wait(ctx, []string{a.ID, b.ID}, time.Second)
		wait <- response{out, err}
	}()
	doneRound(t, m, ctx, b, rb)
	select {
	case out := <-wait:
		if out.err != nil || out.result.ID != b.ID || out.result.TimedOut || out.result.Status != Idle ||
			len(out.result.OtherTasks) != 1 || out.result.OtherTasks[0].ID != a.ID || out.result.OtherTasks[0].Status != Running {
			t.Fatalf("first completed task: %+v, %v", out.result, out.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	doneRound(t, m, ctx, a, ra)
	ready, err := m.Wait(ctx, []string{a.ID, b.ID}, 0)
	if err != nil || ready.ID != b.ID || ready.TimedOut {
		t.Fatalf("already completed: %+v, %v", ready, err)
	}
}

func TestWaitTimeoutAndWake(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	task := startTask(t, m, t.TempDir())
	r := nextRun(t, ctx, executor)
	for i := 1; i <= 4; i++ {
		label := fmt.Sprintf("Tool %d", i)
		emitEvents(t, ctx, r, runner.Event{Kind: runner.ToolStart, ToolID: label, Tool: label},
			runner.Event{Kind: runner.ToolUpdate, ToolID: label, Tool: label + " args"})
	}
	emitEvents(t, ctx, r, runner.Event{Kind: runner.ToolEnd, ToolID: "Tool 4"})
	progress, err := m.Wait(ctx, []string{task.ID}, 30*time.Millisecond)
	if err != nil || !progress.TimedOut || progress.Status != Running || progress.Phase != "tool_use" ||
		progress.CurrentTool != "Tool 3 args" || len(progress.RecentActions) != 3 || progress.RecentActions[0] != "Tool 2 args" {
		t.Fatalf("progress: %+v, %v", progress, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, timeout := range []time.Duration{0, -time.Second} {
		peek, err := m.Wait(cancelled, []string{task.ID}, timeout)
		if err != nil || !peek.TimedOut || peek.ID != task.ID || peek.Status != Running {
			t.Fatalf("peek with timeout %v: %+v, %v", timeout, peek, err)
		}
	}
	if _, err := m.Wait(cancelled, []string{task.ID}, time.Minute); err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
	go func() {
		r.events <- runner.Event{Kind: runner.Result, Summary: "done"}
		r.exit <- nil
	}()
	done, err := m.Wait(ctx, []string{task.ID}, time.Minute)
	if err != nil || done.TimedOut || done.Status != Idle || done.FinalResult != "done" {
		t.Fatalf("wakeup: %+v, %v", done, err)
	}
}

func TestInterruptAndRedirect(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	limit := 5
	task, err := m.Start(ctx, StartRequest{Workdir: t.TempDir(), Prompt: "Do work", PermissionMode: "plan", MaxTurns: &limit})
	if err != nil {
		t.Fatal(err)
	}
	a := nextRun(t, ctx, executor)
	m.mu.Lock()
	tk := m.tasks[task.ID]
	m.mu.Unlock()
	tk.mu.Lock()
	old := tk.current
	tk.mu.Unlock()
	out, err := m.Interrupt(ctx, task.ID, "new scope")
	if err != nil || out.ID != task.ID || out.Workdir != task.Workdir || out.Round != task.Round+1 ||
		out.Status != Running || out.SessionID != "session-on-stop" || !out.FinishedAt.IsZero() {
		t.Fatalf("redirect: %+v, %v", out, err)
	}
	select {
	case <-a.cancelled:
	default:
		t.Fatal("first process was not interrupted")
	}
	<-old.done
	if old.final.Status != Aborted || old.final.FinalResult != "" || old.final.Turns != 3 {
		t.Fatalf("old round: %+v", old.final)
	}
	b := nextRun(t, ctx, executor)
	if b.req.Prompt != "new scope" || b.req.SessionID != "session-on-stop" || b.req.MaxTurns != 0 || b.req.PermissionMode != "plan" {
		t.Fatalf("redirect process: %+v", b.req)
	}
	out, err = m.Interrupt(ctx, task.ID, "")
	if err != nil || out.Status != Aborted || out.Round != task.Round+1 {
		t.Fatalf("interrupt: %+v, %v", out, err)
	}
	if _, err := m.Interrupt(ctx, task.ID, "again"); err == nil {
		t.Fatal("interrupted terminal task")
	}
}

func TestHistoryAndRing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	m, executor, ctx := fixture(t, path)
	task := startTask(t, m, t.TempDir())
	r := nextRun(t, ctx, executor)
	emitEvents(t, ctx, r, runner.Event{Kind: runner.Session, SessionID: "saved"})
	for i := 0; i < EventLimit+5; i++ {
		emitEvents(t, ctx, r, runner.Event{Kind: runner.Text, Summary: fmt.Sprint(i)})
	}
	emitEvents(t, ctx, r, runner.Event{Kind: runner.Result, Summary: "terminal", Failed: true})
	r.exit <- nil
	wait, err := m.Wait(ctx, []string{task.ID}, time.Second)
	if err != nil || wait.Status != Failed || wait.Error != "terminal" {
		t.Fatalf("result: %+v, %v", wait, err)
	}
	m.Close()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("{partial")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	reopened, _, _ := fixture(t, path)
	view, err := reopened.Inspect(task.ID, EventLimit+1)
	if err != nil || len(view.Events) != EventLimit || view.Task.SessionID != "saved" ||
		view.Task.Status != Failed || view.Events[EventLimit-1].Sequence != view.Task.Revision || view.Events[0].Sequence <= 1 {
		t.Fatalf("restored: %+v, events %d, %v", view.Task, len(view.Events), err)
	}
}

func TestModelThoughtLevelAndContinueOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	m, executor, ctx := fixture(t, path)
	task, err := m.Start(ctx, StartRequest{
		Workdir:       t.TempDir(),
		Prompt:        "initial",
		Model:         " minimax/MiniMax-M4 ",
		ThoughtLevel:  " low ",
		Mode:          " default ",
		ConfigOptions: map[string]string{" contextWindow ": " 400000 "},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := nextRun(t, ctx, executor)
	if r.req.Model != "minimax/MiniMax-M4" || r.req.ThoughtLevel != "low" || r.req.Mode != "default" || r.req.ConfigOptions["contextWindow"] != "400000" {
		t.Fatalf("start request: %+v", r.req)
	}
	emitEvents(t, ctx, r,
		runner.Event{Kind: runner.Session, SessionID: "acp-sess", Model: "minimax/MiniMax-M4", ThoughtLevel: "low", Mode: "default"},
		runner.Event{Kind: runner.Result, Summary: "ok"},
	)
	r.exit <- nil
	wait, err := m.Wait(ctx, []string{task.ID}, time.Second)
	if err != nil || wait.Model != "minimax/MiniMax-M4" || wait.ThoughtLevel != "low" || wait.Mode != "default" {
		t.Fatalf("wait result: %+v, %v", wait, err)
	}
	if _, err := m.ContinueWithOptions(task.ID, ContinueRequest{
		Prompt:       "deep fix",
		ThoughtLevel: "max",
	}); err != nil {
		t.Fatal(err)
	}
	r2 := nextRun(t, ctx, executor)
	if r2.req.Model != "minimax/MiniMax-M4" || r2.req.ThoughtLevel != "max" || r2.req.ConfigOptions["contextWindow"] != "400000" {
		t.Fatalf("continued request: %+v", r2.req)
	}
	emitEvents(t, ctx, r2,
		runner.Event{Kind: runner.Session, SessionID: "acp-sess", Model: "minimax/MiniMax-M4", ThoughtLevel: "max", Mode: "default"},
		runner.Event{Kind: runner.Result, Summary: "done"},
	)
	r2.exit <- nil
	if _, err := m.Wait(ctx, []string{task.ID}, time.Second); err != nil {
		t.Fatal(err)
	}
	m.Close()

	reopened, executor2, ctx2 := fixture(t, path)
	if _, err := reopened.Continue(task.ID, "after restart", nil); err != nil {
		t.Fatal(err)
	}
	r3 := nextRun(t, ctx2, executor2)
	if r3.req.Model != "minimax/MiniMax-M4" || r3.req.ThoughtLevel != "max" || r3.req.ConfigOptions["contextWindow"] != "400000" {
		t.Fatalf("reopened request: %+v", r3.req)
	}
	emitEvents(t, ctx2, r3, runner.Event{Kind: runner.Result, Summary: "done"})
	r3.exit <- nil
	if _, err := reopened.Wait(ctx2, []string{task.ID}, time.Second); err != nil {
		t.Fatal(err)
	}
	// Switching model without specifying thought_level clears stale thoughtLevel.
	if _, err := reopened.ContinueWithOptions(task.ID, ContinueRequest{
		Prompt: "switch model",
		Model:  "minimax/MiniMax-M4-Fast",
	}); err != nil {
		t.Fatal(err)
	}
	r4 := nextRun(t, ctx2, executor2)
	if r4.req.Model != "minimax/MiniMax-M4-Fast" || r4.req.ThoughtLevel != "" {
		t.Fatalf("switching model did not clear stale thought_level: %+v", r4.req)
	}
	emitEvents(t, ctx2, r4, runner.Event{Kind: runner.Result, Summary: "done"})
	r4.exit <- nil
}

func TestHistoryDeduplicatesSystemPromptAndContract(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	m, executor, ctx := fixture(t, path)
	repo := repoFixture(t, true)
	bigPrompt := strings.Repeat("custom-system-guidance ", 512)
	task, err := m.Start(ctx, StartRequest{
		Workdir:      repo,
		Prompt:       "work",
		NodeID:       "alpha",
		SystemPrompt: bigPrompt,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = m.Cleanup(context.Background(), task.ID, true)
	})
	r := nextRun(t, ctx, executor)
	emitEvents(t, ctx, r,
		runner.Event{Kind: runner.Session, SessionID: "s1"},
		runner.Event{Kind: runner.ToolStart, ToolID: "t1", Tool: "Read"},
		runner.Event{Kind: runner.ToolEnd, ToolID: "t1"},
		runner.Event{Kind: runner.Result, Summary: "done"},
	)
	r.exit <- nil
	if _, err := m.Wait(ctx, []string{task.ID}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	// Run a second round to create more snapshot records.
	if _, err := m.Continue(task.ID, "round 2", nil); err != nil {
		t.Fatal(err)
	}
	r2 := nextRun(t, ctx, executor)
	emitEvents(t, ctx, r2,
		runner.Event{Kind: runner.Session, SessionID: "s1"},
		runner.Event{Kind: runner.Result, Summary: "done 2"},
	)
	r2.exit <- nil
	if _, err := m.Wait(ctx, []string{task.ID}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	m.Close()

	// Inspect raw JSONL lines: system_prompt and contract must appear only ONCE across all snapshots.
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	promptWrites, contractWrites, snapshotCount := 0, 0, 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 128<<10), 1<<20)
	for scanner.Scan() {
		var rec historyRecord
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Task != nil {
			snapshotCount++
		}
		if rec.SystemPrompt != "" {
			promptWrites++
		}
		if rec.Contract != nil {
			contractWrites++
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if snapshotCount < 5 || promptWrites != 1 || contractWrites != 1 {
		t.Fatalf("expected 1 system_prompt and 1 contract write across %d snapshots, got prompt=%d contract=%d",
			snapshotCount, promptWrites, contractWrites)
	}

	// Reopen and verify SystemPrompt and Contract were completely preserved on replay.
	reopened, executor2, ctx2 := fixture(t, path)
	view, err := reopened.Inspect(task.ID, 0)
	if err != nil || view.Contract == nil || view.Contract.Node.ID != "alpha" {
		t.Fatalf("replayed contract lost: %+v, %v", view.Contract, err)
	}
	if _, err := reopened.Continue(task.ID, "round 3", nil); err != nil {
		t.Fatal(err)
	}
	r3 := nextRun(t, ctx2, executor2)
	if !strings.Contains(r3.req.SystemPrompt, bigPrompt) || !strings.Contains(r3.req.SystemPrompt, `"path":"a.go"`) {
		t.Fatalf("replayed system prompt lost content (len=%d)", len(r3.req.SystemPrompt))
	}
	emitEvents(t, ctx2, r3, runner.Event{Kind: runner.Result, Summary: "done 3"})
	r3.exit <- nil
	if _, err := reopened.Wait(ctx2, []string{task.ID}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestWaitLimit256AndNoSpuriousDoneWake(t *testing.T) {
	if WaitTaskLimit != 256 {
		t.Fatalf("WaitTaskLimit = %d, want 256", WaitTaskLimit)
	}
	m, executor, ctx := fixture(t, "")
	task := startTask(t, m, t.TempDir())
	r := nextRun(t, ctx, executor)
	doneCh := m.doneChanges()
	// Tool events must NOT close doneChanged (only m.changed for Web SSE).
	for i := range 20 {
		id := fmt.Sprintf("tool-%d", i)
		emitEvents(t, ctx, r,
			runner.Event{Kind: runner.ToolStart, ToolID: id, Tool: "Read"},
			runner.Event{Kind: runner.ToolEnd, ToolID: id},
		)
	}
	select {
	case <-doneCh:
		t.Fatal("doneChanged was closed by non-terminal tool events")
	default:
	}
	emitEvents(t, ctx, r, runner.Event{Kind: runner.Result, Summary: "ok"})
	r.exit <- nil
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("doneChanged was not closed when round finished")
	}
	res, err := m.Wait(ctx, []string{task.ID}, time.Second)
	if err != nil || res.Status != Idle {
		t.Fatalf("wait after done: %+v, %v", res, err)
	}
}

type stressRunner struct{}

func (stressRunner) Run(ctx context.Context, req runner.Request, emit func(runner.Event)) error {
	emit(runner.Event{Kind: runner.Session, SessionID: "sess-" + req.Prompt})
	for i := range 25 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		toolID := fmt.Sprintf("tool-%d", i)
		emit(runner.Event{Kind: runner.ToolStart, ToolID: toolID, Tool: "Read", ReadPath: fmt.Sprintf("file-%d.go", i)})
		emit(runner.Event{Kind: runner.ToolEnd, ToolID: toolID})
	}
	emit(runner.Event{Kind: runner.Result, Summary: "ok", Stats: runner.Stats{Turns: 1}})
	return nil
}

func TestManagerConcurrentStressAndAsyncHistory(t *testing.T) {
	historyPath := filepath.Join(t.TempDir(), "stress.jsonl")
	m, err := New(stressRunner{}, historyPath, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)

	const count = 64
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	ids := make([]string, count)
	var startWG sync.WaitGroup
	errs := make(chan error, count)
	for i := range count {
		startWG.Go(func() {
			snap, err := m.Start(ctx, StartRequest{
				Workdir: dir,
				Prompt:  fmt.Sprintf("task-%02d", i),
				Title:   fmt.Sprintf("Stress %02d", i),
			})
			if err != nil {
				errs <- err
				return
			}
			ids[i] = snap.ID
		})
	}
	startWG.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Concurrently inspect/list while waiting for all 64 tasks to complete.
	var readerWG sync.WaitGroup
	stopReaders := make(chan struct{})
	for range 4 {
		readerWG.Go(func() {
			for {
				select {
				case <-stopReaders:
					return
				default:
					_ = m.List()
					_, _ = m.Inspect(ids[0], 10)
				}
			}
		})
	}

	remaining := append([]string(nil), ids...)
	for len(remaining) > 0 {
		res, err := m.Wait(ctx, remaining, 5*time.Second)
		if err != nil || res.TimedOut || res.Status != Idle {
			close(stopReaders)
			readerWG.Wait()
			t.Fatalf("wait failed with %d remaining: %+v, %v", len(remaining), res, err)
		}
		next := remaining[:0]
		for _, id := range remaining {
			if id != res.ID {
				next = append(next, id)
			}
		}
		remaining = next
	}
	close(stopReaders)
	readerWG.Wait()
	m.Close()

	// Verify all 64 tasks flushed cleanly to history and replay cleanly.
	reopened, err := New(stressRunner{}, historyPath, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := len(reopened.List()); got != count {
		t.Fatalf("replayed %d tasks, want %d", got, count)
	}
}
