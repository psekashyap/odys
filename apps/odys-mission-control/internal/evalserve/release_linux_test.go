//go:build linux && (amd64 || arm64) && odys_testpolicy

package evalserve

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasegate"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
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

const evalHost = "eval.odys.test"

// TestEvalReleaseServes: a pinned, verified release whose evaluator binding
// matches the bundle serves the evaluator and Brain planes to a signed-in
// evaluator and the static application from the web snapshot, under the
// deployment's evaluator origin only.
func TestEvalReleaseServes(t *testing.T) {
	w := testWorld(t)
	p, err := w.prepare(nil)
	if err != nil {
		t.Fatalf("verified release refused: %v", err)
	}
	if !p.Release || p.Gate == nil || p.Origin != evalOrigin || !p.Gate.Valid() {
		t.Fatalf("prepared %+v", p)
	}
	srv := w.serve(p)
	ep := w.fx.Facts.EpisodeIDs[0]
	for path, want := range map[string]string{
		"/":                            "<title>odys</title>",
		"/assets/app-1.js":             "console.log('release')",
		"/api/v1/meta":                 `"server_kind":"EVALUATOR"`,
		"/api/v1/evaluator/cases":      w.fx.Facts.CaseID,
		"/api/v1/evaluator/provenance": `"arena_tree":"` + w.fx.Facts.Oracle.ArenaTree + `"`,
		"/api/v1/evaluator/episodes/" + ep + "/truth": `"state":"REPLAY"`,
		"/api/v1/brain/episodes/" + ep + "/health":    `"state":"REPLAY"`,
	} {
		if code, b := get(t, srv, evalHost, path, w.token); code != 200 || !strings.Contains(b, want) {
			t.Errorf("%s: %d %.200q, want 200 containing %q", path, code, b, want)
		}
	}
	if code, b := get(t, srv, evalHost, "/api/v1/evaluator/cases", ""); code != 401 {
		t.Errorf("unauthenticated evaluator route: %d %.100q, want 401 (sessions untouched by the gate)", code, b)
	}
	for path, want := range map[string]int{"/api/v1/nope": 404, "/assets/missing.js": 404, "/api/v1/operator/launch-world": 501} {
		if code, b := get(t, srv, evalHost, path, w.token); code != want {
			t.Errorf("%s: %d %.120q, want %d", path, code, b, want)
		}
	}
	// C5: only the deployment's evaluator origin is answered
	for _, h := range []string{"brain.odys.test", "localhost", strings.TrimPrefix(srv.URL, "http://"), "eval.odys.test.", "evil.example"} {
		if code, _ := get(t, srv, h, "/api/v1/meta", ""); code != 421 {
			t.Errorf("Host %s: %d, want 421", h, code)
		}
	}
	// C3: the served bytes are the snapshot, whatever the directory becomes
	must(t, os.WriteFile(filepath.Join(w.web, "assets", "app-1.js"), []byte("evil()"), 0o644))
	must(t, os.WriteFile(filepath.Join(w.web, "assets", "new.js"), []byte("new()"), 0o644))
	if code, b := get(t, srv, evalHost, "/assets/app-1.js", ""); code != 200 || b != "console.log('release')" {
		t.Errorf("after modification: %d %q", code, b)
	}
	if code, _ := get(t, srv, evalHost, "/assets/new.js", ""); code != 404 {
		t.Errorf("a file added after the snapshot is served: %d", code)
	}
}

// rewriteProvenance edits the fixture's PROVENANCE.json and re-seals the
// evaluator partition and descriptor (the bundle is then a different
// bundle: tests that use it also re-pin the release).
func (w *world) rewriteProvenance(edit func(p *evalplane.ExportProvenance)) {
	t := w.t
	p := filepath.Join(w.bundle, "evaluator", "PROVENANCE.json")
	raw, err := os.ReadFile(p)
	must(t, err)
	var prov evalplane.ExportProvenance
	must(t, json.Unmarshal(raw, &prov))
	edit(&prov)
	b, err := json.MarshalIndent(prov, "", " ")
	must(t, err)
	must(t, os.WriteFile(p, b, 0o644))
	w.reseal()
}

