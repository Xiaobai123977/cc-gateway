package manager

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/topology"
)

const probeWarningTarget = "anchor:alpha:a.go#Missing"
const probeReason = "Alpha is provided by an optional build that is absent in this fixture."

func TestDirectoryProbeApprovalMergesAndStaysLocal(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	repo := repoFixture(t, false)
	if err := os.MkdirAll(filepath.Join(repo, topology.LeavesDir), 0700); err != nil {
		t.Fatal(err)
	}
	const alpha = topology.LeavesDir + "/alpha.json"
	const beta = topology.LeavesDir + "/beta.json"
	put(t, repo, topology.DirJSONFile, `{"nodes":[{"id":"alpha","name":"Alpha","summary":"First"},{"id":"beta","name":"Beta","summary":"Second"}],"edges":[{"from":"alpha-code","to":"beta-code","direction":"roundtrip"}]}`)
	const own = `{"parent":"alpha","nodes":[{"id":"alpha-code","name":"Alpha","summary":"First implementation","code_anchors":[{"path":"a.go","symbols":["Alpha"]}]}]}`
	const peer = `{"parent":"beta","nodes":[{"id":"beta-code","name":"Beta","summary":"Second implementation","code_anchors":[{"path":"b.go","symbols":["Beta"]}]}]}`
	put(t, repo, alpha, own)
	put(t, repo, beta, peer)
	put(t, repo, topology.DirProbeJSONFile, `{"nodes":{"alpha":{"status":"probed","note":"preserved"}}}`)
	gitTest(t, repo, "add", "-A")
	gitTest(t, repo, "commit", "-m", "directory layout")
	task := isolated(t, m, ctx, repo, "alpha")
	doneRound(t, m, ctx, task, nextRun(t, ctx, executor))
	put(t, task.WorktreePath, alpha, strings.Replace(own, `["Alpha"]`, `["Missing"]`, 1))
	verified, err := m.Verify(ctx, task.ID, VerifyOptions{})
	if err != nil || verified.OpenWarningCount != 1 {
		t.Fatalf("expected missing symbol: %+v %v", verified, err)
	}
	warning := verified.Warnings[0]
	merged, err := m.MergeWithOptions(ctx, task.ID, "", MergeOptions{Cleanup: true,
		Dispositions: []DispositionRequest{{WarningID: warning.ID, Action: "ignore", Reason: probeReason}}})
	if err != nil || merged.Status != "merged" {
		t.Fatalf("merge approval: %+v %v", merged, err)
	}
	doc := topology.LoadProbeDocument(repo)
	if doc.Nodes["alpha"] == nil || doc.Nodes["alpha"].Note != "preserved" ||
		doc.Warnings[warning.ID].Fingerprint != warning.Fingerprint ||
		!strings.Contains(gitTest(t, repo, "show", "HEAD:"+topology.DirProbeJSONFile), warning.ID) {
		t.Fatalf("approval ledger: %+v", doc)
	}
	peerTask := isolated(t, m, ctx, repo, "beta")
	doneRound(t, m, ctx, peerTask, nextRun(t, ctx, executor))
	put(t, peerTask.WorktreePath, beta, strings.Replace(peer, "Second implementation", "Updated summary", 1))
	verified, err = m.Verify(ctx, peerTask.ID, VerifyOptions{})
	if err != nil || verified.OpenWarningCount != 0 || len(verified.Warnings) != 1 ||
		verified.Warnings[0].Fingerprint != warning.Fingerprint {
		t.Fatalf("unrelated shard invalidated waiver: %+v %v", verified, err)
	}
	if err := m.Cleanup(ctx, peerTask.ID, true); err != nil {
		t.Fatal(err)
	}
}

func editProbeTopology(t *testing.T, dir, before, after string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, topology.JSONFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), before) {
		t.Fatalf("topology does not contain %q", before)
	}
	put(t, dir, topology.JSONFile, strings.ReplaceAll(string(data), before, after))
}

