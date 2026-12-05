package topology

import "testing"

func TestProbeDocumentIgnoresLegacyWarnings(t *testing.T) {
	root := t.TempDir()
	layoutFile(t, root, DirJSONFile, `{"nodes":[]}`)
	layoutFile(t, root, DirProbeJSONFile, `{"nodes":{"worker":{"status":"probed","note":"legacy evidence"}},"warnings":{"anything":[true]}}`)
	if path := ActiveProbePath(root); path != DirProbeJSONFile {
		t.Fatalf("active probe path: %s", path)
	}
	if got := LoadProbeDocument(root).Nodes["worker"]; !got.Valid() || got.Note != "legacy evidence" {
		t.Fatalf("probe note: %+v", got)
	}
}
