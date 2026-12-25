package runner

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"cc-gateway/internal/textutil"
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
	Kind         Kind
	SessionID    string
	Model        string
	ThoughtLevel string
	Mode         string
	Summary      string
	ToolID       string
	Tool         string
	ReadPath     string
	Stats        Stats
	Failed       bool
}

type OptionChoice struct {
	Value       string `json:"value"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type ModelChoice struct {
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	Description   string   `json:"description,omitempty"`
	EffortOptions []string `json:"effort_options,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
}

type ConfigOption struct {
	ID           string         `json:"id"`
	Name         string         `json:"name,omitempty"`
	Description  string         `json:"description,omitempty"`
	Category     string         `json:"category,omitempty"`
	Type         string         `json:"type,omitempty"`
	CurrentValue string         `json:"current_value,omitempty"`
	Options      []OptionChoice `json:"options,omitempty"`
}

type Capabilities struct {
	AgentName      string         `json:"agent_name"`
	AgentTitle     string         `json:"agent_title,omitempty"`
	AgentVersion   string         `json:"agent_version,omitempty"`
	Command        string         `json:"command,omitempty"`
	LoadSession    bool           `json:"load_session"`
	CurrentMode    string         `json:"current_mode,omitempty"`
	Modes          []OptionChoice `json:"modes,omitempty"`
	CurrentModel   string         `json:"current_model,omitempty"`
	Models         []ModelChoice  `json:"models,omitempty"`
	CurrentThought string         `json:"current_thought_level,omitempty"`
	ThoughtLevels  []OptionChoice `json:"thought_levels,omitempty"`
	ConfigOptions  []ConfigOption `json:"config_options,omitempty"`
}

const ResultLimit = 4096

const (
	fragmentLimit = 720
	fragmentDelay = time.Second
)

type fragmentBatch struct {
	mu    sync.Mutex
	emit  func(Event)
	text  strings.Builder
	kind  Kind
	key   string
	timer *time.Timer
}

