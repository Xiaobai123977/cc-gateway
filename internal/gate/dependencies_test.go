package gate

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cc-gateway/internal/topology"
	"cc-gateway/internal/worktree"
)

func TestDependencyDriftTriggerPolicy(t *testing.T) {
	goMod := "module example.com/app\n\ngo 1.25.0\n\nrequire example.com/lib v1.2.3\n"
	legacy := `{"nodes":[{"id":"gateway","name":"Gateway","summary":"Fixture"}],"auxiliary_paths":["**/*.go","go.mod"]}`
	declared := `{"nodes":[{"id":"gateway","name":"Gateway","summary":"Fixture"}],"auxiliary_paths":["**/*.go","go.mod"],"dependencies":[]}`
	for _, testCase := range []struct {
		name         string
		topologyFile string
		content      string
		warn         bool
	}{
		{"legacy single file without declarations", topology.JSONFile, legacy, false},
		{"inline declarations opt in", topology.JSONFile, declared, true},
		{"directory leaf layout opts in", topology.DirJSONFile,
			`{"granularity":"leaf","nodes":[{"id":"gateway","name":"Gateway","summary":"Fixture"}],"auxiliary_paths":["**/*.go","go.mod"]}`, true},
		{"directory standard layout without declarations", topology.DirJSONFile,
			`{"granularity":"standard","nodes":[{"id":"gateway","name":"Gateway","summary":"Fixture"}],"auxiliary_paths":["**/*.go","go.mod"]}`, false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			root, tracked := writeDependencyTree(t, map[string]string{testCase.topologyFile: testCase.content, "go.mod": goMod})
			_, report, err := ReviewTopology(t.Context(), root, "fixture", nil, tracked)
			if err != nil || len(report.HardErrors) != 0 {
				t.Fatalf("review: %+v, %v", report.HardErrors, err)
			}
			warnings := dependencyWarnings(report)
			if testCase.warn {
				for _, target := range []string{"dep:untracked:go.mod:go", "dep:untracked:go.mod:example.com/lib"} {
					if warning, ok := warnings[target]; !ok || warning.Severity != "medium" || !warning.Persistable() {
						t.Fatalf("missing %s: %+v", target, warnings)
					}
				}
				return
			}
			if len(warnings) != 0 {
				t.Fatalf("legacy repository gained dependency warnings: %+v", warnings)
			}
		})
	}
}

