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
		return ProbeDocument{}, fmt.Errorf("parse %s: %w", DirProbeJSONFile, err)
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
