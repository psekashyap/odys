package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// process simulates one evaluator-server process over a shared bundle, key
// and (optional) revocation store.
func process(t *testing.T, dir, keyFile, store string, start time.Time) (http.Handler, *authz.Keyring) {
	t.Helper()
	keys, err := authz.LoadKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := configureRevocation(keys, store, start, storeOptions(t, store)); err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return start.Add(time.Minute) }
	brain, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	eval, err := evalplane.Open(evalplane.Options{BundleDir: dir, AllowSynthetic: true, Keys: keys, Now: clock})
	if err != nil {
		t.Fatal(err)
	}

	return Handler(brain, eval, keys, nil, httpx.DefaultLimits, httpx.OriginPolicy{}, testkit.Hosts, clock), keys
}

// storeOptions mirrors the operator: --reset-sessions on the first start
// (no store yet), and the root-written witness of the previous clean stop
// afterwards, when there is one.
func storeOptions(t *testing.T, store string) authz.StoreOptions {
	t.Helper()
	if store == "" {
		return authz.StoreOptions{}
	}
	if fi, err := os.Stat(store); err != nil || fi.Size() == 0 {
		return authz.StoreOptions{Reset: true}
	}
	w := filepath.Join(t.TempDir(), "witness.json")
	if err := authz.WriteWitness(store, w); err != nil {
		return authz.StoreOptions{}
	}
	if os.Getuid() != 0 {
		t.Skip("SKIPPED: a trusted session witness is root-owned; run as root")
	}

	return authz.StoreOptions{Witness: w}
}

func TestRestartWithoutStoreRevokesEarlierSessions(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	keyFile := filepath.Join(t.TempDir(), "k")
	_ = authz.NewKeyFile(keyFile)
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	h, keys := process(t, dir, keyFile, "", start)
	before, _ := keys.Mint(authz.RoleEvaluator, "before", time.Hour, start.Add(-time.Second))
	same, _ := keys.Mint(authz.RoleEvaluator, "same-second", time.Hour, start.Add(-time.Millisecond))
	after, _ := keys.Mint(authz.RoleEvaluator, "after", time.Hour, start.Add(time.Millisecond))
	if code, _ := testkit.Get(t, h, "/api/v1/evaluator/cases", same); code != 401 {
		t.Fatalf("a session issued 1 ms before the restart (same second) is valid: %d", code)
	}
	if code, _ := testkit.Get(t, h, "/api/v1/evaluator/cases", before); code != 401 {
		t.Fatalf("a session issued before this process started is valid without a revocation store: %d", code)
	}
	if code, _ := testkit.Get(t, h, "/api/v1/evaluator/cases", after); code != 200 {
		t.Fatalf("a session issued after start refused: %d", code)
	}
}

