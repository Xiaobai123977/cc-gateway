package runner

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestStreamTrackerACPUpdates(t *testing.T) {
	var events []Event
	tracker := NewStreamTracker(func(event Event) { events = append(events, event) }, 0, nil)
	updates := []string{
		`{"sessionUpdate":"agent_thought_chunk","messageId":"m1","content":{"type":"text","text":"Consider"}}`,
		`{"sessionUpdate":"agent_thought_chunk","messageId":"m1","content":{"type":"text","text":" tests"}}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"Checking"}}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"\nnow"}}`,
		`{"sessionUpdate":"tool_call","toolCallId":"t1","title":"bash","name":"bash","kind":"execute","status":"in_progress"}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"in_progress","rawInput":{"command":"go test"}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"failed"}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"m2","content":{"type":"text","text":"Retried and fixed"}}`,
		`{"sessionUpdate":"usage_update","used":1200,"size":100000,"cost":{"amount":0.14,"currency":"USD"}}`,
		`{"sessionUpdate":"unknown_future_event","foo":"bar"}`,
	}
	for _, raw := range updates {
		tracker.HandleUpdate(json.RawMessage(raw))
	}
	tracker.Flush()

	want := []Kind{Turn, Thinking, Text, ToolStart, ToolUpdate, ToolEnd, Turn, Text}
	if len(events) != len(want) {
		t.Fatalf("got %d events: %+v", len(events), events)
	}
	for i, kind := range want {
		if events[i].Kind != kind {
			t.Errorf("event %d = %+v, want %s", i, events[i], kind)
		}
	}
	if events[0].Stats.Turns != 1 || events[1].Summary != "Consider tests" ||
		events[2].Summary != "Checking\nnow" || events[4].Tool != "bash go test" ||
		!events[5].Failed || events[6].Stats.Turns != 2 || events[7].Summary != "Retried and fixed" {
		t.Fatalf("unexpected event fields: %+v", events)
	}
	stats := tracker.Stats(650 * time.Millisecond)
	if stats != (Stats{Turns: 2, CostUSD: 0.14, DurationMS: 650}) {
		t.Fatalf("stats = %+v", stats)
	}
	if got := tracker.FinalText(); got != "Retried and fixed" {
		t.Fatalf("FinalText = %q", got)
	}
}

func TestStreamTrackerReadTargets(t *testing.T) {
	var paths []string
	tracker := NewStreamTracker(func(event Event) {
		if event.ReadPath != "" {
			paths = append(paths, event.ReadPath)
		}
	}, 0, nil)
	updates := []string{
		`{"sessionUpdate":"tool_call","toolCallId":"r1","title":"read","name":"read","kind":"read","status":"in_progress","locations":[{"path":"src/a.go"}]}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"r1","status":"completed","locations":[{"path":"src/a.go"}]}`,
		`{"sessionUpdate":"tool_call","toolCallId":"r2","title":"read_file","name":"read_file","kind":"other","rawInput":{"file_path":"src/b.go"}}`,
		`{"sessionUpdate":"tool_call","toolCallId":"e1","title":"edit","name":"edit","kind":"edit","locations":[{"path":"src/c.go"}]}`,
	}
	for _, raw := range updates {
		tracker.HandleUpdate(json.RawMessage(raw))
	}
	tracker.Flush()
	if len(paths) != 2 || paths[0] != "src/a.go" || paths[1] != "src/b.go" {
		t.Fatalf("read targets = %v", paths)
	}
}

func TestStreamTrackerPublishesPartialTextWhileOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := make(chan Event, 4)
		tracker := NewStreamTracker(func(event Event) { events <- event }, 0, nil)
		tracker.HandleUpdate(json.RawMessage(`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"First words"}}`))
		// Drain the initial Turn event.
		first := <-events
		if first.Kind != Turn {
			t.Fatalf("first event = %+v, want Turn", first)
		}
		synctest.Wait()
		if len(events) != 0 {
			t.Fatal("published a token before the batch deadline")
		}
		time.Sleep(fragmentDelay)
		synctest.Wait()
		select {
		case event := <-events:
			if event.Kind != Text || event.Summary != "First words" {
				t.Fatalf("unexpected batch: %+v", event)
			}
		default:
			t.Fatal("pending text was not published while the stream was open")
		}
		tracker.Flush()
		if len(events) != 0 {
			t.Fatal("published the batch twice")
		}
	})
}

func TestStreamTrackerMaxTurnsCallback(t *testing.T) {
	called := false
	tracker := NewStreamTracker(func(Event) {}, 1, func() { called = true })
	tracker.HandleUpdate(json.RawMessage(`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"turn 1"}}`))
	if called || tracker.MaxTurnsExceeded() {
		t.Fatal("max turns triggered on turn 1")
	}
	tracker.HandleUpdate(json.RawMessage(`{"sessionUpdate":"agent_message_chunk","messageId":"m2","content":{"type":"text","text":"turn 2"}}`))
	if !called || !tracker.MaxTurnsExceeded() {
		t.Fatal("max turns did not trigger on turn 2")
	}
}

func TestStreamTrackerInvalidUpdate(t *testing.T) {
	var events []Event
	tracker := NewStreamTracker(func(event Event) { events = append(events, event) }, 0, nil)
	tracker.HandleUpdate(json.RawMessage(`not-json`))
	if len(events) != 1 || events[0].Kind != Error || !strings.Contains(events[0].Summary, "Invalid ACP update") {
		t.Fatalf("unexpected events: %+v", events)
	}
}
