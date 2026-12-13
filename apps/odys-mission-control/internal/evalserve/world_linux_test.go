//go:build linux && (amd64 || arm64)

package evalserve

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasegate"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// A world is one disposable release fixture for the evaluator server: a
// SEALED_EXPORT-shaped TEST FIXTURE bundle (testkit.SealedFixture: a
// relabelled synthetic export approved under a disposable TEST key; never
// evidence), a web tree, a session key, and a root-owned trust directory
// below /var/lib holding a TEST deployment, keyset, release, the
// fixture's approval anchor and the evaluator binding, all signed with
// disposable keys derived in memory from fixed labels. Nothing here is
// production authority.
type world struct {
	t       *testing.T
	fx      testkit.Sealed
	bundle  string
	web     string
	trust   string
	keyFile string
	keys    *authz.Keyring
	token   string
	ka, rk  ed25519.PrivateKey
	keyset  release.Keyset
	rel     release.Release
	bind    evalbind.Binding
	dep     trustconfig.Deployment
	clock   *fakeClock
	cancel  context.CancelFunc
	extra   map[string]release.Release // further releases installed
	bindFor map[string][]byte          // bindings installed for further releases
}

const (
	testDeployID = "odys-test-deploy-r4"
	testRelease  = "rel-test-0001"
	brainOrigin  = "https://brain.odys.test"
	evalOrigin   = "https://eval.odys.test"
	evalGID      = 990
)

var nobody = trustconfig.ServerIdentity{UID: 65534, GIDs: []uint32{65534, evalGID}}

func testKey(label string) ed25519.PrivateKey {
	s := sha256.Sum256([]byte("odys-test-seed:" + label))

	return ed25519.NewKeyFromSeed(s[:])
}