func TestDependencyUntrackedIdentityMatching(t *testing.T) {
	goMod := `module example.com/app

go 1.25.0

require (
	example.com/declared v1.0.0
	example.com/indirect v0.1.0 // indirect
)
`
	packageJSON := `{
  "engines": {"node": ">=20"},
  "dependencies": {"left-pad": "^1.3.0", "cross-manifest": "1.0.0", "no-manifest": "2.0.0"},
  "devDependencies": {"typescript": "~5.6.0"}
}`
	dllSource := `package tray

import "golang.org/x/sys/windows"

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")
)
`
	topologyJSON := `{"nodes":[
		{"id":"gateway","name":"Gateway","summary":"Fixture"},
		{"id":"tray","name":"Tray","summary":"Tray fixture","code_anchors":[{"path":"internal/tray/tray_windows.go"}]}
	],"auxiliary_paths":["go.mod","package.json"],"dependencies":[
		{"id":"runtime-go","kind":"runtime","name":"go","version":"1.25.0","manifest":"go.mod"},
		{"id":"runtime-node","kind":"runtime","name":"node","version":">=20"},
		{"id":"lib-declared","kind":"library","name":"example.com/declared","version":"v1.0.0","manifest":"go.mod"},
		{"id":"lib-left-pad","kind":"library","name":"left-pad","version":"^1.3.0","manifest":"package.json","phase":"runtime"},
		{"id":"lib-typescript","kind":"library","name":"typescript","version":"~5.6.0","manifest":"package.json","phase":"dev"},
		{"id":"native-user32","kind":"native_lib","name":"User32.DLL"},
		{"id":"lib-cross","kind":"library","name":"cross-manifest","version":"1.0.0","manifest":"go.mod"},
		{"id":"lib-no-manifest","kind":"library","name":"no-manifest","version":"2.0.0"}
	]}`
	root, tracked := writeDependencyTree(t, map[string]string{
		topology.JSONFile:               topologyJSON,
		"go.mod":                        goMod,
		"package.json":                  packageJSON,
		"internal/tray/tray_windows.go": dllSource,
	})
	_, report, err := ReviewTopology(t.Context(), root, "fixture", nil, tracked)
	if err != nil || len(report.HardErrors) != 0 {
		t.Fatalf("review: %+v, %v", report.HardErrors, err)
	}
	warnings := dependencyWarnings(report)
	want := []string{
		"dep:stale:lib-cross",
		"dep:untracked:native:shell32.dll",
		"dep:untracked:package.json:cross-manifest",
		"dep:untracked:package.json:no-manifest",
	}
	if targets := sortedDependencyTargets(warnings); !slices.Equal(targets, want) {
		t.Fatalf("targets: %v, want %v", targets, want)
	}
	untracked := warnings["dep:untracked:package.json:cross-manifest"]
	if untracked.Code != topologyQualityCode || untracked.Severity != "medium" || !untracked.Persistable() {
		t.Fatalf("untracked warning: %+v", untracked)
	}
	if !slices.Contains(untracked.Evidence, "manifest: package.json") || !slices.Contains(untracked.Evidence, "version: 1.0.0") {
		t.Fatalf("untracked evidence: %+v", untracked.Evidence)
	}
	stale := warnings["dep:stale:lib-cross"]
	if stale.Severity != "low" || !stale.Persistable() ||
		!slices.Contains(stale.Evidence, "manifest: go.mod") || !slices.Contains(stale.Evidence, "expected: library cross-manifest") {
		t.Fatalf("stale warning: %+v", stale)
	}
	native := warnings["dep:untracked:native:shell32.dll"]
	if !slices.Contains(native.Evidence, "source: internal/tray/tray_windows.go") ||
		!slices.Contains(native.Evidence, "suggested consumers: tray") ||
		!slices.ContainsFunc(native.Evidence, func(item string) bool { return strings.Contains(item, "NewLazySystemDLL") }) {
		t.Fatalf("native evidence: %+v", native.Evidence)
	}
	for _, absent := range []string{
		"dep:untracked:go.mod:example.com/indirect",
		"dep:untracked:go.mod:example.com/declared",
		"dep:untracked:package.json:left-pad",
		"dep:untracked:package.json:typescript",
		"dep:untracked:native:user32.dll",
		"dep:stale:lib-no-manifest",
	} {
		if _, ok := warnings[absent]; ok {
			t.Fatalf("unexpected warning %s: %+v", absent, warnings[absent])
		}
	}
}

