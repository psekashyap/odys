//go:build linux && (amd64 || arm64)

package brainserve

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasegate"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// A world is one disposable release fixture: a SEALED_EXPORT-shaped TEST
// FIXTURE bundle (a synthetic bundle relabelled; never evidence), a web
// tree, and a root-owned trust directory below /var/lib holding a TEST
// deployment, keyset and release signed with disposable keys derived in
// memory from fixed labels. Nothing here is production authority.
type world struct {
	t       *testing.T
	bundle  string
	raw     []byte
	desc    bundle.Descriptor
	web     string
	trust   string
	ka, rk  ed25519.PrivateKey
	keyset  release.Keyset
	rel     release.Release
	dep     trustconfig.Deployment
	clock   *fakeClock
	cancel  context.CancelFunc
	extra   map[string]release.Release // further releases installed
	evalGID uint32
}

const (
	testDeployID = "odys-test-deploy-r3"
	testRelease  = "rel-test-0001"
	brainOrigin  = "https://brain.odys.test"
	evalOrigin   = "https://eval.odys.test"
)

var nobody = trustconfig.ServerIdentity{UID: 65534, GIDs: []uint32{65534}}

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

// newWorld builds the fixture for environment env (release.EnvTest) and
// installs the seams: the test's identity (tests run as root, which
// trustconfig refuses), no OS-isolation self-test (it needs the real
// disposable accounts; scripts/isolation-test.sh covers it), and a fake
// clock at the fixture's time.
func newWorld(t *testing.T, env string) *world {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root to create a root-owned trust directory (the gate runs this as root)")
	}
	base := time.Now().UTC().Truncate(time.Second)
	w := &world{t: t, ka: testKey("r3-keyset-authority"), rk: testKey("r3-release-key-1"), clock: newFakeClock(base), extra: map[string]release.Release{}}
	w.bundle = filepath.Join(t.TempDir(), "bundle")
	must(t, os.CopyFS(w.bundle, os.DirFS(template(t))))
	w.relabel()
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

	operator := "odys-test-release-authority"
	if env == release.EnvProduction {
		operator = "release-authority"
	}
	w.keyset = release.Keyset{Schema: release.KeysetSchema, DeploymentID: testDeployID, Environment: env, Sequence: 4,
		IssuedAt: ts(base.Add(-time.Hour)), ExpiresAt: ts(base.Add(30 * 24 * time.Hour)),
		Keys: []release.Key{{KeyID: release.KeyIDOf(pubOf(w.rk)), Purpose: release.PurposeRelease, Operator: operator,
			PublicKey: b64(pubOf(w.rk)), NotBefore: ts(base.Add(-24 * time.Hour)), NotAfter: ts(base.Add(90 * 24 * time.Hour)), Status: release.StatusActive}}}
	origins := release.Origins{Brain: brainOrigin, Evaluator: evalOrigin}
	w.rel = release.Release{Schema: release.ReleaseSchema, ReleaseID: testRelease, DeploymentID: testDeployID, Sequence: 7,
		Bundle: release.BundleBinding{BundleID: shaHex(w.raw), BundleKind: release.KindSealedExport,
			BrainSeal: w.desc.Partitions.Brain, EvaluatorSeal: w.desc.Partitions.Evaluator},
		Origins: origins, WebAssetsSHA256: webDigest, EvaluatorBindingSHA256: shaHex([]byte("evaluator binding commitment (not read by the Brain)")),
		Validity: release.Validity{IssuedAt: ts(base.Add(-time.Hour)), NotBefore: ts(base.Add(-time.Hour)), ExpiresAt: ts(base.Add(7 * 24 * time.Hour))},
		KeyID:    release.KeyIDOf(pubOf(w.rk))}
	w.dep = trustconfig.Deployment{Schema: trustconfig.DeploymentSchema, DeploymentID: testDeployID, Environment: env, Origins: origins,
		Keyset:               trustconfig.KeysetPin{MinSequence: 3, AuthorityFingerprints: []string{release.Fingerprint(pubOf(w.ka))}},
		ApprovalAnchorSHA256: shaHex(anchor),
		Expected:             trustconfig.Expected{ReleaseID: testRelease, BundleID: w.rel.Bundle.BundleID, Sequence: 7},
		MinReleaseSequence:   5, ClockFloor: ts(base.Add(-30 * 24 * time.Hour))}
	td, err := os.MkdirTemp("/var/lib", "odys-brainserve-test-")
	must(t, err)
	t.Cleanup(func() {
		if strings.HasPrefix(td, "/var/lib/odys-brainserve-test-") {
			_ = os.RemoveAll(td)
		}
	})
	must(t, os.Chmod(td, 0o755))
	w.trust = td
	w.install()

	saved := struct {
		id      func() (trustconfig.ServerIdentity, error)
		iso     func(string, []string, string) error
		clock   releasegate.Clock
		refresh time.Duration
	}{processIdentity, checkIsolation, gateClock, refreshInterval}
	processIdentity = func() (trustconfig.ServerIdentity, error) { return nobody, nil }
	checkIsolation = func(string, []string, string) error { return nil }
	gateClock = w.clock.read
	refreshInterval = 365 * 24 * time.Hour // deadline tests move the clock by days; staleness has its own test
	t.Cleanup(func() {
		processIdentity, checkIsolation, gateClock, refreshInterval = saved.id, saved.iso, saved.clock, saved.refresh
	})

	return w
}

