//go:build linux && (amd64 || arm64) && odys_testpolicy

package evalserve

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// The real-uid TEST-authority exercise (review R-6), driven by
// scripts/isolation-test.sh:
//
//   - TestRealUIDGenerate runs as root with ODYS_REALUID_OUT set and writes,
//     under that root-owned directory, a sealed-shaped TEST FIXTURE bundle, a
//     web build, a session key and TEST trust directories for each scenario
//     (serve, a validly signed release installed under the pinned name, a
//     rollback pin, a revoked key) plus a bundle copy with one tampered brain
//     chunk. The TEST keys live in memory only.
//   - TestRealUID runs as the disposable evaluator account with the real
//     identity, custody and clock seams (only the policy is the TEST policy,
//     which exists in this tagged build alone) and asserts what
//     ODYS_REALUID_EXPECT names.
//
// The production binaries, run by the same script against trust-serve,
// refuse the TEST authority outright; that refusal is the script's.

func realUIDEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Skipf("SKIPPED: %s is not set (driven by scripts/isolation-test.sh)", name)
	}

	return v
}

func TestRealUIDGenerate(t *testing.T) {
	out := realUIDEnv(t, "ODYS_REALUID_OUT")
	if os.Geteuid() != 0 {
		t.Fatal("the generator must run as root")
	}
	evalGroup, err := user.LookupGroup("odys-eval")
	must(t, err)
	gid, err := strconv.Atoi(evalGroup.Gid)
	must(t, err)
	w := newWorld(t, release.EnvTest)
	// the fixture, the web build and the session key, as root; the script
	// applies the bundle's owners (isolate-bundle.sh) and the key's
	must(t, os.CopyFS(filepath.Join(out, "bundle"), os.DirFS(w.bundle)))
	must(t, os.CopyFS(filepath.Join(out, "web"), os.DirFS(w.web)))
	kb, err := os.ReadFile(w.keyFile)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(out, "key"), kb, 0o600))
	// install writes a trust directory with the production layout, the
	// evaluator-only files in the real evaluator group
	install := func(dir string) {
		must(t, os.Mkdir(dir, 0o755))
		must(t, os.Chmod(dir, 0o755))
		w.trust = dir
		w.install()
		for _, rel := range []string{trustconfig.FileApprovalAnchor, filepath.Join(trustconfig.DirReleases, w.rel.ReleaseID+".eval.json")} {
			must(t, os.Chown(filepath.Join(dir, rel), 0, gid))
		}
	}
	install(filepath.Join(out, "trust-serve"))
	// a validly signed release B (its own binding, sequence 8) installed under A's pinned name
	install(filepath.Join(out, "trust-unpinned"))
	bindB := w.binding("rel-test-0002")
	relB := w.rel
	relB.ReleaseID, relB.Sequence, relB.Supersedes, relB.EvaluatorBindingSHA256 = "rel-test-0002", 8, testRelease, commitment(t, bindB)
	w.put(filepath.Join(out, "trust-unpinned", trustconfig.DirReleases, testRelease+".json"), w.releaseRaw(relB), 0o644, 0)
	// a pin whose minimum sequence is above the release's
	w.dep.MinReleaseSequence = 8
	install(filepath.Join(out, "trust-rollback"))
	w.dep.MinReleaseSequence = 5
	// the key revoked in a newer keyset the pin requires
	saved := w.keyset
	w.keyset.Sequence, w.keyset.Keys[0].Status, w.keyset.Keys[0].RevokedAt = 5, release.StatusRevoked, ts(time.Now().Add(-time.Minute))
	w.dep.Keyset.MinSequence = 5
	install(filepath.Join(out, "trust-revoked"))
	w.keyset, w.dep.Keyset.MinSequence = saved, 3
	// a bundle copy with one brain chunk byte flipped (seals untouched)
	tampered := filepath.Join(out, "bundle-tampered")
	must(t, os.CopyFS(tampered, os.DirFS(w.bundle)))
	var chunk string
	must(t, filepath.WalkDir(filepath.Join(tampered, "brain", "episodes"), func(p string, d os.DirEntry, err error) error {
		if err == nil && chunk == "" && !d.IsDir() && strings.HasPrefix(d.Name(), "logs-") {
			chunk = p
		}
		return err
	}))
	if chunk == "" {
		t.Fatal("no brain chunk to tamper with")
	}
	b, err := os.ReadFile(chunk)
	must(t, err)
	b[len(b)/2] ^= 1
	must(t, os.WriteFile(chunk, b, 0o644))
	t.Logf("real-uid fixtures written under %s (TEST FIXTURE, NOT EVIDENCE)", out)
}