func TestDependencyVersionStaleAndMissingWarnings(t *testing.T) {
	goMod := `module example.com/app

go 1.25.1

require (
	example.com/drift v1.8.1
	example.com/exact v2.0.0
)
`
	topologyJSON := `{"nodes":[{"id":"gateway","name":"Gateway","summary":"Fixture"}],"auxiliary_paths":["go.mod"],"dependencies":[
		{"id":"runtime-go","kind":"runtime","name":"Go","version":"1.25.0","manifest":"go.mod"},
		{"id":"lib-drift","kind":"library","name":"example.com/drift","version":"v1.8.0","manifest":"go.mod"},
		{"id":"lib-exact","kind":"library","name":"example.com/exact","version":"v2.0.0","manifest":"go.mod"},
		{"id":"lib-stale","kind":"library","name":"example.com/stale","version":"v9.0.0","manifest":"go.mod"},
		{"id":"lib-missing","kind":"library","name":"example.com/missing","version":"v1.0.0","manifest":"missing/go.mod"},
		{"id":"cli-git","kind":"cli","name":"git","manifest":"missing/git"}
	]}`
	root, tracked := writeDependencyTree(t, map[string]string{topology.JSONFile: topologyJSON, "go.mod": goMod})
	_, report, err := ReviewTopology(t.Context(), root, "fixture", nil, tracked)
	if err != nil || len(report.HardErrors) != 0 {
		t.Fatalf("review: %+v, %v", report.HardErrors, err)
	}
	warnings := dependencyWarnings(report)
	want := []string{
		"dep:manifest:cli-git",
		"dep:manifest:lib-missing",
		"dep:stale:lib-stale",
		"dep:version:lib-drift",
		"dep:version:runtime-go",
	}
	if targets := sortedDependencyTargets(warnings); !slices.Equal(targets, want) {
		t.Fatalf("targets: %v, want %v", targets, want)
	}
	if warning := warnings["dep:version:runtime-go"]; warning.Severity != "medium" || !warning.Persistable() ||
		!slices.Contains(warning.Evidence, "declared version: 1.25.0") ||
		!slices.Contains(warning.Evidence, "manifest: go.mod observes version: 1.25.1") {
		t.Fatalf("runtime drift: %+v", warning)
	}
	if warning := warnings["dep:version:lib-drift"]; !slices.Contains(warning.Evidence, "declared version: v1.8.0") {
		t.Fatalf("library drift: %+v", warning)
	}
	if warning := warnings["dep:stale:lib-stale"]; warning.Severity != "low" || !warning.Persistable() {
		t.Fatalf("stale: %+v", warning)
	}
	if warning := warnings["dep:manifest:lib-missing"]; warning.Severity != "medium" || !warning.Persistable() {
		t.Fatalf("missing manifest: %+v", warning)
	}
}

func TestDependencyPhaseMatching(t *testing.T) {
	packageJSON := `{"dependencies":{"left-pad":"1.0.0"},"devDependencies":{"typescript":"5.0.0","both-pkg":"2.0.0"}}`
	topologyJSON := `{"nodes":[{"id":"gateway","name":"Gateway","summary":"Fixture"}],"auxiliary_paths":["package.json"],"dependencies":[
		{"id":"lib-left-pad","kind":"library","name":"left-pad","version":"1.0.0","manifest":"package.json","phase":"runtime"},
		{"id":"lib-typescript","kind":"library","name":"typescript","version":"5.0.0","manifest":"package.json","phase":"runtime"},
		{"id":"lib-both","kind":"library","name":"both-pkg","version":"2.0.0","manifest":"package.json","phase":"both"}
	]}`
	root, tracked := writeDependencyTree(t, map[string]string{topology.JSONFile: topologyJSON, "package.json": packageJSON})
	_, report, err := ReviewTopology(t.Context(), root, "fixture", nil, tracked)
	if err != nil || len(report.HardErrors) != 0 {
		t.Fatalf("review: %+v, %v", report.HardErrors, err)
	}
	warnings := dependencyWarnings(report)
	want := []string{"dep:stale:lib-typescript", "dep:untracked:package.json:typescript"}
	if targets := sortedDependencyTargets(warnings); !slices.Equal(targets, want) {
		t.Fatalf("targets: %v, want %v", targets, want)
	}
}