func probeMergeFixture(t *testing.T) (*Manager, mockRunner, context.Context, string, gate.Warning) {
	t.Helper()
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	put(t, dir, topology.ProbeJSONFile, `{"nodes":{"alpha":{"status":"probed","note":"Original probe evidence"}}}`)
	gitTest(t, dir, "add", topology.ProbeJSONFile)
	gitTest(t, dir, "commit", "-m", "keep probe note")
	snapshot := isolated(t, m, ctx, dir, "alpha")
	doneRound(t, m, ctx, snapshot, nextRun(t, ctx, executor))
	editProbeTopology(t, snapshot.WorktreePath, `"Alpha"`, `"Missing"`)
	result, err := m.Verify(ctx, snapshot.ID, VerifyOptions{})
	if err != nil || len(result.HardErrors) != 0 || result.OpenWarningCount != 1 || result.Warnings[0].Target != probeWarningTarget {
		t.Fatalf("expected one missing symbol: %+v, %v", result, err)
	}
	warning := result.Warnings[0]
	merged, err := m.MergeWithOptions(ctx, snapshot.ID, "", MergeOptions{Cleanup: true,
		Dispositions: []DispositionRequest{{WarningID: warning.ID, Action: "ignore", Reason: probeReason}}})
	if err != nil || merged.Status != "merged" || !merged.Cleaned || merged.Gate.TreeHash == result.TreeHash ||
		gitTest(t, dir, "rev-parse", "HEAD^{tree}") != merged.Gate.TreeHash {
		t.Fatalf("merge with waiver: %+v, %v", merged, err)
	}
	doc := topology.LoadProbeDocument(dir)
	stored := doc.Warnings[warning.ID]
	if len(doc.Warnings) != 1 || stored.Fingerprint != warning.Fingerprint || stored.Fingerprint == "" ||
		stored.Actor != "main_agent" || stored.Reason != probeReason || stored.HandledAt.IsZero() ||
		doc.Nodes["alpha"].Note != "Original probe evidence" {
		t.Fatalf("merged probe document: %+v", doc)
	}
	return m, executor, ctx, dir, warning
}

func TestProbeWarningWaiverPersistsAndReusesAcrossTasks(t *testing.T) {
	t.Parallel()
	m, executor, ctx, dir, original := probeMergeFixture(t)
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	snapshot := isolated(t, m, ctx, dir, "beta")
	run := nextRun(t, ctx, executor)
	put(t, snapshot.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 2 }\n")
	editProbeTopology(t, snapshot.WorktreePath, "Second function", "Returns two")
	report, submission, err := m.SubmitWorker(ctx, snapshot.ID, run.req.WorkerToken, nil)
	if err != nil || submission == nil || !submission.Submitted || len(submission.Reasons) != 0 || !report.Passed ||
		report.OpenWarningCount != 0 || len(report.Warnings) != 1 || report.Warnings[0].ID != original.ID ||
		report.Warnings[0].Fingerprint != original.Fingerprint || report.Warnings[0].Disposition.Reason != probeReason {
		t.Fatalf("expected existing waiver without new explanation: %+v, %+v, %v", report, submission, err)
	}
	doneRound(t, m, ctx, snapshot, run)
	merged, err := m.MergeWithOptions(ctx, snapshot.ID, "", MergeOptions{Cleanup: true})
	if err != nil || merged.Status != "merged" || len(merged.HandledWarnings) != 1 {
		t.Fatalf("unrelated merge: %+v, %v", merged, err)
	}
}