// reseal recomputes the fixture's seals and descriptor after an edit and
// re-pins the release and deployment to the new bundle (the binding's
// provenance digest is left to the caller).
func (w *world) reseal() {
	t := w.t
	fx := testkit.ResealFixture(t, w.bundle)
	w.fx.Descriptor, w.fx.DescriptorBytes, w.fx.BundleID = fx.Descriptor, fx.DescriptorBytes, fx.BundleID
	w.rel.Bundle.BundleID, w.rel.Bundle.BrainSeal, w.rel.Bundle.EvaluatorSeal = fx.BundleID, fx.Descriptor.Partitions.Brain, fx.Descriptor.Partitions.Evaluator
	w.dep.Expected.BundleID = fx.BundleID
	w.fx.Facts.ProvenanceSHA256 = fx.Facts.ProvenanceSHA256
	w.fx.Facts.ApprovalSHA256 = fx.Facts.ApprovalSHA256
}

// rebind re-derives the binding from the (possibly edited) facts and
// recommits the release to it, then re-installs the trust directory.
func (w *world) rebind(edit func(b *evalbind.Binding)) {
	w.bind = w.binding(w.rel.ReleaseID)
	if edit != nil {
		edit(&w.bind)
	}
	w.rel.EvaluatorBindingSHA256 = commitment(w.t, w.bind)
	w.install()
}

