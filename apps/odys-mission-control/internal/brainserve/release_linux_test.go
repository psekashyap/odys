//go:build linux && (amd64 || arm64) && odys_testpolicy

package brainserve

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasegate"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// testWorld is a TEST-authority world verified under the TEST policy. The
// policy seam exists only in this tagged test build.
func testWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t, release.EnvTest)
	saved := policy
	policy = release.TestOnlyPolicy
	t.Cleanup(func() { policy = saved })

	return w
}

func wantCode(t *testing.T, name string, err error, code release.Code) {
	t.Helper()
	if got := release.CodeOf(err); got != code {
		t.Errorf("%s: %v (code %q), want refusal %q", name, err, got, code)
	}
}

func episodes(t *testing.T, w *world) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(w.bundle, "brain", "episodes"))
	must(t, err)
	var ids []string
	for _, e := range ents {
		ids = append(ids, e.Name())
	}
	sort.Strings(ids)

	return ids
}

// TestReleaseServes: a pinned, verified release serves the API and the
// static application under the deployment's Brain origin only, from the
// web snapshot (later changes to the directory are never served).
func TestReleaseServes(t *testing.T) {
	w := testWorld(t)
	p, err := w.prepare(nil)
	if err != nil {
		t.Fatalf("verified release refused: %v", err)
	}
	if !p.Release || p.Gate == nil || p.Origin != brainOrigin || !p.Gate.Valid() {
		t.Fatalf("prepared %+v", p)
	}
	srv := w.serve(p)
	ep := episodes(t, w)[0]
	host := "brain.odys.test"
	for path, want := range map[string]string{
		"/":                                      "<title>odys</title>",
		"/some/deep/link":                        "<title>odys</title>",
		"/assets/app-1.js":                       "console.log('release')",
		"/odys.svg":                              "<svg",
		"/api/v1/meta":                           `"bundle_kind":"SEALED_EXPORT"`,
		"/api/v1/brain/episodes":                 ep,
		"/api/v1/brain/episodes/" + ep + "/logs": `"state":"REPLAY"`,
		"/api/v1/brain/episodes/" + ep + "/spans":  `"state":"REPLAY"`,
		"/api/v1/brain/episodes/" + ep + "/health": `"state":"REPLAY"`,
	} {
		if code, b := get(t, srv, host, path); code != 200 || !strings.Contains(b, want) {
			t.Errorf("%s: %d %.200q, want 200 containing %q", path, code, b, want)
		}
	}
	for path, want := range map[string]int{"/api/v1/nope": 404, "/assets/missing.js": 404, "/api/v1/operator/launch-world": 501} {
		if code, b := get(t, srv, host, path); code != want {
			t.Errorf("%s: %d %.120q, want %d", path, code, b, want)
		}
	}
	// C5: only the deployment's Brain origin is answered; the evaluator's
	// credential host, aliases and the listener's own address get 421
	for _, h := range []string{"eval.odys.test", "localhost", strings.TrimPrefix(srv.URL, "http://"), "brain.odys.test.", "evil.example"} {
		if code, _ := get(t, srv, h, "/api/v1/meta"); code != 421 {
			t.Errorf("Host %s: %d, want 421", h, code)
		}
	}
	// C3: the served bytes are the snapshot, whatever the directory becomes
	must(t, os.WriteFile(filepath.Join(w.web, "assets", "app-1.js"), []byte("evil()"), 0o644))
	must(t, os.Remove(filepath.Join(w.web, "odys.svg")))
	must(t, os.Symlink("/etc/hostname", filepath.Join(w.web, "odys.svg")))
	must(t, os.WriteFile(filepath.Join(w.web, "assets", "new.js"), []byte("new()"), 0o644))
	if code, b := get(t, srv, host, "/assets/app-1.js"); code != 200 || b != "console.log('release')" {
		t.Errorf("after modification: %d %q", code, b)
	}
	if code, b := get(t, srv, host, "/odys.svg"); code != 200 || !strings.HasPrefix(b, "<svg") {
		t.Errorf("after symlink swap: %d %q", code, b)
	}
	if code, _ := get(t, srv, host, "/assets/new.js"); code != 404 {
		t.Errorf("a file added after the snapshot is served: %d", code)
	}
}

