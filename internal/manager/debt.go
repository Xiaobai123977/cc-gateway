package manager

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

type commitDebtEntry struct {
	key  commitTopologyKey
	debt gate.DebtReport
}

type commitDebtCache struct {
	mu      sync.Mutex
	entries []commitDebtEntry
}

func (m *Manager) commitDebt(ctx context.Context, repo worktree.Repo, oid string, tree *topology.Topology) (gate.DebtReport, error) {
	key := commitTopologyKey{root: workdirKey(filepath.Clean(repo.Root)), oid: oid}
	cache := &m.committedDebt
	cache.mu.Lock()
	for i, entry := range cache.entries {
		if entry.key == key {
			copy(cache.entries[1:i+1], cache.entries[:i])
			cache.entries[0] = entry
			cache.mu.Unlock()
			return entry.debt, ctx.Err()
		}
	}
	cache.mu.Unlock()

	source, err := m.git.OpenCommitTree(ctx, repo, oid)
	if err != nil {
		return gate.DebtReport{}, err
	}
	debt, err := gate.ScanCommitDebt(ctx, source, tree)
	if err := errors.Join(err, source.Close()); err != nil {
		return gate.DebtReport{}, err
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for i, entry := range cache.entries {
		if entry.key == key {
			copy(cache.entries[1:i+1], cache.entries[:i])
			cache.entries[0] = entry
			return entry.debt, nil
		}
	}
	const capacity = 64
	if len(cache.entries) < capacity {
		cache.entries = append(cache.entries, commitDebtEntry{})
	}
	copy(cache.entries[1:], cache.entries)
	cache.entries[0] = commitDebtEntry{key, debt}
	return debt, nil
}
