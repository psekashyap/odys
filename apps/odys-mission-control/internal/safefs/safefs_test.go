package safefs

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// tree writes a small web tree and returns its directory.
func tree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range map[string]string{
		"index.html":       "<!doctype html><title>t</title>",
		"odys.svg":         "<svg/>",
		"assets/app-1.js":  "console.log(1)",
		"assets/app-1.css": "body{}",
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

func TestSnapshotHoldsExactBytes(t *testing.T) {
	dir := tree(t)
	s, err := Take(dir, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	files := s.Files()
	if len(files) != 4 || string(files["assets/app-1.js"]) != "console.log(1)" {
		t.Fatalf("snapshot = %v", files)
	}
	b, err := fs.ReadFile(s, "index.html")
	if err != nil || string(b) != "<!doctype html><title>t</title>" {
		t.Fatalf("ReadFile = %q, %v", b, err)
	}
	f, err := s.Open("odys.svg")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	if fi, _ := f.Stat(); string(got) != "<svg/>" || fi.Size() != 6 || fi.IsDir() {
		t.Fatalf("Open = %q", got)
	}
	for _, bad := range []string{"missing.js", "../index.html", "/index.html", "assets", "assets/../index.html", ""} {
		if _, err := s.Open(bad); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Open(%q) = %v, want not-exist", bad, err)
		}
	}
	// returned bytes are copies: mutating them never changes the snapshot
	b[0] = 'X'
	files["index.html"][0] = 'X'
	if again, _ := s.ReadFile("index.html"); again[0] != '<' {
		t.Fatal("snapshot bytes were mutated through a returned slice")
	}
}

// After acquisition the live directory no longer matters: modified,
// replaced, removed or symlinked files leave the served bytes unchanged.
func TestSnapshotImmuneToLaterChanges(t *testing.T) {
	dir := tree(t)
	s, err := Take(dir, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	before := s.Files()
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	must(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html>CHANGED"), 0o644))
	must(t, os.Remove(filepath.Join(dir, "odys.svg")))
	must(t, os.Symlink(secret, filepath.Join(dir, "odys.svg")))
	must(t, os.Rename(filepath.Join(dir, "assets"), filepath.Join(dir, "gone")))
	must(t, os.Symlink(filepath.Dir(secret), filepath.Join(dir, "assets")))
	must(t, os.WriteFile(filepath.Join(dir, "extra.js"), []byte("evil()"), 0o644))
	after := s.Files()
	if len(after) != len(before) {
		t.Fatalf("snapshot changed size: %d -> %d", len(before), len(after))
	}
	for k, v := range before {
		if !bytes.Equal(after[k], v) {
			t.Fatalf("%s changed after the snapshot", k)
		}
	}
	if _, err := s.Open("extra.js"); err == nil {
		t.Fatal("a file added after the snapshot is served")
	}
}

func TestSnapshotRefusals(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"symlinked file": func(t *testing.T, dir string) {
			must(t, os.Remove(filepath.Join(dir, "odys.svg")))
			must(t, os.Symlink(filepath.Join(dir, "index.html"), filepath.Join(dir, "odys.svg")))
		},
		"symlinked directory": func(t *testing.T, dir string) {
			other := t.TempDir()
			must(t, os.WriteFile(filepath.Join(other, "x.js"), []byte("x"), 0o644))
			must(t, os.Symlink(other, filepath.Join(dir, "lib")))
		},
		"dangling symlink": func(t *testing.T, dir string) {
			must(t, os.Symlink("/nonexistent", filepath.Join(dir, "a.js")))
		},
		"dot file": func(t *testing.T, dir string) {
			must(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("x"), 0o644))
		},
		"dot directory": func(t *testing.T, dir string) {
			must(t, os.Mkdir(filepath.Join(dir, ".vite"), 0o755))
		},
		"unexpected name": func(t *testing.T, dir string) {
			must(t, os.WriteFile(filepath.Join(dir, "a b.js"), []byte("x"), 0o644))
		},
		"too many files": func(t *testing.T, dir string) {
			for _, n := range []string{"a.js", "b.js"} {
				must(t, os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644))
			}
		},
		"file too large": func(t *testing.T, dir string) {
			must(t, os.WriteFile(filepath.Join(dir, "big.js"), bytes.Repeat([]byte("x"), 1025), 0o644))
		},
		"total too large": func(t *testing.T, dir string) {
			must(t, os.WriteFile(filepath.Join(dir, "a.js"), bytes.Repeat([]byte("x"), 1000), 0o644))
		},
		"too deep": func(t *testing.T, dir string) {
			deep := filepath.Join(dir, "a", "b", "c", "d")
			must(t, os.MkdirAll(deep, 0o755))
			must(t, os.WriteFile(filepath.Join(deep, "x.js"), []byte("x"), 0o644))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			dir := tree(t)
			mutate(t, dir)
			l := Limits{MaxFiles: 64, MaxFileBytes: 1024, MaxTotalBytes: 1 << 20, MaxDepth: 2}
			switch name {
			case "too many files":
				l.MaxFiles = 5
			case "total too large":
				l.MaxTotalBytes = 1000
			}
			if s, err := Take(dir, l); !errors.Is(err, ErrRefused) {
				t.Fatalf("Take = %v, %v; want a refusal", s, err)
			}
		})
	}
	t.Run("symlinked root", func(t *testing.T) {
		dir := tree(t)
		link := filepath.Join(t.TempDir(), "web")
		must(t, os.Symlink(dir, link))
		if _, err := Take(link, DefaultLimits); !errors.Is(err, ErrRefused) {
			t.Fatalf("Take(symlink) = %v", err)
		}
	})
	t.Run("missing root", func(t *testing.T) {
		if _, err := Take(filepath.Join(t.TempDir(), "absent"), DefaultLimits); !errors.Is(err, ErrRefused) {
			t.Fatalf("Take(absent) = %v", err)
		}
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