func TestDependencyVersionRules(t *testing.T) {
	for _, testCase := range []struct {
		name                string
		kind, declared, got string
		match               bool
	}{
		{"library exact", dependencyKindLibrary, "v1.8.0", "v1.8.0", true},
		{"library keeps prefix", dependencyKindLibrary, "1.8.0", "v1.8.0", false},
		{"library keeps range", dependencyKindLibrary, "^1.8.0", "1.8.0", false},
		{"runtime exact", dependencyKindRuntime, "1.25.0", "1.25.0", true},
		{"runtime minimum patch drift", dependencyKindRuntime, "1.25.0", "1.25.1", false},
		{"runtime minimum minor drift", dependencyKindRuntime, "1.24.9", "1.25.0", false},
		{"runtime constraint floor", dependencyKindRuntime, ">=1.25.0", "1.25.0", true},
		{"runtime short constraint", dependencyKindRuntime, ">=1.25", "1.25.0", true},
		{"runtime caret", dependencyKindRuntime, "^20", "20", true},
		{"runtime engine exact", dependencyKindRuntime, ">=20", ">=20", true},
		{"runtime engine minor drift", dependencyKindRuntime, ">=20", ">=20.11.0", false},
		{"runtime wildcard", dependencyKindRuntime, "20.x", "20.11.0", true},
		{"runtime wildcard major drift", dependencyKindRuntime, "20.x", "21.0.0", false},
		{"runtime python floor", dependencyKindRuntime, ">=3.10", ">=3.10", true},
		{"runtime python drift", dependencyKindRuntime, ">=3.10", ">=3.12", false},
		{"runtime range lower bound", dependencyKindRuntime, ">=3.10,<4", "3.10", true},
		{"runtime range upper bound ignored", dependencyKindRuntime, ">=3.10,<4", ">=3.10,<5", true},
		{"runtime non numeric", dependencyKindRuntime, "lts/*", ">=20", false},
		{"empty declaration", dependencyKindLibrary, "", "v1.0.0", true},
		{"empty observation", dependencyKindRuntime, "1.25.0", "", true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := dependencyVersionsMatch(testCase.kind, testCase.declared, testCase.got); got != testCase.match {
				t.Fatalf("dependencyVersionsMatch(%q, %q, %q) = %v, want %v",
					testCase.kind, testCase.declared, testCase.got, got, testCase.match)
			}
		})
	}
}

func TestDependencyFingerprintsStayLocal(t *testing.T) {
	const goMod = `module example.com/app

go 1.25.0

require (
	example.com/drift v2.0.0
	example.com/loose v1.0.0
)
`
	topologyJSON := func(summary, version, note string) string {
		return `{"nodes":[{"id":"gateway","name":"Gateway","summary":"` + summary + `"}],"auxiliary_paths":["**/*.go","go.mod"],"dependencies":[
			{"id":"runtime-go","kind":"runtime","name":"go","version":"1.25.0","manifest":"go.mod"},
			{"id":"lib-drift","kind":"library","name":"example.com/drift","version":"` + version + `","manifest":"go.mod"` + note + `}
		]}`
	}
	root, tracked := writeDependencyTree(t, map[string]string{topology.JSONFile: topologyJSON("Original", "v1.0.0", ""), "go.mod": goMod})
	read := func() (string, string) {
		t.Helper()
		_, report, err := ReviewTopology(t.Context(), root, "fixture", nil, tracked)
		if err != nil || len(report.HardErrors) != 0 {
			t.Fatalf("review: %+v, %v", report.HardErrors, err)
		}
		warnings := dependencyWarnings(report)
		drift, untracked := warnings["dep:version:lib-drift"], warnings["dep:untracked:go.mod:example.com/loose"]
		if drift.Fingerprint == "" || untracked.Fingerprint == "" {
			t.Fatalf("missing local warnings: %+v", warnings)
		}
		return drift.Fingerprint, untracked.Fingerprint
	}
	drift, untracked := read()
	writeFixture(t, root, topology.JSONFile, topologyJSON("Changed summary", "v1.0.0", ""))
	if nextDrift, nextUntracked := read(); nextDrift != drift || nextUntracked != untracked {
		t.Fatalf("topology prose changed dependency fingerprints: %q %q -> %q %q", drift, untracked, nextDrift, nextUntracked)
	}
	writeFixture(t, root, "unrelated.go", "package app\n")
	tracked = append(tracked, "unrelated.go")
	if nextDrift, nextUntracked := read(); nextDrift != drift || nextUntracked != untracked {
		t.Fatalf("unrelated source changed dependency fingerprints: %q %q -> %q %q", drift, untracked, nextDrift, nextUntracked)
	}
	writeFixture(t, root, topology.JSONFile, topologyJSON("Changed summary", "v1.0.0", `,"note":"documented"`))
	if nextDrift, nextUntracked := read(); nextDrift != drift || nextUntracked != untracked {
		t.Fatalf("dependency note changed dependency fingerprints: %q %q -> %q %q", drift, untracked, nextDrift, nextUntracked)
	}
	writeFixture(t, root, "go.mod", goMod+"\n// unrelated manifest edit\n")
	manifestDrift, manifestUntracked := read()
	if manifestDrift == drift || manifestUntracked == untracked {
		t.Fatalf("manifest edit did not expire dependency fingerprints: %q %q", manifestDrift, manifestUntracked)
	}
	writeFixture(t, root, topology.JSONFile, topologyJSON("Changed summary", "v1.1.0", `,"note":"documented"`))
	if nextDrift, nextUntracked := read(); nextDrift == manifestDrift || nextUntracked != manifestUntracked {
		t.Fatalf("declaration edit changed unrelated fingerprints: %q %q -> %q %q",
			manifestDrift, manifestUntracked, nextDrift, nextUntracked)
	}
}

