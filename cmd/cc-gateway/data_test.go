package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestResolveDataDirectory(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "app", "cc-gateway.exe")
	portable := filepath.Join(filepath.Dir(exe), "cc-gateway-data")
	cache := filepath.Join(root, "cache")
	config := filepath.Join(root, "config")
	fallback := filepath.Join(cache, "cc-gateway")
	ok := func(s string) func() (string, error) { return func() (string, error) { return s, nil } }
	for _, tc := range []struct {
		name, explicit, want string
		windows              bool
		denied               []string
		probed               []string
		wantError            bool
	}{
		{name: "explicit", explicit: filepath.Join(root, "custom"), windows: true, want: filepath.Join(root, "custom")},
		{name: "portable", windows: true, want: portable, probed: []string{portable}},
		{name: "fallback", windows: true, denied: []string{portable}, want: fallback, probed: []string{portable, fallback}},
		{name: "unwritable fallback", windows: true, denied: []string{portable, fallback}, want: fallback, probed: []string{portable, fallback}, wantError: true},
		{name: "other platforms", want: filepath.Join(config, "cc-gateway")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var probed []string
			path, err := resolveDataDirectory(tc.explicit, tc.windows, ok(exe), ok(cache), ok(config), func(path string) error {
				probed = append(probed, path)
				for _, denied := range tc.denied {
					if path == denied {
						return os.ErrPermission
					}
				}
				return nil
			})
			if path != tc.want || !reflect.DeepEqual(probed, tc.probed) || (err != nil) != tc.wantError {
				t.Fatalf("directory = %q, probed = %v, err = %v", path, probed, err)
			}
		})
	}
	path, err := resolveDataDirectory("", true, func() (string, error) {
		return "", errors.New("executable unavailable")
	}, ok(cache), ok(config), writableDirectory)
	if err != nil || path != fallback {
		t.Fatalf("could not fall back without executable path: %q, %v", path, err)
	}
}

func TestLogRotatesOnceAtStartup(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cc-gateway.log"), []byte("previous\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cc-gateway.log.1"), []byte("old backup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log, err := openLog(dir, 4)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"abc\n", "def\n", "ghi\n"} {
		if _, err = log.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if err = log.Close(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"cc-gateway.log": "abc\ndef\nghi\n", "cc-gateway.log.1": "previous\n"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v", name, got, err)
		}
	}
}
