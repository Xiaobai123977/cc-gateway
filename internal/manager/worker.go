package manager

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
)

const workerHookSettings = `{"permissions":{"deny":["mcp__cc-gateway__*"]},"hooks":{"PreToolUse":[{"matcher":"Edit|Write|NotebookEdit","hooks":[{"type":"command","command":"\"$CC_GATEWAY_BIN\" worker check-hook","timeout":10}]}]}}`
const workerDenySettings = `{"permissions":{"deny":["mcp__cc-gateway__*"]}}`

func nonIsolatedSettings() (string, error) {
	file, err := os.CreateTemp("", "cc-worker-settings-*.json")
	if err != nil {
		return "", err
	}
	name := filepath.Clean(file.Name())
	_, err = file.WriteString(workerDenySettings)
	if err := errors.Join(err, file.Close()); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func workerProtocol() string {
	bash, ps := runner.WorkerCommands()
	return "Gateway worker protocol. Use the prefix for your shell:\nBash: " + bash + "\nPowerShell: " + ps +
		workerTopologyProtocol +
		"\nWork only in your assigned worktree. Use its files and the worker CLI's stdout and stderr to resolve findings. Do not inspect the gateway installation, source, or data directories. Before editing outside the planned file scope within the worktree, append explain --file PATH --reason REASON. Explain soft warnings by ID. Run submit and resolve its findings before ending. Do not use the cc-gateway MCP tools or merge into the base branch." +
		workerCLISyntax
}

func nonIsolatedWorkerProtocol() string {
	bash, ps := runner.WorkerCommands()
	return "Gateway worker protocol. Use the prefix for your shell:\nBash: " + bash + "\nPowerShell: " + ps +
		workerTopologyProtocol +
		"\nWork only in the target repository. This task has no edit-scope hook. Do not inspect the gateway installation, source, or data directories. Run worker submit before ending. Resolve hard findings and explain each remaining soft warning with worker explain --warning ID --reason REASON, then submit again. Do not call cc-gateway MCP tools directly." +
		workerCLISyntax
}

const workerTopologyProtocol = "\nUse worker topology for shallow navigation, indexed lookups and paginated coverage gaps. Use source_file or suggested_shard to read and edit the specific topology file. Do not bulk-read the leaves directory. Reading source files in the assigned repository is unrestricted. In leaf mode, keep readable Chinese names, summaries and real flow edges for architecture nodes. Under modules, code leaves use file names, symbols or line intervals directly; omit prose summaries and descriptions, and add edges only for real flows. When investigating or changing external dependencies, versions, DLLs, or runtime prerequisites, query with worker topology --mode deps and maintain .cc-topology/dependencies.json."

const workerCLISyntax = `
CLI syntax:
- worker topology --mode shallow|node|lookup|coverage|deps|schema [--node-id ID | --node-ids A,B] [--path P] [--symbol S] [--query Q]
- worker explain --file REL_PATH --reason TEXT   (or --warning ID --reason TEXT)
- worker submit [--reason ID=TEXT ...]
Implicitly allowed without explain --file: same-package test files (*_test.go) and .cc-topology/probe.json (legacy: .cc-probe.json).
`

type WorkerReason struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type Submission struct {
	Submitted    bool           `json:"submitted"`
	VerifyStatus string         `json:"verify_status"`
	Unresolved   bool           `json:"has_unresolved_warnings"`
	TreeHash     string         `json:"tree_hash,omitempty"`
	Reasons      []WorkerReason `json:"worker_reasons"`
}

// ConfigureWorker sets the private worker endpoint before serving requests.
func (m *Manager) ConfigureWorker(url, bin string) {
	m.workerURL, m.workerBin = url, bin
	m.workerPaths = nil
	data, err := filepath.Abs(filepath.Dir(m.verifyLogs))
	if err == nil {
		m.workerPaths = append(m.workerPaths, maskWorkerPath(data, "<gateway-data>"))
	}
	if bin == "" {
		return
	}
	install := filepath.Dir(bin)
	if install != filepath.Dir(install) {
		m.workerPaths = append(m.workerPaths, maskWorkerPath(install, "<gateway-install>"))
	}
	// Development builds may run directly from a checkout or its dist directory.
	for dir := install; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			m.workerPaths = append(m.workerPaths, maskWorkerPath(dir, "<gateway-source>"))
			break
		}
	}
}

type workerPathMask struct {
	pattern *regexp.Regexp
	label   string
}