func TestProbeWarningWaiverExpiresOnLocalChange(t *testing.T) {
	t.Parallel()
	m, executor, ctx, dir, original := probeMergeFixture(t)
	snapshot := isolated(t, m, ctx, dir, "alpha")
	doneRound(t, m, ctx, snapshot, nextRun(t, ctx, executor))
	put(t, snapshot.WorktreePath, "a.go", "package example\n\nfunc Alpha() int { return 3 }\n")
	editProbeTopology(t, snapshot.WorktreePath, "Second function", "Other node changed")
	base := gitTest(t, dir, "rev-parse", "HEAD")
	blocked, err := m.MergeWithOptions(ctx, snapshot.ID, "", MergeOptions{})
	if err != nil || blocked.Status != "warnings_open" || len(blocked.OpenWarnings) != 1 ||
		gitTest(t, dir, "rev-parse", "HEAD") != base {
		t.Fatalf("expected blocked merge: %+v, %v", blocked, err)
	}
	opened := blocked.OpenWarnings[0]
	if opened.ID != original.ID || opened.Fingerprint == original.Fingerprint || !opened.WaiverExpired() || opened.Status != "open" {
		t.Fatalf("expected reopened waiver: %+v", opened)
	}
	merged, err := m.MergeWithOptions(ctx, snapshot.ID, "", MergeOptions{Cleanup: true,
		Dispositions: []DispositionRequest{{WarningID: opened.ID, Action: "ignore", Reason: "Rechecked the updated source."}}})
	if err != nil || merged.Status != "merged" {
		t.Fatalf("merge after fresh approval: %+v, %v", merged, err)
	}
	updated := topology.LoadProbeDocument(dir).Warnings[opened.ID]
	if updated.Fingerprint != opened.Fingerprint || updated.Reason != "Rechecked the updated source." {
		t.Fatalf("expected refreshed waiver: %+v", updated)
	}
}

