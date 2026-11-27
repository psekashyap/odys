package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
)

func TestSealWritesManifestAndPinOnce(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "episode")
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state", "RESULT.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	sum := strings.TrimSpace(out.String())
	pin, err := os.ReadFile(dir + ".SEAL.sha256")
	if err != nil || strings.TrimSpace(string(pin)) != sum {
		t.Fatalf("pin %q %v, sum %s", pin, err, sum)
	}
	if v := custody.Reverify(dir, sum); !v.OK() {
		t.Fatalf("reverify %v", v.Reasons)
	}
	if code := run([]string{dir}, &out, &errb); code != 1 {
		t.Fatalf("a second seal must refuse, exit %d", code)
	}
	if code := run(nil, &out, &errb); code != 2 {
		t.Fatalf("usage exit %d", code)
	}
}
