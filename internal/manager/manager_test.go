package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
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
	m.tasks["fixture"] = &task{
		Snapshot: Snapshot{ID: "fixture", Nodes: []string{"module"}},
		report:   &gate.Report{HardErrors: []string{"original"}},
		conflict: &worktree.MergeResult{ConflictingFiles: []string{"a.go"}},
	}
	first, err := m.Inspect("fixture", 0)
	if err != nil {
		t.Fatal(err)
	}
	first.Task.Nodes[0] = "changed"
	first.Gate.HardErrors[0] = "changed"
	first.Conflict.ConflictingFiles[0] = "changed"
	next, err := m.Inspect("fixture", 0)
	if err != nil || next.Task.Nodes[0] != "module" ||
		next.Gate.HardErrors[0] != "original" || next.Conflict.ConflictingFiles[0] != "a.go" {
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
	executor := make(mockRunner, 8)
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

func TestWaitBatchReturnsAllCompletedTasks(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	a := startTask(t, m, t.TempDir())
	ra := nextRun(t, ctx, executor)
	b := startTask(t, m, t.TempDir())
	rb := nextRun(t, ctx, executor)
	c := startTask(t, m, t.TempDir())
	rc := nextRun(t, ctx, executor)

	type response struct {
		result WaitResult
		err    error
	}
	wait := make(chan response, 1)
	go func() {
		out, err := m.Wait(ctx, []string{a.ID, b.ID, c.ID}, time.Second)
		wait <- response{out, err}
	}()
	doneRound(t, m, ctx, b, rb)
	select {
	case out := <-wait:
		if out.err != nil || out.result.ID != b.ID || out.result.TimedOut || out.result.Status != Idle ||
			len(out.result.Completed) != 1 || out.result.Completed[0].ID != b.ID ||
			len(out.result.OtherTasks) != 2 {
			t.Fatalf("first completed task: %+v, %v", out.result, out.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Finish a as well while c is still running; batch Wait should return BOTH b and a in Completed!
	doneRound(t, m, ctx, a, ra)
	batch, err := m.Wait(ctx, []string{a.ID, b.ID, c.ID}, 0)
	if err != nil || batch.TimedOut || batch.ID != b.ID || len(batch.Completed) != 2 {
		t.Fatalf("batch completed: %+v, %v", batch, err)
	}
	gotIDs := []string{batch.Completed[0].ID, batch.Completed[1].ID}
	if !slices.Equal(gotIDs, []string{b.ID, a.ID}) {
		t.Fatalf("batch completed order: %v, want [%s %s]", gotIDs, b.ID, a.ID)
	}
	doneRound(t, m, ctx, c, rc)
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

func TestDispatchAutoInterruptsActiveAndResumesIdle(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	limit := 5
	task, err := m.Start(ctx, StartRequest{Workdir: t.TempDir(), Prompt: "Do work", MaxTurns: &limit})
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

	// Dispatch on an ACTIVE task automatically interrupts and redirects!
	out, err := m.Dispatch(ctx, task.ID, ContinueRequest{Prompt: "new scope", ThoughtLevel: "high"})
	if err != nil || out.ID != task.ID || out.Workdir != task.Workdir || out.Round != task.Round+1 ||
		out.Status != Running || out.SessionID != "session-on-stop" || out.ThoughtLevel != "high" || !out.FinishedAt.IsZero() {
		t.Fatalf("dispatch redirect: %+v, %v", out, err)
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
	if b.req.Prompt != "new scope" || b.req.SessionID != "session-on-stop" || b.req.MaxTurns != 0 || b.req.ThoughtLevel != "high" {
		t.Fatalf("redirect process: %+v", b.req)
	}
	// Finish round 2, then Dispatch on IDLE task resumes it.
	doneRound(t, m, ctx, task, b)
	resumed, err := m.Dispatch(ctx, task.ID, ContinueRequest{Prompt: "round 3"})
	if err != nil || resumed.Status != Running || resumed.Round != 3 {
		t.Fatalf("dispatch resume: %+v, %v", resumed, err)
	}
	c := nextRun(t, ctx, executor)
	if c.req.Prompt != "round 3" {
		t.Fatalf("round 3 req: %+v", c.req)
	}
	// Pure stop via Interrupt("", "").
	stopped, err := m.Interrupt(ctx, task.ID, "")
	if err != nil || stopped.Status != Aborted || stopped.Round != 3 {
		t.Fatalf("stop: %+v, %v", stopped, err)
	}
	if _, err := m.Interrupt(ctx, task.ID, ""); err == nil {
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
		Workdir:      t.TempDir(),
		Prompt:       "initial",
		Model:        " minimax/MiniMax-M4 ",
		ThoughtLevel: " low ",
		Mode:         " default ",
	})
	if err != nil {
		t.Fatal(err)
	}
	r := nextRun(t, ctx, executor)
	if r.req.Model != "minimax/MiniMax-M4" || r.req.ThoughtLevel != "low" || r.req.Mode != "default" {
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
	if r2.req.Model != "minimax/MiniMax-M4" || r2.req.ThoughtLevel != "max" {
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
	if r3.req.Model != "minimax/MiniMax-M4" || r3.req.ThoughtLevel != "max" {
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

func TestWaitLimit256AndNoSpuriousDoneWake(t *testing.T) {
	if WaitTaskLimit != 256 {
		t.Fatalf("WaitTaskLimit = %d, want 256", WaitTaskLimit)
	}
	m, executor, ctx := fixture(t, "")
	task := startTask(t, m, t.TempDir())
	r := nextRun(t, ctx, executor)
	doneCh := m.doneChanges()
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
		doneSet := map[string]bool{res.ID: true}
		for _, item := range res.Completed {
			doneSet[item.ID] = true
		}
		next := remaining[:0]
		for _, id := range remaining {
			if !doneSet[id] {
				next = append(next, id)
			}
		}
		remaining = next
	}
	close(stopReaders)
	readerWG.Wait()
	m.Close()

	reopened, err := New(stressRunner{}, historyPath, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := len(reopened.List()); got != count {
		t.Fatalf("replayed %d tasks, want %d", got, count)
	}
}