// template is one synthetic bundle generated per test binary; each world
// works on its own copy.
var (
	templateOnce sync.Once
	templateDir  string
	templateErr  error
)

func template(t *testing.T) string {
	t.Helper()
	templateOnce.Do(func() {
		var tmp string
		if tmp, templateErr = os.MkdirTemp("", "odys-brainserve-template-"); templateErr == nil {
			templateDir = filepath.Join(tmp, "bundle")
			_, templateErr = synth.WriteBundle(templateDir, synth.Default)
		}
	})
	if templateErr != nil {
		t.Fatal(templateErr)
	}

	return templateDir
}

func TestMain(m *testing.M) {
	code := m.Run()
	if templateDir != "" && strings.Contains(templateDir, "odys-brainserve-template-") {
		_ = os.RemoveAll(filepath.Dir(templateDir))
	}
	os.Exit(code)
}

// relabel turns the synthetic copy into a SEALED_EXPORT-shaped TEST
// FIXTURE: the Brain manifest and descriptor say not synthetic, and the
// brain partition is re-sealed. It is never evidence and never presented
// as such ("TEST FIXTURE, NOT EVIDENCE" in created_by).
func (w *world) relabel() {
	t := w.t
	sums := filepath.Join(w.bundle, "brain", "SHA256SUMS")
	sb, err := os.ReadFile(sums)
	must(t, err)
	edit := func(rel, from, to string) {
		p := filepath.Join(w.bundle, "brain", filepath.FromSlash(rel))
		old, err := os.ReadFile(p)
		must(t, err)
		nb := bytes.Replace(old, []byte(from), []byte(to), 1)
		if bytes.Equal(nb, old) {
			t.Fatalf("%s: nothing to relabel", rel)
		}
		must(t, os.WriteFile(p, nb, 0o644))
		line := []byte(shaHex(old) + "  " + rel + "\n")
		if !bytes.Contains(sb, line) {
			t.Fatalf("%s is not sealed", rel)
		}
		sb = bytes.Replace(sb, line, []byte(shaHex(nb)+"  "+rel+"\n"), 1)
	}
	edit("BRAIN-MANIFEST.json", `"synthetic": true`, `"synthetic": false`)
	ents, err := os.ReadDir(filepath.Join(w.bundle, "brain", "episodes"))
	must(t, err)
	for _, e := range ents {
		edit("episodes/"+e.Name()+"/EPISODE.json", `"kind":"SYNTHETIC_FIXTURE"`, `"kind":"SEALED_ARCHIVE"`)
	}
	must(t, os.WriteFile(sums, sb, 0o644))
	p := filepath.Join(w.bundle, "BUNDLE.json")
	raw, err := os.ReadFile(p)
	must(t, err)
	must(t, json.Unmarshal(raw, &w.desc))
	w.desc.BundleKind, w.desc.Synthetic, w.desc.CreatedBy = bundle.KindSealedExport, false, "TEST FIXTURE, NOT EVIDENCE: "+w.desc.CreatedBy
	w.desc.Partitions.Brain = shaHex(sb)
	w.raw, err = json.Marshal(w.desc)
	must(t, err)
	must(t, os.WriteFile(p, w.raw, 0o644))
}

var anchor = []byte(`{"schema":"odys.trust-anchor.v1","keys":[]}`)

func (w *world) keysetRaw() []byte {
	return canon(w.t, release.SignedKeyset{Keyset: w.keyset, AuthorityPub: b64(pubOf(w.ka)), Signature: sign(w.t, w.ka, release.KeysetSchema, w.keyset)})
}

func (w *world) releaseRaw(r release.Release) []byte {
	return canon(w.t, release.SignedRelease{Release: r, Signature: sign(w.t, w.rk, release.ReleaseSchema, r)})
}

// install writes the whole trust directory with production modes.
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
	w.put(filepath.Join(w.trust, trustconfig.FileApprovalAnchor), anchor, 0o640, 990)
	w.put(filepath.Join(rd, w.rel.ReleaseID+".json"), w.releaseRaw(w.rel), 0o644, 0)
	for id, r := range w.extra {
		w.put(filepath.Join(rd, id+".json"), w.releaseRaw(r), 0o644, 0)
	}
}

func (w *world) put(p string, b []byte, mode os.FileMode, gid int) {
	_ = os.Remove(p)
	must(w.t, os.WriteFile(p, b, mode))
	must(w.t, os.Chown(p, 0, gid))
	must(w.t, os.Chmod(p, mode))
}

func (w *world) config() Config {
	return Config{BundleDir: w.bundle, WebDir: w.web, DeploymentDir: w.trust}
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
		w.t.Cleanup(func() { p.Store.Close() })
	}

	return p, err
}

// serve starts the prepared handler on a test listener answering the
// deployment's Brain origin.
func (w *world) serve(p *Prepared) *httptest.Server {
	w.t.Helper()
	hosts, err := httpx.NewHostPolicy(p.Origin)
	must(w.t, err)
	srv := httptest.NewServer(p.Handler(httpx.DefaultLimits, hosts))
	w.t.Cleanup(srv.Close)

	return srv
}

// get requests path with the given Host and returns status and body.
func get(t *testing.T, srv *httptest.Server, host, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	must(t, err)
	req.Host = host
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

// setWall moves the wall clock only (an administrator or NTP step).
func (c *fakeClock) setWall(t time.Time) {
	c.mu.Lock()
	c.wall = t
	c.mu.Unlock()
}
