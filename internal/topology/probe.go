package topology

import (
	"encoding/json"
	"errors"
	"fmt"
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
	name, err := activeProbePath(dir)
	if err != nil {
		return ProbeDocument{}
	}
	data, err := (diskSource{dir}).ReadFile(name)
	if err != nil {
		return ProbeDocument{}
	}
	return DecodeProbeDocument(data)
}

func ActiveProbePath(root string) string {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return ProbeJSONFile
	}
	defer dir.Close()
	name, _ := activeProbePath(dir)
	return name
}

func activeProbePath(dir *os.Root) (string, error) {
	info, err := dir.Lstat(Dir)
	if errors.Is(err, os.ErrNotExist) {
		return ProbeJSONFile, nil
	}
	if err != nil {
		return DirProbeJSONFile, err
	}
	if !info.IsDir() {
		return DirProbeJSONFile, fmt.Errorf("%s must be a directory without symlinks", Dir)
	}
	for _, name := range []string{DirJSONFile, DirYAMLFile, JSONFile, YAMLFile, DirProbeJSONFile} {
		_, err := dir.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return DirProbeJSONFile, err
		}
		if name == JSONFile || name == YAMLFile {
			return ProbeJSONFile, nil
		}
		return DirProbeJSONFile, nil
	}
	return ProbeJSONFile, nil
}
