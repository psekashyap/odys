//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package fsseam

// DirLock is unavailable on this platform.
type DirLock struct{}

// TryLockDir always fails closed: without an advisory lock no journal can be
// owned, so no controller can operate it.
func TryLockDir(string) (*DirLock, error) { return nil, ErrLockUnsupported }

// Unlock is a no-op.
func (*DirLock) Unlock() error { return nil }
