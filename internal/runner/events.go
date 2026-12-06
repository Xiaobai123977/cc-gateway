package runner

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Kind string

const (
	Session    Kind = "session"
	Turn       Kind = "turn"
	Thinking   Kind = "thinking"
	Text       Kind = "text"
	ToolStart  Kind = "tool_start"
	ToolUpdate Kind = "tool_update"
	ToolEnd    Kind = "tool_end"
	Result     Kind = "result"
	Error      Kind = "error"
)

type Stats struct {
	Turns      int     `json:"turns"`
	CostUSD    float64 `json:"cost_usd"`
	DurationMS int64   `json:"duration_ms"`
}

type Event struct {
	Kind      Kind
	SessionID string
	Summary   string
	ToolID    string
	Tool      string
	ReadPath  string
	Stats     Stats
	Failed    bool
}

const ResultLimit = 4096

// Clip bounds text by UTF-8 bytes, preserving complete characters.
func Clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	i := limit - len("...")
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + "..."
}

type block struct {
	Type      string
	ID        string
	Name      string
	Input     json.RawMessage
	Text      string
	Thinking  string
	ToolUseID string `json:"tool_use_id"`
	IsError   bool   `json:"is_error"`
}

type message struct {
	ID      string
	Content []block
	notice  string
}

func (m *message) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		*m = message{}
		return json.Unmarshal(data, &m.notice)
	}
	type object message
	return json.Unmarshal(data, (*object)(m))
}

type envelope struct {
	Type      string
	Subtype   string
	SessionID string `json:"session_id"`
	Result    string
	Errors    []string
	IsError   bool    `json:"is_error"`
	Turns     int     `json:"num_turns"`
	Cost      float64 `json:"total_cost_usd"`
	Duration  int64   `json:"duration_ms"`
	Message   message
	Event     struct {
		Type    string
		Index   int
		Block   block `json:"content_block"`
		Message struct{ ID string }
		Delta   struct {
			Type        string
			Text        string
			Thinking    string
			PartialJSON string `json:"partial_json"`
		}
	}
}

type partialTool struct {
	block block
	input strings.Builder
}

const (
	fragmentLimit = 720
	fragmentDelay = time.Second
)

type fragmentBatch struct {
	mu    sync.Mutex
	emit  func(Event)
	text  strings.Builder
	kind  Kind
	index int
	timer *time.Timer
}

func (b *fragmentBatch) add(kind Kind, index int, value string) {
	if value == "" {
		return
	}
	value = Clip(value, fragmentLimit)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.text.Len() > 0 && (b.kind != kind || b.index != index || b.text.Len()+len(value) > fragmentLimit) {
		b.flushLocked()
	}
	if b.text.Len() == 0 {
		b.kind, b.index = kind, index
		var timer *time.Timer
		timer = time.AfterFunc(fragmentDelay, func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.timer == timer {
				b.flushLocked()
			}
		})
		b.timer = timer
	}
	b.text.WriteString(value)
	if b.text.Len() == fragmentLimit {
		b.flushLocked()
	}
}

func (b *fragmentBatch) flush() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushLocked()
}

func (b *fragmentBatch) flushLocked() {
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.text.Len() > 0 {
		b.emit(Event{Kind: b.kind, Summary: b.text.String()})
		b.text.Reset()
	}
}

