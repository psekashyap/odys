//go:build linux && (amd64 || arm64)

package trustconfig

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
	"unsafe"
)

// osFS is the real filesystem: openat(2) relative to an open directory,
// O_NOFOLLOW on every component, and fstat(2) on the descriptor that is
// then read.
type osFS struct{}

func (osFS) root() (dir, error) {
	fd, err := syscall.Open("/", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	return osDir{fd: fd}, nil
}

type osDir struct{ fd int }

func (d osDir) stat() (meta, error) { return fstat(d.fd) }

func (d osDir) lstat(name string) (meta, error) {
	var st syscall.Stat_t
	if err := fstatat(d.fd, name, &st, atSymlinkNoFollow); err != nil {
		return meta{}, errnoText(err)
	}

	return metaOf(&st), nil
}

// atSymlinkNoFollow is AT_SYMLINK_NOFOLLOW.
const atSymlinkNoFollow = 0x100

// fstatat is fstatat(2) (newfstatat on amd64), which the syscall package
// does not wrap; sysFstatat is the per-architecture call number.
func fstatat(dirfd int, name string, st *syscall.Stat_t, flags int) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	if _, _, e := syscall.Syscall6(sysFstatat, uintptr(dirfd), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(st)), uintptr(flags), 0, 0); e != 0 {
		return e
	}

	return nil
}

func (d osDir) openDir(name string) (dir, error) {
	fd, err := syscall.Openat(d.fd, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errnoText(err)
	}

	return osDir{fd: fd}, nil
}

func (d osDir) openFile(name string) (file, error) {
	// O_NONBLOCK: opening a FIFO or device must not block; the fstat that
	// follows refuses anything but a regular file
	fd, err := syscall.Openat(d.fd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, errnoText(err)
	}

	return osFile{f: os.NewFile(uintptr(fd), name)}, nil
}

func (d osDir) names() ([]string, error) {
	dup, err := syscall.Dup(d.fd)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(dup), ".")
	defer f.Close()

	return f.Readdirnames(-1)
}

func (d osDir) close() error { return syscall.Close(d.fd) }

type osFile struct{ f *os.File }

func (f osFile) stat() (meta, error) { return fstat(int(f.f.Fd())) }

func (f osFile) readAll(max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(f.f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errors.New("larger than the size limit")
	}

	return b, nil
}

func (f osFile) close() error { return f.f.Close() }

func fstat(fd int) (meta, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return meta{}, err
	}

	return metaOf(&st), nil
}

func metaOf(st *syscall.Stat_t) meta {
	m := fs.FileMode(st.Mode & 0o777)
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFREG:
	case syscall.S_IFDIR:
		m |= fs.ModeDir
	case syscall.S_IFLNK:
		m |= fs.ModeSymlink
	case syscall.S_IFIFO:
		m |= fs.ModeNamedPipe
	case syscall.S_IFSOCK:
		m |= fs.ModeSocket
	case syscall.S_IFCHR:
		m |= fs.ModeDevice | fs.ModeCharDevice
	default:
		m |= fs.ModeDevice
	}
	if st.Mode&syscall.S_ISUID != 0 {
		m |= fs.ModeSetuid
	}
	if st.Mode&syscall.S_ISGID != 0 {
		m |= fs.ModeSetgid
	}
	if st.Mode&syscall.S_ISVTX != 0 {
		m |= fs.ModeSticky
	}

	return meta{mode: m, uid: st.Uid, gid: st.Gid, nlink: uint64(st.Nlink), size: st.Size}
}

// errnoText names the refusals openat produces for a symlink component
// (ELOOP) or a non-directory (ENOTDIR).
func errnoText(err error) error {
	switch {
	case errors.Is(err, syscall.ELOOP):
		return errors.New("is a symlink (never followed)")
	case errors.Is(err, syscall.ENOTDIR):
		return errors.New("is not a directory")
	case errors.Is(err, syscall.ENOENT):
		return errors.New("does not exist")
	case errors.Is(err, syscall.EACCES):
		return errors.New("permission denied")
	}

	return err
}

func defaultFS() fsys { return osFS{} }
