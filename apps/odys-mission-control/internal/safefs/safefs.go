// Package safefs takes an immutable in-memory snapshot of a directory tree
// (the built web application), so a server serves exactly the bytes it
// read and checked, never the live directory.
//
// On Linux (amd64, arm64) the snapshot is strict: every directory and file
// is opened relative to its parent's descriptor with O_NOFOLLOW (and files
// with O_NONBLOCK), fstat-ed through the open descriptor, and read from that
// same descriptor with a bound. A symlink, FIFO, device, socket, hard link,
// dot-name or a file that grows or shrinks while it is read is refused. A
// change during acquisition can therefore only cause a refusal or produce
// different bytes, which a release's digest then refuses.
//
// Elsewhere the snapshot is best-effort (os.Root and Lstat; Strict reports
// false): enough for labelled synthetic demonstrations, never accepted for
// a release.
package safefs

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"time"
)

// Limits bound a snapshot.
type Limits struct {
	MaxFiles      int
	MaxFileBytes  int64
	MaxTotalBytes int64
	MaxDepth      int
}

// DefaultLimits match the release web-asset bounds.
var DefaultLimits = Limits{MaxFiles: 4096, MaxFileBytes: 16 << 20, MaxTotalBytes: 64 << 20, MaxDepth: 8}

// ErrRefused wraps every refusal.
var ErrRefused = errors.New("safefs: refused")

var nameOK = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// Snapshot is an immutable set of files (slash paths to bytes). It is an
// fs.FS whose reads return copies.
type Snapshot struct {
	files  map[string][]byte
	strict bool
}

// Strict reports whether the snapshot was taken with descriptor-relative,
// no-follow, bounded reads (Linux).
func (s *Snapshot) Strict() bool { return s.strict }

// Files returns a copy of the snapshot's contents.
func (s *Snapshot) Files() map[string][]byte {
	out := make(map[string][]byte, len(s.files))
	for k, v := range s.files {
		out[k] = bytes.Clone(v)
	}

	return out
}

// Open opens a file of the snapshot (directories are not listed).
func (s *Snapshot) Open(name string) (fs.File, error) {
	b, ok := s.lookup(name)
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}

	return &file{name: path.Base(name), r: bytes.NewReader(b), size: int64(len(b))}, nil
}

// ReadFile returns a copy of a file of the snapshot.
func (s *Snapshot) ReadFile(name string) ([]byte, error) {
	b, ok := s.lookup(name)
	if !ok {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: fs.ErrNotExist}
	}

	return bytes.Clone(b), nil
}

// Stat describes a file of the snapshot.
func (s *Snapshot) Stat(name string) (fs.FileInfo, error) {
	b, ok := s.lookup(name)
	if !ok {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}

	return info{name: path.Base(name), size: int64(len(b))}, nil
}

func (s *Snapshot) lookup(name string) ([]byte, bool) {
	if !fs.ValidPath(name) {
		return nil, false
	}
	b, ok := s.files[name]

	return b, ok
}

type file struct {
	name string
	r    *bytes.Reader
	size int64
}

func (f *file) Stat() (fs.FileInfo, error) { return info{name: f.name, size: f.size}, nil }
func (f *file) Read(p []byte) (int, error) { return f.r.Read(p) }
func (f *file) Close() error               { return nil }

type info struct {
	name string
	size int64
}

func (i info) Name() string       { return i.name }
func (i info) Size() int64        { return i.size }
func (i info) Mode() fs.FileMode  { return 0o444 }
func (i info) ModTime() time.Time { return time.Time{} }
func (i info) IsDir() bool        { return false }
func (i info) Sys() any           { return nil }

// collector accumulates files under the limits.
type collector struct {
	l     Limits
	files map[string][]byte
	total int64
}

func (c *collector) add(rel string, b []byte) error {
	if len(c.files) >= c.l.MaxFiles {
		return refuse(rel, "more files than the limit")
	}
	if c.total += int64(len(b)); c.total > c.l.MaxTotalBytes {
		return refuse(rel, "snapshot larger than the limit")
	}
	c.files[rel] = b

	return nil
}

func sortedNames(names []string) []string {
	sort.Strings(names)

	return names
}

// readExactly reads a file of the stated size from r, refusing one that
// grows or shrinks while it is read.
func readExactly(r io.Reader, size int64) ([]byte, bool) {
	b, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil || int64(len(b)) != size {
		return nil, false
	}

	return b, true
}

func refuse(rel, why string) error {
	return &refusal{rel: rel, why: why}
}

type refusal struct{ rel, why string }

func (r *refusal) Error() string        { return "safefs: refused " + r.rel + ": " + r.why }
func (r *refusal) Is(target error) bool { return target == ErrRefused }