func TestLeafCoverageWaiverPersistsAndExpiresOnFileEdit(t *testing.T) {
	t.Parallel()
	m, executor, ctx := fixture(t, "")
	m.ConfigureWorker("http://127.0.0.1:8000", "cc-gateway")
	dir := repoFixture(t, true)
	const source = "package example\n\nfunc Alpha() int { return 1 }\n\nfunc legacy() int { return 1 }\n"
	const target = "unowned_lines:a.go:5-5"
	const reason = "The legacy helper is staying in place until its callers can be split out together."
	first := isolated(t, m, ctx, dir, "alpha")
	run := nextRun(t, ctx, executor)
	put(t, first.WorktreePath, "a.go", source)
	editProbeTopology(t, first.WorktreePath, `"nodes":`, "\"granularity\": \"leaf\",\n  \"nodes\":")
	report, submission, err := m.SubmitWorker(ctx, first.ID, run.req.WorkerToken, nil)
	if err != nil || submission == nil || submission.Submitted || report.OpenWarningCount != 1 || len(report.Warnings) != 1 ||
		report.Warnings[0].Target != target || !report.Warnings[0].Persistable() {
		t.Fatalf("expected one unexplained leaf gap: %+v, %+v, %v", report, submission, err)
	}
	original := report.Warnings[0]
	if err := m.ExplainWorker(first.ID, run.req.WorkerToken, "", original.ID, reason); err != nil {
		t.Fatal(err)
	}
	report, submission, err = m.SubmitWorker(ctx, first.ID, run.req.WorkerToken, nil)
	if err != nil || submission == nil || !submission.Submitted || len(submission.Reasons) != 1 ||
		submission.Reasons[0].ID != original.ID || submission.Reasons[0].Reason != reason || report.Passed ||
		len(topology.LoadProbeDocument(first.WorktreePath).Warnings) != 0 {
		t.Fatalf("worker reason must not approve the warning on its own: %+v, %+v, %v", report, submission, err)
	}
	doneRound(t, m, ctx, first, run)
	merged, err := m.MergeWithOptions(ctx, first.ID, "", MergeOptions{Cleanup: true, ApproveWorkerReasons: true})
	if err != nil || merged.Status != "merged" || len(merged.HandledWarnings) != 1 || !merged.Cleaned {
		t.Fatalf("merge with main-agent approval: %+v, %v", merged, err)
	}
	ledger := topology.LoadProbeDocument(dir)
	stored := ledger.Warnings[original.ID]
	if len(ledger.Warnings) != 1 || stored.Target != target || stored.Fingerprint != original.Fingerprint ||
		stored.Reason != reason || stored.Actor != "main_agent" || stored.HandledAt.IsZero() {
		t.Fatalf("expected a persisted leaf waiver: %+v", ledger)
	}

	unrelated := isolated(t, m, ctx, dir, "beta")
	run = nextRun(t, ctx, executor)
	put(t, unrelated.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 2 }\n")
	editProbeTopology(t, unrelated.WorktreePath, "Second function", "Returns two")
	report, submission, err = m.SubmitWorker(ctx, unrelated.ID, run.req.WorkerToken, nil)
	if err != nil || submission == nil || !submission.Submitted || len(submission.Reasons) != 0 || !report.Passed ||
		report.OpenWarningCount != 0 || len(report.Warnings) != 1 || report.Warnings[0].ID != original.ID ||
		report.Warnings[0].Fingerprint != stored.Fingerprint || report.Warnings[0].Status != "handled" {
		t.Fatalf("unrelated edit lost its inherited waiver: %+v, %+v, %v", report, submission, err)
	}
	doneRound(t, m, ctx, unrelated, run)
	merged, err = m.MergeWithOptions(ctx, unrelated.ID, "", MergeOptions{Cleanup: true})
	if err != nil || merged.Status != "merged" || topology.LoadProbeDocument(dir).Warnings[original.ID] != stored {
		t.Fatalf("unrelated merge changed the ledger: %+v, %v", merged, err)
	}

	changed := isolated(t, m, ctx, dir, "alpha")
	run = nextRun(t, ctx, executor)
	put(t, changed.WorktreePath, "a.go", strings.Replace(source, "legacy() int { return 1 }", "legacy() int { return 2 }", 1))
	editProbeTopology(t, changed.WorktreePath, "First function", "Contains a legacy helper")
	report, submission, err = m.SubmitWorker(ctx, changed.ID, run.req.WorkerToken, nil)
	if err != nil || submission == nil || submission.Submitted || report.Passed || report.OpenWarningCount != 1 || len(report.Warnings) != 1 {
		t.Fatalf("local edit did not reopen the gap on submit: %+v, %+v, %v", report, submission, err)
	}
	opened := report.Warnings[0]
	if opened.ID != original.ID || opened.Target != target || !opened.Persistable() || opened.Fingerprint == stored.Fingerprint || !opened.WaiverExpired() {
		t.Fatalf("expected original warning ID with a fresh fingerprint: %+v", opened)
	}
	doneRound(t, m, ctx, changed, run)
	base := gitTest(t, dir, "rev-parse", "HEAD")
	blocked, err := m.MergeWithOptions(ctx, changed.ID, "", MergeOptions{})
	if err != nil || blocked.Status != "warnings_open" || len(blocked.OpenWarnings) != 1 || blocked.OpenWarnings[0].ID != original.ID ||
		!blocked.OpenWarnings[0].WaiverExpired() || gitTest(t, dir, "rev-parse", "HEAD") != base {
		t.Fatalf("expired waiver did not block merge: %+v, %v", blocked, err)
	}
}

func TestProbeWarningPrunedWhenFixed(t *testing.T) {
	m, executor, ctx, dir, _ := probeMergeFixture(t)
	snapshot := isolated(t, m, ctx, dir, "alpha")
	doneRound(t, m, ctx, snapshot, nextRun(t, ctx, executor))
	editProbeTopology(t, snapshot.WorktreePath, `"Missing"`, `"Alpha"`)
	merge, err := m.MergeWithOptions(ctx, snapshot.ID, "", MergeOptions{Cleanup: true})
	if err != nil || merge.Status != "merged" || len(merge.Gate.Warnings) != 0 {
		t.Fatalf("merge fix: %+v, %v", merge, err)
	}
	doc := topology.LoadProbeDocument(dir)
	if len(doc.Warnings) != 0 || doc.Nodes["alpha"].Note != "Original probe evidence" {
		t.Fatalf("expected existing notes without the fixed waiver: %+v", doc)
	}
}

