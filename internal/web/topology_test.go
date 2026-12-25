package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/topology"
)

func TestDashboardTopologyAndCoverage(t *testing.T) {
	dir := t.TempDir()
	write := func(name, contents string) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(topology.DirJSONFile, `{"nodes":[
		{"id":"app","name":"App","children":[{"id":"entry","name":"Entry","summary":"Runs the program","constraints":["Stable interface"],"children":[{"id":"source","name":"Main source","kind":"symbol","code_anchors":[{"path":"entry.go","symbols":["Run"]}]}]}]},
		{"id":"other","name":"Other","code_anchors":[{"path":"dead.go"},{"path":"missing.go"}]}
	],"edges":[{"from":"source","to":"other"}]}`)
	write(topology.DirProbeJSONFile, `{"nodes":{"entry":{"status":"probed","note":"Runs the fixture"},"source":{"status":"unprobeable","note":"Needs a physical device"},"missing":{"status":"probed","note":"Unknown node"}},"passes":{"notes.txt":{"kind":"unowned_file","note":"Intentional notes"}}}`)
	write(topology.DirDepsJSONFile, `{"dependencies":[{"id":"git","kind":"cli","name":"Git","consumers":["entry"]}]}`)
	write("entry.go", "package fixture\n\nfunc Run() {}\n")
	write("dead.go", "package fixture\n\nfunc Obsolete() {}\n")
	write("orphan.go", "package fixture\n\nfunc Orphan() {}\n")
	write("orphan2.go", "package fixture\n\nfunc Orphan2() {}\n")
	write("notes.txt", "unowned\n")
	tasks, err := manager.New(nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	mux := http.NewServeMux()
	Register(mux, tasks)
	get := func(query string, expected int, result any) {
		t.Helper()
		path := "/api/topology?workdir=" + url.QueryEscape(dir) + query
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		if res.Code != expected || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: HTTP %d: %s", path, res.Code, res.Body)
		}
		if result != nil {
			if err := json.Unmarshal(res.Body.Bytes(), result); err != nil {
				t.Fatal(err)
			}
		}
	}
	var overview topology.Overview
	get("", http.StatusOK, &overview)
	if len(overview.Nodes) != 3 || overview.Nodes[2].ParentID != "app" || overview.Nodes[2].OwnedFiles != 1 ||
		overview.Nodes[0].OwnedFiles != 1 || len(overview.Edges) != 1 || overview.Edges[0].From != "entry" || overview.Edges[0].To != "other" {
		t.Fatalf("overview: %+v", overview)
	}
	if overview.ProbeCount != 2 || len(overview.Nodes[0].Probes) != 2 || len(overview.Nodes[2].Probes) != 2 ||
		overview.Nodes[2].Probes[1].ID != "source" || overview.Nodes[2].Probes[1].Status != "unprobeable" || len(overview.Nodes[1].Probes) != 0 {
		t.Fatalf("overview probes: %+v", overview)
	}
	var detail manager.TopologyQueryResult
	get("&mode=node&node_id=entry", http.StatusOK, &detail)
	if detail.Node == nil || detail.Node.Probe == nil || detail.Node.Probe.Note != "Runs the fixture" || len(detail.Node.Dependencies) != 1 {
		t.Fatalf("node: %+v", detail.Node)
	}
	get("&mode=lookup&path=entry.go&line=3", http.StatusOK, &detail)
	if len(detail.Matches) != 1 || detail.Matches[0].MatchedLines != [2]int{3, 3} {
		t.Fatalf("lookup: %+v", detail.Matches)
	}
	var cov manager.TopologyQueryResult
	get("&mode=coverage&limit=2&offset=0", http.StatusOK, &cov)
	if cov.Coverage == nil || cov.Coverage.TotalFiles != 5 || cov.Coverage.OwnedFiles != 2 || cov.Coverage.UnownedFiles != 3 ||
		cov.Coverage.Total != 3 || len(cov.Coverage.Gaps) != 2 || cov.Coverage.NextOffset != 2 || len(cov.Coverage.Passed) != 1 {
		t.Fatalf("coverage first page: %+v", cov.Coverage)
	}
	var next manager.TopologyQueryResult
	get("&mode=coverage&limit=2&offset=2", http.StatusOK, &next)
	if next.Coverage == nil || len(next.Coverage.Gaps) != 1 || next.Coverage.NextOffset != 0 {
		t.Fatalf("coverage second page: %+v", next.Coverage)
	}
	foundMissing := false
	for _, gap := range append(cov.Coverage.Gaps, next.Coverage.Gaps...) {
		foundMissing = foundMissing || (gap.Kind == "missing_anchor_file" && strings.Contains(gap.Path, "missing.go"))
	}
	if !foundMissing {
		t.Fatalf("missing anchor finding absent: %+v / %+v", cov.Coverage.Gaps, next.Coverage.Gaps)
	}
	for _, query := range []string{"&mode=node&node_id=absent", "&mode=coverage&limit=x"} {
		get(query, http.StatusBadRequest, nil)
	}
}