// TestSignOutSurvivesRestartWithStore: a signed-out session stays revoked
// across a restart; an unrevoked one survives only a clean restart under
// the root-written witness, and a restart without the witness revokes it.
func TestSignOutSurvivesRestartWithStore(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	keyFile := filepath.Join(t.TempDir(), "k")
	_ = authz.NewKeyFile(keyFile)
	store := filepath.Join(t.TempDir(), "revoked")
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	h, keys := process(t, dir, keyFile, store, start)
	out, _ := keys.Mint(authz.RoleEvaluator, "out", time.Hour, start.Add(time.Millisecond))
	kept, _ := keys.Mint(authz.RoleEvaluator, "kept", time.Hour, start.Add(time.Millisecond))
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	r.Header.Set("Origin", "http://example.com")
	r.AddCookie(&http.Cookie{Name: "odys_session", Value: out})
	if code, _ := testkit.Serve(h, r); code != 204 {
		t.Fatal(code)
	}
	// a cleanly stopped process, then a new one on the same store
	if err := keys.Close(start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	h2, keys2 := process(t, dir, keyFile, store, start.Add(time.Minute))
	if code, _ := testkit.Get(t, h2, "/api/v1/evaluator/cases", out); code != 401 {
		t.Fatalf("signed-out session valid after restart: %d", code)
	}
	if code, _ := testkit.Get(t, h2, "/api/v1/evaluator/cases", kept); code != 200 {
		t.Fatalf("the store revoked a session that never signed out under the witness: %d", code)
	}
	if keys2.CutoffReason() != "" {
		t.Fatalf("a witnessed clean restart reported a cutoff: %q", keys2.CutoffReason())
	}
	// the same clean stop, restarted without the witness: the restart cutoff
	if err := keys2.Close(start.Add(2 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	keys3, err := authz.LoadKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := configureRevocation(keys3, store, start.Add(3*time.Minute), authz.StoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := keys3.Verify(kept, start.Add(4*time.Minute)); !errors.Is(err, authz.ErrRevoked) {
		t.Fatalf("a session survived a restart without the witness: %v", err)
	}
	if keys3.CutoffReason() != "restart" {
		t.Fatalf("cutoff reason: %q", keys3.CutoffReason())
	}
}

func TestNonLoopbackNeedsExplicitOrigin(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	keyFile := filepath.Join(t.TempDir(), "k")
	_ = authz.NewKeyFile(keyFile)
	var errb bytes.Buffer
	err := run([]string{"serve", "--bundle", dir, "--key-file", keyFile, "--allow-synthetic", "--allow-non-loopback", "--addr", "127.0.0.1:0"}, &errb, &errb)
	if err == nil || !strings.Contains(err.Error(), "--external-origin") {
		t.Fatalf("non-loopback without an explicit origin: %v", err)
	}
}

func TestExternalOriginGovernsAuthPosts(t *testing.T) {
	f := setup(t, catalogue)
	o, _ := httpx.ParseExternalOrigin("https://odys.example")
	brain, _ := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	h := Handler(brain, f.eval, f.keys, nil, httpx.DefaultLimits, o, testkit.Hosts, func() time.Time { return f.now })
	body := `{"token":"` + f.token + `"}`
	for origin, want := range map[string]int{"https://odys.example": 204, "http://example.com": 403, "https://evil.test": 403} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/session", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Forwarded-Host", strings.TrimPrefix(origin, "https://"))
		if code, _ := testkit.Serve(h, r); code != want {
			t.Errorf("Origin %s: %d, want %d", origin, code, want)
		}
	}
}

// TestDeploymentFlagWiring (H-1 R-4): --deployment reaches the release
// enforcement: a synthetic bundle is never released, and a CLI-selected
// trust anchor is refused in release mode, both before anything is served.
func TestDeploymentFlagWiring(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	keyFile := filepath.Join(t.TempDir(), "k")
	_ = authz.NewKeyFile(keyFile)
	var errb bytes.Buffer
	err := run([]string{"serve", "--bundle", dir, "--key-file", keyFile, "--allow-synthetic", "--deployment", "/etc/odys", "--addr", "127.0.0.2:0"}, &errb, &errb)
	if err == nil || !strings.Contains(err.Error(), "synthetic bundle is never released") {
		t.Fatalf("synthetic with --deployment: %v", err)
	}
}

// TestPeerOriginWiring (H-2 B-1, B-6): through run(), an evaluator server
// whose peer (the Brain) would share its credential host is refused, the
// default peer being the Brain's default address; a malformed peer is
// refused.
func TestPeerOriginWiring(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	keyFile := filepath.Join(t.TempDir(), "k")
	_ = authz.NewKeyFile(keyFile)
	for _, tc := range []struct{ addr, peer, want string }{
		{"127.0.0.1:0", "", "share the credential host"}, // the Brain's default host
		{"127.0.0.2:0", "http://127.0.0.2:8740", "share the credential host"},
		{"127.0.0.2:0", "nonsense", "invalid origin"},
	} {
		args := []string{"serve", "--bundle", dir, "--key-file", keyFile, "--allow-synthetic", "--addr", tc.addr}
		if tc.peer != "" {
			args = append(args, "--peer-origin", tc.peer)
		}
		var errb bytes.Buffer
		err := run(args, &errb, &errb)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s peer %q: %v (want %q)", tc.addr, tc.peer, err, tc.want)
		}
	}
}