func pubOf(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }
func b64(b []byte) string                          { return base64.StdEncoding.EncodeToString(b) }
func ts(t time.Time) string                        { return t.UTC().Format("2006-01-02T15:04:05Z") }
func shaHex(b []byte) string                       { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func canon(t *testing.T, v any) []byte {
	t.Helper()
	b, err := release.Canonical(v)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func sign(t *testing.T, k ed25519.PrivateKey, domain string, v any) string {
	t.Helper()

	return b64(ed25519.Sign(k, append([]byte(domain+"\x00"), canon(t, v)...)))
}

// webFiles is the fixture web application.
var webFiles = map[string]string{
	"index.html":        "<!doctype html><title>odys</title><script src=/assets/app-1.js></script>",
	"odys.svg":          "<svg xmlns='http://www.w3.org/2000/svg'/>",
	"assets/app-1.js":   "console.log('release')",
	"assets/app-1.css":  "body{color:#000}",
	"assets/font.woff2": "wOF2-not-a-font",
}

// template is one sealed fixture built per test binary; each world works
// on its own copy.
var (
	templateOnce sync.Once
	templateDir  string
	templateFx   testkit.Sealed
)

func template(t *testing.T) testkit.Sealed {
	t.Helper()
	templateOnce.Do(func() {
		tmp, err := os.MkdirTemp("", "odys-evalserve-template-")
		if err != nil {
			t.Fatal(err)
		}
		templateDir = filepath.Join(tmp, "bundle")
		templateFx = testkit.SealedFixture(t, templateDir)
	})
	if templateDir == "" {
		t.Fatal("no fixture template")
	}

	return templateFx
}

func TestMain(m *testing.M) {
	code := m.Run()
	if templateDir != "" && strings.Contains(templateDir, "odys-evalserve-template-") {
		_ = os.RemoveAll(filepath.Dir(templateDir))
	}
	os.Exit(code)
}

// newWorld builds the fixture for environment env (release.EnvTest) and
// installs the seams: the test's identity (tests run as root, which
// trustconfig refuses), no custody self-test (it needs the real disposable
// accounts; scripts/isolation-test.sh covers it), and a fake clock.
func newWorld(t *testing.T, env string) *world {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root to create a root-owned trust directory (the gate runs this as root)")
	}
	base := time.Now().UTC().Truncate(time.Second)
	w := &world{t: t, ka: testKey("r4-keyset-authority"), rk: testKey("r4-release-key-1"), clock: newFakeClock(base),
		extra: map[string]release.Release{}, bindFor: map[string][]byte{}}
	w.fx = template(t)
	w.bundle = filepath.Join(t.TempDir(), "bundle")
	must(t, os.CopyFS(w.bundle, os.DirFS(w.fx.Dir)))
	w.fx.Dir = w.bundle
	w.web = t.TempDir()
	for rel, body := range webFiles {
		f := filepath.Join(w.web, rel)
		must(t, os.MkdirAll(filepath.Dir(f), 0o755))
		must(t, os.WriteFile(f, []byte(body), 0o644))
	}
	files := map[string][]byte{}
	for k, v := range webFiles {
		files[k] = []byte(v)
	}
	_, webDigest, err := release.WebAssetsFromFiles(files)
	must(t, err)
	w.keyFile = filepath.Join(t.TempDir(), "eval.key")
	must(t, authz.NewKeyFile(w.keyFile))
	w.keys, err = authz.LoadKey(w.keyFile)
	must(t, err)
	w.keys.SetNotBefore(base.Add(-time.Hour))
	w.token, err = w.keys.Mint(authz.RoleEvaluator, "test", time.Hour, base)
	must(t, err)

	operator := "odys-test-release-authority"
	if env == release.EnvProduction {
		operator = "release-authority"
	}
	w.keyset = release.Keyset{Schema: release.KeysetSchema, DeploymentID: testDeployID, Environment: env, Sequence: 4,
		IssuedAt: ts(base.Add(-time.Hour)), ExpiresAt: ts(base.Add(30 * 24 * time.Hour)),
		Keys: []release.Key{{KeyID: release.KeyIDOf(pubOf(w.rk)), Purpose: release.PurposeRelease, Operator: operator,
			PublicKey: b64(pubOf(w.rk)), NotBefore: ts(base.Add(-24 * time.Hour)), NotAfter: ts(base.Add(90 * 24 * time.Hour)), Status: release.StatusActive}}}
	origins := release.Origins{Brain: brainOrigin, Evaluator: evalOrigin}
	w.bind = w.binding(testRelease)
	w.rel = release.Release{Schema: release.ReleaseSchema, ReleaseID: testRelease, DeploymentID: testDeployID, Sequence: 7,
		Bundle: release.BundleBinding{BundleID: w.fx.BundleID, BundleKind: release.KindSealedExport,
			BrainSeal: w.fx.Descriptor.Partitions.Brain, EvaluatorSeal: w.fx.Descriptor.Partitions.Evaluator},
		Origins: origins, WebAssetsSHA256: webDigest, EvaluatorBindingSHA256: commitment(t, w.bind),
		Validity: release.Validity{IssuedAt: ts(base.Add(-time.Hour)), NotBefore: ts(base.Add(-time.Hour)), ExpiresAt: ts(base.Add(7 * 24 * time.Hour))},
		KeyID:    release.KeyIDOf(pubOf(w.rk))}
	w.dep = trustconfig.Deployment{Schema: trustconfig.DeploymentSchema, DeploymentID: testDeployID, Environment: env, Origins: origins,
		Keyset:               trustconfig.KeysetPin{MinSequence: 3, AuthorityFingerprints: []string{release.Fingerprint(pubOf(w.ka))}},
		ApprovalAnchorSHA256: w.fx.AnchorSHA256,
		Expected:             trustconfig.Expected{ReleaseID: testRelease, BundleID: w.fx.BundleID, Sequence: 7},
		MinReleaseSequence:   5, ClockFloor: ts(base.Add(-30 * 24 * time.Hour))}
	td, err := os.MkdirTemp("/var/lib", "odys-evalserve-test-")
	must(t, err)
	t.Cleanup(func() {
		if strings.HasPrefix(td, "/var/lib/odys-evalserve-test-") {
			_ = os.RemoveAll(td)
		}
	})
	must(t, os.Chmod(td, 0o755))
	w.trust = td
	w.install()

	saved := struct {
		id      func() (trustconfig.ServerIdentity, error)
		cust    func(string, string, string) error
		clock   releasegate.Clock
		refresh time.Duration
	}{processIdentity, checkCustody, gateClock, refreshInterval}
	processIdentity = func() (trustconfig.ServerIdentity, error) { return nobody, nil }
	checkCustody = func(string, string, string) error { return nil }
	gateClock = w.clock.read
	refreshInterval = 365 * 24 * time.Hour // deadline tests move the clock by days; staleness has its own test
	t.Cleanup(func() {
		processIdentity, checkCustody, gateClock, refreshInterval = saved.id, saved.cust, saved.clock, saved.refresh
	})

	return w
}

// binding is the evaluator binding of the fixture for release id.
func (w *world) binding(releaseID string) evalbind.Binding {
	var nonce [32]byte
	_, _ = rand.Read(nonce[:])
	f := w.fx.Facts

	return evalbind.Binding{Schema: evalbind.Schema, ReleaseID: releaseID, DeploymentID: testDeployID, Nonce: hex.EncodeToString(nonce[:]),
		CaseID: f.CaseID, EpisodeIDs: append([]string(nil), f.EpisodeIDs...), ProvenanceSHA256: f.ProvenanceSHA256,
		ApprovalSHA256: f.ApprovalSHA256, ApprovalID: f.ApprovalID, ApprovalKeyID: f.ApprovalKeyID,
		ApprovalAnchorSHA256: f.ApprovalAnchorSHA256, ClassificationSHA256: f.ClassificationSHA256, Oracle: f.Oracle}
}

func commitment(t *testing.T, b evalbind.Binding) string {
	t.Helper()
	c, err := evalbind.Commitment(b)
	must(t, err)

	return c
}

func (w *world) keysetRaw() []byte {
	return canon(w.t, release.SignedKeyset{Keyset: w.keyset, AuthorityPub: b64(pubOf(w.ka)), Signature: sign(w.t, w.ka, release.KeysetSchema, w.keyset)})
}

func (w *world) releaseRaw(r release.Release) []byte {
	return canon(w.t, release.SignedRelease{Release: r, Signature: sign(w.t, w.rk, release.ReleaseSchema, r)})
}

// install writes the whole trust directory with production modes: shared
// files root:root 0644, the evaluator-only anchor and bindings root:eval
// 0640.
func (w *world) install() {
	t := w.t
	ks := w.keysetRaw()
	w.dep.Keyset.SHA256 = shaHex(ks)
	rd := filepath.Join(w.trust, trustconfig.DirReleases)
	if err := os.Mkdir(rd, 0o755); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	must(t, os.Chmod(rd, 0o755))
	ents, err := os.ReadDir(rd)
	must(t, err)
	for _, e := range ents {
		must(t, os.Remove(filepath.Join(rd, e.Name())))
	}
	w.put(filepath.Join(w.trust, trustconfig.FileDeployment), canon(t, w.dep), 0o644, 0)
	w.put(filepath.Join(w.trust, trustconfig.FileKeyset), ks, 0o644, 0)
	w.put(filepath.Join(w.trust, trustconfig.FileApprovalAnchor), w.fx.AnchorBytes, 0o640, evalGID)
	w.put(filepath.Join(rd, w.rel.ReleaseID+".json"), w.releaseRaw(w.rel), 0o644, 0)
	w.put(filepath.Join(rd, w.rel.ReleaseID+".eval.json"), canon(t, w.bind), 0o640, evalGID)
	for id, r := range w.extra {
		w.put(filepath.Join(rd, id+".json"), w.releaseRaw(r), 0o644, 0)
		if b, ok := w.bindFor[id]; ok {
			w.put(filepath.Join(rd, id+".eval.json"), b, 0o640, evalGID)
		}
	}
}

func (w *world) put(p string, b []byte, mode os.FileMode, gid int) {
	_ = os.Remove(p)
	must(w.t, os.WriteFile(p, b, mode))
	must(w.t, os.Chown(p, 0, gid))
	must(w.t, os.Chmod(p, mode))
}

func (w *world) config() Config {
	return Config{BundleDir: w.bundle, WebDir: w.web, DeploymentDir: w.trust, KeyFile: w.keyFile, Keys: w.keys,
		Now: func() time.Time { t, _ := w.clock.read(); return t }}
}

// prepare runs Prepare with the world's config changed by mod.
func (w *world) prepare(mod func(*Config)) (*Prepared, error) {
	c := w.config()
	if mod != nil {
		mod(&c)
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	w.t.Cleanup(cancel)
	p, err := Prepare(ctx, c)
	if err == nil {
		w.t.Cleanup(func() { p.Close() })
	}

	return p, err
}

// serve starts the prepared handler on a test listener answering the
// deployment's evaluator origin.
func (w *world) serve(p *Prepared) *httptest.Server {
	w.t.Helper()
	hosts, err := httpx.NewHostPolicy(p.Origin)
	must(w.t, err)
	now := func() time.Time { t, _ := w.clock.read(); return t }
	srv := httptest.NewServer(p.Handler(w.keys, httpx.DefaultLimits, httpx.OriginPolicy{}, hosts, now))
	w.t.Cleanup(srv.Close)

	return srv
}

// get requests path with the given Host, signed in when cookie is set,
// and returns status and body.
func get(t *testing.T, srv *httptest.Server, host, path, cookie string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	must(t, err)
	req.Host = host
	if cookie != "" {
		// release mode issues the Secure __Host- cookie only (Prepared.Handler)
		req.AddCookie(&http.Cookie{Name: authz.SecureCookieName, Value: cookie})
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)

	return resp.StatusCode, string(b)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// wantRefused asserts err is a refusal mentioning want.
func wantRefused(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: accepted, want a refusal containing %q", name, want)
		return
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("%s: %v, want a refusal containing %q", name, err, want)
	}
}

// fakeClock is a wall clock and a monotonic clock a test moves
// independently (a wall clock can be set back; the monotonic one cannot).
type fakeClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{wall: t} }

func (c *fakeClock) read() (time.Time, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.wall, c.mono
}

// advance moves both clocks forward.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.wall, c.mono = c.wall.Add(d), c.mono+d
	c.mu.Unlock()
}