// TestEvalReleaseStartupRefusals: every way the authority, the binding, the
// approval, the provenance, the bundle, the web application or the topology
// can disagree refuses before serving.
func TestEvalReleaseStartupRefusals(t *testing.T) {
	type tc struct {
		mod  func(w *world, c *Config)
		code release.Code
		msg  string
	}
	bindField := func(edit func(b *evalbind.Binding)) func(w *world, _ *Config) {
		return func(w *world, _ *Config) { w.rebind(edit) }
	}
	cases := map[string]tc{
		"no --deployment":       {mod: func(_ *world, c *Config) { c.DeploymentDir = "" }, msg: "requires a verified deployment release: --deployment"},
		"relative --deployment": {mod: func(w *world, c *Config) { c.DeploymentDir = strings.TrimPrefix(w.trust, "/") }, msg: "absolute"},
		"absent --deployment":   {mod: func(w *world, c *Config) { c.DeploymentDir = w.trust + "-absent" }, code: trustconfig.CodeCustody},
		"no --web-dir":          {mod: func(_ *world, c *Config) { c.WebDir = "" }, msg: "requires --web-dir"},
		"non-loopback":          {mod: func(_ *world, c *Config) { c.AllowNonLoopback = true }, msg: "loopback only"},
		"trust-anchor flag in release mode": {mod: func(w *world, c *Config) {
			c.TrustAnchorPath, c.TrustAnchorSHA256 = filepath.Join(w.trust, trustconfig.FileApprovalAnchor), w.fx.AnchorSHA256
		}, msg: "pinned by the deployment"},
		"trust-anchor sha flag alone in release mode": {mod: func(w *world, c *Config) { c.TrustAnchorSHA256 = w.fx.AnchorSHA256 },
			msg: "pinned by the deployment"},
		"catalogue flags in release mode": {mod: func(w *world, c *Config) {
			c.Catalogue, c.CatalogueSums = filepath.Join(w.trust, "c.json"), filepath.Join(w.trust, "SUMS")
		},
			msg: "not bound to the release"},
		"catalogue repo path alone in release mode": {mod: func(_ *world, c *Config) { c.CatalogueRepoPath = "docs/x.json" }, msg: "not bound to the release"},
		"external origin differs":                   {mod: func(_ *world, c *Config) { c.ExternalOrigin = "https://other.odys.test" }, msg: "is not the deployment's evaluator origin"},
		"external origin is the Brain's":            {mod: func(_ *world, c *Config) { c.ExternalOrigin = brainOrigin }, msg: "is not the deployment's evaluator origin"},
		"pinned sequence differs":                   {mod: func(w *world, _ *Config) { w.dep.Expected.Sequence = 8; w.install() }, code: release.CodeSequencePin},
		"release and pin for another bundle": {mod: func(w *world, _ *Config) {
			w.rel.Bundle.BundleID = shaHex([]byte("another bundle"))
			w.dep.Expected.BundleID = w.rel.Bundle.BundleID
			w.install()
		}, code: release.CodeSeal},
		"BUNDLE.json bytes altered": {mod: func(w *world, _ *Config) {
			must(w.t, os.WriteFile(filepath.Join(w.bundle, "BUNDLE.json"), append(append([]byte{}, w.fx.DescriptorBytes...), '\n'), 0o644))
		}, code: release.CodeSeal},
		"evaluator seal differs": {mod: func(w *world, _ *Config) { w.rel.Bundle.EvaluatorSeal = shaHex([]byte("x")); w.install() }, code: release.CodeSeal},
		"web application differs": {mod: func(w *world, _ *Config) {
			must(w.t, os.WriteFile(filepath.Join(w.web, "assets", "app-1.js"), []byte("console.log('other')"), 0o644))
		}, code: release.CodeWebAssets},
		"shared credential host": {mod: func(w *world, _ *Config) {
			w.dep.Origins.Brain = "https://eval.odys.test:8443"
			w.rel.Origins = w.dep.Origins
			w.install()
		}, code: release.CodeOrigin},
		"release expired": {mod: func(w *world, _ *Config) { w.clock.advance(8 * 24 * time.Hour) }, code: release.CodeReleaseExpired},
		"signing key revoked": {mod: func(w *world, _ *Config) {
			w.keyset.Sequence, w.keyset.Keys[0].Status, w.keyset.Keys[0].RevokedAt = 5, release.StatusRevoked, ts(time.Now().Add(-time.Minute))
			w.install()
		}, code: release.CodeRevoked},
		"root identity": {mod: func(_ *world, _ *Config) {
			processIdentity = func() (trustconfig.ServerIdentity, error) {
				return trustconfig.ServerIdentity{UID: 0, GIDs: []uint32{0}}, nil
			}
		}, msg: "root"},
		// the deployment-pinned anchor
		"anchor file is not the pinned anchor": {mod: func(w *world, _ *Config) {
			w.put(filepath.Join(w.trust, trustconfig.FileApprovalAnchor), []byte(`{"schema":"odys.trust-anchor.v1","keys":[]}`), 0o640, evalGID)
		}, code: trustconfig.CodeConfig},
		"pinned anchor without the approval key": {mod: func(w *world, _ *Config) {
			other := []byte(`{"schema":"odys.trust-anchor.v1","keys":[]}`)
			w.dep.ApprovalAnchorSHA256 = shaHex(other)
			w.install()
			w.put(filepath.Join(w.trust, trustconfig.FileApprovalAnchor), other, 0o640, evalGID)
		}, msg: "anchor"},
		"binding file absent": {mod: func(w *world, _ *Config) {
			must(w.t, os.Remove(filepath.Join(w.trust, "releases", testRelease+".eval.json")))
		}, code: trustconfig.CodeCustody},
		"binding not the committed one": {mod: func(w *world, _ *Config) {
			w.put(filepath.Join(w.trust, "releases", testRelease+".eval.json"), canon(w.t, w.binding(testRelease)), 0o640, evalGID)
		}, code: release.CodeBinding},
		"binding for another release id": {mod: bindField(func(b *evalbind.Binding) { b.ReleaseID = "rel-test-0002" }), code: release.CodeBinding},
		// every fact the binding commits to, one at a time (E1–E8)
		"binding case id":         {mod: bindField(func(b *evalbind.Binding) { b.CaseID = b.CaseID + "x" }), code: release.CodeBinding},
		"binding episode missing": {mod: bindField(func(b *evalbind.Binding) { b.EpisodeIDs = b.EpisodeIDs[:1] }), code: release.CodeBinding},
		"binding episode extra": {mod: bindField(func(b *evalbind.Binding) {
			b.EpisodeIDs = append(b.EpisodeIDs, "ep-ffffffffffffffffffff")
		}), code: release.CodeBinding},
		"binding provenance sha":      {mod: bindField(func(b *evalbind.Binding) { b.ProvenanceSHA256 = shaHex([]byte("p")) }), code: release.CodeBinding},
		"binding approval sha":        {mod: bindField(func(b *evalbind.Binding) { b.ApprovalSHA256 = shaHex([]byte("a")) }), code: release.CodeBinding},
		"binding approval id":         {mod: bindField(func(b *evalbind.Binding) { b.ApprovalID = "other-approval" }), code: release.CodeBinding},
		"binding approval key id":     {mod: bindField(func(b *evalbind.Binding) { b.ApprovalKeyID = "0123456789abcdef" }), code: release.CodeBinding},
		"binding anchor sha":          {mod: bindField(func(b *evalbind.Binding) { b.ApprovalAnchorSHA256 = shaHex([]byte("anchor")) }), code: release.CodeBinding},
		"binding classification sha":  {mod: bindField(func(b *evalbind.Binding) { b.ClassificationSHA256 = shaHex([]byte("c")) }), code: release.CodeBinding},
		"binding arena revision":      {mod: bindField(func(b *evalbind.Binding) { b.Oracle.ArenaRevision = strings.Repeat("a", 40) }), code: release.CodeBinding},
		"binding arena tree":          {mod: bindField(func(b *evalbind.Binding) { b.Oracle.ArenaTree = strings.Repeat("b", 40) }), code: release.CodeBinding},
		"binding oracle record sha":   {mod: bindField(func(b *evalbind.Binding) { b.Oracle.OracleRecordSHA256 = shaHex([]byte("o")) }), code: release.CodeBinding},
		"binding episode-inspect sha": {mod: bindField(func(b *evalbind.Binding) { b.Oracle.EpisodeInspectSHA256 = shaHex([]byte("i")) }), code: release.CodeBinding},
		"binding episode-archive sha": {mod: bindField(func(b *evalbind.Binding) { b.Oracle.EpisodeArchiveSHA256 = shaHex([]byte("r")) }), code: release.CodeBinding},
		"binding parity result sha":   {mod: bindField(func(b *evalbind.Binding) { b.Oracle.ParityResultSHA256 = shaHex([]byte("q")) }), code: release.CodeBinding},
		// the approval and provenance themselves
		"approval purpose OPERATOR required under TEST": {mod: func(w *world, _ *Config) {
			w.rewriteProvenance(func(p *evalplane.ExportProvenance) { p.Approval.KeyPurpose = approval.PurposeOperator })
			w.rebind(nil)
		}, msg: "approval"},
		"provenance oracle NOT_RUN": {mod: func(w *world, _ *Config) {
			w.rewriteProvenance(func(p *evalplane.ExportProvenance) { p.Oracle.Status = "NOT_RUN" })
			w.rebind(nil)
		}, msg: "oracle"},
		"provenance results digest inconsistent": {mod: func(w *world, _ *Config) {
			w.rewriteProvenance(func(p *evalplane.ExportProvenance) { p.Oracle.ResultsSHA256 = shaHex([]byte("x")) })
			w.rebind(nil)
		}, msg: "results"},
		"provenance anchor sha differs from the pin": {mod: func(w *world, _ *Config) {
			w.rewriteProvenance(func(p *evalplane.ExportProvenance) {
				p.Approval.TrustAnchorSHA256 = shaHex([]byte("export-time anchor"))
			})
			w.rebind(nil)
		}, msg: "anchor"},
		"provenance approval id differs from the approval": {mod: func(w *world, _ *Config) {
			w.rewriteProvenance(func(p *evalplane.ExportProvenance) { p.Approval.ApprovalID = "renamed" })
			w.rebind(nil)
		}, msg: "approval"},
		// the binding follows the edited provenance, so only the approval's
		// own policy can catch the change
		"provenance classification differs from the approval": {mod: func(w *world, _ *Config) {
			w.rewriteProvenance(func(p *evalplane.ExportProvenance) { p.ClassificationSHA = shaHex([]byte("other classification")) })
			w.fx.Facts.ClassificationSHA256 = shaHex([]byte("other classification"))
			w.rebind(nil)
		}, msg: "classification"},
		"approval bytes tampered": {mod: func(w *world, _ *Config) {
			p := filepath.Join(w.bundle, "evaluator", "APPROVAL.json")
			raw, err := os.ReadFile(p)
			must(w.t, err)
			must(w.t, os.WriteFile(p, bytes.Replace(raw, []byte("TEST OPERATOR"), []byte("TEST OPERATOX"), 1), 0o644))
			w.reseal()
			w.rebind(nil)
		}, msg: "approval"},
		// a well-formed two-case manifest (one episode moved to a second
		// case, its evaluator record following): a release binds one case
		"two cases in the manifest": {mod: func(w *world, _ *Config) {
			p := filepath.Join(w.bundle, "evaluator", "EVAL-MANIFEST.json")
			raw, err := os.ReadFile(p)
			must(w.t, err)
			var m evalplane.Manifest
			must(w.t, json.Unmarshal(raw, &m))
			second := m.Cases[0]
			second.CaseID, second.HasRecord = "synthetic-case-02", false
			second.Episodes = []evalplane.CaseEpisode{m.Cases[0].Episodes[1]}
			m.Cases[0].Episodes = m.Cases[0].Episodes[:1]
			m.Cases = append(m.Cases, second)
			b, _ := json.Marshal(m)
			must(w.t, os.WriteFile(p, b, 0o644))
			ep := filepath.Join(w.bundle, "evaluator", "episodes", second.Episodes[0].EpisodeID+".json")
			eraw, err := os.ReadFile(ep)
			must(w.t, err)
			var e evalplane.Episode
			must(w.t, json.Unmarshal(eraw, &e))
			e.CaseID = second.CaseID
			eb, _ := json.Marshal(e)
			must(w.t, os.WriteFile(ep, eb, 0o644))
			w.reseal()
			w.rebind(nil)
		}, msg: "case"},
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
			if c.msg != "" && !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(c.msg)) {
				t.Errorf("%v, want %q", err, c.msg)
			}
			if errors.Is(err, releasegate.ErrNotValid) {
				t.Errorf("refused only by the startup grant, not by its own check: %v", err)
			}
		})
	}
	t.Run("matching external origin is accepted", func(t *testing.T) {
		w := testWorld(t)
		if _, err := w.prepare(func(c *Config) { c.ExternalOrigin = "https://EVAL.odys.test:443" }); err != nil {
			t.Fatal(err)
		}
	})
}

