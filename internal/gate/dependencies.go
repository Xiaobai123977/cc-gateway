package gate

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"cc-gateway/internal/topology"
)

const dependencyKindRuntime = "runtime"
const dependencyKindNative = "native_lib"
const dependencyKindLibrary = "library"
const dependencyPhaseRuntime = "runtime"
const dependencyPhaseBoth = "both"
const dependencyMissingFile = "<missing>"

// dependencyDrift matches deterministic scanner observations against the
// dependencies declared by the candidate topology and publishes atomic
// topology_quality warnings with local, content-bound fingerprints.
type dependencyDrift struct {
	dir                       *os.Root
	tree                      *topology.Topology
	observations              []DependencyObservation
	declared                  []topology.Dependency
	index                     dependencyIndex
	matched                   []bool
	matchedObservation        []bool
	observationsByDeclaration [][]int
	digests                   map[string]dependencyFileDigest
}

// dependencyIndex maps normalized dependency identities to declaration
// positions so matching stays linear in the number of observations.
type dependencyIndex struct {
	runtime   map[string][]int
	libraries map[string][]int
	native    map[string][]int
}

// dependencyFileDigest is one read-only source or manifest content digest used
// by local fingerprints. Missing files remain explicit so a waiver expires
// when a manifest appears or disappears.
type dependencyFileDigest struct {
	Path    string
	Hash    [sha256.Size]byte
	Missing bool
}

// normalizedDependencyEntry is the stable fingerprint view of a declaration.
// Note prose is excluded so documentation edits do not expire waivers.
type normalizedDependencyEntry struct {
	ID           string
	Kind         string
	Name         string
	Version      string
	Phase        string
	Platforms    []string
	Optional     bool
	Manifest     string
	Consumers    []string
	Probeability string
}

// checkDependencyDrift reports undeclared direct dependencies, version drift,
// stale declarations and missing manifests. It only runs when the repository
// opts into dependency declarations or uses the directory leaf layout, so
// legacy single-file topologies keep their zero-warning behavior.
func checkDependencyDrift(ctx context.Context, report *Report, root string, tree *topology.Topology, tracked []string) error {
	if !dependencyChecksEnabled(tree) {
		return nil
	}
	scan, err := ScanDependencies(ctx, root, tracked)
	if err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	drift := dependencyDrift{
		dir: dir, tree: tree, observations: scan.Observations, declared: tree.Dependencies,
		matched:                   make([]bool, len(tree.Dependencies)),
		matchedObservation:        make([]bool, len(scan.Observations)),
		observationsByDeclaration: make([][]int, len(tree.Dependencies)),
		digests:                   make(map[string]dependencyFileDigest),
	}
	drift.buildIndex()
	for position := range drift.observations {
		drift.recordObservation(position)
	}
	drift.report(report)
	return nil
}

// dependencyChecksEnabled implements the trigger policy: an explicit
// dependency declaration always opts in, and the directory leaf layout opts in
// because it promises a complete deep topology.
func dependencyChecksEnabled(tree *topology.Topology) bool {
	if tree == nil {
		return false
	}
	return tree.DependenciesDeclared() || tree.IsDirectoryLayout() && tree.IsLeafGranularity()
}

// document names the declaration source in warning evidence.
func (drift *dependencyDrift) document() string {
	if file := drift.tree.DepsFile(); file != "" {
		return file
	}
	return "the topology dependencies"
}

// buildIndex groups declarations by the identity fields used for matching.
func (drift *dependencyDrift) buildIndex() {
	drift.index = dependencyIndex{
		runtime: make(map[string][]int), libraries: make(map[string][]int), native: make(map[string][]int),
	}
	for position, dep := range drift.declared {
		switch dep.Kind {
		case dependencyKindRuntime:
			name := strings.ToLower(strings.TrimSpace(dep.Name))
			if name != "" {
				drift.index.runtime[name] = append(drift.index.runtime[name], position)
			}
		case dependencyKindLibrary:
			if dep.Manifest == "" {
				continue
			}
			key := dependencyLibraryKey(dep.Manifest, dep.Name)
			drift.index.libraries[key] = append(drift.index.libraries[key], position)
		case dependencyKindNative:
			if name := dependencyDLLName(dep.Name); name != "" {
				drift.index.native[name] = append(drift.index.native[name], position)
			}
		}
	}
}

