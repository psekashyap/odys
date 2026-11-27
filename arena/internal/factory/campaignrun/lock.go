package campaignrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
)

// LockSchema names the run lock content.
const LockSchema = "arena.factory.campaign-run-lock.v1"

// Lock errors. Neither is ever resolved automatically: a held lock is a
// concurrent controller (H07); a stale lock is an interrupted controller
// that a human must inspect (H30). The lock is never stolen.
var (
	ErrLockHeld  = errors.New("campaignrun: run lock held by a live controller")
	ErrLockStale = errors.New("campaignrun: stale run lock (holder gone); a human must inspect before removing it")
)

// LockInfo is the run lock's content.
type LockInfo struct {
	Schema   string    `json:"schema"`
	PID      int       `json:"pid"`
	BootID   string    `json:"boot_id"`
	Host     string    `json:"host"`
	Acquired time.Time `json:"acquired"`
	Mode     string    `json:"mode"`
}

// Liveness reports whether a lock holder is alive. The default inspects
// /proc and the kernel boot ID; tests substitute it.
type Liveness func(LockInfo) bool

// ProcessAlive is the default Liveness: same boot and the PID exists.
func ProcessAlive(info LockInfo) bool {
	if info.BootID != BootID() {
		return false
	}
	if info.PID <= 0 {
		return false
	}
	err := syscall.Kill(info.PID, 0)

	return err == nil || errors.Is(err, syscall.EPERM)
}

// BootID is this kernel boot's ID ("" if unreadable).
func BootID() string {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(raw))
}

// RunLock is the single-writer lock.
type RunLock struct {
	path string
	info LockInfo
}

// AcquireLock creates the lock exclusively (O_EXCL). An existing lock is
// classified live (ErrLockHeld) or stale (ErrLockStale) and left in place.
func AcquireLock(path string, info LockInfo, alive Liveness) (*RunLock, error) {
	info.Schema = LockSchema
	raw, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if err == nil {
		if _, werr := f.Write(append(raw, '\n')); werr != nil {
			f.Close()
			os.Remove(path)

			return nil, werr
		}
		if serr := f.Sync(); serr != nil {
			f.Close()
			os.Remove(path)

			return nil, serr
		}

		return &RunLock{path: path, info: info}, f.Close()
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	held, rerr := os.ReadFile(path)
	if rerr != nil {
		return nil, fmt.Errorf("%w: unreadable lock %s: %v", ErrLockStale, path, rerr)
	}
	var cur LockInfo
	if jerr := json.Unmarshal(held, &cur); jerr != nil || cur.Schema != LockSchema {
		return nil, fmt.Errorf("%w: malformed lock %s", ErrLockStale, path)
	}
	if alive(cur) {
		return nil, fmt.Errorf("%w: pid %d on %s since %s", ErrLockHeld, cur.PID, cur.Host, cur.Acquired.Format(time.RFC3339))
	}

	return nil, fmt.Errorf("%w: pid %d boot %s acquired %s", ErrLockStale, cur.PID, cur.BootID, cur.Acquired.Format(time.RFC3339))
}

// Release removes the lock if it is still this holder's.
func (l *RunLock) Release() error {
	raw, err := os.ReadFile(l.path)
	if err != nil {
		return err
	}
	var cur LockInfo
	if err := json.Unmarshal(raw, &cur); err != nil || cur.PID != l.info.PID || !cur.Acquired.Equal(l.info.Acquired) {
		return fmt.Errorf("campaignrun: lock %s is no longer this controller's", l.path)
	}

	return os.Remove(l.path)
}