// Parse reads Claude Code's newline-delimited JSON. Unknown event types are
// ignored so newer CLI versions can add frames without breaking the stream.
func Parse(input io.Reader, emit func(Event)) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	fragments := fragmentBatch{emit: emit}
	defer fragments.flush()
	tools := make(map[int]*partialTool)
	seen := make(map[string]string)
	var streamedText, streamedThinking bool
	var sessionID string
	var turns int
	turnIDs := make(map[string]bool)
	newTurn := func(id string) {
		if id == "" || turnIDs[id] {
			return
		}
		turnIDs[id] = true
		turns++
		emit(Event{Kind: Turn, Summary: "Assistant turn started", Stats: Stats{Turns: turns}})
	}
	for scanner.Scan() {
		if len(strings.TrimSpace(scanner.Text())) == 0 {
			continue
		}
		var msg envelope
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			fragments.flush()
			emit(Event{Kind: Error, Summary: Clip("Invalid Claude JSON: "+err.Error(), 240)})
			continue
		}
		if msg.SessionID != "" && msg.SessionID != sessionID &&
			(msg.Type == "result" || msg.Type == "system" && msg.Subtype == "init") {
			fragments.flush()
			sessionID = Clip(msg.SessionID, 128)
			emit(Event{Kind: Session, SessionID: sessionID, Summary: "Session captured"})
		}
		switch msg.Type {
		case "stream_event":
			frame := msg.Event
			switch frame.Type {
			case "message_start":
				fragments.flush()
				newTurn(frame.Message.ID)
				clear(tools)
				streamedText, streamedThinking = false, false
			case "content_block_start":
				fragments.flush()
				if frame.Block.Type == "tool_use" {
					tools[frame.Index] = &partialTool{block: frame.Block}
					emitTool(frame.Block, seen, emit)
				}
			case "content_block_delta":
				switch frame.Delta.Type {
				case "text_delta":
					streamedText = true
					fragments.add(Text, frame.Index, frame.Delta.Text)
				case "thinking_delta":
					streamedThinking = true
					fragments.add(Thinking, frame.Index, frame.Delta.Thinking)
				case "input_json_delta":
					if tool := tools[frame.Index]; tool != nil && tool.input.Len() < 64<<10 {
						fragment := frame.Delta.PartialJSON
						tool.input.WriteString(fragment[:min(len(fragment), (64<<10)-tool.input.Len())])
					}
				}
			case "content_block_stop":
				fragments.flush()
				if tool := tools[frame.Index]; tool != nil {
					if tool.input.Len() > 0 {
						tool.block.Input = json.RawMessage(tool.input.String())
						emitTool(tool.block, seen, emit)
					}
					delete(tools, frame.Index)
				}
			case "message_stop":
				fragments.flush()
			}
		case "assistant":
			fragments.flush()
			newTurn(msg.Message.ID)
			for _, item := range msg.Message.Content {
				switch item.Type {
				case "text":
					if !streamedText {
						emitFragment(Text, item.Text, emit)
					}
				case "thinking":
					if !streamedThinking {
						emitFragment(Thinking, item.Thinking, emit)
					}
				case "tool_use":
					emitTool(item, seen, emit)
				}
			}
			streamedText, streamedThinking = false, false
		case "user":
			fragments.flush()
			for _, item := range msg.Message.Content {
				if item.Type != "tool_result" || item.ToolUseID == "" {
					continue
				}
				label := seen[item.ToolUseID]
				delete(seen, item.ToolUseID)
				summary := strings.TrimSpace(label + " completed")
				if item.IsError {
					summary = strings.TrimSpace(label + " failed")
				}
				emit(Event{Kind: ToolEnd, ToolID: item.ToolUseID, Tool: label, Summary: summary, Failed: item.IsError})
			}
		case "result":
			fragments.flush()
			summary := msg.Result
			failed := msg.IsError || strings.HasPrefix(msg.Subtype, "error")
			if summary == "" && failed {
				summary = strings.Join(msg.Errors, "\n")
				if summary == "" {
					summary = msg.Subtype
				}
			}
			emit(Event{
				Kind: Result, Summary: Clip(summary, ResultLimit), Failed: failed,
				Stats: Stats{Turns: msg.Turns, CostUSD: msg.Cost, DurationMS: msg.Duration},
			})
		case "system":
			if msg.Subtype == "permission_denied" || msg.Subtype == "warning" {
				fragments.flush()
				summary := msg.Subtype
				if notice := strings.TrimSpace(msg.Message.notice); notice != "" {
					summary += ": " + notice
				}
				emit(Event{Kind: Error, Summary: Clip(summary, 240)})
			}
		}
	}
	return scanner.Err()
}

func emitFragment(kind Kind, value string, emit func(Event)) {
	if value != "" {
		emit(Event{Kind: kind, Summary: Clip(value, 360)})
	}
}

func emitTool(item block, seen map[string]string, emit func(Event)) {
	if item.ID == "" || item.Name == "" {
		return
	}
	var args struct {
		FilePath    string `json:"file_path"`
		Path        string
		Command     string
		Pattern     string
		Query       string
		URL         string
		Description string
	}
	_ = json.Unmarshal(item.Input, &args)
	label := Clip(item.Name, 72)
	for _, target := range []string{args.FilePath, args.Command, args.Path, args.Pattern, args.Query, args.URL, args.Description} {
		if target != "" {
			label = Clip(label+" "+strings.Join(strings.Fields(target), " "), 240)
			break
		}
	}
	kind := ToolStart
	if previous, ok := seen[item.ID]; ok {
		if previous == label || label == item.Name {
			return
		}
		kind = ToolUpdate
	}
	seen[item.ID] = label
	event := Event{Kind: kind, ToolID: item.ID, Tool: label, Summary: label}
	if item.Name == "Read" {
		event.ReadPath = args.FilePath
	}
	emit(event)
}
