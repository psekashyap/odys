package authz

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// restart builds a fresh keyring (a new server process) from the same key
// file(s) and revocation store, the way an operator restarts it: under the
// root-written witness of the previous clean stop when there is one (so an
// unrevoked session survives a clean restart), and with the restart cutoff
// otherwise.
func restart(t *testing.T, key, previous, store string, at time.Time) *Keyring {
	t.Helper()
	k, err := LoadKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if previous != "" {
		if err := k.AddVerifyOnly(previous); err != nil {
			t.Fatal(err)
		}
	}
	o := StoreOptions{Witness: witnessFor(t, store)}
	if fi, err := os.Stat(store); err != nil || fi.Size() == 0 {
		o = StoreOptions{Reset: true} // the operator's first start
	}
	if err := k.OpenStore(store, at, o); err != nil {
		t.Fatal(err)
	}

	return k
}

// witnessFor writes the witness of a cleanly stopped store (as root; the
// tests that rely on continuity need root, as the server does) and returns
// its path, or "" when the store did not stop cleanly (no witness exists
// then, exactly as in production).
func witnessFor(t *testing.T, store string) string {
	t.Helper()
	w := filepath.Join(t.TempDir(), "witness.json")
	if err := WriteWitness(store, w); err != nil {
		return ""
	}
	if os.Getuid() != 0 {
		t.Skip("SKIPPED: a trusted session witness is root-owned; run as root")
	}

	return w
}

// crash abandons a keyring's store the way a killed process does: no
// clean-shutdown record, file handles released by the kernel.
func crash(k *Keyring) {
	k.store.Close()
	k.storeLock.Close()
	k.store, k.storeLock = nil, nil
}

func storeSetup(t *testing.T) (*Keyring, string, string) {
	t.Helper()
	k, keyPath := keyring(t)
	store := filepath.Join(t.TempDir(), "revoked")
	if err := k.OpenStore(store, t0, StoreOptions{Reset: true}); err != nil {
		t.Fatal(err)
	}

	return k, keyPath, store
}