func TestDependencyPublishedWaiversExpireOnManifestChange(t *testing.T) {
	const goMod = `module example.com/app

go 1.25.0

require (
	example.com/drift v2.0.0
	example.com/loose v1.0.0
)
`
	topologyJSON := func(summary, note string) string {
		return `{"nodes":[{"id":"gateway","name":"Gateway","summary":"` + summary + `"}],"auxiliary_paths":["**/*.go","go.mod"],"dependencies":[
			{"id":"runtime-go","kind":"runtime","name":"go","version":"1.25.0","manifest":"go.mod"},
			{"id":"lib-drift","kind":"library","name":"example.com/drift","version":"v1.0.0","manifest":"go.mod"` + note + `}
		]}`
	}
	root, tracked := writeDependencyTree(t, map[string]string{topology.JSONFile: topologyJSON("Original", ""), "go.mod": goMod})
	review := func() Report {
		t.Helper()
		_, report, err := ReviewTopology(t.Context(), root, "fixture", nil, tracked)
		if err != nil || len(report.HardErrors) != 0 {
			t.Fatalf("review: %+v, %v", report.HardErrors, err)
		}
		return report
	}
	const untrackedTarget, driftTarget = "dep:untracked:go.mod:example.com/loose", "dep:version:lib-drift"
	targets := []string{untrackedTarget, driftTarget}
	first := dependencyWarnings(review())
	entries := make(map[string]any, len(targets))
	for _, target := range targets {
		warning := first[target]
		if warning.ID == "" || warning.Fingerprint == "" {
			t.Fatalf("missing dependency warning %s: %+v", target, first)
		}
		entries[warning.ID] = map[string]any{
			"code": warning.Code, "target": warning.Target, "action": "ignore", "reason": "accepted by fixture review",
			"actor": "main_agent", "fingerprint": warning.Fingerprint, "handled_at": "2025-01-02T03:04:05Z",
		}
	}
	data, err := json.Marshal(map[string]any{"nodes": map[string]any{}, "warnings": entries})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, topology.ProbeJSONFile, string(data))
	handled := review()
	for _, target := range targets {
		if got := dependencyWarnings(handled)[target]; got.Status != "handled" {
			t.Fatalf("waiver %s was not reused: %+v", target, got)
		}
	}
	if handled.OpenWarningCount != 0 || !handled.Passed {
		t.Fatalf("handled waivers were not applied: open=%d passed=%v", handled.OpenWarningCount, handled.Passed)
	}
	writeFixture(t, root, topology.JSONFile, topologyJSON("Changed summary", `,"note":"documented"`))
	afterProse := dependencyWarnings(review())
	for _, target := range targets {
		if got := afterProse[target]; got.Status != "handled" {
			t.Fatalf("topology prose expired waiver %s: %+v", target, got)
		}
	}
	writeFixture(t, root, "go.mod", goMod+"\n// manifest edit\n")
	expired := dependencyWarnings(review())
	for _, target := range targets {
		if got := expired[target]; got.Status != "open" || !got.WaiverExpired() {
			t.Fatalf("manifest edit did not expire waiver %s: %+v", target, got)
		}
	}
}

