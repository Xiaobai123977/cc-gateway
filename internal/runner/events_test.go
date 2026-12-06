package runner

import (
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestParseClaudeStream(t *testing.T) {
	input := `
{"type":"system","subtype":"init","session_id":"abc"}
{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg1"}}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"Consider"}}}
{"type":"system","subtype":"thinking_tokens","tokens":1}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":" tests"}}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Checking"}}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"\nnow"}}}
{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tool1","name":"Bash","input":{}}}}
{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"go "}}}
{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"test\"}"}}}
{"type":"stream_event","event":{"type":"content_block_stop","index":1}}
{"type":"assistant","message":{"id":"msg1","content":[{"type":"text","text":"Checking\nnow"},{"type":"tool_use","id":"tool1","name":"Bash","input":{"command":"go test"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tool1","is_error":true}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"Retried"}]}}
not-json
{"type":"unknown"}
{"type":"result","subtype":"success","session_id":"abc","result":"Done","num_turns":3,"total_cost_usd":0.14,"duration_ms":650}
`
	var events []Event
	if err := Parse(strings.NewReader(input), func(event Event) { events = append(events, event) }); err != nil {
		t.Fatal(err)
	}
	want := []Kind{Session, Turn, Thinking, Text, ToolStart, ToolUpdate, ToolEnd, Text, Error, Result}
	if len(events) != len(want) {
		t.Fatalf("got %+v", events)
	}
	for i, kind := range want {
		if events[i].Kind != kind {
			t.Errorf("event %d = %+v, want %s", i, events[i], kind)
		}
	}
	if events[0].SessionID != "abc" || events[1].Stats.Turns != 1 || events[2].Summary != "Consider tests" ||
		events[3].Summary != "Checking\nnow" || events[5].Tool != "Bash go test" || !events[6].Failed ||
		events[7].Summary != "Retried" || events[9].Summary != "Done" ||
		events[9].Stats != (Stats{Turns: 3, CostUSD: 0.14, DurationMS: 650}) {
		t.Fatalf("unexpected event fields: %+v", events)
	}
}

func TestParseClaudeStringMessages(t *testing.T) {
	source := `
{"type":"system","subtype":"permission_denied","message":"Edit requires approval"}
{"type":"system","subtype":"status","message":"Routine notice"}
{"type":"assistant","message":{"id":"msg1","content":[{"type":"text","text":"I am blocked"}]}}
{"type":"result","subtype":"success","result":"Permission blocked the edit"}
`
	var events []Event
	if err := Parse(strings.NewReader(source), func(event Event) { events = append(events, event) }); err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[0].Kind != Error || events[0].Summary != "permission_denied: Edit requires approval" ||
		events[1].Kind != Turn || events[2].Kind != Text || events[2].Summary != "I am blocked" ||
		events[3].Kind != Result || events[3].Summary != "Permission blocked the edit" {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestParseReadTargets(t *testing.T) {
	source := `
{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"read","name":"Read","input":{}}}}
{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"file_path\":\"src/a.go\"}"}}}
{"type":"stream_event","event":{"type":"content_block_stop","index":0}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"read","name":"Read","input":{"file_path":"src/a.go"}},{"type":"tool_use","id":"edit","name":"Edit","input":{"file_path":"src/b.go"}}]}}
`
	var paths []string
	if err := Parse(strings.NewReader(source), func(event Event) {
		if event.ReadPath != "" {
			paths = append(paths, event.ReadPath)
		}
	}); err != nil || len(paths) != 1 || paths[0] != "src/a.go" {
		t.Fatalf("read targets: %v, %v", paths, err)
	}
}

func TestParsePublishesPartialTextWhileStreamIsOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		defer writer.Close()
		events := make(chan Event, 2)
		done := make(chan error, 1)
		go func() {
			done <- Parse(reader, func(event Event) { events <- event })
		}()
		if _, err := io.WriteString(writer, `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"First words"}}}`+"\n"); err != nil {
			t.Fatal(err)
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
		writer.Close()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(events) != 0 {
			t.Fatal("published the batch twice")
		}
	})
}

func TestParseErrorResultAndTextLimit(t *testing.T) {
	var events []Event
	source := "{\"type\":\"result\",\"subtype\":\"error_during_execution\",\"errors\":[\"" + strings.Repeat("测", 2000) + "\"]}"
	err := Parse(strings.NewReader(source), func(event Event) { events = append(events, event) })
	if err != nil || len(events) != 1 || !events[0].Failed || len(events[0].Summary) > ResultLimit ||
		!strings.HasSuffix(events[0].Summary, "...") || strings.Contains(events[0].Summary, "\uFFFD") {
		t.Fatalf("unexpected result: %v, %+v", err, events)
	}
}