func TestProbeWarningCannotBeApprovedByEditingCandidateLedger(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	snapshot := isolated(t, m, ctx, dir, "alpha")
	doneRound(t, m, ctx, snapshot, nextRun(t, ctx, executor))
	editProbeTopology(t, snapshot.WorktreePath, `"Alpha"`, `"Missing"`)
	verified, err := m.Verify(ctx, snapshot.ID, VerifyOptions{})
	if err != nil || verified.OpenWarningCount != 1 {
		t.Fatalf("verify: %+v, %v", verified, err)
	}
	warning := verified.Warnings[0]
	if err := topology.SaveProbeDocumentAt(snapshot.WorktreePath, topology.ProbeJSONFile, topology.ProbeDocument{Warnings: map[string]topology.ProbeWarning{
		warning.ID: {Code: warning.Code, Target: warning.Target, Action: "ignore", Reason: probeReason,
			Actor: "main_agent", Fingerprint: warning.Fingerprint, HandledAt: time.Now().UTC()},
	}}); err != nil {
		t.Fatal(err)
	}
	blocked, err := m.MergeWithOptions(ctx, snapshot.ID, "", MergeOptions{})
	if err != nil || blocked.Status != "warnings_open" || len(blocked.OpenWarnings) != 1 || blocked.OpenWarnings[0].ID != warning.ID {
		t.Fatalf("candidate ledger bypassed approval: %+v, %v", blocked, err)
	}
}

func TestProbeWaiverRecheckedWhenBaseAdvances(t *testing.T) {
	m, executor, ctx, dir, original := probeMergeFixture(t)
	snapshot := isolated(t, m, ctx, dir, "beta")
	doneRound(t, m, ctx, snapshot, nextRun(t, ctx, executor))
	put(t, snapshot.WorktreePath, "b.go", "package example\n\nfunc Beta() int { return 2 }\n")
	editProbeTopology(t, snapshot.WorktreePath, "Second function", "Returns two")
	put(t, dir, "a.go", "package example\n\nfunc Alpha() int { return 3 }\n")
	gitTest(t, dir, "commit", "-am", "upstream anchor content changed")
	head := gitTest(t, dir, "rev-parse", "HEAD")
	blocked, err := m.MergeWithOptions(ctx, snapshot.ID, "", MergeOptions{})
	if err != nil || blocked.Status != "warnings_open" || len(blocked.OpenWarnings) != 1 ||
		blocked.OpenWarnings[0].ID != original.ID || !blocked.OpenWarnings[0].WaiverExpired() ||
		gitTest(t, dir, "rev-parse", "HEAD") != head {
		t.Fatalf("advanced base did not reopen waiver: %+v, %v", blocked, err)
	}
}

func TestMergeBlocksNewAnchorFailureOnAdvancedBase(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	const source = "package example\n\nfunc Alpha() int { return 1 }\n"
	put(t, dir, "a.go", source+"\nfunc LegacyAlpha() {}\n")
	gitTest(t, dir, "commit", "-am", "add an unanchored symbol")

	snapshot := isolated(t, m, ctx, dir, "alpha")
	doneRound(t, m, ctx, snapshot, nextRun(t, ctx, executor))
	tree, err := topology.Load(snapshot.WorktreePath)
	if err != nil {
		t.Fatal(err)
	}
	tree.Nodes[0].Anchors[0].Symbols = append(tree.Nodes[0].Anchors[0].Symbols, "LegacyAlpha")
	data, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	put(t, snapshot.WorktreePath, topology.JSONFile, string(data)+"\n")
	if report, err := m.Verify(ctx, snapshot.ID, VerifyOptions{}); err != nil || !report.Passed || len(report.Warnings) != 0 {
		t.Fatalf("task tree should pass before merging: %+v, %v", report, err)
	}

	put(t, dir, "a.go", source)
	gitTest(t, dir, "commit", "-am", "remove the unanchored symbol upstream")
	base := gitTest(t, dir, "rev-parse", "HEAD")
	if _, report, err := gate.ReviewTopology(ctx, dir, "", nil, []string{"a.go", "b.go"}); err != nil || !report.Passed {
		t.Fatalf("advanced base should pass on its own: %+v, %v", report, err)
	}

	blocked, err := m.MergeWithOptions(ctx, snapshot.ID, "", MergeOptions{})
	if err != nil || blocked.Status != "warnings_open" || blocked.Stage != "static" || blocked.Gate == nil || blocked.Gate.Passed ||
		blocked.Gate.OpenWarningCount != 1 || len(blocked.HardErrors) != 0 || len(blocked.OpenWarnings) != 1 ||
		gitTest(t, dir, "rev-parse", "HEAD") != base {
		t.Fatalf("new failure on merge tree was not blocked: %+v, %v", blocked, err)
	}
	if warning := blocked.OpenWarnings[0]; warning.Code != "topology_quality" || warning.Status != "open" ||
		warning.Target != "anchor:alpha:a.go#LegacyAlpha" || warning.Disposition != nil {
		t.Fatalf("unexpected merge finding: %+v", warning)
	}
}