func TestRevocationSurvivesCleanRestartAndRotation(t *testing.T) {
	k, keyPath, store := storeSetup(t)
	out, _ := k.Mint(RoleEvaluator, "signed-out", time.Hour, t0.Add(time.Millisecond))
	kept, _ := k.Mint(RoleEvaluator, "kept", time.Hour, t0.Add(time.Millisecond))
	p, _ := k.Verify(out, t0.Add(time.Second))
	if err := k.Revoke(p, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(store); fi.Mode().Perm() != 0o600 {
		t.Fatalf("store mode %v", fi.Mode().Perm())
	}
	if err := k.Close(t0.Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	k2 := restart(t, keyPath, "", store, t0.Add(3*time.Second))
	if _, err := k2.Verify(out, t0.Add(4*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("signed-out session revived by a clean restart: %v", err)
	}
	if _, err := k2.Verify(kept, t0.Add(4*time.Second)); err != nil {
		t.Fatalf("a clean restart lost an unrevoked session: %v", err)
	}
	_ = k2.Close(t0.Add(5 * time.Second))

	// rotation: new signing key, old key verify-only, same store
	newKey := filepath.Join(t.TempDir(), "new.key")
	if err := NewKeyFile(newKey); err != nil {
		t.Fatal(err)
	}
	k3 := restart(t, newKey, keyPath, store, t0.Add(6*time.Second))
	if _, err := k3.Verify(out, t0.Add(7*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("signed-out session revived by key rotation: %v", err)
	}
	if _, err := k3.Verify(kept, t0.Add(7*time.Second)); err != nil {
		t.Fatalf("rotation lost a valid session of the previous key: %v", err)
	}
	_ = k3.Close(t0.Add(8 * time.Second))
	k4 := restart(t, newKey, "", store, t0.Add(9*time.Second))
	if _, err := k4.Verify(kept, t0.Add(10*time.Second)); !errors.Is(err, ErrBadToken) {
		t.Fatalf("session of a retired key accepted: %v", err)
	}
}

func TestCrashRevokesEarlierSessions(t *testing.T) {
	k, keyPath, store := storeSetup(t)
	kept, _ := k.Mint(RoleEvaluator, "kept", time.Hour, t0.Add(time.Millisecond))
	crash(k)
	k2 := restart(t, keyPath, "", store, t0.Add(time.Second))
	if _, err := k2.Verify(kept, t0.Add(2*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a session survived an unclean restart: %v", err)
	}
	later, _ := k2.Mint(RoleEvaluator, "later", time.Hour, t0.Add(time.Second+time.Millisecond))
	if _, err := k2.Verify(later, t0.Add(2*time.Second)); err != nil {
		t.Fatalf("a session issued after the restart refused: %v", err)
	}
}

// TestFailedPersistenceThenRestart: a sign-out that could not be persisted
// is reported as failed, revokes everything in this process, and the next
// process (on a healthy store) revokes everything earlier too.
func TestFailedPersistenceThenRestart(t *testing.T) {
	k, keyPath, store := storeSetup(t)
	out, _ := k.Mint(RoleEvaluator, "out", time.Hour, t0.Add(time.Millisecond))
	other, _ := k.Mint(RoleEvaluator, "other", time.Hour, t0.Add(time.Millisecond))
	saved := k.store
	k.store, _ = os.Open(store) // read-only handle: every write fails
	p, _ := k.Verify(out, t0.Add(time.Second))
	err := k.Revoke(p, t0.Add(time.Second))
	if err == nil || !strings.Contains(err.Error(), "not persisted") {
		t.Fatalf("an unpersisted revocation reported success: %v", err)
	}
	for _, tok := range []string{out, other} {
		if _, err := k.Verify(tok, t0.Add(time.Second)); !errors.Is(err, ErrRevoked) {
			t.Fatalf("same process after a failed revocation: %v", err)
		}
	}
	_ = k.Close(t0.Add(2 * time.Second)) // dirty: no clean-shutdown record
	saved.Close()
	k2 := restart(t, keyPath, "", store, t0.Add(3*time.Second))
	for _, tok := range []string{out, other} {
		if _, err := k2.Verify(tok, t0.Add(4*time.Second)); !errors.Is(err, ErrRevoked) {
			t.Fatalf("a session revived after a failed revocation and a restart: %v", err)
		}
	}
}

func TestSingleWriter(t *testing.T) {
	k, keyPath, store := storeSetup(t)
	other, _ := LoadKey(keyPath)
	if err := other.OpenStore(store, t0, StoreOptions{}); !errors.Is(err, ErrRevocationStore) || !strings.Contains(err.Error(), "another process") {
		t.Fatalf("a second owner was admitted: %v", err)
	}
	_ = k.Close(t0)
	if err := other.OpenStore(store, t0.Add(time.Second), StoreOptions{}); err != nil {
		t.Fatalf("store not released by Close: %v", err)
	}
}

func TestTornRecordIsACrash(t *testing.T) {
	k, keyPath, store := storeSetup(t)
	kept, _ := k.Mint(RoleEvaluator, "kept", time.Hour, t0.Add(time.Millisecond))
	_ = k.Close(t0.Add(time.Second))
	f, _ := os.OpenFile(store, os.O_WRONLY|os.O_APPEND, 0o600)
	_, _ = f.WriteString(`{"nonce":"abc`)
	f.Close()
	k2 := restart(t, keyPath, "", store, t0.Add(2*time.Second))
	if _, err := k2.Verify(kept, t0.Add(3*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a torn store did not fail closed: %v", err)
	}
	_ = k2.Close(t0.Add(4 * time.Second))
	b, _ := os.ReadFile(store)
	if strings.Contains(string(b), `"abc`) || !strings.HasSuffix(string(b), "}\n") {
		t.Fatalf("torn record not removed: %q", b)
	}
	restart(t, keyPath, "", store, t0.Add(5*time.Second)) // and the store loads again
}

func TestRevocationStoreRefusals(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"garbled":   "{\"start_ms\":1}\nnot json\n",
		"ambiguous": "{\"nonce\":\"a\",\"exp\":1,\"not_before_ms\":5}\n",
		"unknown":   "{\"revoked_all\":true}\n",
	}
	for name, body := range cases {
		k, _ := keyring(t)
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, []byte(body), 0o600)
		if err := k.OpenStore(p, t0, StoreOptions{}); !errors.Is(err, ErrRevocationStore) || !strings.Contains(err.Error(), "--reset-sessions") {
			t.Errorf("%s store accepted: %v", name, err)
		}
		// --reset-sessions recreates it with a cutoff at now
		k2, _ := keyring(t)
		if err := k2.OpenStore(p, t0, StoreOptions{Reset: true}); err != nil {
			t.Errorf("%s store not recreated under --reset-sessions: %v", name, err)
		} else if k2.notBefore != t0.UnixMilli() || k2.CutoffReason() == "" {
			t.Errorf("%s: a recreated store has no cutoff (%d, %q)", name, k2.notBefore, k2.CutoffReason())
		}
		_ = k2.Close(t0)
	}
	k, _ := keyring(t)
	loose := filepath.Join(dir, "loose")
	_ = os.WriteFile(loose, nil, 0o644)
	if err := k.OpenStore(loose, t0, StoreOptions{Reset: true}); !errors.Is(err, ErrRevocationStore) {
		t.Fatalf("group/other-readable store accepted: %v", err)
	}
	link := filepath.Join(dir, "link")
	_ = os.Symlink(filepath.Join(dir, "target"), link)
	if err := k.OpenStore(link, t0, StoreOptions{Reset: true}); err == nil {
		t.Fatal("symlinked store accepted")
	}
	if err := k.OpenStore(filepath.Join(dir, "missing-dir", "revoked"), t0, StoreOptions{Reset: true}); err == nil {
		t.Fatal("a store whose start cannot be recorded was accepted")
	}
}

func TestFullRevocationSetIsCompactedDurably(t *testing.T) {
	k, keyPath, store := storeSetup(t)
	keep, _ := k.Mint(RoleEvaluator, "keep", time.Hour, t0.Add(time.Millisecond))
	for i := 0; i <= maxRevoked; i++ {
		tok, _ := k.Mint(RoleEvaluator, "x", time.Hour, t0.Add(time.Millisecond))
		p, _ := k.Verify(tok, t0.Add(time.Second))
		if err := k.Revoke(p, t0.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(store); strings.Count(string(b), "\n") > maxRevoked+2 {
		t.Fatalf("store grew to %d lines", strings.Count(string(b), "\n"))
	}
	_ = k.Close(t0.Add(2 * time.Second))
	k2 := restart(t, keyPath, "", store, t0.Add(3*time.Second))
	if _, err := k2.Verify(keep, t0.Add(4*time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("the fail-closed not-before mark did not survive a restart: %v", err)
	}
}

// TestMillisecondCutoff: a session issued in the same second as the cutoff
// but before it is refused; one issued after it is accepted.
func TestMillisecondCutoff(t *testing.T) {
	k, _ := keyring(t)
	cut := t0.Add(500 * time.Millisecond)
	before, _ := k.Mint(RoleEvaluator, "b", time.Hour, cut.Add(-time.Millisecond))
	at, _ := k.Mint(RoleEvaluator, "a", time.Hour, cut)
	after, _ := k.Mint(RoleEvaluator, "c", time.Hour, cut.Add(time.Millisecond))
	if err := k.SetNotBefore(cut); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Verify(before, t0.Add(time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("same-second session before the cutoff: %v", err)
	}
	if _, err := k.Verify(at, t0.Add(time.Second)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("session issued at the cutoff instant: %v", err)
	}
	if _, err := k.Verify(after, t0.Add(time.Second)); err != nil {
		t.Fatalf("session after the cutoff: %v", err)
	}
	// forged claims: missing or inconsistent iat_ms
	for name, mut := range map[string]func(*Claims){
		"missing iat_ms":      func(c *Claims) { c.IssuedAtMs = 0 },
		"iat_ms in another s": func(c *Claims) { c.IssuedAtMs = (c.IssuedAt + 1) * 1000 },
	} {
		c := Claims{Schema: Schema, KeyID: k.KeyID(), Role: RoleEvaluator, Subject: "f", IssuedAt: cut.Add(time.Second).Unix(),
			IssuedAtMs: cut.Add(time.Second).UnixMilli(), Expires: cut.Add(time.Hour).Unix(), Nonce: strings.Repeat("ab", 12)}
		mut(&c)
		b, _ := json.Marshal(c)
		p := base64.RawURLEncoding.EncodeToString(b)
		tok := p + "." + base64.RawURLEncoding.EncodeToString(sign(k.current.key, p))
		if _, err := k.Verify(tok, cut.Add(2*time.Second)); !errors.Is(err, ErrBadToken) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestRevokeRacingClose: revocations racing the store's close either reach
// the file before the clean-shutdown record (and survive a restart) or fail;
// none is reported persisted without being durable.
func TestRevokeRacingClose(t *testing.T) {
	t0 := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	for iter := 0; iter < 25; iter++ {
		dir := t.TempDir()
		key, store := filepath.Join(dir, "k"), filepath.Join(dir, "revoked")
		if err := NewKeyFile(key); err != nil {
			t.Fatal(err)
		}
		k := restart(t, key, "", store, t0)
		const n = 32
		toks := make([]string, n)
		ps := make([]Principal, n)
		for i := range toks {
			toks[i], _ = k.Mint(RoleEvaluator, "s", time.Hour, t0.Add(time.Millisecond))
			ps[i], _ = k.Verify(toks[i], t0.Add(time.Second))
		}
		errs := make([]error, n)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range ps {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				errs[i] = k.Revoke(ps[i], t0.Add(time.Second))
			}(i)
		}
		closed := make(chan error, 1)
		go func() { <-start; closed <- k.Close(t0.Add(2 * time.Second)) }()
		close(start)
		wg.Wait()
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(store)
		clean := strings.Index(string(raw), "clean_shutdown_ms")
		k2 := restart(t, key, "", store, t0.Add(3*time.Second))
		for i := range ps {
			if errs[i] != nil {
				continue
			}
			at := strings.Index(string(raw), ps[i].nonce)
			if at < 0 || (clean >= 0 && at > clean) {
				t.Fatalf("iteration %d: revocation %d reported persisted but not durable before the close record", iter, i)
			}
			if _, err := k2.Verify(toks[i], t0.Add(4*time.Second)); err == nil {
				t.Fatalf("iteration %d: a persisted revocation did not survive the restart", iter)
			}
		}
		_ = k2.Close(t0.Add(5 * time.Second))
	}
}

// TestRevokeAfterCloseFailsClosed: after Close nothing can be persisted,
// so Revoke reports failure and refuses the session in this process.
func TestRevokeAfterCloseFailsClosed(t *testing.T) {
	t0 := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	key, store := filepath.Join(dir, "k"), filepath.Join(dir, "revoked")
	_ = NewKeyFile(key)
	k := restart(t, key, "", store, t0)
	tok, _ := k.Mint(RoleEvaluator, "s", time.Hour, t0.Add(time.Millisecond))
	p, _ := k.Verify(tok, t0.Add(time.Second))
	if err := k.CloseUnclean(t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := k.Revoke(p, t0.Add(2*time.Second)); err == nil {
		t.Fatal("a revocation after close was reported persisted")
	}
	if _, err := k.Verify(tok, t0.Add(3*time.Second)); err == nil {
		t.Fatal("the session stays valid after a refused revocation")
	}
	// without a store, a revocation is in memory by design (a restart
	// revokes every earlier session), so closing changes nothing
	k3, _ := LoadKey(key)
	_ = k3.SetNotBefore(t0)
	tok3, _ := k3.Mint(RoleEvaluator, "s", time.Hour, t0.Add(time.Millisecond))
	p3, _ := k3.Verify(tok3, t0.Add(time.Second))
	_ = k3.Close(t0.Add(time.Second))
	if err := k3.Revoke(p3, t0.Add(2*time.Second)); err != nil {
		t.Fatalf("store-less revocation: %v", err)
	}
}
