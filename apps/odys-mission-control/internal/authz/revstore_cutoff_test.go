package authz

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The restart cutoff and the bound store (odys.revocation-store.v1): no
// deleted, emptied, swapped, truncated, edited or rolled-back store, and no
// restart of any kind, revives a signed-out or pre-restart session; sessions
// survive a restart only under the root-written witness of an unchanged,
// cleanly stopped store.

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func needRoot(t *testing.T) {
	t.Helper()
	if os.Getuid() != 0 {
		t.Skip("SKIPPED: a trusted session witness is root-owned; run as root")
	}
}

// cleanStop closes k cleanly and writes the witness root would write.
func cleanStop(t *testing.T, k *Keyring, store string, at time.Time) string {
	t.Helper()
	if err := k.Close(at); err != nil {
		t.Fatal(err)
	}
	w := filepath.Join(t.TempDir(), "witness.json")
	if err := WriteWitness(store, w); err != nil {
		t.Fatal(err)
	}

	return w
}

func reopen(t *testing.T, key, store string, at time.Time, o StoreOptions) *Keyring {
	t.Helper()
	k, err := LoadKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.OpenStore(store, at, o); err != nil {
		t.Fatal(err)
	}

	return k
}

func TestMissingStoreNeedsReset(t *testing.T) {
	k, _ := keyring(t)
	store := filepath.Join(t.TempDir(), "revoked")
	err := k.OpenStore(store, t0, StoreOptions{})
	if !errors.Is(err, ErrRevocationStore) || !strings.Contains(err.Error(), "--reset-sessions") {
		t.Fatalf("a missing store was accepted: %v", err)
	}
	if _, err := os.Stat(store); err == nil {
		b, _ := os.ReadFile(store)
		if len(b) != 0 {
			t.Fatalf("a refused start wrote records: %q", b)
		}
	}
	if err := k.OpenStore(store, t0, StoreOptions{Reset: true}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(store)
	first, _, _ := strings.Cut(string(b), "\n")
	if !strings.Contains(first, `"schema":"`+StoreSchema+`"`) || !strings.Contains(first, `"store_id":"`) || !strings.Contains(first, `"mac":"`) {
		t.Fatalf("no bound genesis record: %q", first)
	}
	if k.notBefore != t0.UnixMilli() || !strings.Contains(k.CutoffReason(), "fresh store") {
		t.Fatalf("a fresh store has no cutoff at now: %d %q", k.notBefore, k.CutoffReason())
	}
	if fi, _ := os.Stat(store); fi.Mode().Perm() != 0o600 {
		t.Fatalf("store mode %v", fi.Mode().Perm())
	}
}

// TestDeletedEmptiedOrSwappedStoreCutsOff: the three revival attacks on the
// store file itself. Each refuses startup without --reset-sessions, and with
// it every earlier session is revoked.
func TestDeletedEmptiedOrSwappedStoreCutsOff(t *testing.T) {
	needRoot(t)
	for _, tc := range []struct {
		name   string
		attack func(t *testing.T, store string)
	}{
		{"deleted", func(t *testing.T, store string) { must(t, os.Remove(store)) }},
		{"emptied", func(t *testing.T, store string) { must(t, os.Truncate(store, 0)) }},
		{"swapped", func(t *testing.T, store string) {
			// a well-formed store of another key, cleanly stopped
			other, _ := keyring(t)
			o := filepath.Join(t.TempDir(), "other")
			must(t, other.OpenStore(o, t0, StoreOptions{Reset: true}))
			must(t, other.Close(t0.Add(time.Second)))
			b, _ := os.ReadFile(o)
			must(t, os.WriteFile(store, b, 0o600))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, key, store := storeSetup(t)
			kept, _ := k.Mint(RoleEvaluator, "kept", time.Hour, t0.Add(time.Millisecond))
			w := cleanStop(t, k, store, t0.Add(time.Second))
			tc.attack(t, store)
			k2, _ := LoadKey(key)
			if err := k2.OpenStore(store, t0.Add(2*time.Second), StoreOptions{Witness: w}); !errors.Is(err, ErrRevocationStore) {
				t.Fatalf("%s store accepted without --reset-sessions: %v", tc.name, err)
			}
			k3 := reopen(t, key, store, t0.Add(3*time.Second), StoreOptions{Witness: w, Reset: true})
			if _, err := k3.Verify(kept, t0.Add(4*time.Second)); !errors.Is(err, ErrRevoked) {
				t.Fatalf("%s store revived a session: %v", tc.name, err)
			}
		})
	}
}

// TestRolledBackStoreCutsOff: a copy of the store taken before a sign-out,
// restored afterwards, does not match the current witness: the restart
// cutoff applies and the signed-out session stays dead.
func TestRolledBackStoreCutsOff(t *testing.T) {
	needRoot(t)
	k, key, store := storeSetup(t)
	out, _ := k.Mint(RoleEvaluator, "out", time.Hour, t0.Add(time.Millisecond))
	w1 := cleanStop(t, k, store, t0.Add(time.Second))
	snapshot, _ := os.ReadFile(store)
	k2 := reopen(t, key, store, t0.Add(2*time.Second), StoreOptions{Witness: w1})
	p, err := k2.Verify(out, t0.Add(3*time.Second))
	must(t, err)
	must(t, k2.Revoke(p, t0.Add(3*time.Second)))
	w2 := cleanStop(t, k2, store, t0.Add(4*time.Second))
	must(t, os.WriteFile(store, snapshot, 0o600)) // the rollback
	k3 := reopen(t, key, store, t0.Add(5*time.Second), StoreOptions{Witness: w2})
	if _, err := k3.Verify(out, t0.Add(6*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a rolled-back store revived a signed-out session: %v", err)
	}
	if !strings.Contains(k3.CutoffReason(), "changed since the witness") {
		t.Fatalf("cutoff reason: %q", k3.CutoffReason())
	}
}

// TestDeletedRecordBreaksTheChain: removing one revocation line (to revive
// that session) breaks the MAC chain: the store is refused, or reset with a
// cutoff that kills the session anyway.
func TestDeletedRecordBreaksTheChain(t *testing.T) {
	needRoot(t)
	k, key, store := storeSetup(t)
	out, _ := k.Mint(RoleEvaluator, "out", time.Hour, t0.Add(time.Millisecond))
	p, _ := k.Verify(out, t0.Add(time.Second))
	must(t, k.Revoke(p, t0.Add(time.Second)))
	w := cleanStop(t, k, store, t0.Add(2*time.Second))
	b, _ := os.ReadFile(store)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	var kept []string
	for _, l := range lines {
		if !strings.Contains(l, p.nonce) {
			kept = append(kept, l)
		}
	}
	if len(kept) != len(lines)-1 {
		t.Fatalf("revocation record not found in %d lines", len(lines))
	}
	must(t, os.WriteFile(store, []byte(strings.Join(kept, "\n")+"\n"), 0o600))
	k2, _ := LoadKey(key)
	err := k2.OpenStore(store, t0.Add(3*time.Second), StoreOptions{Witness: w})
	if !errors.Is(err, ErrRevocationStore) || !strings.Contains(err.Error(), "breaks the chain") {
		t.Fatalf("an edited store was accepted: %v", err)
	}
	k3 := reopen(t, key, store, t0.Add(4*time.Second), StoreOptions{Witness: w, Reset: true})
	if _, err := k3.Verify(out, t0.Add(5*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a revived session after an edited store: %v", err)
	}
}

// TestLegacyStoreRefused: a store of the previous (unbound) format is not a
// bound store; it refuses startup until --reset-sessions.
func TestLegacyStoreRefused(t *testing.T) {
	k, _ := keyring(t)
	store := filepath.Join(t.TempDir(), "revoked")
	must(t, os.WriteFile(store, []byte(`{"start_ms":1761566400000}`+"\n"+`{"clean_shutdown_ms":1761566401000}`+"\n"), 0o600))
	if err := k.OpenStore(store, t0, StoreOptions{}); !errors.Is(err, ErrRevocationStore) || !strings.Contains(err.Error(), "--reset-sessions") {
		t.Fatalf("legacy store accepted: %v", err)
	}
}

// TestNotBeforeIsPersisted: --sessions-not-before is written to the store
// before it is relied on, so a restart (under the witness, without the
// flag) keeps it.
func TestNotBeforeIsPersisted(t *testing.T) {
	needRoot(t)
	k, key, store := storeSetup(t)
	early, _ := k.Mint(RoleEvaluator, "early", time.Hour, t0.Add(10*time.Second))
	must(t, k.SetNotBefore(t0.Add(20*time.Second)))
	late, _ := k.Mint(RoleEvaluator, "late", time.Hour, t0.Add(25*time.Second))
	if _, err := k.Verify(early, t0.Add(26*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("not-before not applied: %v", err)
	}
	w := cleanStop(t, k, store, t0.Add(30*time.Second))
	k2 := reopen(t, key, store, t0.Add(40*time.Second), StoreOptions{Witness: w})
	if _, err := k2.Verify(early, t0.Add(41*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("the persisted not-before was lost by a restart: %v", err)
	}
	if _, err := k2.Verify(late, t0.Add(41*time.Second)); err != nil {
		t.Fatalf("a session issued after the mark refused (the cutoff came from the restart, not the store): %v", err)
	}
}

// TestSecondRestartAfterCrashKeepsCutoff: the crash cutoff is persisted by
// the first restart, so a second, clean, witnessed restart does not revive
// the sessions the crash killed.
func TestSecondRestartAfterCrashKeepsCutoff(t *testing.T) {
	needRoot(t)
	k, key, store := storeSetup(t)
	kept, _ := k.Mint(RoleEvaluator, "kept", time.Hour, t0.Add(time.Millisecond))
	crash(k)
	k2 := reopen(t, key, store, t0.Add(time.Second), StoreOptions{})
	if _, err := k2.Verify(kept, t0.Add(2*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("after the crash: %v", err)
	}
	w := cleanStop(t, k2, store, t0.Add(3*time.Second))
	k3 := reopen(t, key, store, t0.Add(4*time.Second), StoreOptions{Witness: w})
	if _, err := k3.Verify(kept, t0.Add(5*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a second restart revived a session killed by the crash: %v", err)
	}
	if k3.CutoffReason() != "" {
		t.Fatalf("the witnessed restart should continue, not cut off: %q", k3.CutoffReason())
	}
	// and a dirty run (failed persistence, closed without a clean record)
	saved := k3.store
	k3.store, _ = os.Open(store)
	tok, _ := k3.Mint(RoleEvaluator, "x", time.Hour, t0.Add(6*time.Second))
	p, _ := k3.Verify(tok, t0.Add(7*time.Second))
	if err := k3.Revoke(p, t0.Add(7*time.Second)); err == nil {
		t.Fatal("unpersisted revocation reported success")
	}
	_ = k3.Close(t0.Add(8 * time.Second))
	saved.Close()
	if err := WriteWitness(store, filepath.Join(t.TempDir(), "w")); err == nil {
		t.Fatal("a witness was written for a dirty run")
	}
	k4 := reopen(t, key, store, t0.Add(9*time.Second), StoreOptions{Witness: w})
	if _, err := k4.Verify(tok, t0.Add(10*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a session revived after a dirty run and a restart under a stale witness: %v", err)
	}
	w5 := cleanStop(t, k4, store, t0.Add(11*time.Second))
	k5 := reopen(t, key, store, t0.Add(12*time.Second), StoreOptions{Witness: w5})
	if _, err := k5.Verify(tok, t0.Add(13*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a third restart revived it: %v", err)
	}
}

// TestWitnessCustody: the witness is trusted only when root owns it and
// nobody else can write it; a stale witness (the store changed since) and a
// witness of another store apply the cutoff.
func TestWitnessCustody(t *testing.T) {
	needRoot(t)
	k, key, store := storeSetup(t)
	kept, _ := k.Mint(RoleEvaluator, "kept", time.Hour, t0.Add(time.Millisecond))
	w := cleanStop(t, k, store, t0.Add(time.Second))
	check := func(name string, prepare func(w string) string, wantReason string) {
		t.Helper()
		snapshot, _ := os.ReadFile(store)
		wp := prepare(w)
		k2 := reopen(t, key, store, t0.Add(2*time.Second), StoreOptions{Witness: wp})
		_, err := k2.Verify(kept, t0.Add(3*time.Second))
		if wantReason == "" {
			if err != nil || k2.CutoffReason() != "" {
				t.Fatalf("%s: continuity refused: %v %q", name, err, k2.CutoffReason())
			}
		} else if !errors.Is(err, ErrRevoked) || !strings.Contains(k2.CutoffReason(), wantReason) {
			t.Fatalf("%s: %v, reason %q (want %q)", name, err, k2.CutoffReason(), wantReason)
		}
		_ = k2.Close(t0.Add(4 * time.Second))
		must(t, os.WriteFile(store, snapshot, 0o600)) // back to the witnessed state
	}
	copyTo := func(mode os.FileMode, uid, gid int) func(string) string {
		return func(w string) string {
			b, _ := os.ReadFile(w)
			p := filepath.Join(t.TempDir(), "w")
			must(t, os.WriteFile(p, b, mode))
			must(t, os.Chmod(p, mode)) // the umask must not hide the mode under test
			must(t, os.Chown(p, uid, gid))
			return p
		}
	}
	check("matching root-owned 0640 witness", func(w string) string { return w }, "")
	check("witness owned by another account", copyTo(0o640, 65534, 65534), "not owned by root")
	check("group-writable witness", copyTo(0o660, 0, 0), "writable by group or others")
	check("world-writable witness", copyTo(0o646, 0, 0), "writable by group or others")
	check("missing witness", func(string) string { return filepath.Join(t.TempDir(), "none") }, "witness:")
	check("witness of another store", func(string) string {
		other, _ := keyring(t)
		o := filepath.Join(t.TempDir(), "other")
		must(t, other.OpenStore(o, t0, StoreOptions{Reset: true}))
		must(t, other.Close(t0))
		p := filepath.Join(t.TempDir(), "w")
		must(t, WriteWitness(o, p))
		return p
	}, "for another store")
	check("stale witness after a later run", func(w string) string {
		k2 := reopen(t, key, store, t0.Add(time.Second+time.Millisecond), StoreOptions{Witness: w})
		must(t, k2.Close(t0.Add(time.Second+2*time.Millisecond)))
		return w
	}, "changed since the witness")
	check("no witness at all", func(string) string { return "" }, "restart")
	// the witness tool refuses to vouch for an unclean store
	crash(reopen(t, key, store, t0.Add(5*time.Second), StoreOptions{Witness: w}))
	if err := WriteWitness(store, filepath.Join(t.TempDir(), "w")); err == nil || !strings.Contains(err.Error(), "did not stop cleanly") {
		t.Fatalf("a witness was written for a crashed store: %v", err)
	}
}

// TestPreviousKeyWindow: a retired (verify-only) key vouches only for
// sessions issued before the rotation, and only for one session lifetime
// after it; a session the old key signs after the rotation is refused.
func TestPreviousKeyWindow(t *testing.T) {
	needRoot(t)
	oldK, oldPath, store := storeSetup(t)
	before, _ := oldK.Mint(RoleEvaluator, "before", time.Hour, t0.Add(time.Millisecond))
	w := cleanStop(t, oldK, store, t0.Add(time.Second))
	newPath := filepath.Join(t.TempDir(), "new.key")
	must(t, NewKeyFile(newPath))
	rot := t0.Add(2 * time.Second)
	k, err := LoadKey(newPath)
	must(t, err)
	must(t, k.AddVerifyOnly(oldPath))
	must(t, k.OpenStore(store, rot, StoreOptions{Witness: w}))
	if _, err := k.Verify(before, rot.Add(time.Minute)); err != nil {
		t.Fatalf("a pre-rotation session of the previous key refused: %v", err)
	}
	after, _ := oldK.Mint(RoleEvaluator, "after", time.Hour, rot.Add(time.Millisecond))
	if _, err := k.Verify(after, rot.Add(time.Minute)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a session signed by the retired key after the rotation accepted: %v", err)
	}
	long, _ := oldK.Mint(RoleEvaluator, "long", MaxTTL, rot.Add(-time.Millisecond))
	if _, err := k.Verify(long, rot.Add(MaxTTL)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("the retired key still vouched one lifetime after the rotation: %v", err)
	}
	// the rotation instant is persisted: a restart keeps the window
	w2 := cleanStop(t, k, store, rot.Add(time.Second))
	k2, err := LoadKey(newPath)
	must(t, err)
	must(t, k2.AddVerifyOnly(oldPath))
	must(t, k2.OpenStore(store, rot.Add(2*time.Second), StoreOptions{Witness: w2}))
	if _, err := k2.Verify(after, rot.Add(time.Minute)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("the rotation instant was lost by a restart: %v", err)
	}
	if _, err := k2.Verify(before, rot.Add(time.Minute)); err != nil {
		t.Fatalf("a pre-rotation session lost by a restart: %v", err)
	}
	// without a store the rotation instant is this process's start (RetireAt)
	k3, err := LoadKey(newPath)
	must(t, err)
	must(t, k3.AddVerifyOnly(oldPath))
	k3.RetireAt(rot)
	must(t, k3.SetNotBefore(rot))
	if _, err := k3.Verify(after, rot.Add(time.Minute)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("store-less rotation accepted a post-rotation session of the old key: %v", err)
	}
	if _, err := k3.Verify(long, rot.Add(MaxTTL)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("store-less rotation has no window: %v", err)
	}
	// a verify-only key without any rotation record never vouches
	k4, err := LoadKey(newPath)
	must(t, err)
	must(t, k4.AddVerifyOnly(oldPath))
	if _, err := k4.Verify(before, rot.Add(time.Minute)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a retired key without a rotation instant vouched: %v", err)
	}
}

// TestCompactionKeepsTheBoundChain: a compacted store is a fresh chain under
// the same store id: a witnessed restart loads it, and nothing was revived.
func TestCompactionKeepsTheBoundChain(t *testing.T) {
	needRoot(t)
	k, key, store := storeSetup(t)
	id := k.storeID
	keep, _ := k.Mint(RoleEvaluator, "keep", time.Hour, t0.Add(time.Millisecond))
	for i := 0; i <= maxRevoked; i++ {
		tok, _ := k.Mint(RoleEvaluator, "x", time.Hour, t0.Add(time.Millisecond))
		p, _ := k.Verify(tok, t0.Add(time.Second))
		must(t, k.Revoke(p, t0.Add(time.Second)))
	}
	w := cleanStop(t, k, store, t0.Add(2*time.Second))
	b, _ := os.ReadFile(store)
	if !strings.Contains(strings.SplitN(string(b), "\n", 2)[0], id) {
		t.Fatalf("compaction changed the store id: %q", strings.SplitN(string(b), "\n", 2)[0])
	}
	k2 := reopen(t, key, store, t0.Add(3*time.Second), StoreOptions{Witness: w})
	if k2.storeID != id || k2.CutoffReason() != "" {
		t.Fatalf("compacted store not continued: %q %q", k2.storeID, k2.CutoffReason())
	}
	if _, err := k2.Verify(keep, t0.Add(4*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("the fail-closed mark did not survive compaction and restart: %v", err)
	}
}

// TestCutoffPersistenceFailureIsAnError: a cutoff that cannot be written is
// reported (the server refuses to start on it) and taints the run so no
// clean shutdown is recorded.
func TestCutoffPersistenceFailureIsAnError(t *testing.T) {
	k, _, store := storeSetup(t)
	saved := k.store
	k.store, _ = os.Open(store) // read-only handle: writes fail
	err := k.SetNotBefore(t0.Add(time.Second))
	if !errors.Is(err, ErrRevocationStore) || !strings.Contains(err.Error(), "cannot persist the cutoff") {
		t.Fatalf("unpersisted cutoff reported success: %v", err)
	}
	if !k.dirty {
		t.Fatal("a failed cutoff persistence left the run clean")
	}
	tok, _ := k.Mint(RoleEvaluator, "x", time.Hour, t0)
	if _, err := k.Verify(tok, t0.Add(2*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("the in-memory cutoff was not applied: %v", err)
	}
	k.store.Close()
	k.store = saved
	_ = k.Close(t0.Add(3 * time.Second))
	if b, _ := os.ReadFile(store); strings.Contains(string(b), "clean_shutdown_ms") {
		t.Fatal("a dirty run recorded a clean shutdown")
	}
	// an unwritable store refuses startup outright
	k2, _ := keyring(t)
	ro := filepath.Join(t.TempDir(), "ro")
	must(t, os.WriteFile(ro, nil, 0o600))
	must(t, os.Chmod(filepath.Dir(ro), 0o500))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(ro), 0o700) })
	if os.Getuid() == 0 {
		t.Log("root bypasses directory modes; the start-record failure is covered by TestRevocationStoreRefusals (missing directory)")
	} else if err := k2.OpenStore(ro, t0, StoreOptions{Reset: true}); err == nil {
		t.Fatal("a store whose records cannot be written was accepted")
	}
}

// TestClockRollbackDoesNotRevive: a start whose clock is earlier than the
// persisted cutoff keeps the later cutoff.
func TestClockRollbackDoesNotRevive(t *testing.T) {
	needRoot(t)
	k, key, store := storeSetup(t)
	must(t, k.SetNotBefore(t0.Add(time.Hour)))
	tok, _ := k.Mint(RoleEvaluator, "x", time.Hour, t0.Add(30*time.Minute))
	w := cleanStop(t, k, store, t0.Add(2*time.Hour))
	k2 := reopen(t, key, store, t0, StoreOptions{Witness: w}) // the clock went back two hours
	if _, err := k2.Verify(tok, t0.Add(31*time.Minute)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a clock rollback revived a session before the persisted cutoff: %v", err)
	}
	if k2.notBefore != t0.Add(time.Hour).UnixMilli() {
		t.Fatalf("persisted cutoff lowered to %d", k2.notBefore)
	}
}
