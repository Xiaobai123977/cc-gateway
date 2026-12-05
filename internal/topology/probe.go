package topology

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"time"
)

type ProbeDocument struct {
	Nodes    map[string]*ProbeSpec   `json:"nodes"`
	Warnings map[string]ProbeWarning `json:"warnings,omitempty"`
}

type ProbeWarning struct {
	Code        string    `json:"code"`
	Target      string    `json:"target"`
	Action      string    `json:"action"`
	Reason      string    `json:"reason"`
	Actor       string    `json:"actor"`
	Fingerprint string    `json:"fingerprint"`
	HandledAt   time.Time `json:"handled_at"`
}

func DecodeProbeDocument(data []byte) ProbeDocument {
	var raw struct {
		Nodes    map[string]*ProbeSpec `json:"nodes"`
		Warnings json.RawMessage       `json:"warnings"`
	}
	if len(data) > SizeLimit || json.Unmarshal(data, &raw) != nil {
		return ProbeDocument{}
	}
	doc := ProbeDocument{Nodes: raw.Nodes}
	var entries map[string]json.RawMessage
	if json.Unmarshal(raw.Warnings, &entries) == nil && len(entries) > 0 {
		doc.Warnings = make(map[string]ProbeWarning)
		for id, data := range entries {
			var entry ProbeWarning
			if len(id) == 16 && strings.Trim(id, "0123456789abcdef") == "" && json.Unmarshal(data, &entry) == nil && entry.valid() {
				entry.HandledAt = entry.HandledAt.UTC()
				doc.Warnings[id] = entry
			}
		}
	}
	return doc
}

func (w ProbeWarning) valid() bool {
	digest, ok := strings.CutPrefix(w.Fingerprint, "sha256:")
	return w.Code == "topology_quality" && w.Target != "" && w.Action == "ignore" && w.Actor == "main_agent" &&
		!blank(w.Reason) && !strings.ContainsRune(w.Reason, 0) && !w.HandledAt.IsZero() &&
		ok && len(digest) == 64 && strings.Trim(digest, "0123456789abcdef") == ""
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

func ProbePathForLayout(layout string) string {
	if layout == "directory" {
		return DirProbeJSONFile
	}
	return ProbeJSONFile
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

func SaveProbeDocument(root string, doc ProbeDocument) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	name, err := activeProbePath(dir)
	if err != nil {
		return err
	}
	return saveProbe(dir, name, doc)
}

func SaveProbeDocumentAt(root, name string, doc ProbeDocument) error {
	if name != ProbeJSONFile && name != DirProbeJSONFile {
		return fmt.Errorf("invalid probe path %q", name)
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return saveProbe(dir, name, doc)
}

func saveProbe(dir *os.Root, name string, doc ProbeDocument) error {
	if doc.Nodes == nil {
		doc.Nodes = make(map[string]*ProbeSpec)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > SizeLimit {
		return fmt.Errorf("%s exceeds the %d MiB size limit", name, SizeLimit>>20)
	}
	if name == DirProbeJSONFile {
		if err := dir.Mkdir(Dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		before, err := dir.Lstat(Dir)
		if err != nil {
			return err
		}
		if !before.IsDir() {
			return fmt.Errorf("%s must be a directory without symlinks", Dir)
		}
		sub, err := dir.OpenRoot(Dir)
		if err != nil {
			return err
		}
		defer sub.Close()
		after, err := sub.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			return fmt.Errorf("%s changed while opening", Dir)
		}
		dir = sub
	}
	base := path.Base(name)
	if info, err := dir.Lstat(base); err == nil {
		if !info.Mode().IsRegular() || info.Size() > SizeLimit {
			return fmt.Errorf("%s must be a regular file within the %d MiB size limit", name, SizeLimit>>20)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temp := ".cc-probe-" + rand.Text() + ".tmp"
	file, err := dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(temp)
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return dir.Rename(temp, base)
}