// TestReleaseStartupRefusals: every way the authority, the bundle, the web
// application or the topology can disagree refuses before serving.
func TestReleaseStartupRefusals(t *testing.T) {
	type tc struct {
		mod  func(w *world, c *Config)
		code release.Code
		msg  string
	}
	cases := map[string]tc{
		"no --deployment":       {mod: func(_ *world, c *Config) { c.DeploymentDir = "" }, msg: "requires a verified deployment release: --deployment"},
		"relative --deployment": {mod: func(w *world, c *Config) { c.DeploymentDir = strings.TrimPrefix(w.trust, "/") }, msg: "absolute"},
		"absent --deployment":   {mod: func(w *world, c *Config) { c.DeploymentDir = w.trust + "-absent" }, code: trustconfig.CodeCustody},
		"no --web-dir":          {mod: func(_ *world, c *Config) { c.WebDir = "" }, msg: "requires --web-dir"},
		"non-loopback":          {mod: func(_ *world, c *Config) { c.AllowNonLoopback = true }, msg: "loopback only"},
		"external origin differs": {mod: func(_ *world, c *Config) { c.ExternalOrigin = "https://other.odys.test" },
			msg: "is not the deployment's Brain origin"},
		"external origin is the evaluator's": {mod: func(_ *world, c *Config) { c.ExternalOrigin = evalOrigin },
			msg: "is not the deployment's Brain origin"},
		"pinned sequence differs": {mod: func(w *world, _ *Config) { w.dep.Expected.Sequence = 8; w.install() }, code: release.CodeSequencePin},
		"pinned release not installed": {mod: func(w *world, _ *Config) { w.dep.Expected.ReleaseID = "rel-test-0009"; w.install() },
			code: trustconfig.CodeCustody},
		"release and pin for another bundle": {mod: func(w *world, _ *Config) {
			w.rel.Bundle.BundleID = shaHex([]byte("another bundle"))
			w.dep.Expected.BundleID = w.rel.Bundle.BundleID
			w.install()
		}, code: release.CodeSeal},
		"BUNDLE.json bytes altered": {mod: func(w *world, _ *Config) {
			must(w.t, os.WriteFile(filepath.Join(w.bundle, "BUNDLE.json"), append(append([]byte{}, w.raw...), '\n'), 0o644))
		}, code: release.CodeSeal},
		// the release is bound before any Brain content is read: an
		// unreadable partition is never reached
		"BUNDLE.json altered, partition unreadable": {mod: func(w *world, _ *Config) {
			must(w.t, os.WriteFile(filepath.Join(w.bundle, "BUNDLE.json"), append(append([]byte{}, w.raw...), '\n'), 0o644))
			must(w.t, os.Remove(filepath.Join(w.bundle, "brain", "SHA256SUMS")))
		}, code: release.CodeSeal},
		"brain seal differs": {mod: func(w *world, _ *Config) { w.rel.Bundle.BrainSeal = shaHex([]byte("x")); w.install() }, code: release.CodeSeal},
		"evaluator seal differs": {mod: func(w *world, _ *Config) { w.rel.Bundle.EvaluatorSeal = shaHex([]byte("x")); w.install() },
			code: release.CodeSeal},
		"validly signed release B under A's name": {mod: func(w *world, _ *Config) {
			w.rel.ReleaseID, w.rel.Sequence = "rel-test-0002", 8
			raw := w.releaseRaw(w.rel)
			w.rel.ReleaseID, w.rel.Sequence = testRelease, 7
			w.install()
			w.put(filepath.Join(w.trust, trustconfig.DirReleases, testRelease+".json"), raw, 0o644, 0)
		}, code: release.CodeReleasePin},
		"web application differs": {mod: func(w *world, _ *Config) {
			must(w.t, os.WriteFile(filepath.Join(w.web, "assets", "app-1.js"), []byte("console.log('other')"), 0o644))
		}, code: release.CodeWebAssets},
		"unexpected web file": {mod: func(w *world, _ *Config) {
			must(w.t, os.WriteFile(filepath.Join(w.web, "assets", "app-1.js.map"), []byte("{}"), 0o644))
		}, code: release.CodeWebAssets},
		"web file is a symlink": {mod: func(w *world, _ *Config) {
			must(w.t, os.Remove(filepath.Join(w.web, "odys.svg")))
			must(w.t, os.Symlink(filepath.Join(w.web, "index.html"), filepath.Join(w.web, "odys.svg")))
		}, msg: "symlink"},
		"shared credential host": {mod: func(w *world, _ *Config) {
			w.dep.Origins.Evaluator = "https://brain.odys.test:8443"
			w.rel.Origins = w.dep.Origins
			w.install()
		}, code: release.CodeOrigin},
		"release expired": {mod: func(w *world, _ *Config) { w.clock.advance(8 * 24 * time.Hour) }, code: release.CodeReleaseExpired},
		"signing key revoked": {mod: func(w *world, _ *Config) {
			w.keyset.Sequence, w.keyset.Keys[0].Status, w.keyset.Keys[0].RevokedAt = 5, release.StatusRevoked, ts(w.clock.wall.Add(-time.Minute))
			w.install()
		}, code: release.CodeRevoked},
		"root identity": {mod: func(_ *world, _ *Config) {
			processIdentity = func() (trustconfig.ServerIdentity, error) {
				return trustconfig.ServerIdentity{UID: 0, GIDs: []uint32{0}}, nil
			}
		}, msg: "root"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := testWorld(t)
			p, err := w.prepare(func(cfg *Config) { c.mod(w, cfg) })
			if err == nil {
				t.Fatalf("served: %+v", p)
			}
			if c.code != "" {
				wantCode(t, name, err, c.code)
			}
			if c.msg != "" && !strings.Contains(err.Error(), c.msg) {
				t.Errorf("%v, want %q", err, c.msg)
			}
			// startup checks refuse directly, before any grant is attempted
			if errors.Is(err, releasegate.ErrNotValid) {
				t.Errorf("refused only by the startup grant, not by its own check: %v", err)
			}
		})
	}
	t.Run("matching external origin is accepted", func(t *testing.T) {
		w := testWorld(t)
		if _, err := w.prepare(func(c *Config) { c.ExternalOrigin = "https://BRAIN.odys.test:443" }); err != nil {
			t.Fatal(err)
		}
	})
}

