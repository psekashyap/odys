//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package fsseam

import (
	"errors"
	"os"
	"sync"
	"syscall"
)

// DirLock is an exclusive advisory lock (flock) on one directory. It lives
// in the kernel, not on disk: it disappears when Unlock closes it or when the
// owning process exits for any reason, so a crashed owner never leaves a
// stale lock that needs manual recovery. Two opens of the same directory
// conflict even inside one process, so separate lock holders model separate
// processes exactly.
type DirLock struct {
	once sync.Once
	f    *os.File
	err  error
}

// TryLockDir takes the lock without waiting. It returns ErrLocked if another
// holder has it.
func TryLockDir(dir string) (*DirLock, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}

		return nil, err
	}

	return &DirLock{f: f}, nil
}

// Unlock releases the lock. It is idempotent.
func (l *DirLock) Unlock() error {
	l.once.Do(func() {
		_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
		l.err = l.f.Close()
	})

	return l.err
}