func maskWorkerPath(path, label string) workerPathMask {
	pattern := regexp.QuoteMeta(path)
	if runtime.GOOS == "windows" {
		slashPath := filepath.ToSlash(path)
		parts := strings.Split(slashPath, "/")
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		pattern = `(?i)` + strings.Join(parts, `[\\/]+`)
		if len(slashPath) > 2 && slashPath[1:3] == ":/" {
			pattern = `(?:` + pattern + `|(?i)/` + regexp.QuoteMeta(slashPath[:1]+slashPath[2:]) + `)`
		}
	}
	// Keep following diagnostic text intact when a path is unquoted.
	pattern += `(?:[\\/][^\s"'<>|,:]*)?`
	return workerPathMask{regexp.MustCompile(pattern), label}
}

func (m *Manager) WorkerDiagnostic(text string) string {
	for _, mask := range m.workerPaths {
		text = mask.pattern.ReplaceAllLiteralString(text, mask.label)
	}
	return text
}

func (m *Manager) workerTask(id, token string) (*task, error) {
	t := m.tasks[id]
	if t == nil || t.current == nil || t.Status != Running || t.current.ctx.Err() != nil || m.closing ||
		token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(t.current.workerToken)) != 1 {
		return nil, ErrWorkerAccess
	}
	return t, nil
}

var ErrWorkerAccess = errors.New("worker credentials are invalid or the round has ended")

func (t *task) invalidateSubmission() {
	t.Submitted, t.submission = false, nil
	if t.PRStatus == "submitted" {
		t.PRStatus = "unmerged"
	}
}

func workerPath(root, cwd, name string) (string, error) {
	if !filepath.IsAbs(name) {
		name = filepath.Join(cwd, filepath.FromSlash(name))
	}
	rel, err := filepath.Rel(root, name)
	rel = filepath.ToSlash(rel)
	if err != nil || !topology.ValidateRelative(rel) {
		return "", errors.New("worker file must be inside its worktree")
	}
	// Check existing ancestors too, including a link whose final file does not exist yet.
	for p := name; workdirKey(p) != workdirKey(root); p = filepath.Dir(p) {
		if target, err := filepath.EvalSymlinks(p); err == nil {
			resolved, err := filepath.Rel(root, target)
			if err != nil || resolved == ".." || strings.HasPrefix(resolved, ".."+string(os.PathSeparator)) {
				return "", errors.New("worker file resolves outside its worktree")
			}
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return rel, nil
}

func (m *Manager) CheckWorkerPath(id, token, cwd, name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.workerTask(id, token)
	if err != nil {
		return "", err
	}
	if t.workspace == nil {
		return "", nil
	}
	rel, err := workerPath(t.workspace.Path, cwd, name)
	if err != nil {
		return "", err
	}
	if t.scope.Contains(rel) || t.explanations["file:"+rel] != "" {
		return "", nil
	}
	return rel, nil
}

func (m *Manager) ExplainWorker(id, token, file, warning, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.workerTask(id, token)
	if err != nil {
		return err
	}
	if t.busy || (file == "") == (warning == "") {
		return errors.New("provide exactly one file or warning while the worker is not submitting")
	}
	key := "warning:" + warning
	if file != "" {
		if t.workspace == nil {
			return errors.New("file explanations require an isolated task; use --warning for gate findings")
		}
		rel, err := workerPath(t.workspace.Path, t.workspace.Path, file)
		if err != nil {
			return err
		}
		key = "file:" + rel
	} else if !validWarningID(warning) {
		return errors.New("invalid warning ID")
	}
	return m.storeExplanations(t, map[string]string{key: reason})
}

func validWarningID(id string) bool {
	return len(id) == 16 && strings.Trim(id, "0123456789abcdef") == ""
}

func (m *Manager) storeExplanations(t *task, pending map[string]string) error {
	if len(pending) == 0 {
		return nil
	}
	reasons := maps.Clone(t.explanations)
	if reasons == nil {
		reasons = make(map[string]string)
	}
	for key, value := range pending {
		reason := strings.TrimSpace(value)
		if reason == "" || len(reason) > 4096 || strings.ContainsRune(reason, 0) {
			return errors.New("provide a nonempty reason of at most 4096 bytes")
		}
		reasons[key] = reason
	}
	if len(reasons) > 256 {
		return errors.New("a task accepts at most 256 explanations")
	}
	before, submitted, submission, status := t.explanations, t.Submitted, t.submission, t.PRStatus
	t.explanations = reasons
	t.invalidateSubmission()
	m.transition(t, "worker explanation recorded")
	if m.historyErr != nil {
		t.explanations, t.Submitted, t.submission, t.PRStatus = before, submitted, submission, status
	}
	return m.historyErr
}

func workerMechanical(w gate.Warning) bool {
	switch w.Code {
	case "verify_failed", "verify_skipped", "orphan_code", "git_merge_conflict":
		return true
	}
	return false
}

func (m *Manager) SubmitWorker(ctx context.Context, id, token string, reasons map[string]string) (gate.Report, *Submission, error) {
	m.mu.Lock()
	t, err := m.workerTask(id, token)
	if err != nil {
		m.mu.Unlock()
		return gate.Report{}, nil, err
	}
	if t.busy {
		m.mu.Unlock()
		return gate.Report{}, nil, errors.New("a worker submission is already running")
	}
	pending := make(map[string]string, len(reasons))
	for id, reason := range reasons {
		if !validWarningID(id) {
			m.mu.Unlock()
			return gate.Report{}, nil, fmt.Errorf("invalid warning ID %q", id)
		}
		pending["warning:"+id] = reason
	}
	if err := m.storeExplanations(t, pending); err != nil {
		m.mu.Unlock()
		return gate.Report{}, nil, err
	}
	t.busy = true
	m.workers.Add(1)
	r := t.current
	done := make(chan struct{})
	r.submitDone = done
	ctx, cancel := context.WithCancel(ctx)
	t.reviewCancel = cancel
	m.mu.Unlock()
	defer close(done)
	defer m.finishReview(t)
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	diff, report, err := m.runGate(ctx, t, VerifyOptions{})

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, access := m.workerTask(id, token); access != nil {
		t.verification = nil
		return report, nil, access
	}
	if err != nil {
		t.verification = nil
		t.invalidateSubmission()
		m.transition(t, "worker submission interrupted")
		return report, nil, err
	}
	submission := &Submission{Submitted: true, VerifyStatus: report.VerifyStatus, TreeHash: report.TreeHash, Reasons: []WorkerReason{}}
	submission.Submitted = len(report.HardErrors) == 0 && len(report.BlockingDebt) == 0 && report.VerifyStatus != "failed"
	for i := range report.Warnings {
		w := &report.Warnings[i]
		if w.Status == "handled" {
			continue
		}
		if workerMechanical(*w) {
			submission.Submitted = false
			continue
		}
		w.WorkerReason = t.explanations["warning:"+w.ID]
		if w.WorkerReason == "" && w.Code == "out_of_scope_edit" {
			w.WorkerReason = t.explanations["file:"+w.Target]
		}
		if w.WorkerReason == "" {
			submission.Submitted = false
			continue
		}
		submission.Reasons = append(submission.Reasons, WorkerReason{ID: w.ID, Path: w.Target, Reason: w.WorkerReason})
	}
	submission.Unresolved = !submission.Submitted
	t.report, t.receipt, t.conflict, t.verification = &report, &report, diff.Conflict, nil
	t.Submitted, t.submission = submission.Submitted, submission
	t.PRStatus = reviewStatus(report)
	if t.Submitted {
		t.PRStatus = "submitted"
		t.submissionReceipt = &report
	}
	m.transition(t, "worker submission: "+t.PRStatus)
	if m.historyErr != nil {
		t.invalidateSubmission()
		t.PRStatus = reviewStatus(report)
		return report, nil, m.historyErr
	}
	return report, submission, nil
}

func (t *task) workerReasons(report *gate.Report, explicit []DispositionRequest, approve bool) []DispositionRequest {
	if t.submission == nil || t.submission.TreeHash == "" || t.submission.TreeHash != report.TreeHash {
		return explicit
	}
	for i := range report.Warnings {
		w := &report.Warnings[i]
		for _, reason := range t.submission.Reasons {
			if w.ID == reason.ID && !workerMechanical(*w) {
				w.WorkerReason = reason.Reason
				if approve && w.Status == "open" && t.submission.Submitted && !slices.ContainsFunc(explicit, func(req DispositionRequest) bool { return req.WarningID == w.ID }) {
					explicit = append(explicit, DispositionRequest{WarningID: w.ID, Action: "ignore", Reason: reason.Reason})
				}
				break
			}
		}
	}
	return explicit
}
