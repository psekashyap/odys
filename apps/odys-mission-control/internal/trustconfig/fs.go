package trustconfig

import "io/fs"

// meta is what custody needs from fstat(2) or fstatat(2).
type meta struct {
	mode  fs.FileMode // type bits, permission bits, setuid, setgid, sticky
	uid   uint32
	gid   uint32
	nlink uint64
	size  int64
}

// dir is an open directory descriptor. Every operation is relative to it
// and never follows a symlink: a name that is a symlink is refused or
// reported as one, never resolved.
type dir interface {
	stat() (meta, error)
	// lstat reports an entry's metadata without opening it (fstatat with
	// AT_SYMLINK_NOFOLLOW), so custody of a file the server may not read
	// can still be checked.
	lstat(name string) (meta, error)
	openDir(name string) (dir, error)
	openFile(name string) (file, error)
	names() ([]string, error)
	close() error
}

// file is an open regular-file descriptor; its content is read from the
// same descriptor that was checked.
type file interface {
	stat() (meta, error)
	readAll(max int64) ([]byte, error)
	close() error
}

// fsys opens the filesystem root descriptor ("/").
type fsys interface {
	root() (dir, error)
}
