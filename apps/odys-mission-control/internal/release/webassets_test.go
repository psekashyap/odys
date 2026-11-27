package release_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

func assets() fstest.MapFS {
	return fstest.MapFS{
		"index.html":                    {Data: []byte("<!doctype html>")},
		"assets/index-abc123.js":        {Data: []byte("console.log(1)")},
		"assets/index-abc123.css":       {Data: []byte("body{}")},
		"assets/inter-latin.woff2":      {Data: []byte("wOF2")},
		"favicon.svg":                   {Data: []byte("<svg/>")},
		"assets/fonts/mono-latin.woff2": {Data: []byte("wOF2b")},
	}
}

// TestWebAssetsDigest: the digest covers the exact inventory, is
// independent of how the tree is walked, and changes with any byte or name.
func TestWebAssetsDigest(t *testing.T) {
	m, d1, err := release.WebAssetsDigest(assets())
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 6 || m.Files[0].Path != "assets/fonts/mono-latin.woff2" || m.Files[5].Path != "index.html" {
		t.Fatalf("inventory %+v", m.Files)
	}
	_, d2, _ := release.WebAssetsDigest(assets())
	if d1 != d2 || !release.IsSHA256(d1) {
		t.Fatalf("not deterministic: %s %s", d1, d2)
	}
	// the same tree on a real filesystem has the same digest
	dir := t.TempDir()
	for p, f := range assets() {
		_ = os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, p), f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, d3, err := release.WebAssetsDigest(os.DirFS(dir)); err != nil || d3 != d1 {
		t.Fatalf("real tree digest %s, %v (want %s)", d3, err, d1)
	}
	for name, edit := range map[string]func(m fstest.MapFS){
		"content": func(m fstest.MapFS) { m["assets/index-abc123.js"] = &fstest.MapFile{Data: []byte("console.log(2)")} },
		"renamed": func(m fstest.MapFS) {
			m["assets/index-xyz.js"] = m["assets/index-abc123.js"]
			delete(m, "assets/index-abc123.js")
		},
		"added":   func(m fstest.MapFS) { m["assets/extra.js"] = &fstest.MapFile{Data: []byte("x")} },
		"removed": func(m fstest.MapFS) { delete(m, "favicon.svg") },
	} {
		a := assets()
		edit(a)
		if _, d, err := release.WebAssetsDigest(a); err != nil || d == d1 {
			t.Errorf("%s: digest unchanged or refused (%v)", name, err)
		}
	}
}

func TestWebAssetsRefusals(t *testing.T) {
	cases := map[string]func(m fstest.MapFS){
		"symlink": func(m fstest.MapFS) {
			m["assets/link.js"] = &fstest.MapFile{Data: []byte("index.html"), Mode: fs.ModeSymlink}
		},
		"named pipe":        func(m fstest.MapFS) { m["assets/pipe.js"] = &fstest.MapFile{Mode: fs.ModeNamedPipe} },
		"device":            func(m fstest.MapFS) { m["assets/dev.js"] = &fstest.MapFile{Mode: fs.ModeDevice} },
		"source map":        func(m fstest.MapFS) { m["assets/index.js.map"] = &fstest.MapFile{Data: []byte("{}")} },
		"unexpected type":   func(m fstest.MapFS) { m["notes.txt"] = &fstest.MapFile{Data: []byte("x")} },
		"dot-file":          func(m fstest.MapFS) { m[".env.js"] = &fstest.MapFile{Data: []byte("x")} },
		"hidden directory":  func(m fstest.MapFS) { m[".git/x.js"] = &fstest.MapFile{Data: []byte("x")} },
		"space in name":     func(m fstest.MapFS) { m["assets/a b.js"] = &fstest.MapFile{Data: []byte("x")} },
		"no index.html":     func(m fstest.MapFS) { delete(m, "index.html") },
		"index only nested": func(m fstest.MapFS) { m["sub/index.html"] = m["index.html"]; delete(m, "index.html") },
		"oversized":         func(m fstest.MapFS) { m["assets/big.js"] = &fstest.MapFile{Data: make([]byte, 16<<20+1)} },
		"nested too deep":   func(m fstest.MapFS) { m["a/b/c/d/e/f/g/h/i.js"] = &fstest.MapFile{Data: []byte("x")} },
	}
	for name, edit := range cases {
		m := assets()
		edit(m)
		_, _, err := release.WebAssetsDigest(m)
		wantCode(t, name, err, release.CodeWebAssets)
	}
	// real filesystem: a symlink and a FIFO are seen as such, never followed
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("x"), 0o644)
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "passwd.js")); err != nil {
		t.Fatal(err)
	}
	_, _, err := release.WebAssetsDigest(os.DirFS(dir))
	wantCode(t, "real symlink", err, release.CodeWebAssets)
	_ = os.Remove(filepath.Join(dir, "passwd.js"))
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.js"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = release.WebAssetsDigest(os.DirFS(dir))
	wantCode(t, "real FIFO", err, release.CodeWebAssets)
}

// TestWebAssetsFromFiles: the digest of an exact in-memory file set (what
// a server holds and serves) equals the digest of the same tree walked,
// and the same inventory rules apply to it.
func TestWebAssetsFromFiles(t *testing.T) {
	files := map[string][]byte{}
	for p, f := range assets() {
		files[p] = f.Data
	}
	_, want, err := release.WebAssetsDigest(assets())
	if err != nil {
		t.Fatal(err)
	}
	if _, got, err := release.WebAssetsFromFiles(files); err != nil || got != want {
		t.Fatalf("WebAssetsFromFiles = %s, %v; want %s", got, err, want)
	}
	for name, mutate := range map[string]func(map[string][]byte){
		"unexpected extension": func(m map[string][]byte) { m["assets/x.js.map"] = []byte("{}") },
		"dot file":             func(m map[string][]byte) { m[".env"] = []byte("x") },
		"traversal":            func(m map[string][]byte) { m["../x.js"] = []byte("x") },
		"absolute":             func(m map[string][]byte) { m["/x.js"] = []byte("x") },
		"no index.html":        func(m map[string][]byte) { delete(m, "index.html") },
		"too deep":             func(m map[string][]byte) { m["a/b/c/d/e/f/g/h/i.js"] = []byte("x") },
		"oversized":            func(m map[string][]byte) { m["big.js"] = make([]byte, 16<<20+1) },
	} {
		m := map[string][]byte{}
		for k, v := range files {
			m[k] = v
		}
		mutate(m)
		if _, _, err := release.WebAssetsFromFiles(m); release.CodeOf(err) != release.CodeWebAssets {
			t.Errorf("%s: %v, want a web_assets refusal", name, err)
		}
	}
}
