package topology

import (
	"encoding/json"
	"os"
)

type ProbeDocument struct {
	Nodes map[string]*ProbeSpec `json:"nodes"`
}

func DecodeProbeDocument(data []byte) ProbeDocument {
	var doc ProbeDocument
	if len(data) > SizeLimit || json.Unmarshal(data, &doc) != nil {
		return ProbeDocument{}
	}
	return doc
}

func LoadProbeDocument(root string) ProbeDocument {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return ProbeDocument{}
	}
	defer dir.Close()
	data, err := (diskSource{dir}).ReadFile(DirProbeJSONFile)
	if err != nil {
		return ProbeDocument{}
	}
	return DecodeProbeDocument(data)
}