// candidates lists declarations that accept one observation. Libraries must
// share the exact manifest; native libraries match by declared name only;
// runtime declarations may omit the manifest but still honor it when present.
func (drift *dependencyDrift) candidates(observation DependencyObservation) []int {
	var positions []int
	switch observation.Kind {
	case dependencyKindRuntime:
		positions = drift.index.runtime[strings.ToLower(strings.TrimSpace(observation.Name))]
	case dependencyKindLibrary:
		positions = drift.index.libraries[dependencyLibraryKey(observation.Manifest, observation.Name)]
	case dependencyKindNative:
		positions = drift.index.native[dependencyDLLName(observation.Name)]
	default:
		return nil
	}
	var matches []int
	for _, position := range positions {
		dep := drift.declared[position]
		if !dependencyIdentityMatches(dep, observation) {
			continue
		}
		if dep.Kind != dependencyKindNative && !dependencyPhaseMatches(dep.Phase, observation.Phase) {
			continue
		}
		matches = append(matches, position)
	}
	return matches
}

// recordObservation marks declarations consumed by one observation.
func (drift *dependencyDrift) recordObservation(position int) {
	matches := drift.candidates(drift.observations[position])
	if len(matches) == 0 {
		return
	}
	drift.matchedObservation[position] = true
	for _, declaration := range matches {
		drift.matched[declaration] = true
		drift.observationsByDeclaration[declaration] = append(drift.observationsByDeclaration[declaration], position)
	}
}

// report publishes every dependency warning in deterministic scanner order.
func (drift *dependencyDrift) report(report *Report) {
	for position, observation := range drift.observations {
		if drift.matchedObservation[position] {
			continue
		}
		drift.reportUntracked(report, observation)
	}
	drift.reportVersions(report)
	drift.reportStale(report)
	drift.reportManifests(report)
}

// reportUntracked warns about one direct manifest dependency or DLL load that
// no declaration covers.
func (drift *dependencyDrift) reportUntracked(report *Report, observation DependencyObservation) {
	switch observation.Kind {
	case dependencyKindRuntime, dependencyKindLibrary, dependencyKindNative:
	default:
		return
	}
	location := observation.Manifest
	if location == "" {
		location = strings.Join(observation.Files, ", ")
	}
	message := fmt.Sprintf("Direct %s %q from %s is not declared in %s.", observation.Kind, observation.Name, location, drift.document())
	report.warn(topologyQualityCode, "medium", dependencyUntrackedTarget(observation),
		drift.untrackedFingerprint(observation), message, drift.untrackedEvidence(observation)...)
}

// reportVersions compares declared versions with every declaration that the
// manifests still contain.
func (drift *dependencyDrift) reportVersions(report *Report) {
	for position, dep := range drift.declared {
		observations := drift.observationsByDeclaration[position]
		if len(observations) == 0 {
			continue
		}
		var differing []DependencyObservation
		evidence := []string{fmt.Sprintf("declared version: %s", dep.Version)}
		for _, index := range observations {
			observation := drift.observations[index]
			if dependencyVersionsMatch(dep.Kind, dep.Version, observation.Version) {
				continue
			}
			differing = append(differing, observation)
			evidence = append(evidence, fmt.Sprintf("manifest: %s observes version: %s", observation.Manifest, observation.Version))
		}
		if len(differing) == 0 {
			continue
		}
		slices.Sort(evidence)
		message := fmt.Sprintf("Declared %s %q version %q does not match the manifest.", dep.Kind, dep.Name, dep.Version)
		report.warn(topologyQualityCode, "medium", "dep:version:"+dep.ID,
			localFingerprint(drift.digestsFor(dependencyDeclarationFiles(dep, differing)), normalizedDependency(dep)),
			message, evidence...)
	}
}

