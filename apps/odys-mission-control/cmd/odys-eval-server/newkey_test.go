package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNewKeyRefusesSharedAndRepositoryPaths (F-3): `new-key` applies the
// rule the other key-writing tools apply: an absolute path, outside any git
// checkout, under a directory not writable by group or others. A refused
// path leaves no file.
func TestNewKeyRefusesSharedAndRepositoryPaths(t *testing.T) {
	base := t.TempDir()
	git := filepath.Join(base, "checkout")
	if err := os.MkdirAll(filepath.Join(git, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(base, "private"), link); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(base, "private")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ path, want string }{
		"relative":            {"eval.key", "absolute path"},
		"inside a checkout":   {filepath.Join(git, "state", "eval.key"), "git checkout"},
		"shared directory":    {filepath.Join(shared, "eval.key"), "writable by group or others"},
		"symlinked directory": {filepath.Join(link, "eval.key"), "real directory"},
		"missing directory":   {filepath.Join(base, "none", "eval.key"), "no such file"},
		"no path":             {"", "required"},
	} {
		var errb bytes.Buffer
		args := []string{"new-key"}
		if tc.path != "" {
			args = append(args, "--key-file", tc.path)
		}
		err := run(args, &errb, &errb)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error mentioning %q", name, err, tc.want)
		}
		if tc.path != "" {
			if _, serr := os.Lstat(tc.path); serr == nil {
				t.Errorf("%s: a refused new-key left a file", name)
			}
		}
	}
	key := filepath.Join(private, "eval.key")
	var errb bytes.Buffer
	if err := run([]string{"new-key", "--key-file", key}, &errb, &errb); err != nil {
		t.Fatalf("private directory refused: %v", err)
	}
	if fi, err := os.Lstat(key); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key: %v %v", fi, err)
	}
	if err := run([]string{"new-key", "--key-file", key}, &errb, &errb); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second new-key: %v", err)
	}
}
