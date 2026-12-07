package destroy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func holdLock(t *testing.T, path string) func() {
	t.Helper()

	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	return func() { _ = f.Close() }
}

// TestActionLockHeldElsewhereDelaysTheOwnershipReadAndDelete: while the
// remediation executor holds the store's STOP/action lock (its last check
// through its kubectl call), a teardown neither reads ownership nor requests
// the delete; once it is released the teardown proceeds and holds it.
func TestActionLockHeldElsewhereDelaysTheOwnershipReadAndDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ACTION.lock")
	release := holdLock(t, path)
	client := &fakeNamespaceClient{namespace: gate06OwnedNamespace("arena-episode-001"), disappearAfterDelete: true}
	opts := gate06Options()
	opts.Timeout = 5 * time.Second
	opts.ActionLockPath = path

	type out struct {
		r   Result
		err error
	}
	done := make(chan out, 1)

	go func() {
		r, err := Destroy(context.Background(), client, "arena-episode-001", opts)
		done <- out{r, err}
	}()

	time.Sleep(300 * time.Millisecond)
	client.mu.Lock()
	gets, deletes := client.getCalls, client.deleteCalls
	client.mu.Unlock()

	if gets != 0 || deletes != 0 {
		t.Fatalf("while the lock is held elsewhere: %d ownership reads, %d deletes; want none", gets, deletes)
	}

	release()

	select {
	case o := <-done:
		if o.err != nil {
			t.Fatal(o.err)
		}

		if !o.r.DeleteRequested || !o.r.VerifiedGone || o.r.ActionLock != "HELD" {
			t.Fatalf("result %+v; want the delete under the held lock", o.r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("teardown did not proceed after the lock was released")
	}
}

// TestActionLockNeverWithholdsCleanup: a holder past every bound of its own
// does not stop the teardown; it proceeds without the lock and says so.
func TestActionLockNeverWithholdsCleanup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ACTION.lock")
	defer holdLock(t, path)()

	client := &fakeNamespaceClient{namespace: gate06OwnedNamespace("arena-episode-002"), disappearAfterDelete: true}
	opts := gate06Options()
	opts.Timeout = 5 * time.Second
	opts.ActionLockPath = path
	opts.ActionLockWait = 200 * time.Millisecond

	r, err := Destroy(context.Background(), client, "arena-episode-002", opts)
	if err != nil {
		t.Fatal(err)
	}

	if !r.DeleteRequested || !r.VerifiedGone || !strings.HasPrefix(r.ActionLock, "NOT_HELD:") {
		t.Fatalf("result %+v; want the teardown done without the lock, recorded NOT_HELD", r)
	}
}

// TestNoActionLockPathKeepsTheTeardownUnchanged: without the path nothing
// is locked or recorded (fixtures and tools that run outside a store).
func TestNoActionLockPathKeepsTheTeardownUnchanged(t *testing.T) {
	client := &fakeNamespaceClient{namespace: gate06OwnedNamespace("arena-episode-003"), disappearAfterDelete: true}

	r, err := Destroy(context.Background(), client, "arena-episode-003", gate06Options())
	if err != nil {
		t.Fatal(err)
	}

	if r.ActionLock != "" || !r.VerifiedGone {
		t.Fatalf("result %+v", r)
	}
}