// TestEvalReleaseDeadline: after the earliest expiry every route, static,
// meta, auth, evaluator with a valid session, 404 and a foreign Host alike,
// gets the refusal.
func TestEvalReleaseDeadline(t *testing.T) {
	w := testWorld(t)
	w.keyset.Keys[0].NotAfter = ts(time.Now().UTC().Truncate(time.Second).Add(2 * 24 * time.Hour))
	w.install()
	p, err := w.prepare(nil)
	must(t, err)
	srv := w.serve(p)
	w.clock.advance(2*24*time.Hour - time.Second)
	if code, _ := get(t, srv, evalHost, "/api/v1/meta", ""); code != 200 {
		t.Fatalf("before the deadline: %d", code)
	}
	w.clock.advance(time.Second)
	for _, path := range []string{"/", "/assets/app-1.js", "/api/v1/meta", "/api/v1/evaluator/cases", "/api/v1/nope"} {
		if code, b := get(t, srv, evalHost, path, w.token); code != 503 || !strings.Contains(b, "release_not_valid") {
			t.Errorf("%s after the deadline: %d %.100q", path, code, b)
		}
	}
	if code, _ := get(t, srv, "evil.example", "/", ""); code != 503 {
		t.Errorf("foreign Host after the deadline: %d (the gate is outermost)", code)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/session", strings.NewReader(`{"token":"x"}`))
	req.Host = evalHost
	req.Header.Set("Content-Type", "application/json")
	resp, err := srv.Client().Do(req)
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Errorf("sign-in after the deadline: %d, want 503", resp.StatusCode)
	}
}

