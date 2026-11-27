//go:build linux && (amd64 || arm64) && odys_testpolicy

package brainserve

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

// TestRealUID (review R-6): Prepare as the real disposable Brain account on
// the fixtures and root-owned TEST trust directories that
// internal/evalserve's TestRealUIDGenerate wrote, with the real identity,
// isolation and clock seams; only the policy is the TEST policy of this
// tagged build. scripts/isolation-test.sh drives it; ODYS_REALUID_EXPECT
// names the expected outcome. The production binary, run by the same
// script, refuses the TEST authority outright.
func TestRealUID(t *testing.T) {
	env := func(name string) string {
		v := os.Getenv(name)
		if v == "" {
			t.Skipf("SKIPPED: %s is not set (driven by scripts/isolation-test.sh)", name)
		}
		return v
	}
	trust, bundleDir, web, expect := env("ODYS_REALUID_TRUST"), env("ODYS_REALUID_BUNDLE"), env("ODYS_REALUID_WEB"), env("ODYS_REALUID_EXPECT")
	if os.Geteuid() == 0 {
		t.Fatal("TestRealUID must run as the disposable Brain account, not root")
	}
	savedPolicy := policy
	policy = release.TestOnlyPolicy
	t.Cleanup(func() { policy = savedPolicy })
	p, err := Prepare(context.Background(), Config{BundleDir: bundleDir, WebDir: web, DeploymentDir: trust})
	switch expect {
	case "serve":
		if err != nil {
			t.Fatalf("real uid %d: %v", os.Geteuid(), err)
		}
		defer p.Store.Close()
		if !p.Release || p.Origin != brainOrigin {
			t.Fatalf("prepared as %+v", p)
		}
		hosts, err := httpx.NewHostPolicy(p.Origin)
		must(t, err)
		srv := httptest.NewServer(p.Handler(httpx.DefaultLimits, hosts))
		defer srv.Close()
		for path, want := range map[string]int{"/api/v1/meta": 200, "/api/v1/brain/episodes": 200, "/": 200, "/api/v1/evaluator/cases": 404} {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
			req.Host = "brain.odys.test"
			r, err := http.DefaultClient.Do(req)
			must(t, err)
			r.Body.Close()
			if r.StatusCode != want {
				t.Errorf("GET %s: %d, want %d", path, r.StatusCode, want)
			}
		}
	case "release_pin", "rollback", "revoked":
		want := map[string]release.Code{"release_pin": release.CodeReleasePin, "rollback": release.CodeSequenceBelowMinimum, "revoked": release.CodeRevoked}[expect]
		if err == nil {
			p.Store.Close()
			t.Fatalf("%s: served", expect)
		}
		if release.CodeOf(err) != want {
			t.Fatalf("%s: %v (want %s)", expect, err, want)
		}
		t.Logf("%s refused as the real Brain account: %v", expect, err)
	case "integrity":
		if err == nil {
			p.Store.Close()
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
