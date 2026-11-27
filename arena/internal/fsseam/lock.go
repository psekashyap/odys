package fsseam

import "errors"

// ErrLocked reports that another open lock already holds the directory.
var ErrLocked = errors.New("fsseam: directory is locked by another owner")

// ErrLockUnsupported reports a platform without advisory directory locks.
var ErrLockUnsupported = errors.New("fsseam: advisory directory locks are not supported on this platform")