// TestEvalReleaseReload (C2): re-verification replaces the authority
// atomically; any failure refuses serving; a legitimate rotation to a new
// release over the same bundle, with its own binding, is accepted.
func TestEvalReleaseReload(t *testing.T) {
	rotate := func(w *world) {
		w.extra = map[string]release.Release{}
		w.bindFor = map[string][]byte{}
		w.rel.ReleaseID, w.rel.Sequence, w.rel.Supersedes = "rel-test-0002", 8, testRelease
		w.rel.Validity.ExpiresAt = ts(time.Now().UTC().Truncate(time.Second).Add(14 * 24 * time.Hour))
		w.dep.Expected = trustconfig.Expected{ReleaseID: w.rel.ReleaseID, BundleID: w.rel.Bundle.BundleID, Sequence: 8}
		w.rebind(nil)
	}
	cases := map[string]struct {
		change func(w *world)
		ok     bool
		code   release.Code
	}{
		"valid rotation with a new binding": {change: rotate, ok: true},
		"rotation whose binding names another case": {change: func(w *world) {
			w.rel.ReleaseID, w.rel.Sequence, w.rel.Supersedes = "rel-test-0002", 8, testRelease
			w.dep.Expected = trustconfig.Expected{ReleaseID: w.rel.ReleaseID, BundleID: w.rel.Bundle.BundleID, Sequence: 8}
			w.rebind(func(b *evalbind.Binding) { b.CaseID = "other-case" })
		}, code: release.CodeBinding},
		"anchor replaced": {change: func(w *world) {
			other := []byte(`{"schema":"odys.trust-anchor.v1","keys":[]}`)
			w.dep.ApprovalAnchorSHA256 = shaHex(other)
			w.install()
			w.put(filepath.Join(w.trust, trustconfig.FileApprovalAnchor), other, 0o640, evalGID)
		}},
		"binding file replaced by another binding": {change: func(w *world) {
			w.put(filepath.Join(w.trust, "releases", testRelease+".eval.json"), canon(w.t, w.binding(testRelease)), 0o640, evalGID)
		}, code: release.CodeBinding},
		"revoked key": {change: func(w *world) {
			w.keyset.Sequence, w.keyset.Keys[0].Status, w.keyset.Keys[0].RevokedAt = 5, release.StatusRevoked, ts(time.Now().Add(-time.Minute))
			w.install()
		}, code: release.CodeRevoked},
		"rollback to the older release": {change: func(w *world) {
			rotate(w)
		}, ok: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := testWorld(t)
			p, err := w.prepare(nil)
			must(t, err)
			srv := w.serve(p)
			c.change(w)
			err = p.Gate.Reload()
			code, _ := get(t, srv, evalHost, "/api/v1/meta", "")
			if c.ok {
				if err != nil || code != 200 {
					t.Fatalf("reload %v, status %d, want serving", err, code)
				}
				if name == "rollback to the older release" {
					// now roll the pin back to the first release
					w.rel.ReleaseID, w.rel.Sequence, w.rel.Supersedes = testRelease, 7, ""
					w.dep.Expected = trustconfig.Expected{ReleaseID: testRelease, BundleID: w.rel.Bundle.BundleID, Sequence: 7}
					w.rebind(nil)
					if err := p.Gate.Reload(); err == nil || p.Gate.Valid() {
						t.Fatal("rollback to the older release was accepted")
					}
				}
				return
			}
			if err == nil || code != 503 || p.Gate.Valid() {
				t.Fatalf("reload %v, status %d, want refusal", err, code)
			}
			if c.code != "" {
				wantCode(t, name, err, c.code)
			}
		})
	}
}

