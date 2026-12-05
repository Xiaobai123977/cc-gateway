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
	ID                string                             `json:"task_id"`
	Event             Event                              `json:"event"`
	Task              *Snapshot                          `json:"task,omitempty"`
	PermissionMode    string                             `json:"permission_mode,omitempty"`
	MaxTurns          int                                `json:"max_turns,omitempty"`
	SystemPrompt      string                             `json:"system_prompt,omitempty"`
	Workspace         *worktree.Workspace                `json:"workspace,omitempty"`
	Contract          *topology.Contract                 `json:"contract,omitempty"`
	Report            *gate.Report                       `json:"gate_report,omitempty"`
	Conflict          *worktree.MergeResult              `json:"conflict,omitempty"`
	Dispositions      map[string]gate.WarningDisposition `json:"warning_dispositions,omitempty"`
	ApprovedProbes    map[string]topology.ProbeWarning   `json:"approved_probe_warnings,omitempty"`
	Explanations      map[string]string                  `json:"worker_explanations,omitempty"`
	Submission        *Submission                        `json:"worker_submission,omitempty"`
	SubmissionReceipt *gate.Report                       `json:"worker_receipt,omitempty"`
	VerifiedSteps     map[string]map[string]bool         `json:"verified_steps,omitempty"`
}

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
	m.history = f
	for _, t := range m.tasks {
		if t.contract != nil {
			contract := t.contract.WithoutProbes()
			t.contract = &contract
			t.systemPrompt = topology.StripTaskPromptProbes(t.systemPrompt)
			t.scope = t.contract.Scope()
		}
		if t.Status.Active() {
			t.invalidateSubmission()
			t.Status, t.Phase, t.CurrentTool = Failed, "", ""
			t.FinishedAt = time.Now()
			t.Error = "Gateway exited before this round finished"
			m.transition(t, t.Error)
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
			if t.Round != record.Task.Round {
				t.actions = nil
			}
			t.Snapshot = *record.Task
			if len(t.NodeIDs) == 0 && t.NodeID != "" {
				t.NodeIDs = []string{t.NodeID}
			}
			t.explanations, t.submission = record.Explanations, record.Submission
			t.approvedProbes = record.ApprovedProbes
			t.submissionReceipt = record.SubmissionReceipt
			t.verifiedSteps = record.VerifiedSteps
			t.permissionMode, t.maxTurns, t.systemPrompt = record.PermissionMode, record.MaxTurns, record.SystemPrompt
			t.key = workdirKey(t.Workdir)
			t.workspace, t.contract, t.report, t.conflict = record.Workspace, record.Contract, record.Report, record.Conflict
			if t.report != nil && !t.report.CheckedAt.IsZero() {
				t.receipt = t.report
			}
			if t.workspace != nil {
				t.key = workdirKey(t.workspace.RunDir)
			}
		}
		t.Revision = record.Event.Sequence
		t.events.add(record.Event)
		if len(record.Dispositions) > 0 {
			if t.dispositions == nil {
				t.dispositions = make(map[string]gate.WarningDisposition)
			}
			maps.Copy(t.dispositions, record.Dispositions)
		}
	}
}

func (m *Manager) persist(t *task, event Event, saveSnapshot bool) {
	if m.history == nil {
		return
	}
	record := historyRecord{ID: t.ID, Event: event}
	if saveSnapshot {
		s := t.snapshot()
		record.Task = &s
		record.PermissionMode, record.MaxTurns, record.SystemPrompt = t.permissionMode, t.maxTurns, t.systemPrompt
		record.Workspace, record.Contract, record.Report, record.Conflict = t.workspace, t.contract, t.report, t.conflict
		record.Explanations, record.Submission = t.explanations, t.submission
		record.ApprovedProbes = t.approvedProbes
		record.SubmissionReceipt = t.submissionReceipt
		record.VerifiedSteps = t.verifiedSteps
	}
	if err := m.writeHistory(record); err != nil {
		slog.Error("write history", "error", err)
	}
}

func (m *Manager) writeHistory(record historyRecord) error {
	if m.historyErr != nil || m.history == nil {
		return m.historyErr
	}
	if err := json.NewEncoder(m.history).Encode(record); err != nil {
		m.historyErr = fmt.Errorf("write task history: %w", err)
		_ = m.history.Close()
		m.history = nil
		return m.historyErr
	}
	return nil
}

func (m *Manager) persistDispositions(t *task, dispositions map[string]gate.WarningDisposition) error {
	event := Event{Sequence: t.Revision + 1, Time: time.Now(), Round: t.Round, Kind: "warnings",
		Summary: "warning dispositions recorded"}
	if err := m.writeHistory(historyRecord{ID: t.ID, Event: event, Dispositions: dispositions}); err != nil {
		return err
	}
	if t.dispositions == nil {
		t.dispositions = make(map[string]gate.WarningDisposition)
	}
	maps.Copy(t.dispositions, dispositions)
	t.Revision = event.Sequence
	t.events.add(event)
	m.broadcast()
	return nil
}