// TestReleaseDeadline: validity ends at the earliest of the release's
// expiry, its key's not_after and the keyset's expiry; then every route,
// static, meta, operator, 404 and a foreign Host alike, gets the refusal.
func TestReleaseDeadline(t *testing.T) {
	for name, set := range map[string]func(w *world) time.Duration{
		"release": func(*world) time.Duration { return 7 * 24 * time.Hour },
		"key": func(w *world) time.Duration {
			w.keyset.Keys[0].NotAfter = ts(w.clock.wall.Add(2 * 24 * time.Hour))
			return 2 * 24 * time.Hour
		},
		"keyset": func(w *world) time.Duration {
			w.keyset.ExpiresAt = ts(w.clock.wall.Add(24 * time.Hour))
			return 24 * time.Hour
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := testWorld(t)
			left := set(w)
			w.install()
			p, err := w.prepare(nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Gate.Deadline(); !got.Equal(w.clock.wall.Add(left)) {
				t.Fatalf("deadline %s, want %s", got, w.clock.wall.Add(left))
			}
			srv := w.serve(p)
			w.clock.advance(left - time.Second)
			if code, _ := get(t, srv, "brain.odys.test", "/api/v1/meta"); code != 200 {
				t.Fatalf("before the deadline: %d", code)
			}
			w.clock.advance(time.Second)
			for _, path := range []string{"/", "/assets/app-1.js", "/api/v1/meta", "/api/v1/brain/episodes", "/api/v1/nope", "/api/v1/operator/x"} {
				if code, b := get(t, srv, "brain.odys.test", path); code != 503 || !strings.Contains(b, "release_not_valid") {
					t.Errorf("%s after the %s deadline: %d %.100q", path, name, code, b)
				}
			}
			if code, _ := get(t, srv, "evil.example", "/"); code != 503 {
				t.Errorf("foreign Host after the deadline: %d (the gate is outermost)", code)
			}
		})
	}
}

// TestReleaseReload (C2): re-verification replaces the authority
// atomically; any failure refuses serving.
func TestReleaseReload(t *testing.T) {
	type step struct {
		change func(w *world)
		ok     bool
		code   release.Code
	}
	replacement := func(w *world) {
		w.extra = map[string]release.Release{}
		w.rel.ReleaseID, w.rel.Sequence, w.rel.Supersedes = "rel-test-0002", 8, testRelease
		w.rel.Validity.ExpiresAt = ts(w.clock.wall.Add(14 * 24 * time.Hour))
		w.dep.Expected = trustconfig.Expected{ReleaseID: w.rel.ReleaseID, BundleID: w.rel.Bundle.BundleID, Sequence: 8}
		w.install()
	}
	revoke := func(w *world) {
		w.keyset.Sequence, w.keyset.Keys[0].Status, w.keyset.Keys[0].RevokedAt = w.keyset.Sequence+1, release.StatusRevoked, ts(w.clock.wall.Add(-time.Minute))
		w.install()
	}
	cases := map[string][]step{
		"valid replacement":        {{change: replacement, ok: true}},
		"revoked before a refresh": {{change: revoke}},
		"malformed deployment.json": {{change: func(w *world) {
			w.put(filepath.Join(w.trust, trustconfig.FileDeployment), []byte(`{"schema":`), 0o644, 0)
		}}},
		"rollback to the older release": {{change: replacement, ok: true}, {change: func(w *world) {
			w.rel.ReleaseID, w.rel.Sequence, w.rel.Supersedes = testRelease, 7, ""
			w.dep.Expected = trustconfig.Expected{ReleaseID: testRelease, BundleID: w.rel.Bundle.BundleID, Sequence: 7}
			w.install()
		}}},
		"keyset rollback": {{change: func(w *world) { w.keyset.Sequence = 6; w.install() }, ok: true},
			{change: func(w *world) { w.keyset.Sequence = 5; w.install() }}},
		"another pinned bundle": {{change: func(w *world) {
			w.rel.ReleaseID, w.rel.Sequence = "rel-test-0003", 9
			w.rel.Bundle.BundleID = shaHex([]byte("another bundle"))
			w.dep.Expected = trustconfig.Expected{ReleaseID: w.rel.ReleaseID, BundleID: w.rel.Bundle.BundleID, Sequence: 9}
			w.install()
		}, code: release.CodeSeal}},
		"another web application": {{change: func(w *world) {
			w.rel.ReleaseID, w.rel.Sequence, w.rel.WebAssetsSHA256 = "rel-test-0003", 9, shaHex([]byte("other web"))
			w.dep.Expected = trustconfig.Expected{ReleaseID: w.rel.ReleaseID, BundleID: w.rel.Bundle.BundleID, Sequence: 9}
			w.install()
		}, code: release.CodeWebAssets}},
		"origins changed": {{change: func(w *world) {
			w.dep.Origins = release.Origins{Brain: "https://brain2.odys.test", Evaluator: evalOrigin}
			w.rel.ReleaseID, w.rel.Sequence, w.rel.Origins = "rel-test-0003", 9, w.dep.Origins
			w.dep.Expected = trustconfig.Expected{ReleaseID: w.rel.ReleaseID, BundleID: w.rel.Bundle.BundleID, Sequence: 9}
			w.install()
		}}},
		"expired replacement": {{change: func(w *world) {
			w.rel.ReleaseID, w.rel.Sequence = "rel-test-0003", 9
			w.rel.Validity = release.Validity{IssuedAt: ts(w.clock.wall.Add(-20 * time.Hour)), NotBefore: ts(w.clock.wall.Add(-20 * time.Hour)),
				ExpiresAt: ts(w.clock.wall.Add(-time.Hour))}
			w.dep.Expected = trustconfig.Expected{ReleaseID: w.rel.ReleaseID, BundleID: w.rel.Bundle.BundleID, Sequence: 9}
			w.install()
		}, code: release.CodeReleaseExpired}},
	}
	for name, steps := range cases {
		t.Run(name, func(t *testing.T) {
			w := testWorld(t)
			p, err := w.prepare(nil)
			if err != nil {
				t.Fatal(err)
			}
			srv := w.serve(p)
			for i, s := range steps {
				s.change(w)
				err := p.Gate.Reload()
				code, _ := get(t, srv, "brain.odys.test", "/api/v1/meta")
				if s.ok {
					if err != nil || code != 200 {
						t.Fatalf("step %d: reload %v, status %d, want serving", i, err, code)
					}
					continue
				}
				if err == nil || code != 503 || p.Gate.Valid() {
					t.Fatalf("step %d: reload %v, status %d, want refusal", i, err, code)
				}
				if s.code != "" {
					wantCode(t, name, err, s.code)
				}
			}
		})
	}
	t.Run("valid replacement extends the deadline", func(t *testing.T) {
		w := testWorld(t)
		p, err := w.prepare(nil)
		if err != nil {
			t.Fatal(err)
		}
		replacement(w)
		must(t, p.Gate.Reload())
		if want := w.clock.wall.Add(14 * 24 * time.Hour); !p.Gate.Deadline().Equal(want) {
			t.Fatalf("deadline %s, want %s", p.Gate.Deadline(), want)
		}
	})
}

// TestRevocationFreshnessWindow (C2) documents the window: a revocation
// installed just after a refresh is not seen until the next refresh or a
// SIGHUP; one installed just before is seen by that refresh.
func TestRevocationFreshnessWindow(t *testing.T) {
	w := testWorld(t)
	p, err := w.prepare(nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := w.serve(p)
	must(t, p.Gate.Reload()) // a refresh
	w.keyset.Sequence, w.keyset.Keys[0].Status, w.keyset.Keys[0].RevokedAt = 5, release.StatusRevoked, ts(w.clock.wall)
	w.install() // revoked immediately after it
	if code, _ := get(t, srv, "brain.odys.test", "/api/v1/meta"); code != 200 {
		t.Fatalf("revocation seen without re-verification (%d): the documented window is wrong", code)
	}
	if err := p.Gate.Reload(); err == nil {
		t.Fatal("the next refresh accepted a revoked key")
	}
	if code, _ := get(t, srv, "brain.odys.test", "/api/v1/meta"); code != 503 {
		t.Fatalf("after the refresh: %d", code)
	}
}

// TestSIGHUPReverifies: Prepare wires SIGHUP; a real signal to the process
// re-verifies at once (the refresh interval is an hour here).
func TestSIGHUPReverifies(t *testing.T) {
	w := testWorld(t)
	p, err := w.prepare(nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // let the refresh goroutine register
	w.keyset.Sequence, w.keyset.Keys[0].Status, w.keyset.Keys[0].RevokedAt = 5, release.StatusRevoked, ts(w.clock.wall)
	w.install()
	must(t, syscall.Kill(os.Getpid(), syscall.SIGHUP))
	deadline := time.Now().Add(5 * time.Second)
	for p.Gate.Valid() {
		if time.Now().After(deadline) {
			t.Fatal("SIGHUP did not re-verify the authority")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// and a valid replacement plus SIGHUP serves again
	w.keyset.Sequence, w.keyset.Keys[0].Status, w.keyset.Keys[0].RevokedAt = 6, release.StatusActive, ""
	w.install()
	must(t, syscall.Kill(os.Getpid(), syscall.SIGHUP))
	deadline = time.Now().Add(5 * time.Second)
	for !p.Gate.Valid() {
		if time.Now().After(deadline) {
			t.Fatal("SIGHUP did not re-grant a valid authority")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// corrupt rewrites one byte of a sealed brain file.
func corrupt(t *testing.T, w *world, ep, name string) {
	t.Helper()
	p := filepath.Join(w.bundle, "brain", "episodes", ep, name)
	b, err := os.ReadFile(p)
	must(t, err)
	i := bytes.LastIndexByte(b, '}')
	b[i-1] ^= 0x01
	must(t, os.WriteFile(p, b, 0o644))
}

// TestReleaseIntegrity (C4): no modified or unverified byte is served.
// Every disk read is re-hashed against the seals the release binds; a
// detected mismatch stops the whole server for good. Decoded chunks may be
// served from memory while the authority is valid: they are copies of
// bytes verified when read. A change on disk is detected when the file is
// next read, not before.
func TestReleaseIntegrity(t *testing.T) {
	logs := func(ep string) string { return "/api/v1/brain/episodes/" + ep + "/logs?limit=5" }
	spans := func(ep string) string { return "/api/v1/brain/episodes/" + ep + "/spans?limit=5" }
	t.Run("uncached chunk replaced", func(t *testing.T) {
		w := testWorld(t)
		p, err := w.prepare(func(c *Config) { c.ChunkCacheBytes = 1 })
		if err != nil {
			t.Fatal(err)
		}
		srv := w.serve(p)
		ep := episodes(t, w)[0]
		if code, _ := get(t, srv, "brain.odys.test", logs(ep)); code != 200 {
			t.Fatalf("before: %d", code)
		}
		corrupt(t, w, ep, "logs-00000.json")
		if code, b := get(t, srv, "brain.odys.test", logs(ep)); code == 200 {
			t.Fatalf("a changed chunk was served: %.200q", b)
		}
		for _, path := range []string{"/", "/api/v1/meta", spans(ep)} {
			if code, _ := get(t, srv, "brain.odys.test", path); code != 503 {
				t.Errorf("%s after an integrity failure: %d, want 503", path, code)
			}
		}
		if err := p.Gate.Reload(); err == nil || p.Gate.Valid() {
			t.Fatal("a reload revalidated after an integrity failure")
		}
	})
	t.Run("cached chunk replaced", func(t *testing.T) {
		w := testWorld(t)
		p, err := w.prepare(nil)
		if err != nil {
			t.Fatal(err)
		}
		srv := w.serve(p)
		ep := episodes(t, w)[0]
		_, before := get(t, srv, "brain.odys.test", logs(ep))
		corrupt(t, w, ep, "logs-00000.json")
		code, after := get(t, srv, "brain.odys.test", logs(ep))
		if code != 200 || after != before {
			t.Fatalf("cached verified bytes not served unchanged: %d", code)
		}
	})
	t.Run("evicted chunk replaced", func(t *testing.T) {
		w := testWorld(t)
		// measure one chunk's cache cost, then hold only one
		p, err := w.prepare(nil)
		if err != nil {
			t.Fatal(err)
		}
		srv := w.serve(p)
		ep := episodes(t, w)[0]
		used0, _, _, _, _, _ := p.Store.CacheStats()
		get(t, srv, "brain.odys.test", logs(ep))
		usedA, _, _, _, _, _ := p.Store.CacheStats()
		get(t, srv, "brain.odys.test", spans(ep))
		usedB, _, _, _, _, _ := p.Store.CacheStats()
		capacity := max(usedA-used0, usedB-usedA)
		if capacity <= 0 {
			t.Fatalf("could not measure chunk cost (%d %d %d)", used0, usedA, usedB)
		}
		w.cancel()
		p.Store.Close()
		p, err = w.prepare(func(c *Config) { c.ChunkCacheBytes = capacity })
		if err != nil {
			t.Fatal(err)
		}
		srv = w.serve(p)
		get(t, srv, "brain.odys.test", logs(ep))
		_, _, _, _, _, ev0 := p.Store.CacheStats()
		get(t, srv, "brain.odys.test", spans(ep))
		if _, _, _, _, _, ev := p.Store.CacheStats(); ev <= ev0 {
			t.Fatalf("no eviction happened (%d -> %d): the test exercised nothing", ev0, ev)
		}
		corrupt(t, w, ep, "logs-00000.json")
		if code, _ := get(t, srv, "brain.odys.test", logs(ep)); code == 200 {
			t.Fatal("an evicted, changed chunk was served")
		}
		if code, _ := get(t, srv, "brain.odys.test", "/"); code != 503 {
			t.Fatalf("serving continued after the integrity failure: %d", code)
		}
	})
}

// TestTestAuthorityIsNeverProductionReplay: the same TEST deployment that
// verifies under the TEST policy is refused under Production, the only
// policy the server binary has.
func TestTestAuthorityIsNeverProductionReplay(t *testing.T) {
	w := testWorld(t)
	if _, err := w.prepare(nil); err != nil {
		t.Fatal(err)
	}
	policy = release.Production
	_, err := w.prepare(nil)
	wantCode(t, "TEST deployment under Production", err, release.CodeTestAuthority)
}

// TestBrainNeverOpensEvaluatorData: with the evaluator partition removed
// and the evaluator-only approval anchor replaced by junk, the Brain
// server still verifies and serves: it never reads either (the anchor's
// custody is checked by fstatat only).
func TestBrainNeverOpensEvaluatorData(t *testing.T) {
	w := testWorld(t)
	must(t, os.RemoveAll(filepath.Join(w.bundle, "evaluator")))
	w.put(filepath.Join(w.trust, trustconfig.FileApprovalAnchor), []byte("not json, never read by the Brain"), 0o640, 990)
	p, err := w.prepare(nil)
	if err != nil {
		t.Fatalf("the Brain server depends on evaluator data: %v", err)
	}
	if code, _ := get(t, w.serve(p), "brain.odys.test", "/api/v1/brain/episodes"); code != 200 {
		t.Fatalf("serving: %d", code)
	}
}
