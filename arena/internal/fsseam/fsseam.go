// Package fsseam is the narrow filesystem-operation seam behind every Day-5
// durable write (episode archive, control-state journal, run-envelope
// record). Production code uses OS, a thin veneer over the os package. Tests
// wrap it in Faulty to fail one named operation deterministically, so no test
// ever fills a disk or crashes a process.
//
// It is deliberately not a virtual filesystem: only the operations the
// durable write sequence needs exist.
package fsseam

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Kind names one injectable operation.
type Kind string

const (
	OpMkdirAll   Kind = "MKDIR_ALL"
	OpCreateTemp Kind = "CREATE_TEMP"
	OpWrite      Kind = "WRITE"
	OpSync       Kind = "SYNC"
	OpClose      Kind = "CLOSE"
	OpRename     Kind = "RENAME"
	OpSyncDir    Kind = "SYNC_DIR"
	OpRemove     Kind = "REMOVE"
)

// Op identifies one filesystem operation. Path is the file the operation
// acts on (the destination for OpRename, the directory for OpSyncDir /
// OpMkdirAll / OpCreateTemp).
type Op struct {
	Kind Kind
	Path string
}

// File is a writable temporary file.
type File interface {
	Name() string
	Write(p []byte) (int, error)
	Sync() error
	Close() error
}

// FS is the operation set the durable write sequences use.
type FS interface {
	MkdirAll(path string, perm os.FileMode) error
	CreateTemp(dir, pattern string) (File, error)
	Rename(oldpath, newpath string) error
	SyncDir(dir string) error
	Remove(path string) error
	// ReadFile reads a regular file; a symlink or non-regular file is an
	// error. A missing file satisfies errors.Is(err, fs.ErrNotExist).
	ReadFile(path string) ([]byte, error)
	ReadDir(dir string) ([]os.DirEntry, error)
	// Lstat does not follow symlinks.
	Lstat(path string) (os.FileInfo, error)
}

// OS is the production filesystem.
type OS struct{}

var _ FS = OS{}

func (OS) MkdirAll(path string, perm os.FileMode) error { return os.MkdirAll(path, perm) }

func (OS) CreateTemp(dir, pattern string) (File, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}

	return f, nil
}

func (OS) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }

func (OS) SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()

		return err
	}

	return d.Close()
}

func (OS) Remove(path string) error { return os.Remove(path) }

func (OS) ReadFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("fsseam: %s is not a regular file", path)
	}

	return os.ReadFile(path)
}

func (OS) ReadDir(dir string) ([]os.DirEntry, error) { return os.ReadDir(dir) }

func (OS) Lstat(path string) (os.FileInfo, error) { return os.Lstat(path) }

// ErrInjected is the default injected failure.
var ErrInjected = errors.New("fsseam: injected failure")

// Faulty wraps an FS and consults Hook before every mutating operation. A
// non-nil hook result fails the operation without performing it.
type Faulty struct {
	Inner FS
	Hook  func(Op) error
}

var _ FS = Faulty{}

func (f Faulty) check(kind Kind, path string) error {
	if f.Hook == nil {
		return nil
	}

	return f.Hook(Op{Kind: kind, Path: path})
}

func (f Faulty) MkdirAll(path string, perm os.FileMode) error {
	if err := f.check(OpMkdirAll, path); err != nil {
		return err
	}

	return f.Inner.MkdirAll(path, perm)
}

func (f Faulty) CreateTemp(dir, pattern string) (File, error) {
	if err := f.check(OpCreateTemp, filepath.Join(dir, pattern)); err != nil {
		return nil, err
	}
	file, err := f.Inner.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}

	return &faultyFile{File: file, fs: f}, nil
}

func (f Faulty) Rename(oldpath, newpath string) error {
	if err := f.check(OpRename, newpath); err != nil {
		return err
	}

	return f.Inner.Rename(oldpath, newpath)
}

func (f Faulty) SyncDir(dir string) error {
	if err := f.check(OpSyncDir, dir); err != nil {
		return err
	}

	return f.Inner.SyncDir(dir)
}

func (f Faulty) Remove(path string) error {
	if err := f.check(OpRemove, path); err != nil {
		return err
	}

	return f.Inner.Remove(path)
}

func (f Faulty) ReadFile(path string) ([]byte, error)      { return f.Inner.ReadFile(path) }
func (f Faulty) ReadDir(dir string) ([]os.DirEntry, error) { return f.Inner.ReadDir(dir) }
func (f Faulty) Lstat(path string) (os.FileInfo, error)    { return f.Inner.Lstat(path) }