func (b *fragmentBatch) add(kind Kind, key, value string) {
	if value == "" {
		return
	}
	value = textutil.Clip(value, fragmentLimit)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.text.Len() > 0 && (b.kind != kind || b.key != key || b.text.Len()+len(value) > fragmentLimit) {
		b.flushLocked()
	}
	if b.text.Len() == 0 {
		b.kind, b.key = kind, key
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

type acpUpdateEnvelope struct {
	SessionID string          `json:"sessionId"`
	Update    json.RawMessage `json:"update"`
}

type acpUpdate struct {
	SessionUpdate string          `json:"sessionUpdate"`
	MessageID     string          `json:"messageId"`
	Content       *acpContent     `json:"content"`
	ToolCallID    string          `json:"toolCallId"`
	Title         string          `json:"title"`
	Name          string          `json:"name"`
	Kind          string          `json:"kind"`
	Status        string          `json:"status"`
	RawInput      json.RawMessage `json:"rawInput"`
	Locations     []acpLocation   `json:"locations"`
	Cost          *acpCost        `json:"cost"`
	ConfigOptions []acpConfigOpt  `json:"configOptions"`
	CurrentModeID string          `json:"currentModeId"`
}

type acpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type acpLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

type acpCost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

type trackedTool struct {
	title    string
	name     string
	kind     string
	label    string
	readPath string
	ended    bool
}

// StreamTracker translates ACP session/update notifications into gateway Events.
type StreamTracker struct {
	mu               sync.Mutex
	emit             func(Event)
	fragments        fragmentBatch
	turns            int
	turnIDs          map[string]bool
	needNewTurn      bool
	lastMsgID        string
	currentMsg       strings.Builder
	lastNonEmptyText string
	tools            map[string]*trackedTool
	costUSD          float64
	maxTurns         int
	onMaxTurns       func()
	maxTurnsFired    bool
}

func NewStreamTracker(emit func(Event), maxTurns int, onMaxTurns func()) *StreamTracker {
	return &StreamTracker{
		emit:        emit,
		fragments:   fragmentBatch{emit: emit},
		turnIDs:     make(map[string]bool),
		needNewTurn: true,
		tools:       make(map[string]*trackedTool),
		maxTurns:    maxTurns,
		onMaxTurns:  onMaxTurns,
	}
}

func (s *StreamTracker) HandleUpdate(raw json.RawMessage) {
	var upd acpUpdate
	if err := json.Unmarshal(raw, &upd); err != nil {
		s.fragments.flush()
		s.emit(Event{Kind: Error, Summary: textutil.Clip("Invalid ACP update: "+err.Error(), 240)})
		return
	}
	switch upd.SessionUpdate {
	case "agent_thought_chunk":
		text := contentText(upd.Content)
		if text == "" {
			return
		}
		if s.startTurn(upd.MessageID) {
			return
		}
		s.fragments.add(Thinking, upd.MessageID, text)
	case "agent_message_chunk":
		text := contentText(upd.Content)
		if text == "" {
			return
		}
		if s.startTurn(upd.MessageID) {
			return
		}
		s.mu.Lock()
		if upd.MessageID != "" && upd.MessageID != s.lastMsgID {
			s.currentMsg.Reset()
			s.lastMsgID = upd.MessageID
		}
		if s.currentMsg.Len() < ResultLimit*4 {
			s.currentMsg.WriteString(text[:min(len(text), ResultLimit*4-s.currentMsg.Len())])
		}
		if trimmed := strings.TrimSpace(s.currentMsg.String()); trimmed != "" {
			s.lastNonEmptyText = trimmed
		}
		s.mu.Unlock()
		s.fragments.add(Text, upd.MessageID, text)
	case "tool_call", "tool_call_update":
		s.fragments.flush()
		s.handleTool(upd)
	case "usage_update":
		if upd.Cost != nil {
			s.mu.Lock()
			s.costUSD = upd.Cost.Amount
			s.mu.Unlock()
		}
	}
}

func (s *StreamTracker) startTurn(messageID string) bool {
	s.mu.Lock()
	var fireNewTurn bool
	var turns int
	var exceeded bool
	if messageID != "" {
		if !s.turnIDs[messageID] {
			s.turnIDs[messageID] = true
			s.turns++
			s.needNewTurn = false
			fireNewTurn, turns = true, s.turns
		}
	} else if s.needNewTurn {
		s.turns++
		s.needNewTurn = false
		fireNewTurn, turns = true, s.turns
	}
	if fireNewTurn && s.maxTurns > 0 && turns > s.maxTurns && !s.maxTurnsFired {
		s.maxTurnsFired = true
		exceeded = true
	}
	onMax := s.onMaxTurns
	s.mu.Unlock()
	if exceeded {
		s.fragments.flush()
		if onMax != nil {
			onMax()
		}
		return true
	}
	if fireNewTurn {
		s.fragments.flush()
		s.emit(Event{Kind: Turn, Summary: "Assistant turn started", Stats: Stats{Turns: turns}})
	}
	return false
}

func (s *StreamTracker) handleTool(upd acpUpdate) {
	if upd.ToolCallID == "" {
		return
	}
	s.mu.Lock()
	s.needNewTurn = true
	if s.currentMsg.Len() > 0 {
		if trimmed := strings.TrimSpace(s.currentMsg.String()); trimmed != "" {
			s.lastNonEmptyText = trimmed
		}
		s.currentMsg.Reset()
		s.lastMsgID = ""
	}
	tool, existed := s.tools[upd.ToolCallID]
	if !existed {
		tool = &trackedTool{}
		s.tools[upd.ToolCallID] = tool
	}
	if upd.Title != "" {
		tool.title = upd.Title
	}
	if upd.Name != "" {
		tool.name = upd.Name
	}
	if upd.Kind != "" {
		tool.kind = upd.Kind
	}
	baseName := tool.name
	if baseName == "" {
		baseName = tool.title
	}
	if baseName == "" {
		baseName = tool.kind
	}
	if baseName == "" {
		baseName = "tool"
	}
	target := extractToolTarget(upd.Locations, upd.RawInput)
	label := textutil.Clip(baseName, 72)
	if target != "" {
		label = textutil.Clip(label+" "+strings.Join(strings.Fields(target), " "), 240)
	}
	var readPath string
	if isReadTool(tool.kind, tool.name, tool.title) {
		candidate := extractReadPath(upd.Locations, upd.RawInput)
		if candidate != "" && candidate != tool.readPath {
			tool.readPath = candidate
			readPath = candidate
		}
	}
	var toEmit []Event
	if !existed {
		tool.label = label
		toEmit = append(toEmit, Event{Kind: ToolStart, ToolID: upd.ToolCallID, Tool: label, Summary: label, ReadPath: readPath})
	} else if (label != tool.label && label != baseName) || readPath != "" {
		if label != baseName {
			tool.label = label
		}
		toEmit = append(toEmit, Event{Kind: ToolUpdate, ToolID: upd.ToolCallID, Tool: tool.label, Summary: tool.label, ReadPath: readPath})
	}
	if isTerminalToolStatus(upd.Status) && !tool.ended {
		tool.ended = true
		failed := !strings.EqualFold(upd.Status, "completed")
		summary := strings.TrimSpace(tool.label + " completed")
		if failed {
			summary = strings.TrimSpace(tool.label + " failed")
		}
		toEmit = append(toEmit, Event{Kind: ToolEnd, ToolID: upd.ToolCallID, Tool: tool.label, Summary: summary, Failed: failed})
	}
	s.mu.Unlock()
	for _, ev := range toEmit {
		s.emit(ev)
	}
}

func (s *StreamTracker) Flush() { s.fragments.flush() }

func (s *StreamTracker) Stats(duration time.Duration) Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Turns: s.turns, CostUSD: s.costUSD, DurationMS: duration.Milliseconds()}
}

