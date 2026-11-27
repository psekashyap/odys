package oracle

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestPrivateCopyHashesWhatRuns (O-4): the private copy's digests are of
// the bytes written into a fresh 0700 directory (files 0500), the source
// is opened without following symlinks, and changing the source afterwards
// changes nothing in the copy.
func TestPrivateCopyHashesWhatRuns(t *testing.T) {
	bin := t.TempDir()
	want := map[string]string{}
	for _, n := range Binaries {
		body := []byte("#!/bin/sh\necho " + n + "\n")
		if err := os.WriteFile(filepath.Join(bin, n), body, 0o755); err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(body)
		want[n] = hex.EncodeToString(s[:])
	}
	p, err := PrivateCopy(bin)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if fi, err := os.Stat(p.Dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("private dir: %v %v", fi, err)
	}
	for _, n := range Binaries {
		if p.SHA256[n] != want[n] {
			t.Errorf("%s: digest %s, want %s", n, p.SHA256[n], want[n])
		}
		fi, err := os.Lstat(filepath.Join(p.Dir, n))
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o500 {
			t.Errorf("%s: copy %v %v", n, fi, err)
		}
	}
	// the source is replaced after the copy: the copy is unchanged
	if err := os.WriteFile(filepath.Join(bin, "episode-inspect"), []byte("#!/bin/sh\necho replaced\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(p.Dir, "episode-inspect"))
	if s := sha256.Sum256(b); hex.EncodeToString(s[:]) != want["episode-inspect"] {
		t.Fatal("the private copy followed the source")
	}
	// a symlinked binary is refused
	link := t.TempDir()
	for _, n := range Binaries {
		if err := os.Symlink(filepath.Join(bin, n), filepath.Join(link, n)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := PrivateCopy(link); err == nil {
		t.Fatal("symlinked oracle binaries were copied")
	}
	// a missing binary is refused
	if _, err := PrivateCopy(t.TempDir()); err == nil {
		t.Fatal("an empty bin directory was accepted")
	}
	// a special file (a FIFO) in place of a binary is refused, without blocking
	fifo := t.TempDir()
	for _, n := range Binaries {
		if err := syscall.Mkfifo(filepath.Join(fifo, n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := PrivateCopy(fifo); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("a FIFO was copied as an oracle binary: %v", err)
	}
	p.Close()
	if _, err := os.Stat(p.Dir); !os.IsNotExist(err) {
		t.Fatal("Close left the private copy")
	}
}

// TestScratchCopyNeedsEmptyDestination (O-2): the oracle runs only on a
// tree this run copied; a destination that already holds anything is
// refused, an absent or empty one is accepted.
func TestScratchCopyNeedsEmptyDestination(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "dst")
	if err := ScratchCopy(src, dst); err != nil {
		t.Fatalf("absent destination: %v", err)
	}
	if err := ScratchCopy(src, dst); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("a non-empty destination was accepted: %v", err)
	}
	empty := t.TempDir()
	if err := ScratchCopy(src, empty); err != nil {
		t.Fatalf("empty destination: %v", err)
	}
	if err := ScratchCopy(src, filepath.Join(src, "inside")); err == nil {
		t.Fatal("a destination inside the source was accepted")
	}
}

// TestSourcePins: the pinned arena revision and tree are the Day 10
// baseline's (build-oracle.sh's default revision).
func TestSourcePins(t *testing.T) {
	if PinnedRevision != "614ed667c29a4ca94f823b64965d1bf25f6b3009" || PinnedArenaTree != "65f45b86ccd30a103d739f1eebad069a5f480c51" {
		t.Fatalf("pins changed: %s %s", PinnedRevision, PinnedArenaTree)
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "build-oracle.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `rev="${ODYS_ORACLE_REV:-`+PinnedRevision+`}"`) {
		t.Fatal("build-oracle.sh does not default to the pinned revision")
	}
	// the gate drops an inherited override and checks the built record against the pins (review F9)
	v, err := os.ReadFile(filepath.Join("..", "..", "scripts", "verify.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"env -u ODYS_ORACLE_REV", PinnedRevision, PinnedArenaTree} {
		if !strings.Contains(string(v), want) {
			t.Fatalf("verify.sh lacks %q", want)
		}
	}
}