type faultyFile struct {
	File
	fs Faulty
}

func (f *faultyFile) Write(p []byte) (int, error) {
	if err := f.fs.check(OpWrite, f.Name()); err != nil {
		return 0, err
	}

	return f.File.Write(p)
}

func (f *faultyFile) Sync() error {
	if err := f.fs.check(OpSync, f.Name()); err != nil {
		return err
	}

	return f.File.Sync()
}

func (f *faultyFile) Close() error {
	if err := f.fs.check(OpClose, f.Name()); err != nil {
		_ = f.File.Close()

		return err
	}

	return f.File.Close()
}

// FailOn returns a hook that fails the first (or every, if repeat) operation
// of kind whose path contains substr.
func FailOn(kind Kind, substr string, err error, repeat bool) func(Op) error {
	if err == nil {
		err = ErrInjected
	}
	done := false

	return func(op Op) error {
		if op.Kind != kind || !strings.Contains(op.Path, substr) {
			return nil
		}
		if done && !repeat {
			return nil
		}
		done = true

		return err
	}
}

// PublishError reports which step of an atomic publish failed.
type PublishError struct {
	Step Kind
	Path string
	Err  error
	// Renamed is true when the rename already happened: the new content is
	// visible at Path but its durability is not established.
	Renamed bool
}

func (e *PublishError) Error() string {
	return fmt.Sprintf("fsseam: publish %s at %s: %v", e.Step, e.Path, e.Err)
}

func (e *PublishError) Unwrap() error { return e.Err }

// Publish atomically installs data at finalPath: create a temp file in
// tmpDir, write, fsync, close, rename over finalPath, fsync finalPath's
// directory. A crash or failure before the rename leaves the previous file
// (or none) untouched; the temp is removed best-effort. tmpDir must be on
// the same filesystem as finalPath.
func Publish(fsys FS, tmpDir, finalPath, tmpPrefix string, data []byte) error {
	tmp, err := fsys.CreateTemp(tmpDir, tmpPrefix+"*.tmp")
	if err != nil {
		return &PublishError{Step: OpCreateTemp, Path: tmpDir, Err: err}
	}
	name := tmp.Name()
	fail := func(step Kind, err error) error {
		_ = tmp.Close()
		_ = fsys.Remove(name)

		return &PublishError{Step: step, Path: name, Err: err}
	}

	if n, err := tmp.Write(data); err != nil {
		return fail(OpWrite, err)
	} else if n != len(data) {
		return fail(OpWrite, errors.New("short write"))
	}
	if err := tmp.Sync(); err != nil {
		return fail(OpSync, err)
	}
	if err := tmp.Close(); err != nil {
		_ = fsys.Remove(name)

		return &PublishError{Step: OpClose, Path: name, Err: err}
	}
	if err := fsys.Rename(name, finalPath); err != nil {
		_ = fsys.Remove(name)

		return &PublishError{Step: OpRename, Path: finalPath, Err: err}
	}
	if err := fsys.SyncDir(filepath.Dir(finalPath)); err != nil {
		return &PublishError{Step: OpSyncDir, Path: filepath.Dir(finalPath), Err: err, Renamed: true}
	}
	if filepath.Dir(name) != filepath.Dir(finalPath) {
		if err := fsys.SyncDir(filepath.Dir(name)); err != nil {
			return &PublishError{Step: OpSyncDir, Path: filepath.Dir(name), Err: err, Renamed: true}
		}
	}

	return nil
}

// MkdirAllDurable creates dir (and any missing parents) and fsyncs the parent
// of every directory it created, so the new directory entries survive a
// crash: a file published into a directory whose own entry is not durable
// can vanish with that directory. The parent of dir is synced even when dir
// already existed, because an interrupted earlier call may have created it
// without syncing its entry.
func MkdirAllDurable(fsys FS, dir string, perm os.FileMode) error {
	dir = filepath.Clean(dir)
	parents := []string{filepath.Dir(dir)}
	for p := dir; filepath.Dir(p) != p; p = filepath.Dir(p) {
		if _, err := fsys.Lstat(p); err == nil {
			break
		} else if !IsNotExist(err) {
			return err
		}
		if parent := filepath.Dir(p); parent != parents[len(parents)-1] {
			parents = append(parents, parent)
		}
	}
	if err := fsys.MkdirAll(dir, perm); err != nil {
		return err
	}
	for _, p := range parents {
		if err := fsys.SyncDir(p); err != nil {
			return err
		}
	}

	return nil
}

// IsNotExist reports whether err means the file is absent.
func IsNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }
