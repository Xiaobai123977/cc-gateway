package topology

import "testing"

func TestProbeDocumentRejectsUnknownFields(t *testing.T) {
	for _, data := range []string{
		`{"nodes":{"worker":{"status":"probed","note":"ok"}},"warnings":{}}`,
		`{"nodes":{"worker":{"status":"probed","note":"ok","extra":true}}}`,
	} {
		if got := DecodeProbeDocument([]byte(data)); got.Nodes != nil {
			t.Errorf("accepted unknown field in %s", data)
		}
	}
}
