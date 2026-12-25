package manager

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type historyRecord struct {
	ID             string                `json:"task_id"`
	Event          Event                 `json:"event"`
	Task           *Snapshot             `json:"task,omitempty"`
	PermissionMode string                `json:"permission_mode,omitempty"`
	Model          string                `json:"model,omitempty"`
	ThoughtLevel   string                `json:"thought_level,omitempty"`
	Mode           string                `json:"mode,omitempty"`
	ConfigOptions  map[string]string     `json:"config_options,omitempty"`
	MaxTurns       int                   `json:"max_turns,omitempty"`
	SystemPrompt   string                `json:"system_prompt,omitempty"`
	Workspace      *worktree.Workspace   `json:"workspace,omitempty"`
	Contract       *topology.Contract    `json:"contract,omitempty"`
	Report         *gate.Report          `json:"gate_report,omitempty"`
	Conflict       *worktree.MergeResult `json:"conflict,omitempty"`
	Submission     *Submission           `json:"worker_submission,omitempty"`
	SubmittedTree  string                `json:"submitted_tree,omitempty"`
}

const historyQueueCapacity = 4096

func (m *Manager) loadHistory(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open history: %w", err)
	}
	if err := m.replayHistory(f); err != nil {
		f.Close()
		return fmt.Errorf("read history: %w", err)
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		f.Close()
		return fmt.Errorf("seek to end of history: %w", err)
	}
	ch := make(chan historyRecord, historyQueueCapacity)
	done := make(chan struct{})
	m.historyCh = ch
	m.historyDone = done
	go m.runHistoryWriter(f, ch, done)
	for _, t := range m.tasks {
		t.snapshotSaved = true
		t.savedSystemPrompt = t.systemPrompt
		t.savedContract = t.contract
		if t.Status.Active() {
			t.invalidateSubmission()
			t.Status, t.Phase, t.CurrentTool = Failed, "", ""
			t.FinishedAt = time.Now()
			t.Error = "Gateway exited before this round finished"
			m.transitionLocked(t, t.Error)
		}
	}
	return nil
}

func (m *Manager) replayHistory(f *os.File) error {
	reader := bufio.NewReader(f)
	var offset int64
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) > 0 {
				return f.Truncate(offset)
			}
			return nil
		}
		if err != nil {
			return err
		}
		var record historyRecord
		if err := json.Unmarshal(line, &record); err != nil {
			return fmt.Errorf("invalid JSON at byte %d: %w", offset, err)
		}
		offset += int64(len(line))
		t := m.tasks[record.ID]
		if t == nil {
			if record.Task == nil || record.ID == "" || record.Task.ID != record.ID {
				return fmt.Errorf("missing initial task record for %q", record.ID)
			}
			t = &task{}
			m.tasks[record.ID] = t
		}
		if record.Task != nil {
			t.Snapshot = *record.Task
			if len(t.NodeIDs) == 0 && t.NodeID != "" {
				t.NodeIDs = []string{t.NodeID}
			}
			t.submission, t.submittedTree = record.Submission, record.SubmittedTree
			if t.submittedTree == "" {
				t.invalidateSubmission()
			}
			t.permissionMode, t.maxTurns = record.PermissionMode, record.MaxTurns
			if record.SystemPrompt != "" {
				t.systemPrompt = record.SystemPrompt
			}
			t.model, t.thoughtLevel, t.mode, t.configOptions = record.Model, record.ThoughtLevel, record.Mode, maps.Clone(record.ConfigOptions)
			t.key = workdirKey(t.Workdir)
			t.workspace, t.report, t.conflict = record.Workspace, record.Report, record.Conflict
			if record.Contract != nil {
				t.contract = record.Contract
			}
			if t.workspace != nil {
				t.key = workdirKey(t.workspace.RunDir)
			}
		}
		t.Revision = record.Event.Sequence
		t.events.add(record.Event)
	}
}

// persist enqueues a history record for asynchronous disk writing. Caller must hold t.mu.
func (m *Manager) persist(t *task, event Event, saveSnapshot bool) {
	if m.historyCh == nil {
		return
	}
	record := historyRecord{ID: t.ID, Event: event}
	if saveSnapshot {
		s := t.snapshot()
		record.Task = &s
		record.PermissionMode, record.MaxTurns = t.permissionMode, t.maxTurns
		if !t.snapshotSaved || t.systemPrompt != t.savedSystemPrompt {
			record.SystemPrompt = t.systemPrompt
			t.savedSystemPrompt = t.systemPrompt
		}
		if !t.snapshotSaved || t.contract != t.savedContract {
			record.Contract = t.contract
			t.savedContract = t.contract
		}
		t.snapshotSaved = true
		record.Model, record.ThoughtLevel, record.Mode, record.ConfigOptions = t.model, t.thoughtLevel, t.mode, maps.Clone(t.configOptions)
		record.Workspace = t.workspace
		record.Report, record.Conflict = t.report.Clone(), t.conflict.Clone()
		record.Submission, record.SubmittedTree = t.submission.clone(), t.submittedTree
	}
	m.historyCh <- record
}

func (m *Manager) runHistoryWriter(f *os.File, ch <-chan historyRecord, done chan<- struct{}) {
	defer close(done)
	bw := bufio.NewWriterSize(f, 64<<10)
	enc := json.NewEncoder(bw)
	var writeErr error
	for record := range ch {
		if writeErr != nil {
			continue
		}
		if err := enc.Encode(record); err != nil {
			writeErr = fmt.Errorf("write task history: %w", err)
			slog.Error("write history", "error", writeErr)
			_ = f.Close()
			f = nil
			continue
		}
		if len(ch) == 0 {
			if err := bw.Flush(); err != nil {
				writeErr = fmt.Errorf("write task history: %w", err)
				slog.Error("write history", "error", writeErr)
				_ = f.Close()
				f = nil
			}
		}
	}
	if f != nil {
		if err := bw.Flush(); err != nil {
			slog.Error("flush history", "error", err)
		}
		if err := f.Close(); err != nil {
			slog.Error("close history", "error", err)
		}
	}
}

func (m *Manager) closeHistory() {
	m.historyCloseOnce.Do(func() {
		if m.historyCh != nil {
			close(m.historyCh)
			<-m.historyDone
		}
	})
}
