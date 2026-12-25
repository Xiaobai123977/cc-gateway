package topology

import "testing"

func TestProbeDocumentRejectsUnknownFields(t *testing.T) {
	for _, data := range []string{
		`{"nodes":{"worker":{"status":"probed","note":"ok"}},"warnings":{}}`,
		`{"nodes":{"worker":{"status":"probed","note":"ok","extra":true}}}`,
		`{"checks":[{"name":"test","status":"passed","extra":1}]}`,
		`{"passes":{"a.go":{"note":"ok","extra":true}}}`,
	} {
		if got := DecodeProbeDocument([]byte(data)); got.Nodes != nil || got.Checks != nil || got.Passes != nil {
			t.Errorf("accepted unknown field in %s", data)
		}
		if _, err := DecodeProbeDocumentStrict([]byte(data)); err == nil {
			t.Errorf("strict decode accepted unknown field in %s", data)
		}
	}
}

func TestProbeDocumentChecksAndPasses(t *testing.T) {
	raw := `{
		"nodes": {"worker": {"status": "probed", "note": "checked locally"}},
		"checks": [
			{"name": "go test", "status": "passed", "note": "all green"},
			{"name": "e2e", "status": "untested", "note": "no docker"},
			{"name": "lint", "status": "failed", "note": "1 warning"}
		],
		"passes": {
			"legacy.txt": {"kind": "unowned_file", "note": "Owned externally"},
			"blank.txt": {"note": "   "}
		}
	}`
	doc, err := DecodeProbeDocumentStrict([]byte(raw))
	if err != nil {
		t.Fatalf("strict decode: %v", err)
	}
	if !doc.Nodes["worker"].Valid() || len(doc.Checks) != 3 {
		t.Fatalf("unexpected probe doc: %+v", doc)
	}
	for _, c := range doc.Checks {
		if !c.Valid() {
			t.Fatalf("expected valid check: %+v", c)
		}
	}
	if (CheckEntry{Name: "", Status: "passed"}).Valid() || (CheckEntry{Name: "x", Status: "skipped"}).Valid() {
		t.Fatal("accepted invalid check entry")
	}
	if !doc.Passes["legacy.txt"].Valid() || doc.Passes["blank.txt"].Valid() || (*PassEntry)(nil).Valid() {
		t.Fatalf("pass validation mismatch: %+v", doc.Passes)
	}
}