func (s *StreamTracker) FinalText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if text := strings.TrimSpace(s.currentMsg.String()); text != "" {
		return text
	}
	return s.lastNonEmptyText
}

func (s *StreamTracker) MaxTurnsExceeded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxTurnsFired
}

func contentText(c *acpContent) string {
	if c == nil {
		return ""
	}
	if c.Type == "" || c.Type == "text" {
		return c.Text
	}
	return ""
}

func isReadTool(kind, name, title string) bool {
	if strings.EqualFold(kind, "read") {
		return true
	}
	for _, candidate := range []string{name, title} {
		switch strings.ToLower(strings.TrimSpace(candidate)) {
		case "read", "read_file", "readfile":
			return true
		}
	}
	return false
}

func isTerminalToolStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "error", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func extractReadPath(locations []acpLocation, rawInput json.RawMessage) string {
	for _, loc := range locations {
		if path := strings.TrimSpace(loc.Path); path != "" {
			return path
		}
	}
	var args struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if len(rawInput) > 0 && json.Unmarshal(rawInput, &args) == nil {
		if p := strings.TrimSpace(args.FilePath); p != "" {
			return p
		}
		if p := strings.TrimSpace(args.Path); p != "" {
			return p
		}
	}
	return ""
}

func extractToolTarget(locations []acpLocation, rawInput json.RawMessage) string {
	for _, loc := range locations {
		if path := strings.TrimSpace(loc.Path); path != "" {
			return path
		}
	}
	if len(rawInput) == 0 {
		return ""
	}
	var args struct {
		FilePath    string `json:"file_path"`
		Path        string `json:"path"`
		Command     string `json:"command"`
		Pattern     string `json:"pattern"`
		Query       string `json:"query"`
		URL         string `json:"url"`
		Description string `json:"description"`
	}
	if json.Unmarshal(rawInput, &args) != nil {
		return ""
	}
	for _, target := range []string{args.FilePath, args.Command, args.Path, args.Pattern, args.Query, args.URL, args.Description} {
		if strings.TrimSpace(target) != "" {
			return target
		}
	}
	return ""
}