// TestRealUID: Prepare as the real evaluator account, on a root-owned trust
// directory, under the TEST policy only. ODYS_REALUID_EXPECT names the
// expected outcome.
func TestRealUID(t *testing.T) {
	trust := realUIDEnv(t, "ODYS_REALUID_TRUST")
	bundleDir, web, keyFile, expect := realUIDEnv(t, "ODYS_REALUID_BUNDLE"), realUIDEnv(t, "ODYS_REALUID_WEB"), realUIDEnv(t, "ODYS_REALUID_KEY"), realUIDEnv(t, "ODYS_REALUID_EXPECT")
	if os.Geteuid() == 0 {
		t.Fatal("TestRealUID must run as the disposable evaluator account, not root")
	}
	savedPolicy := policy
	policy = release.TestOnlyPolicy // the only seam replaced: identity, custody and clock are real
	t.Cleanup(func() { policy = savedPolicy })
	open := func() (*authz.Keyring, error) {
		k, err := authz.LoadKey(keyFile)
		if err != nil {
			return nil, err
		}
		return k, k.SetNotBefore(time.Now().Add(-time.Hour))
	}
	p, err := Prepare(t.Context(), Config{BundleDir: bundleDir, WebDir: web, DeploymentDir: trust, KeyFile: keyFile, OpenKeys: open, Now: time.Now})
	switch expect {
	case "serve":
		if err != nil {
			t.Fatalf("real uid %d: %v", os.Geteuid(), err)
		}
		defer p.Close()
		if !p.Release || p.Origin != evalOrigin {
			t.Fatalf("prepared as %+v", p)
		}
		hosts, err := httpx.NewHostPolicy(p.Origin)
		must(t, err)
		srv := httptest.NewServer(p.Handler(p.Keys, httpx.DefaultLimits, httpx.OriginPolicy{}, hosts, time.Now))
		defer srv.Close()
		tok, err := p.Keys.Mint(authz.RoleEvaluator, "real-uid", time.Hour, time.Now())
		must(t, err)
		for _, tc := range []struct {
			path, cookie string
			want         int
		}{{"/api/v1/meta", "", 200}, {"/api/v1/evaluator/cases", "", 401}, {"/api/v1/evaluator/cases", tok, 200}, {"/", "", 200}} {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+tc.path, nil)
			req.Host = "eval.odys.test"
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: p.Keys.CookieName(), Value: tc.cookie}) // the Secure name: release mode
			}
			r, err := http.DefaultClient.Do(req)
			must(t, err)
			r.Body.Close()
			if r.StatusCode != tc.want {
				t.Errorf("GET %s (session %v): %d, want %d", tc.path, tc.cookie != "", r.StatusCode, tc.want)
			}
		}
	case "release_pin", "rollback", "revoked":
		want := map[string]release.Code{"release_pin": release.CodeReleasePin, "rollback": release.CodeSequenceBelowMinimum, "revoked": release.CodeRevoked}[expect]
		if err == nil {
			p.Close()
			t.Fatalf("%s: served", expect)
		}
		if release.CodeOf(err) != want {
			t.Fatalf("%s: %v (want %s)", expect, err, want)
		}
		t.Logf("%s refused as the real evaluator account: %v", expect, err)
	case "integrity":
		if err == nil {
			p.Close()
			t.Fatal("a bundle with a tampered brain chunk was served")
		}
		if !errors.Is(err, bundle.ErrInvalid) && !strings.Contains(err.Error(), "sha256") && !strings.Contains(err.Error(), "integrity") {
			t.Fatalf("tampered chunk refused for another reason: %v", err)
		}
		t.Logf("tampered chunk refused at open: %v", err)
	default:
		t.Fatalf("unknown ODYS_REALUID_EXPECT %q", expect)
	}
}
