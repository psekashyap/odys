//go:build linux && (amd64 || arm64)

package safefs

import (
	"errors"
	"os"
	"path"
	"syscall"
)

// Take snapshots dir strictly (see the package documentation).
func Take(dir string, l Limits) (*Snapshot, error) { return take(dir, l, hooks{}) }

// hooks let tests change the tree during acquisition: before an entry is
// opened, and between a file's fstat and its read.
type hooks struct {
	beforeOpen, beforeRead func(rel string)
}

func take(dir string, l Limits, h hooks) (*Snapshot, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, refuse(dir, "cannot open the directory without following a symlink: "+err.Error())
	}
	defer syscall.Close(fd)
	c := &collector{l: l, files: map[string][]byte{}}
	if err := walkDir(c, fd, "", 0, h); err != nil {
		return nil, err
	}

	return &Snapshot{files: c.files, strict: true}, nil
}

func walkDir(c *collector, dirfd int, prefix string, depth int, h hooks) error {
	if depth > c.l.MaxDepth {
		return refuse(prefix, "nested too deep")
	}
	names, err := readNames(dirfd)
	if err != nil {
		return refuse(prefix, "cannot list: "+err.Error())
	}
	for _, name := range sortedNames(names) {
		rel := path.Join(prefix, name)
		if !nameOK.MatchString(name) {
			return refuse(rel, "unexpected name")
		}
		if h.beforeOpen != nil {
			h.beforeOpen(rel)
		}
		fd, err := syscall.Openat(dirfd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0)
		if err != nil {
			if errors.Is(err, syscall.ELOOP) {
				return refuse(rel, "is a symlink (never followed)")
			}
			return refuse(rel, "cannot open: "+err.Error())
		}
		err = entry(c, fd, rel, depth, h)
		syscall.Close(fd)
		if err != nil {
			return err
		}
	}

	return nil
}

// entry checks the open descriptor and recurses into a directory or reads
// a regular file from that same descriptor.
func entry(c *collector, fd int, rel string, depth int, h hooks) error {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return refuse(rel, "fstat: "+err.Error())
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		return walkDir(c, fd, rel, depth+1, h)
	case syscall.S_IFREG:
	default:
		return refuse(rel, "not a regular file or directory")
	}
	switch {
	case st.Nlink != 1:
		return refuse(rel, "has more than one hard link")
	case st.Size > c.l.MaxFileBytes:
		return refuse(rel, "larger than the limit")
	}
	if h.beforeRead != nil {
		h.beforeRead(rel)
	}
	dup, err := syscall.Dup(fd)
	if err != nil {
		return refuse(rel, "dup: "+err.Error())
	}
	f := os.NewFile(uintptr(dup), rel)
	b, ok := readExactly(f, st.Size)
	f.Close()
	if !ok {
		return refuse(rel, "changed size while it was read")
	}

	return c.add(rel, b)
}

func readNames(dirfd int) ([]string, error) {
	dup, err := syscall.Dup(dirfd)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(dup), ".")
	defer f.Close()

	return f.Readdirnames(-1)
}
