package topology

import (
	"errors"
	"fmt"
	"os"
)

type ProbeDocument struct {
	Nodes  map[string]*ProbeSpec `json:"nodes,omitempty"`
	Checks []CheckEntry          `json:"checks,omitempty"`
	Passes map[string]*PassEntry `json:"passes,omitempty"`
}

func DecodeProbeDocumentStrict(data []byte) (ProbeDocument, error) {
	if len(data) > SizeLimit {
		return ProbeDocument{}, fmt.Errorf("%s exceeds the %d MiB size limit", DirProbeJSONFile, SizeLimit>>20)
	}
	var doc ProbeDocument
	if err := decodeFile(data, &doc); err != nil {
		return ProbeDocument{}, fmt.Errorf(`parse %s: %w (expected format: {"nodes":{"<id>":{"status":"probed|unprobeable","note":"..."}},"checks":[{"name":"...","status":"passed|failed|untested","note":"..."}],"passes":{"<target>":{"note":"..."}}})`, DirProbeJSONFile, err)
	}
	return doc, nil
}

func DecodeProbeDocument(data []byte) ProbeDocument {
	doc, err := DecodeProbeDocumentStrict(data)
	if err != nil {
		return ProbeDocument{}
	}
	return doc
}

func LoadProbeDocumentStrict(root string) (ProbeDocument, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return ProbeDocument{}, err
	}
	defer dir.Close()
	data, err := (diskSource{dir}).ReadFile(DirProbeJSONFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ProbeDocument{}, nil
		}
		return ProbeDocument{}, err
	}
	return DecodeProbeDocumentStrict(data)
}

func LoadProbeDocument(root string) ProbeDocument {
	doc, err := LoadProbeDocumentStrict(root)
	if err != nil {
		return ProbeDocument{}
	}
	return doc
}

// MergeProbeDocuments performs a deterministic 3-way merge of .cc-topology/probe.json.
// It returns ok=false if both sides modified the same node or pass key to different values.
func MergeProbeDocuments(base, ours, theirs ProbeDocument) (ProbeDocument, bool) {
	nodes, ok := mergeMap3(base.Nodes, ours.Nodes, theirs.Nodes)
	if !ok {
		return ProbeDocument{}, false
	}
	passes, ok := mergeMap3(base.Passes, ours.Passes, theirs.Passes)
	if !ok {
		return ProbeDocument{}, false
	}
	baseChecks := make(map[CheckEntry]bool, len(base.Checks))
	for _, c := range base.Checks {
		baseChecks[c] = true
	}
	checks := make([]CheckEntry, 0, len(ours.Checks)+len(theirs.Checks))
	seen := make(map[CheckEntry]bool, len(ours.Checks)+len(theirs.Checks))
	for _, c := range ours.Checks {
		if !seen[c] {
			seen[c] = true
			checks = append(checks, c)
		}
	}
	for _, c := range theirs.Checks {
		if !baseChecks[c] && !seen[c] {
			seen[c] = true
			checks = append(checks, c)
		}
	}
	return ProbeDocument{Nodes: nodes, Checks: checks, Passes: passes}, true
}

func mergeMap3[T comparable](base, ours, theirs map[string]*T) (map[string]*T, bool) {
	keys := make(map[string]struct{}, len(base)+len(ours)+len(theirs))
	for k := range base {
		keys[k] = struct{}{}
	}
	for k := range ours {
		keys[k] = struct{}{}
	}
	for k := range theirs {
		keys[k] = struct{}{}
	}
	eq := func(a, b *T) bool {
		if a == nil || b == nil {
			return a == b
		}
		return *a == *b
	}
	var out map[string]*T
	set := func(k string, v *T) {
		if v == nil {
			return
		}
		if out == nil {
			out = make(map[string]*T)
		}
		cp := *v
		out[k] = &cp
	}
	for k := range keys {
		b, o, t := base[k], ours[k], theirs[k]
		switch {
		case eq(o, t):
			set(k, o)
		case eq(o, b):
			set(k, t)
		case eq(t, b):
			set(k, o)
		default:
			return nil, false
		}
	}
	return out, true
}