// reportStale warns about library and runtime declarations whose manifest no
// longer contains them. A missing manifest is reported separately.
func (drift *dependencyDrift) reportStale(report *Report) {
	for position, dep := range drift.declared {
		if drift.matched[position] || dep.Manifest == "" ||
			dep.Kind != dependencyKindRuntime && dep.Kind != dependencyKindLibrary {
			continue
		}
		if !drift.manifestExists(dep.Manifest) {
			continue
		}
		evidence := []string{"manifest: " + dep.Manifest, "expected: " + dep.Kind + " " + dep.Name}
		if dep.Phase != "" {
			evidence = append(evidence, "phase: "+dep.Phase)
		}
		slices.Sort(evidence)
		message := fmt.Sprintf("Declared %s %q is no longer present in %s.", dep.Kind, dep.Name, dep.Manifest)
		report.warn(topologyQualityCode, "low", "dep:stale:"+dep.ID,
			localFingerprint(drift.digestsFor([]string{dep.Manifest}), normalizedDependency(dep)), message, evidence...)
	}
}

// reportManifests warns about declarations whose manifest path is absent from
// the worktree.
func (drift *dependencyDrift) reportManifests(report *Report) {
	for _, dep := range drift.declared {
		if dep.Manifest == "" || drift.manifestExists(dep.Manifest) {
			continue
		}
		message := fmt.Sprintf("Declared dependency %q references missing manifest %s.", dep.ID, dep.Manifest)
		report.warn(topologyQualityCode, "medium", "dep:manifest:"+dep.ID,
			localFingerprint(normalizedDependency(dep), dependencyMissingFile), message, "manifest: "+dep.Manifest)
	}
}

// dependencyUntrackedTarget builds the stable atomic target for one observation.
func dependencyUntrackedTarget(observation DependencyObservation) string {
	if observation.Kind == dependencyKindNative {
		return "dep:untracked:native:" + dependencyDLLName(observation.Name)
	}
	return "dep:untracked:" + observation.Manifest + ":" + observation.Name
}

// untrackedFingerprint binds a waiver to the source content, the target name
// and the declarations that currently share its identity. Unrelated code,
// topology prose and unrelated dependency entries never expire it.
func (drift *dependencyDrift) untrackedFingerprint(observation DependencyObservation) string {
	var declared []normalizedDependencyEntry
	for _, dep := range drift.declared {
		if dependencyIdentityMatches(dep, observation) {
			declared = append(declared, normalizedDependency(dep))
		}
	}
	return localFingerprint(dependencyUntrackedTarget(observation), drift.digestsFor(observation.Files), sortJSON(declared))
}

// untrackedEvidence lists the manifest or call sites, the observed version and
// the topology nodes that anchor the source file.
func (drift *dependencyDrift) untrackedEvidence(observation DependencyObservation) []string {
	evidence := []string{}
	if observation.Manifest != "" {
		evidence = append(evidence, "manifest: "+observation.Manifest)
	} else {
		for _, file := range observation.Files {
			evidence = append(evidence, "source: "+file)
		}
	}
	if observation.Version != "" {
		evidence = append(evidence, "version: "+observation.Version)
	}
	if observation.Phase != "" {
		evidence = append(evidence, "phase: "+observation.Phase)
	}
	evidence = append(evidence, observation.Evidence...)
	if consumers := dependencyConsumers(drift.tree, observation.Files); len(consumers) > 0 {
		evidence = append(evidence, "suggested consumers: "+strings.Join(consumers, ", "))
	}
	slices.Sort(evidence)
	return slices.Compact(evidence)
}

