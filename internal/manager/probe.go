package manager

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func (m *Manager) committedProbeWarnings(ctx context.Context, repo worktree.Repo, ref string) map[string]topology.ProbeWarning {
	path := topology.ProbeJSONFile
	for _, name := range []string{topology.DirJSONFile, topology.DirYAMLFile} {
		_, err := m.git.ReadFile(ctx, repo, ref, name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil
		}
		path = topology.ProbePathForLayout("directory")
		break
	}
	data, err := m.git.ReadFile(ctx, repo, ref, path)
	if err != nil {
		return nil
	}
	return topology.DecodeProbeDocument(data).Warnings
}

func (m *Manager) syncProbeWarnings(ctx context.Context, t *task, report *gate.Report, tree taskTree) error {
	if len(report.HardErrors) != 0 || report.StaticChecks[2].DurationMS == nil {
		return nil
	}
	doc := topology.LoadProbeDocument(tree.root)
	next := make(map[string]topology.ProbeWarning)
	for _, warning := range report.Warnings {
		if !warning.Persistable() {
			continue
		}
		if stored, ok := doc.Warnings[warning.ID]; ok && stored == t.approvedProbes[warning.ID] &&
			stored.Code == warning.Code && stored.Target == warning.Target {
			next[warning.ID] = stored
		}
		if approved, ok := t.dispositions[warning.ID]; ok && approved.TreeHash == report.TreeHash {
			next[warning.ID] = approvedProbe(warning, approved)
		}
	}
	if maps.Equal(doc.Warnings, next) {
		return nil
	}
	previous := report.TreeHash
	var prior directoryState
	if tree.git {
		if err := m.checkTree(ctx, tree.root, tree.excluded, previous); err != nil {
			return err
		}
	} else {
		var err error
		prior, err = scanDirectory(ctx, tree.root)
		if err != nil {
			return err
		}
		if prior.hash != previous {
			return errors.New("task directory changed before saving probe warnings; retry review")
		}
	}
	doc.Warnings = next
	probePath := topology.ActiveProbePath(tree.root)
	if err := topology.SaveProbeDocumentAt(tree.root, probePath, doc); err != nil {
		return fmt.Errorf("save probe warnings: %w", err)
	}
	current, err := m.probeUpdateTree(ctx, tree, previous, prior, probePath)
	if err != nil {
		return err
	}
	if !maps.Equal(topology.LoadProbeDocument(tree.root).Warnings, next) {
		return errors.New("probe warnings changed while saving; retry review")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	rebound := make(map[string]gate.WarningDisposition)
	for id, disposition := range t.dispositions {
		if disposition.TreeHash == previous {
			disposition.TreeHash = current
			rebound[id] = disposition
		}
	}
	if len(rebound) > 0 {
		if err := m.persistDispositions(t, rebound); err != nil {
			return err
		}
	}
	t.approvedProbes = next
	if t.submission != nil && t.submission.TreeHash == previous {
		submission := *t.submission
		submission.TreeHash = current
		t.submission = &submission
	}
	if t.submissionReceipt != nil && t.submissionReceipt.TreeHash == previous {
		receipt := *t.submissionReceipt
		receipt.TreeHash = current
		t.submissionReceipt = &receipt
	}
	if steps := t.verifiedSteps[previous]; steps != nil {
		t.verifiedSteps[current] = maps.Clone(steps)
	}
	report.TreeHash = current
	report.ApplyDispositions(t.dispositions)
	return nil
}

func (m *Manager) probeUpdateTree(ctx context.Context, tree taskTree, previous string, prior directoryState, probePath string) (string, error) {
	if tree.git {
		current, err := m.git.SnapshotFingerprint(ctx, tree.root, tree.excluded)
		if err != nil {
			return "", err
		}
		paths, err := m.git.ChangedPaths(ctx, worktree.Repo{Root: tree.root}, previous, current)
		if err != nil {
			return "", err
		}
		if len(paths) == 0 {
			return "", fmt.Errorf("%s is not included in the Git snapshot", probePath)
		}
		if slices.Equal(paths, []string{probePath}) {
			return current, nil
		}
	} else {
		current, err := scanDirectory(ctx, tree.root)
		if err != nil {
			return "", err
		}
		if current.withoutProbe == prior.withoutProbe {
			return current.hash, nil
		}
	}
	return "", fmt.Errorf("files other than %s changed while saving probe warnings; retry review", probePath)
}

func approvedProbe(warning gate.Warning, approved gate.WarningDisposition) topology.ProbeWarning {
	return topology.ProbeWarning{Code: warning.Code, Target: warning.Target, Action: approved.Action,
		Reason: approved.Reason, Actor: approved.Actor, Fingerprint: warning.Fingerprint, HandledAt: approved.HandledAt}
}

func (m *Manager) prepareMergedProbeWarnings(ctx context.Context, t *task, report *gate.Report, candidate worktree.MergedTree, base string) (string, error) {
	baseWarnings := m.committedProbeWarnings(ctx, t.workspace.Repo, base)
	doc := topology.LoadProbeDocument(candidate.Dir)
	reviewed := make(map[string]int)
	for index, warning := range report.Warnings {
		if warning.Persistable() && warning.Disposition != nil {
			reviewed[warning.ID] = index
		}
	}
	tree := taskTree{root: candidate.Dir, git: true, excluded: t.workspace.LinkedPaths}
	before, files, err := m.git.SnapshotFiles(ctx, tree.root, tree.excluded)
	if err != nil {
		return "", err
	}
	if before != candidate.Hash {
		return "", errors.New("merge tree changed before checking probe warnings; retry merge")
	}
	_, merged, err := gate.ReviewTopology(ctx, tree.root, before, nil, files)
	if err != nil {
		return "", err
	}
	if len(merged.HardErrors) != 0 || merged.StaticChecks[2].DurationMS == nil {
		return before, nil
	}
	merged.TrustProbeWarnings(baseWarnings)
	merged.ApplyDispositions(nil)
	next := make(map[string]topology.ProbeWarning)
	for _, warning := range merged.Warnings {
		if !warning.Persistable() {
			continue
		}
		index, onTask := reviewed[warning.ID]
		stored, onBase := baseWarnings[warning.ID]
		approved := t.dispositions[warning.ID]
		if onTask && approved.TreeHash == report.TreeHash && report.Warnings[index].Fingerprint == warning.Fingerprint {
			next[warning.ID] = approvedProbe(warning, approved)
			continue
		}
		if onBase && stored.Code == warning.Code && stored.Target == warning.Target && stored.Fingerprint == warning.Fingerprint {
			next[warning.ID] = stored
			continue
		}
		warning.Evidence = append(warning.Evidence, "The warning needs review on the actual merge tree; update the task base and verify again.")
		if onTask {
			report.Warnings[index] = warning
		} else {
			report.Warnings = append(report.Warnings, warning)
		}
		report.OpenWarningCount++
		report.Passed = false
	}
	if !report.Passed {
		return "", errGate
	}
	if maps.Equal(doc.Warnings, next) {
		return before, nil
	}
	doc.Warnings = next
	probePath := topology.ActiveProbePath(tree.root)
	if err := topology.SaveProbeDocumentAt(tree.root, probePath, doc); err != nil {
		return "", fmt.Errorf("save merged probe warnings: %w", err)
	}
	current, err := m.probeUpdateTree(ctx, tree, before, directoryState{}, probePath)
	if err != nil {
		return "", err
	}
	if !maps.Equal(topology.LoadProbeDocument(tree.root).Warnings, next) {
		return "", errors.New("probe warnings changed while saving; retry merge")
	}
	return current, nil
}
