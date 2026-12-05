package gate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
)

func ReviewTopology(ctx context.Context, root, hash string, original *topology.Topology, files []string) (*topology.Topology, Report, error) {
	report := Report{TreeHash: hash, probeWarnings: topology.LoadProbeDocument(root).Warnings}
	report.SetStaticChecks()
	candidate, err := inspectTopology(ctx, &report, root, original, nil, files)
	report.SetStaticChecks()
	report.ApplyDispositions(nil)
	return candidate, report, err
}

func inspectTopology(ctx context.Context, report *Report, root string, original *topology.Topology, ids, files []string) (*topology.Topology, error) {
	start := time.Now()
	candidate, err := ReadTopology(root)
	if err != nil && !errors.Is(err, topology.ErrMissing) {
		message := runner.Clip(err.Error(), 512)
		report.TopologyErrors = append(report.TopologyErrors, message)
		report.HardErrors = append(report.HardErrors, message)
	} else if candidate == nil && (original != nil || report.TopologyChanged) {
		report.Warn("topology_quality", "medium", "topology_removed", "The candidate removes the repository topology.")
	}
	if candidate != nil {
		for _, id := range ids {
			if _, err := candidate.Node(id); err != nil {
				report.TopologyErrors = append(report.TopologyErrors, err.Error())
				report.Warn("topology_quality", "medium", "task_node_missing:"+id, "The task node is absent from the candidate topology.", err.Error())
			}
		}
	}
	schemaMS := time.Since(start).Milliseconds()
	report.StaticChecks[1].DurationMS = &schemaMS
	if candidate == nil {
		return nil, nil
	}

	report.addDiagnostics(candidate, root)
	if err := checkDependencyDrift(ctx, report, root, candidate, files); err != nil {
		return nil, err
	}
	start = time.Now()
	failures, err := checkAnchors(ctx, root, candidate, files)
	var coverage CoverageResult
	if err == nil && candidate.IsLeafGranularity() {
		coverage, err = ScanLeafCoverage(ctx, root, candidate, files)
	}
	anchorMS := time.Since(start).Milliseconds()
	report.StaticChecks[2].DurationMS = &anchorMS
	if err != nil {
		return nil, err
	}
	for _, failure := range failures {
		report.AnchorErrors = append(report.AnchorErrors, failure.Message)
		report.warn("topology_quality", "medium", failure.target(), failure.fingerprint, failure.Message, failure.Kind)
	}
	slices.Sort(report.AnchorErrors)
	report.coverageGaps = len(coverage.Gaps) > 0
	for _, gap := range coverage.Gaps {
		report.Warnings = append(report.Warnings, Warning{
			ID: gap.WarningID, Code: topologyQualityCode, Severity: "medium", Target: gap.target,
			Fingerprint: gap.fingerprint, Message: gap.Message, Evidence: []string{gap.Kind, gap.Path}, Status: "open",
		})
	}
	return candidate, nil
}

func localFingerprint(values ...any) string {
	data, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}

func normalizedAnchors(anchors []topology.Anchor) []topology.Anchor {
	anchors = slices.Clone(anchors)
	for index := range anchors {
		symbols := slices.Clone(anchors[index].Symbols)
		slices.Sort(symbols)
		anchors[index].Symbols = slices.Compact(symbols)
		lines := slices.Clone(anchors[index].Lines)
		slices.SortFunc(lines, func(left, right [2]int) int {
			return cmp.Or(cmp.Compare(left[0], right[0]), cmp.Compare(left[1], right[1]))
		})
		anchors[index].Lines = slices.Compact(lines)
	}
	return sortJSON(anchors)
}

func normalizedNode(node topology.Node) topology.Node {
	node.Children = nil
	node.Anchors = normalizedAnchors(node.Anchors)
	return node
}

func sortJSON[T any](values []T) []T {
	type item struct {
		value T
		key   string
	}
	ordered := make([]item, 0, len(values))
	for _, value := range values {
		data, _ := json.Marshal(value)
		ordered = append(ordered, item{value, string(data)})
	}
	slices.SortFunc(ordered, func(left, right item) int {
		return strings.Compare(left.key, right.key)
	})
	for index, item := range ordered {
		values[index] = item.value
	}
	return values
}

