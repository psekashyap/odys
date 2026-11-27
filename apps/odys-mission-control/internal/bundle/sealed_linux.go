//go:build linux

package bundle

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// openSealed opens the sealed file rel for reading and returns it with the
// size its metadata reports. Every path component is opened relative to
// the partition directory's own descriptor with O_NOFOLLOW (a directory
// component must be a directory; the file is also opened O_NONBLOCK, so a
// FIFO put in its place is seen, not waited on), and the open descriptor
// is checked with fstat: a regular file with exactly one hard link. The
// caller reads from that same descriptor. Anything else is an integrity
// failure (ErrInvalid): the name was sealed, so what is there now is not
// what was sealed.
func (p *Partition) openSealed(rel string) (*os.File, int64, error) {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s/%s %s", ErrInvalid, p.Name, rel, fmt.Sprintf(format, args...))
	}
	dirfd := int(p.dir.Fd())
	comps := strings.Split(rel, "/")
	owned := false // whether dirfd is ours to close
	for _, c := range comps[:len(comps)-1] {
		fd, err := syscall.Openat(dirfd, c, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if owned {
			syscall.Close(dirfd)
		}
		if err != nil {
			return nil, 0, bad("directory %q: %s", c, openReason(err))
		}
		dirfd, owned = fd, true
	}
	fd, err := syscall.Openat(dirfd, comps[len(comps)-1],
		syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0)
	if owned {
		syscall.Close(dirfd)
	}
	if err != nil {
		return nil, 0, bad("%s", openReason(err))
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, 0, bad("fstat: %v", err)
	}
	switch {
	case st.Mode&syscall.S_IFMT != syscall.S_IFREG:
		syscall.Close(fd)
		return nil, 0, bad("is no longer a regular file")
	case st.Nlink != 1:
		syscall.Close(fd)
		return nil, 0, bad("has %d hard links", st.Nlink)
	}

	return os.NewFile(uintptr(fd), rel), st.Size, nil
}

func openReason(err error) string {
	switch {
	case errors.Is(err, syscall.ELOOP):
		return "is a symlink (never followed)"
	case errors.Is(err, syscall.ENOENT):
		return "is missing"
	case errors.Is(err, syscall.ENOTDIR):
		return "is not a directory (a symlink in its place is never followed)"
	}

	return "cannot be opened: " + err.Error()
}