func TestParallelProbeApprovalsMergeByWarningID(t *testing.T) {
	m, executor, ctx := fixture(t, "")
	dir := repoFixture(t, true)
	put(t, dir, topology.ProbeJSONFile, `{"nodes":{"alpha":{"status":"probed","note":"Original probe evidence"}}}`)
	gitTest(t, dir, "add", topology.ProbeJSONFile)
	gitTest(t, dir, "commit", "-m", "keep probe note")
	first := isolated(t, m, ctx, dir, "alpha")
	doneRound(t, m, ctx, first, nextRun(t, ctx, executor))
	second := isolated(t, m, ctx, dir, "beta")
	doneRound(t, m, ctx, second, nextRun(t, ctx, executor))
	editProbeTopology(t, first.WorktreePath, `"Alpha"`, `"Missing"`)
	editProbeTopology(t, second.WorktreePath, `"Beta"`, `"Deferred"`)

	secondReview, err := m.Verify(ctx, second.ID, VerifyOptions{})
	if err != nil || secondReview.OpenWarningCount != 1 {
		t.Fatalf("second review: %+v, %v", secondReview, err)
	}
	secondWarning := secondReview.Warnings[0]
	approved, err := m.Verify(ctx, second.ID, VerifyOptions{Dispositions: dispositionsFor(secondReview.Warnings)})
	if err != nil || !approved.Passed || len(topology.LoadProbeDocument(second.WorktreePath).Warnings) != 0 {
		t.Fatalf("isolated approval should stay on the reviewed task until merge: %+v, %v", approved, err)
	}
	firstMerge, err := mergeAcknowledged(t, m, ctx, first.ID, true)
	if err != nil || firstMerge.Status != "merged" || len(firstMerge.HandledWarnings) != 1 {
		t.Fatalf("first merge: %+v, %v", firstMerge, err)
	}
	secondMerge, err := m.MergeWithOptions(ctx, second.ID, "", MergeOptions{Cleanup: true})
	if err != nil || secondMerge.Status != "merged" || secondMerge.Gate.TreeHash != gitTest(t, dir, "rev-parse", "HEAD^{tree}") {
		t.Fatalf("second merge: %+v, %v", secondMerge, err)
	}
	firstWarning := firstMerge.HandledWarnings[0]
	doc := topology.LoadProbeDocument(dir)
	if len(doc.Warnings) != 2 || doc.Warnings[firstWarning.ID].Fingerprint != firstWarning.Fingerprint ||
		doc.Warnings[secondWarning.ID].Fingerprint != secondWarning.Fingerprint ||
		doc.Nodes["alpha"] == nil || doc.Nodes["alpha"].Note != "Original probe evidence" {
		t.Fatalf("parallel approvals or probe note lost: %+v", doc)
	}
}