func TestDirectoryDependencyDocumentFeedsDriftCheck(t *testing.T) {
	goMod := "module example.com/app\n\ngo 1.25.0\n\nrequire example.com/lib v1.2.3\n"
	skeleton := `{"granularity":"leaf","nodes":[{"id":"gateway","name":"Gateway","summary":"Fixture"}],"auxiliary_paths":["**/*.go","go.mod"]}`
	dependencies := func(extra string) string {
		return `{"dependencies":[
			{"id":"runtime-go","kind":"runtime","name":"go","version":"1.25.0","manifest":"go.mod"}` + extra + `
		]}`
	}
	root, tracked := writeDependencyTree(t, map[string]string{
		topology.DirJSONFile:     skeleton,
		topology.DirDepsJSONFile: dependencies(`,{"id":"lib","kind":"library","name":"example.com/lib","version":"v1.2.3","manifest":"go.mod"}`),
		"go.mod":                 goMod,
	})
	_, report, err := ReviewTopology(t.Context(), root, "fixture", nil, tracked)
	if err != nil || len(report.HardErrors) != 0 {
		t.Fatalf("review: %+v, %v", report.HardErrors, err)
	}
	if warnings := dependencyWarnings(report); len(warnings) != 0 {
		t.Fatalf("declared directory dependencies warned: %+v", warnings)
	}
	writeFixture(t, root, topology.DirDepsJSONFile, dependencies(""))
	_, report, err = ReviewTopology(t.Context(), root, "fixture", nil, tracked)
	if err != nil || len(report.HardErrors) != 0 {
		t.Fatalf("review after edit: %+v, %v", report.HardErrors, err)
	}
	if _, ok := dependencyWarnings(report)["dep:untracked:go.mod:example.com/lib"]; !ok {
		t.Fatalf("removed declaration was not reported: %+v", report.Warnings)
	}
}

func TestDependencyHistoryLoadsPublishedManifest(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	git("init", "-b", "main")
	git("config", "user.name", "cc-gateway")
	git("config", "user.email", "cc-gateway@local")
	for name, data := range map[string]string{
		topology.DirJSONFile:     `{"nodes":[{"id":"gateway","name":"Gateway","summary":"Fixture"}]}`,
		topology.DirDepsJSONFile: `{"dependencies":[{"id":"runtime-go","kind":"runtime","name":"go","version":"1.25.0","manifest":"go.mod"}]}`,
		"go.mod":                 "module example.com/app\n\ngo 1.25.0\n",
	} {
		absolute := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-m", "publish dependencies")
	commit := strings.TrimSpace(gitOutput(t, root, "rev-parse", "HEAD"))
	writeFixture(t, filepath.Join(root, ".cc-topology"), "dependencies.json", `{"dependencies":[]}`)
	source := dependencyHistorySource{ctx: ctx, git: &worktree.Git{}, repo: worktree.Repo{Root: root, BaseBranch: "main"}, ref: commit}
	tree, err := topology.ReadSource(source)
	if err != nil {
		t.Fatalf("read committed topology: %v", err)
	}
	if tree.DepsFile() != topology.DirDepsJSONFile || !tree.DependenciesDeclared() || len(tree.Dependencies) != 1 ||
		tree.Dependencies[0].ID != "runtime-go" {
		t.Fatalf("historical dependencies: file=%q declared=%v deps=%+v",
			tree.DepsFile(), tree.DependenciesDeclared(), tree.Dependencies)
	}
}

type dependencyHistorySource struct {
	ctx  context.Context
	git  *worktree.Git
	repo worktree.Repo
	ref  string
}

func (source dependencyHistorySource) ReadFile(name string) ([]byte, error) {
	return source.git.ReadFile(source.ctx, source.repo, source.ref, name)
}

func (source dependencyHistorySource) ListDir(prefix string) ([]string, error) {
	return source.git.ListFiles(source.ctx, source.repo, source.ref, prefix)
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(output)
}

func dependencyWarnings(report Report) map[string]Warning {
	warnings := make(map[string]Warning)
	for _, warning := range report.Warnings {
		if strings.HasPrefix(warning.Target, "dep:") {
			warnings[warning.Target] = warning
		}
	}
	return warnings
}

func sortedDependencyTargets(warnings map[string]Warning) []string {
	targets := make([]string, 0, len(warnings))
	for target := range warnings {
		targets = append(targets, target)
	}
	slices.Sort(targets)
	return targets
}
