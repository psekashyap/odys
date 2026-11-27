package authz

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Corrections from the consolidated independent review (reviewer B).

// TestStaleWitnessAfterTruncation (RB1): a witnessed run signs a session
// out and then ends uncleanly; root cannot write a new witness, so the old
// one stays. Truncating the store back to the witnessed bytes must not buy
// continuity under that witness: the store changed after the witness was
// written (its change time is later), so the restart cutoff applies and
// the signed-out session stays dead.
func TestStaleWitnessAfterTruncation(t *testing.T) {
	needRoot(t)
	k, key, store := storeSetup(t)
	w := cleanStop(t, k, store, t0.Add(time.Second))
	witnessed, _ := os.ReadFile(store)
	k2 := reopen(t, key, store, t0.Add(2*time.Second), StoreOptions{Witness: w})
	if k2.CutoffReason() != "" {
		t.Fatalf("continuity refused before the attack: %q", k2.CutoffReason())
	}
	out, _ := k2.Mint(RoleEvaluator, "out", time.Hour, t0.Add(3*time.Second))
	p, _ := k2.Verify(out, t0.Add(4*time.Second))
	must(t, k2.Revoke(p, t0.Add(4*time.Second)))
	crash(k2)
	if err := WriteWitness(store, filepath.Join(t.TempDir(), "w2")); err == nil {
		t.Fatal("a witness was written for an unclean store")
	}
	time.Sleep(20 * time.Millisecond)              // the truncation's change time must be observably later than the witness's
	must(t, os.WriteFile(store, witnessed, 0o600)) // the rollback: exactly the witnessed bytes again
	k3 := reopen(t, key, store, t0.Add(5*time.Second), StoreOptions{Witness: w})
	if _, err := k3.Verify(out, t0.Add(6*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a stale witness revived a signed-out session after truncation: %v", err)
	}
	if !strings.Contains(k3.CutoffReason(), "changed after the witness") {
		t.Fatalf("cutoff reason: %q", k3.CutoffReason())
	}
}

// TestWitnessDirectoryCustody (RB10): a witness in a directory the
// evaluator account could write is not trusted.
func TestWitnessDirectoryCustody(t *testing.T) {
	needRoot(t)
	k, key, store := storeSetup(t)
	kept, _ := k.Mint(RoleEvaluator, "kept", time.Hour, t0.Add(time.Millisecond))
	w := cleanStop(t, k, store, t0.Add(time.Second))
	loose := filepath.Join(t.TempDir(), "loose")
	must(t, os.Mkdir(loose, 0o777))
	must(t, os.Chmod(loose, 0o777))
	b, _ := os.ReadFile(w)
	must(t, os.WriteFile(filepath.Join(loose, "w"), b, 0o640))
	k2 := reopen(t, key, store, t0.Add(2*time.Second), StoreOptions{Witness: filepath.Join(loose, "w")})
	if _, err := k2.Verify(kept, t0.Add(3*time.Second)); !errors.Is(err, ErrRevoked) || !strings.Contains(k2.CutoffReason(), "its directory") {
		t.Fatalf("witness in a world-writable directory trusted: %v %q", err, k2.CutoffReason())
	}
}

// TestForwardClockStepKeepsRevocations (RB3): a sign-out while the wall
// clock is stepped forward past the token's expiry does not drop the
// revocation; after the clock is corrected the token is still refused.
func TestForwardClockStepKeepsRevocations(t *testing.T) {
	k, _ := keyring(t)
	now := time.Now()
	tok, _ := k.Mint(RoleEvaluator, "x", time.Hour, now)
	p, err := k.Verify(tok, now)
	must(t, err)
	must(t, k.Revoke(p, now))
	// another sign-out, with the clock two hours ahead: pruning must not drop the first
	other, _ := k.Mint(RoleEvaluator, "y", time.Hour, now.Add(2*time.Hour))
	po, _ := k.Verify(other, now.Add(2*time.Hour))
	must(t, k.Revoke(po, now.Add(2*time.Hour)))
	if _, err := k.Verify(tok, now.Add(time.Minute)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a forward clock step then a correction revived a signed-out session: %v", err)
	}
}

// TestRotationRecordFailureIsAnError (RB5): a rotation record that cannot
// be written refuses the start instead of leaving the window in memory.
func TestRotationRecordFailureIsAnError(t *testing.T) {
	oldK, oldPath, store := storeSetup(t)
	must(t, oldK.Close(t0.Add(time.Second)))
	newPath := filepath.Join(t.TempDir(), "new.key")
	must(t, NewKeyFile(newPath))
	k, err := LoadKey(newPath)
	must(t, err)
	must(t, k.AddVerifyOnly(oldPath))
	must(t, os.Chmod(filepath.Dir(store), 0o500))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(store), 0o700) })
	if os.Getuid() == 0 {
		t.Skip("SKIPPED: root bypasses directory modes; the append failure path is covered by TestCutoffPersistenceFailureIsAnError")
	}
	if err := k.OpenStore(store, t0.Add(2*time.Second), StoreOptions{}); err == nil {
		t.Fatal("a store whose rotation record cannot be written was opened")
	}
}

