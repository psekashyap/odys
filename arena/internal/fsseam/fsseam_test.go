package fsseam

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishInstallsAtomicallyAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "rec.json")
	if err := Publish(OS{}, dir, final, ".rec.", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := Publish(OS{}, dir, final, ".rec.", []byte("two")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(final); string(b) != "two" {
		t.Fatalf("content %q", b)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("leftover files: %v", entries)
	}
}

func TestPublishFailureBeforeRenameKeepsPreviousFile(t *testing.T) {
	for _, kind := range []Kind{OpCreateTemp, OpWrite, OpSync, OpClose, OpRename} {
		dir := t.TempDir()
		final := filepath.Join(dir, "rec.json")
		if err := Publish(OS{}, dir, final, ".rec.", []byte("old")); err != nil {
			t.Fatal(err)
		}
		f := Faulty{Inner: OS{}, Hook: FailOn(kind, "", nil, false)}
		err := Publish(f, dir, final, ".rec.", []byte("new"))
		var pe *PublishError
		if !errors.Is(err, ErrInjected) || !errors.As(err, &pe) || pe.Step != kind || pe.Renamed {
			t.Fatalf("%s: err = %v", kind, err)
		}
		if b, _ := os.ReadFile(final); string(b) != "old" {
			t.Fatalf("%s: previous content lost: %q", kind, b)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Fatalf("%s: temp not cleaned: %v", kind, entries)
		}
	}
}

func TestPublishDirSyncFailureIsReportedAsRenamed(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "rec.json")
	err := Publish(Faulty{Inner: OS{}, Hook: FailOn(OpSyncDir, "", nil, true)}, dir, final, ".rec.", []byte("x"))
	var pe *PublishError
	if !errors.As(err, &pe) || !pe.Renamed || pe.Step != OpSyncDir {
		t.Fatalf("err = %v", err)
	}
}

func TestOSReadFileRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "t")
	_ = os.WriteFile(target, []byte("x"), 0o600)
	link := filepath.Join(dir, "l")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks")
	}
	if _, err := (OS{}).ReadFile(link); err == nil {
		t.Fatal("symlink read")
	}
	if _, err := (OS{}).ReadFile(filepath.Join(dir, "missing")); !IsNotExist(err) {
		t.Fatalf("missing: %v", err)
	}
}

// CP7: every directory entry MkdirAllDurable creates is synced in its
// parent, and the parent of the target is synced even when the target
// already exists (an interrupted earlier call may never have synced it).
func TestMkdirAllDurableSyncsEveryNewEntry(t *testing.T) {
	root := t.TempDir()
	var synced []string
	fsys := Faulty{Inner: OS{}, Hook: func(op Op) error {
		if op.Kind == OpSyncDir {
			rel, _ := filepath.Rel(root, op.Path)
			synced = append(synced, rel)
		}

		return nil
	}}
	target := filepath.Join(root, "a", "b", "c")
	if err := MkdirAllDurable(fsys, target, 0o700); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		t.Fatalf("target: %v", err)
	}
	if got, want := strings.Join(synced, ","), "a/b,a,."; got != want {
		t.Fatalf("synced %s, want %s", got, want)
	}

	synced = nil
	if err := MkdirAllDurable(fsys, target, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(synced, ","); got != "a/b" {
		t.Fatalf("existing target synced %s, want a/b", got)
	}
}

func TestMkdirAllDurableReportsSyncFailure(t *testing.T) {
	root := t.TempDir()
	fsys := Faulty{Inner: OS{}, Hook: FailOn(OpSyncDir, root, nil, false)}
	if err := MkdirAllDurable(fsys, filepath.Join(root, "x"), 0o700); !errors.Is(err, ErrInjected) {
		t.Fatalf("err = %v, want the injected fsync failure", err)
	}
}

// CP7: a directory lock is exclusive across independent holders (separate
// opens model separate processes), per directory, and released by Unlock.
func TestTryLockDirIsExclusivePerDirectory(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	la, err := TryLockDir(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLockDir(a); !errors.Is(err, ErrLocked) {
		t.Fatalf("second holder: %v, want ErrLocked", err)
	}
	lb, err := TryLockDir(b)
	if err != nil {
		t.Fatalf("unrelated directory: %v", err)
	}
	if err := la.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := la.Unlock(); err != nil {
		t.Fatalf("second unlock: %v", err)
	}
	again, err := TryLockDir(a)
	if err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	_ = again.Unlock()
	_ = lb.Unlock()
}