// TestEvalSIGHUPReverifies: Prepare wires SIGHUP; a real signal re-verifies
// at once.
func TestEvalSIGHUPReverifies(t *testing.T) {
	w := testWorld(t)
	p, err := w.prepare(nil)
	must(t, err)
	time.Sleep(50 * time.Millisecond)
	w.keyset.Sequence, w.keyset.Keys[0].Status, w.keyset.Keys[0].RevokedAt = 5, release.StatusRevoked, ts(time.Now())
	w.install()
	must(t, syscall.Kill(os.Getpid(), syscall.SIGHUP))
	deadline := time.Now().Add(5 * time.Second)
	for p.Gate.Valid() {
		if time.Now().After(deadline) {
			t.Fatal("SIGHUP did not re-verify the authority")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestEvalIntegrityTerminal (C4): a sealed Brain chunk changed on disk is
// detected when read and stops the whole evaluator server for good.
func TestEvalIntegrityTerminal(t *testing.T) {
	w := testWorld(t)
	p, err := w.prepare(func(c *Config) { c.ChunkCacheBytes = 1 })
	must(t, err)
	srv := w.serve(p)
	ep := w.fx.Facts.EpisodeIDs[0]
	logs := "/api/v1/brain/episodes/" + ep + "/logs?limit=5"
	if code, _ := get(t, srv, evalHost, logs, w.token); code != 200 {
		t.Fatalf("before: %d", code)
	}
	chunk := filepath.Join(w.bundle, "brain", "episodes", ep, "logs-00000.json")
	b, err := os.ReadFile(chunk)
	must(t, err)
	i := bytes.LastIndexByte(b, '}')
	b[i-1] ^= 0x01
	must(t, os.WriteFile(chunk, b, 0o644))
	if code, _ := get(t, srv, evalHost, logs, w.token); code == 200 {
		t.Fatal("a changed chunk was served")
	}
	for _, path := range []string{"/", "/api/v1/meta", "/api/v1/evaluator/cases"} {
		if code, _ := get(t, srv, evalHost, path, w.token); code != 503 {
			t.Errorf("%s after an integrity failure: %d, want 503", path, code)
		}
	}
	if err := p.Gate.Reload(); err == nil || p.Gate.Valid() {
		t.Fatal("a reload revalidated after an integrity failure")
	}
	_ = bundle.ErrInvalid
}

// TestEvalTestAuthorityIsNeverProductionReplay: the same TEST deployment
// that verifies under the TEST policy is refused under Production, the only
// policy the server binary has.
func TestEvalTestAuthorityIsNeverProductionReplay(t *testing.T) {
	w := testWorld(t)
	if _, err := w.prepare(nil); err != nil {
		t.Fatal(err)
	}
	policy = release.Production
	_, err := w.prepare(nil)
	wantCode(t, "TEST deployment under Production", err, release.CodeTestAuthority)
}