// TestRotateLockedFailureIsReported (RB5, root-capable): rotateLocked on a
// store handle that cannot be written returns the error and taints the run.
func TestRotateLockedFailureIsReported(t *testing.T) {
	oldK, oldPath, store := storeSetup(t)
	must(t, oldK.Close(t0.Add(time.Second)))
	newPath := filepath.Join(t.TempDir(), "new.key")
	must(t, NewKeyFile(newPath))
	k, err := LoadKey(newPath)
	must(t, err)
	must(t, k.AddVerifyOnly(oldPath))
	k.storePath, k.storeID = store, "0123456789abcdef0123456789abcdef"
	k.store, err = os.Open(store) // read-only: every append fails
	must(t, err)
	defer k.store.Close()
	k.mu.Lock()
	err = k.rotateLocked(t0.Add(2 * time.Second))
	k.mu.Unlock()
	if err == nil || !errors.Is(err, ErrRevocationStore) || !k.dirty {
		t.Fatalf("a rotation record that could not be written was not reported: %v dirty=%v", err, k.dirty)
	}
}

// TestLockReleasedAfterStoreHandleLoss (RB12): a compaction whose reopen of
// the rewritten store fails leaves the keyring without a store handle while
// the flock on <store>.lock is still held (revstore.go, compactLocked: the
// old handle is closed before the new one is opened). The failure cannot be
// forced from outside without a seam, so the exact post-state is
// reproduced here; closing the keyring, cleanly or not, must release the
// lock so that the next process can open the store, and until then the
// lost handle must fail every revocation closed.
func TestLockReleasedAfterStoreHandleLoss(t *testing.T) {
	for _, clean := range []bool{false, true} {
		k, keyPath, store := storeSetup(t)
		tok, _ := k.Mint(RoleEvaluator, "s", time.Hour, t0.Add(time.Millisecond))
		// the post-state of a failed reopen: handle gone, lock held
		k.mu.Lock()
		k.store.Close()
		k.store = nil
		k.mu.Unlock()
		other, err := LoadKey(keyPath)
		must(t, err)
		if err := other.OpenStore(store, t0.Add(time.Second), StoreOptions{}); err == nil || !strings.Contains(err.Error(), "another process") {
			t.Fatalf("clean=%v: the lock is not held before close: %v", clean, err)
		}
		p, err := k.Verify(tok, t0.Add(time.Second))
		must(t, err)
		if err := k.Revoke(p, t0.Add(time.Second)); err == nil {
			t.Fatalf("clean=%v: a revocation was reported persisted without a store handle", clean)
		}
		if clean {
			must(t, k.Close(t0.Add(2*time.Second)))
		} else {
			must(t, k.CloseUnclean(t0.Add(2*time.Second)))
		}
		if k.storeLock != nil {
			t.Fatalf("clean=%v: the lock is still referenced after close", clean)
		}
		if err := other.OpenStore(store, t0.Add(3*time.Second), StoreOptions{}); err != nil {
			t.Fatalf("clean=%v: the lock was not released by close: %v", clean, err)
		}
		if other.CutoffReason() == "" {
			t.Errorf("clean=%v: a store that never recorded a clean shutdown continued sessions", clean)
		}
		_ = other.Close(t0.Add(4 * time.Second))
	}
}