func (r *Report) addDiagnostics(tree *topology.Topology, root string) {
	r.Diagnostics = topology.Diagnose(tree, root)
	if len(r.Diagnostics) == 0 {
		return
	}
	nodes := make(map[string]topology.Node)
	var collect func([]topology.Node, string)
	collect = func(list []topology.Node, parent string) {
		for index, node := range list {
			location := fmt.Sprintf("%s/%d", parent, index)
			nodes[location] = node
			if _, ok := nodes[node.ID]; !ok && node.ID != "" {
				nodes[node.ID] = node
			}
			collect(node.Children, location)
		}
	}
	collect(tree.Nodes, "nodes")
	aux := slices.Clone(tree.AuxiliaryPaths)
	slices.Sort(aux)
	edges := make(map[string][]topology.Edge)
	for _, edge := range tree.Edges {
		edges[edge.ID] = append(edges[edge.ID], edge)
	}
	directoryFiles := make(map[string][]string)
	for _, diagnostic := range r.Diagnostics {
		if diagnostic.Code == "unmatched_anchor" {
			continue
		}
		base := diagnostic.Target
		if base == "" {
			base = diagnostic.NodeID
		}
		target := diagnostic.Code + ":" + base
		for _, name := range diagnosticPaths(diagnostic) {
			atomicTarget := target
			if name != "" {
				atomicTarget += ":" + name
			}
			fingerprint := ""
			node, hasNode := nodes[base]
			switch {
			case diagnostic.Code == "unclaimed_sibling_file" && hasNode:
				dir := path.Dir(name)
				files, loaded := directoryFiles[dir]
				if !loaded {
					files = regularNames(root, dir)
					directoryFiles[dir] = files
				}
				if files != nil {
					fingerprint = localFingerprint(normalizedAnchors(node.Anchors), aux, name, files)
				}
			case diagnostic.Code == "invalid_auxiliary_path":
				fingerprint = localFingerprint(aux)
			case diagnostic.Code == "invalid_verify" && base == "verify" && diagnostic.NodeID == "":
				fingerprint = localFingerprint(tree.Verify)
			case diagnostic.Code == "multiple_topology_files" || diagnostic.Code == "legacy_probe_file":
				fingerprint = topologyFilesFingerprint(root, diagnostic.Paths)
			case diagnostic.EdgeIndex != nil:
				edge := tree.Edges[*diagnostic.EdgeIndex]
				entries := []topology.Edge{edge}
				if diagnostic.Code == "duplicate_or_blank_edge_id" {
					entries = sortJSON(slices.Clone(edges[edge.ID]))
				}
				endpoints := make(map[string]bool)
				for _, edge := range entries {
					for _, id := range []string{edge.From, edge.To} {
						_, exists := nodes[id]
						endpoints[id] = exists || id == "external"
					}
				}
				fingerprint = localFingerprint(entries, endpoints)
			case hasNode:
				fingerprint = localFingerprint(normalizedNode(node), sortJSON(tree.RelatedEdges(node)))
			}
			evidence := []string{diagnostic.Code}
			if name != "" {
				evidence = append(evidence, name)
			}
			r.warn("topology_quality", "medium", atomicTarget, fingerprint, diagnostic.Message, evidence...)
		}
	}
}

func diagnosticPaths(diagnostic topology.Diagnostic) []string {
	paths := slices.Clone(diagnostic.Paths)
	if len(paths) == 0 {
		return []string{""}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func regularNames(root, dir string) []string {
	directory, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer directory.Close()
	entries, err := fs.ReadDir(directory.FS(), dir)
	if err != nil {
		return nil
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Type().IsRegular() && !topology.IsProbeFile(path.Join(dir, entry.Name())) {
			files = append(files, entry.Name())
		}
	}
	return files
}

func topologyFilesFingerprint(root string, paths []string) string {
	files := make(map[string][sha256.Size]byte, len(paths))
	for _, name := range paths {
		file, err := openRegular(root, name)
		if err != nil {
			return ""
		}
		data, err := io.ReadAll(io.LimitReader(file, topology.SizeLimit+1))
		file.Close()
		if err != nil || len(data) > topology.SizeLimit {
			return ""
		}
		files[name] = sha256.Sum256(data)
	}
	return localFingerprint(files)
}
