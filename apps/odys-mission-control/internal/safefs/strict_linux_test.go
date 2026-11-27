//go:build linux && (amd64 || arm64)

package safefs

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestStrictOnLinux(t *testing.T) {
	s, err := Take(tree(t), DefaultLimits)
	if err != nil || !s.Strict() {
		t.Fatalf("Take = %v, strict %v; want a strict snapshot on Linux", err, s != nil && s.Strict())
	}
}

// Special files and hard links are refused from the open descriptor's
// fstat (O_NONBLOCK keeps a FIFO from blocking the open).
func TestStrictRefusesSpecialFilesAndHardLinks(t *testing.T) {
	t.Run("fifo", func(t *testing.T) {
		dir := tree(t)
		must(t, syscall.Mkfifo(filepath.Join(dir, "pipe.js"), 0o644))
		if _, err := Take(dir, DefaultLimits); !errors.Is(err, ErrRefused) {
			t.Fatalf("Take = %v", err)
		}
	})
	t.Run("hard link", func(t *testing.T) {
		dir := tree(t)
		must(t, os.Link(filepath.Join(dir, "index.html"), filepath.Join(dir, "copy.html")))
		if _, err := Take(dir, DefaultLimits); !errors.Is(err, ErrRefused) {
			t.Fatalf("Take = %v", err)
		}
	})
	t.Run("socket", func(t *testing.T) {
		dir := tree(t)
		fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		must(t, err)
		defer syscall.Close(fd)
		must(t, syscall.Bind(fd, &syscall.SockaddrUnix{Name: filepath.Join(dir, "sock")}))
		if _, err := Take(dir, DefaultLimits); !errors.Is(err, ErrRefused) {
			t.Fatalf("Take = %v", err)
		}
	})
}

// Substitution during acquisition: the tree changes between listing and
// open, or between fstat and read. Each change is refused, or yields the
// bytes actually read (which a release's digest then refuses: brainserve).
func TestStrictSubstitutionDuringAcquisition(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	must(t, os.WriteFile(secret, []byte("SECRET-CONTENT"), 0o644))
	refused := map[string]hooks{
		"file swapped for a symlink before open": {beforeOpen: func(rel string) {
			if rel == "index.html" {
				swap(t, rel, func(p string) { must(t, os.Symlink(secret, p)) })
			}
		}},
		"directory swapped for a symlink before open": {beforeOpen: func(rel string) {
			if rel == "assets" {
				swap(t, rel, func(p string) { must(t, os.Symlink(filepath.Dir(secret), p)) })
			}
		}},
		"file swapped for a FIFO before open": {beforeOpen: func(rel string) {
			if rel == "odys.svg" {
				swap(t, rel, func(p string) { must(t, syscall.Mkfifo(p, 0o644)) })
			}
		}},
		"file grown between fstat and read": {beforeRead: func(rel string) {
			if rel == "index.html" {
				appendTo(t, rel, "<script>evil()</script>")
			}
		}},
		"file truncated between fstat and read": {beforeRead: func(rel string) {
			if rel == "assets/app-1.js" {
				must(t, os.Truncate(filepath.Join(current, rel), 3))
			}
		}},
		"file hard-linked before open": {beforeOpen: func(rel string) {
			if rel == "odys.svg" {
				must(t, os.Link(filepath.Join(current, rel), filepath.Join(t.TempDir(), "x")))
			}
		}},
	}
	for name, h := range refused {
		t.Run(name, func(t *testing.T) {
			current = tree(t)
			if s, err := take(current, DefaultLimits, h); !errors.Is(err, ErrRefused) {
				t.Fatalf("take = %v, %v; want a refusal", s, err)
			}
		})
	}

	// Same-size different content, or an extra file appearing in a
	// directory not yet listed, is captured exactly as read: the snapshot
	// is self-consistent, and the release digest decides (brainserve tests).
	t.Run("content replaced before open is what is held", func(t *testing.T) {
		current = tree(t)
		s, err := take(current, DefaultLimits, hooks{beforeOpen: func(rel string) {
			if rel == "assets/app-1.js" {
				must(t, os.WriteFile(filepath.Join(current, rel), []byte("console.log(2)"), 0o644))
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := s.ReadFile("assets/app-1.js"); !bytes.Equal(got, []byte("console.log(2)")) {
			t.Fatalf("held %q, want the bytes read", got)
		}
	})
	t.Run("extra file added during acquisition is held", func(t *testing.T) {
		current = tree(t)
		s, err := take(current, DefaultLimits, hooks{beforeOpen: func(rel string) {
			if rel == "assets" {
				must(t, os.WriteFile(filepath.Join(current, "assets", "late.js"), []byte("late()"), 0o644))
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReadFile("assets/late.js"); err != nil {
			t.Fatalf("extra file not held: %v", err)
		}
	})
}

// current is the tree a substitution hook changes.
var current string

func swap(t *testing.T, rel string, create func(p string)) {
	t.Helper()
	p := filepath.Join(current, rel)
	must(t, os.RemoveAll(p))
	create(p)
}

func appendTo(t *testing.T, rel, s string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(current, rel), os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteString(s)
	must(t, err)
	must(t, f.Close())
}

// TestPortableFallback runs this package's portable tests against the
// best-effort implementation (safefs_other.go: macOS and other platforms,
// synthetic demonstrations only), built for this host's 32-bit sibling
// architecture so it runs here.
func TestPortableFallback(t *testing.T) {
	arch := map[string]string{"amd64": "386", "arm64": "arm"}[runtime.GOARCH]
	cmd := exec.Command("go", "test", "-count=1", "-run", "^TestSnapshot", ".")
	cmd.Env = append(os.Environ(), "GOARCH="+arch, "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("portable snapshot tests (GOARCH=%s): %v\n%s", arch, err, out)
	}
}
