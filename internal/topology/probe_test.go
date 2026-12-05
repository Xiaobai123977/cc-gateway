package topology

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProbeDocumentRoundTripAndMalformedWarning(t *testing.T) {
	root := t.TempDir()
	const warningID = "0011223344556677"
	handledAt := time.Date(2026, 12, 5, 10, 15, 0, 0, time.FixedZone("UTC+05:45", 5*60*60+45*60))
	doc := ProbeDocument{
		Nodes: map[string]*ProbeSpec{"worker": {Status: "probed", Note: "submit returned HTTP 200"}},
		Warnings: map[string]ProbeWarning{warningID: {Code: "topology_quality", Target: "vague_summary:worker",
			Action: "ignore", Reason: "The upstream name is still pending", Actor: "main_agent",
			Fingerprint: "sha256:" + strings.Repeat("a", 64), HandledAt: handledAt}},
	}
	if err := SaveProbeDocumentAt(root, ProbeJSONFile, doc); err != nil {
		t.Fatal(err)
	}
	loaded := LoadProbeDocument(root)
	expected := doc.Warnings[warningID]
	expected.HandledAt = handledAt.UTC()
	if loaded.Nodes["worker"] == nil || *loaded.Nodes["worker"] != *doc.Nodes["worker"] || loaded.Warnings[warningID] != expected {
		t.Fatalf("round trip: %+v", loaded)
	}
	name := filepath.Join(root, ProbeJSONFile)
	data := `{"nodes":{"worker":{"status":"probed","note":"legacy evidence"}},"warnings":{"0011223344556677":{"handled_at":42}}}`
	if err := os.WriteFile(name, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	loaded = LoadProbeDocument(root)
	if len(loaded.Warnings) != 0 || loaded.Nodes["worker"].Note != "legacy evidence" {
		t.Fatalf("malformed entry lost notes: %+v", loaded)
	}
	if err := SaveProbeDocumentAt(root, ProbeJSONFile, ProbeDocument{}); err != nil {
		t.Fatal(err)
	}
	if loaded = LoadProbeDocument(root); loaded.Nodes == nil || len(loaded.Warnings) != 0 {
		t.Fatalf("empty document: %+v", loaded)
	}
}
