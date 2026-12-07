package destroy

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"
)

// ActionLockEnv names the environment variable that carries the path of the
// ODYS store's STOP/action lock (<store>/ACTION.lock, factory/store.py
// action_lock). The remediation executor holds that lock from its last STOP
// and namespace-ownership check through its kubectl call; a world teardown
// takes it around its ownership read and delete request, so a namespace is
// never released between that check and that call.
const ActionLockEnv = "ODYS_ACTION_LOCK"

// ActionLockWait bounds how long a teardown waits for the lock. The executor
// holds it for a bounded time (its own reads, one kubectl call, each with a
// timeout); past this bound the holder is stuck, and cleanup is never
// withheld: the teardown proceeds without the lock and says so.
const ActionLockWait = 180 * time.Second

// acquireActionLock takes an exclusive flock on path, waiting at most wait or
// until ctx ends. It returns the release function (always non-nil) and a
// status: "HELD", or "NOT_HELD: <why>" when the teardown proceeds without it.
func acquireActionLock(
	ctx context.Context,
	path string,
	wait time.Duration,
) (func(), string) {
	noop := func() {}

	f, err := os.OpenFile(
		path,
		os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_CLOEXEC,
		0o600,
	)
	if err != nil {
		return noop, fmt.Sprintf("NOT_HELD: open %s: %v", path, err)
	}

	deadline := time.Now().Add(wait)

	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, "HELD"
		}

		if err != syscall.EWOULDBLOCK {
			_ = f.Close()

			return noop, fmt.Sprintf("NOT_HELD: flock %s: %v", path, err)
		}

		if ctx.Err() != nil || time.Now().After(deadline) {
			_ = f.Close()

			return noop, fmt.Sprintf("NOT_HELD: %s held for more than %s", path, wait)
		}

		time.Sleep(50 * time.Millisecond)
	}
}
