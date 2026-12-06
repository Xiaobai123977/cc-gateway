package topology

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

func (t *Topology) taskShards(ids []string) []string {
	var shards []string
	for _, id := range ids {
		shards = append(shards, t.SubtreeShards(id)...)
		if file := t.SourceFile(id); IsShardFile(file) {
			shards = append(shards, file)
		}
	}
	slices.Sort(shards)
	return slices.Compact(shards)
}

func IsTestPath(name string) bool {
	base := strings.ToLower(path.Base(name))
	switch path.Ext(base) {
	case ".go":
		return strings.HasSuffix(base, "_test.go")
	case ".py":
		return strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py")
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		stem := strings.TrimSuffix(base, path.Ext(base))
		return strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec")
	}
	return false
}

func NormalizeNodeIDs(id string, ids []string) ([]string, error) {
	out := make([]string, 0, len(ids)+1)
	if id != "" {
		ids = append([]string{id}, ids...)
	}
	for _, value := range ids {
		if blank(value) || len(value) > 512 || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("invalid node ID %q", value)
		}
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	if len(out) > 32 {
		return nil, fmt.Errorf("node_ids accepts at most 32 entries")
	}
	return out, nil
}