// dependencyConsumers resolves topology nodes whose anchors claim the observed
// manifest or source files.
func dependencyConsumers(tree *topology.Topology, files []string) []string {
	paths := newPathBindings[string]()
	var collect func([]topology.Node)
	collect = func(nodes []topology.Node) {
		for _, node := range nodes {
			if node.ID != "" {
				for _, anchor := range node.Anchors {
					paths.add(anchor.Path, node.ID)
				}
			}
			collect(node.Children)
		}
	}
	collect(tree.Nodes)
	var ids []string
	for _, file := range files {
		ids = append(ids, paths.matching(file)...)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	return ids[:min(len(ids), 8)]
}

// dependencyIdentityMatches compares kind, name and manifest while ignoring the
// phase and version that produce dedicated warnings.
func dependencyIdentityMatches(dep topology.Dependency, observation DependencyObservation) bool {
	switch dep.Kind {
	case dependencyKindRuntime:
		return strings.EqualFold(strings.TrimSpace(dep.Name), strings.TrimSpace(observation.Name)) &&
			(dep.Manifest == "" || dep.Manifest == observation.Manifest)
	case dependencyKindLibrary:
		return dep.Manifest != "" && dep.Manifest == observation.Manifest &&
			dependencyLibraryKey(dep.Manifest, dep.Name) == dependencyLibraryKey(observation.Manifest, observation.Name)
	case dependencyKindNative:
		name := dependencyDLLName(observation.Name)
		return name != "" && dependencyDLLName(dep.Name) == name
	default:
		return false
	}
}

// dependencyPhaseMatches normalizes the default runtime phase and lets an
// explicit both declaration cover runtime, build and dev observations.
func dependencyPhaseMatches(declared, observed string) bool {
	declared, observed = strings.TrimSpace(declared), strings.TrimSpace(observed)
	if declared == "" {
		declared = dependencyPhaseRuntime
	}
	if observed == "" {
		observed = dependencyPhaseRuntime
	}
	return declared == dependencyPhaseBoth || observed == dependencyPhaseBoth || declared == observed
}

// dependencyLibraryKey scopes a library name to its manifest so equal names in
// different manifests never satisfy each other.
func dependencyLibraryKey(manifest, name string) string {
	return strings.TrimSpace(manifest) + "\x00" + dependencyLibraryName(manifest, name)
}

// dependencyLibraryName applies PEP 503 normalization to Python manifests and
// keeps every other ecosystem name exact.
func dependencyLibraryName(manifest, name string) string {
	name = strings.TrimSpace(name)
	switch path.Base(strings.TrimSpace(manifest)) {
	case "pyproject.toml", "requirements.txt":
		return dependencyPythonName(name)
	default:
		return name
	}
}

// dependencyVersionsMatch enforces exact library strings and a numeric
// constraint comparison for runtimes. A declared ">=1.25.0" matches a go.mod
// "1.25.0", while a minimum bump from 1.25.0 to 1.25.1 is still a drift; the
// comparison never stops at the major component.
func dependencyVersionsMatch(kind, declared, observed string) bool {
	declared, observed = strings.TrimSpace(declared), strings.TrimSpace(observed)
	if declared == "" || observed == "" || declared == observed {
		return true
	}
	if kind != dependencyKindRuntime {
		return false
	}
	left, leftWildcard, leftOK := dependencyVersionNumbers(declared)
	right, rightWildcard, rightOK := dependencyVersionNumbers(observed)
	if !leftOK || !rightOK {
		return false
	}
	components := len(left)
	if leftWildcard || rightWildcard {
		components = min(len(left), len(right))
	} else {
		components = max(len(left), len(right))
	}
	for index := 0; index < components; index++ {
		leftValue, rightValue := 0, 0
		if index < len(left) {
			leftValue = left[index]
		}
		if index < len(right) {
			rightValue = right[index]
		}
		if leftValue != rightValue {
			return false
		}
	}
	return true
}

// dependencyVersionNumbers extracts the numeric lower bound of a runtime
// constraint such as ">=1.25.0", "^20", "1.2.x" or ">=3.10,<4".
func dependencyVersionNumbers(value string) ([]int, bool, bool) {
	parts := strings.FieldsFunc(value, func(char rune) bool {
		return char == ',' || char == ' ' || char == '\t'
	})
	var fallback []int
	fallbackWildcard, fallbackOK := false, false
	for _, part := range parts {
		numbers, wildcard, lowerBound, ok := dependencyVersionPart(part)
		if !ok {
			continue
		}
		if lowerBound {
			return numbers, wildcard, true
		}
		if !fallbackOK {
			fallback, fallbackWildcard, fallbackOK = numbers, wildcard, true
		}
	}
	return fallback, fallbackWildcard, fallbackOK
}

// dependencyVersionPart decodes one comparison token into numeric components.
// Explicit x/* components stay wildcards so only the written prefix applies.
func dependencyVersionPart(part string) ([]int, bool, bool, bool) {
	part, lowerBound := strings.TrimSpace(part), true
	for _, operator := range []string{">=", "<=", "==", "!=", ">", "<", "=", "^", "~"} {
		if strings.HasPrefix(part, operator) {
			lowerBound = operator != "<" && operator != "<=" && operator != "!="
			part = strings.TrimSpace(strings.TrimPrefix(part, operator))
			break
		}
	}
	if strings.HasPrefix(part, "v") || strings.HasPrefix(part, "V") {
		part = part[1:]
	}
	if part == "" {
		return nil, false, false, false
	}
	var numbers []int
	wildcard := false
	for _, piece := range strings.Split(part, ".") {
		if piece == "*" || strings.EqualFold(piece, "x") {
			wildcard = true
			break
		}
		if piece == "" || len(piece) > 18 {
			return nil, false, false, false
		}
		number, err := strconv.Atoi(piece)
		if err != nil || number < 0 {
			return nil, false, false, false
		}
		numbers = append(numbers, number)
	}
	if len(numbers) == 0 {
		return nil, false, false, false
	}
	return numbers, wildcard, lowerBound, true
}

// normalizedDependency canonicalizes the declaration fields that identify a
// dependency and its version contract.
func normalizedDependency(dep topology.Dependency) normalizedDependencyEntry {
	return normalizedDependencyEntry{
		ID: strings.TrimSpace(dep.ID), Kind: strings.TrimSpace(dep.Kind), Name: strings.TrimSpace(dep.Name),
		Version: strings.TrimSpace(dep.Version), Phase: strings.TrimSpace(dep.Phase),
		Platforms: sortedStrings(dep.Platforms), Optional: dep.Optional,
		Manifest: strings.TrimSpace(dep.Manifest), Consumers: sortedStrings(dep.Consumers),
		Probeability: strings.TrimSpace(dep.Probeability),
	}
}

// sortedStrings returns a sorted, deduplicated copy suitable for fingerprints.
func sortedStrings(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return slices.Compact(values)
}

// dependencyDeclarationFiles picks the manifest digest source for a version
// drift fingerprint, falling back to the matched observation files when the
// declaration omits the manifest.
func dependencyDeclarationFiles(dep topology.Dependency, observations []DependencyObservation) []string {
	if dep.Manifest != "" {
		return []string{dep.Manifest}
	}
	var files []string
	for _, observation := range observations {
		files = append(files, observation.Files...)
	}
	return files
}

// digestsFor lazily hashes read-only source files for local fingerprints.
func (drift *dependencyDrift) digestsFor(names []string) []dependencyFileDigest {
	names = sortedStrings(names)
	out := make([]dependencyFileDigest, 0, len(names))
	for _, name := range names {
		digest, ok := drift.digests[name]
		if !ok {
			digest = dependencyFileDigest{Path: name, Missing: true}
			if info, err := drift.dir.Lstat(name); err == nil && info.Mode().IsRegular() && info.Size() <= dependencySourceSizeLimit {
				if file, err := openRootRegular(drift.dir, name); err == nil {
					data, readErr := io.ReadAll(io.LimitReader(file, dependencySourceSizeLimit+1))
					file.Close()
					if readErr == nil && len(data) <= dependencySourceSizeLimit {
						digest = dependencyFileDigest{Path: name, Hash: sha256.Sum256(data)}
					}
				}
			}
			drift.digests[name] = digest
		}
		out = append(out, digest)
	}
	return out
}

// manifestExists reports whether a declared manifest is a regular file in the
// worktree. Symlinks never count.
func (drift *dependencyDrift) manifestExists(name string) bool {
	info, err := drift.dir.Lstat(name)
	return err == nil && info.Mode().IsRegular()
}
