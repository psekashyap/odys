package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainserve"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/safefs"
)

// TestGenuineFactoryBundleServeForBrowser serves the genuine TEST-authority
// FACTORY_V2_EPISODE bundle on two loopback origins for a real browser
// (web/e2e/genuine/genuine-episode.genuine.ts), through the servers' own
// handlers and web snapshot, WITHOUT the release gate, custody or OS
// isolation: the server binaries serve a SEALED_EXPORT only under a
// root-owned deployment (BLOCKED on this host). The Brain origin is
// 127.0.0.1, the evaluator origin 127.0.0.2 (distinct credential hosts, as
// in e2e/env.ts). It writes, into ODYS_PHASE_H_OUT (mode 0700, outside any
// checkout): tokens.json (the export's truth tokens: evaluator truth, mode
// 0600), token (an evaluator session, mode 0600) and READY; it serves until
// ODYS_PHASE_H_OUT/STOP exists or 30 minutes pass.
//
//	ODYS_PHASE_H_BUNDLE    the exported bundle
//	ODYS_PHASE_H_KEYS      the directory holding test-anchor.json
//	ODYS_PHASE_H_OUT       private output directory
//	ODYS_PHASE_H_WEB       built web/dist
//	ODYS_PHASE_H_PORTS     "<brain port>,<evaluator port>" (default 8776,8777)
func TestGenuineFactoryBundleServeForBrowser(t *testing.T) {
	dir, keysDir, out, webDir := os.Getenv("ODYS_PHASE_H_BUNDLE"), os.Getenv("ODYS_PHASE_H_KEYS"), os.Getenv("ODYS_PHASE_H_OUT"), os.Getenv("ODYS_PHASE_H_WEB")
	if dir == "" || keysDir == "" || out == "" || webDir == "" {
		t.Skip("ODYS_PHASE_H_BUNDLE, _KEYS, _OUT and _WEB name the genuine bundle, its TEST anchor, a private output directory and web/dist")
	}
	if st, err := os.Stat(out); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("ODYS_PHASE_H_OUT must be an existing mode-0700 directory (%v)", err)
	}
	brainPort, evalPort := "8776", "8777"
	if p := os.Getenv("ODYS_PHASE_H_PORTS"); p != "" {
		var a, b int
		if _, err := fmt.Sscanf(p, "%d,%d", &a, &b); err != nil {
			t.Fatal(err)
		}
		brainPort, evalPort = strconv.Itoa(a), strconv.Itoa(b)
	}
	d, _, err := bundle.ReadDescriptor(dir)
	if err != nil || d.BundleKind != bundle.KindSealedExport {
		t.Fatalf("descriptor %+v %v", d, err)
	}
	anchorRaw, err := os.ReadFile(filepath.Join(keysDir, "test-anchor.json"))
	if err != nil {
		t.Fatal(err)
	}
	anchor, anchorSHA, err := approval.ParseAnchor(anchorRaw, bundle.SHA256Hex(anchorRaw))
	if err != nil {
		t.Fatal(err)
	}
	store, err := brainplane.Open(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	set, err := odysrec.Attach(store, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := safefs.Take(webDir, safefs.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	web, err := httpx.StaticFS(snap)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "k")
	if err := authz.NewKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	keys, err := authz.LoadKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return time.Now().UTC() }
	// the production rule (OPERATOR) refuses the TEST-authority bundle
	if _, err := evalplane.Open(evalplane.Options{BundleDir: dir, Keys: keys, Now: clock, TrustAnchor: anchor, TrustAnchorSHA256: anchorSHA, ODYS: set}); err == nil {
		t.Fatal("an OPERATOR-requiring evaluator served a TEST-authority bundle")
	}
	eval, err := evalplane.Open(evalplane.Options{BundleDir: dir, Keys: keys, Now: clock, TrustAnchor: anchor, TrustAnchorSHA256: anchorSHA,
		RequiredApprovalPurpose: approval.PurposeTest, ODYS: set})
	if err != nil {
		t.Fatalf("evaluator plane: %v", err)
	}
	lim := httpx.Limits{MaxInFlight: 64, RatePerSec: 1e9, Burst: 1 << 30, Timeout: time.Minute}
	brainOrigin, evalOrigin := "http://127.0.0.1:"+brainPort, "http://127.0.0.2:"+evalPort
	if err := httpx.DistinctCredentialHosts(brainOrigin, evalOrigin); err != nil {
		t.Fatal(err)
	}
	brainH := brainserve.Handler(store, web, lim, httpx.MustHostPolicy(brainOrigin))
	evalH := Handler(store, eval, keys, web, lim, httpx.OriginPolicy{}, httpx.MustHostPolicy(evalOrigin), clock)
	tokens := genuineTokens(t, dir)
	tb, _ := json.Marshal(map[string]any{"long": tokens.Long, "short": tokens.Short})
	if err := os.WriteFile(filepath.Join(out, "tokens.json"), tb, 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := keys.Mint(authz.RoleEvaluator, "phase-h-sec", time.Hour, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "token"), []byte(session), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct {
		addr string
		h    http.Handler
	}{{"127.0.0.1:" + brainPort, brainH}, {"127.0.0.2:" + evalPort, evalH}} {
		ln, err := net.Listen("tcp", s.addr)
		if err != nil {
			t.Fatal(err)
		}
		srv := httpx.Server(s.h)
		go func() { _ = srv.Serve(ln) }()
		t.Cleanup(func() { _ = srv.Close() })
	}
	if err := os.WriteFile(filepath.Join(out, "READY"), []byte(store.Manifest().Episodes[0]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("serving %s (%s) on %s and %s; %d long, %d short tokens", store.BundleID[:16], d.BundleKind, brainOrigin, evalOrigin, len(tokens.Long), len(tokens.Short))
	for end := time.Now().Add(30 * time.Minute); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(out, "STOP")); err == nil {
			return
		}
	}
}
