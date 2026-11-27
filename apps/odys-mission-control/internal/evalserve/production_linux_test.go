//go:build linux && (amd64 || arm64)

package evalserve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// These tests run in the ordinary (untagged) build, where the only policy
// that exists is release.Production().

// productionIdentity is the identity seam as the server has it, captured
// before any test replaces it.
var productionIdentity = processIdentity

// TestEvalProductionRefusesTestAuthority: a complete, correctly signed TEST
// deployment with a TEST approval never yields a served SEALED_EXPORT under
// the server's policy.
func TestEvalProductionRefusesTestAuthority(t *testing.T) {
	w := newWorld(t, release.EnvTest)
	p, err := w.prepare(nil)
	if err == nil {
		t.Fatalf("TEST authority served under Production: %+v", p)
	}
	if release.CodeOf(err) != release.CodeTestAuthority {
		t.Fatalf("%v, want %s", err, release.CodeTestAuthority)
	}
}

// TestEvalKernelIdentityRoot: the identity is the kernel's; this test
// process runs as root (as the gate does), which is refused.
func TestEvalKernelIdentityRoot(t *testing.T) {
	w := newWorld(t, release.EnvTest)
	processIdentity = productionIdentity
	_, err := w.prepare(nil)
	if err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("root identity: %v", err)
	}
}

// TestEvalSealedRequiresDeployment: a SEALED_EXPORT bundle is never served
// without a deployment, release mode is loopback only and takes no
// CLI-selected anchor; every refusal comes before any authority or content
// is read.
func TestEvalSealedRequiresDeployment(t *testing.T) {
	w := newWorld(t, release.EnvTest)
	for name, c := range map[string]struct {
		mod  func(*Config)
		want string
	}{
		"no deployment": {func(c *Config) { c.DeploymentDir = "" }, "requires a verified deployment release: --deployment"},
		"no deployment, CLI anchor": {func(c *Config) {
			c.DeploymentDir, c.TrustAnchorPath, c.TrustAnchorSHA256 = "", filepath.Join(w.trust, "approval-anchor.json"), w.fx.AnchorSHA256
		}, "pinned by the deployment"},
		"non-loopback":        {func(c *Config) { c.AllowNonLoopback = true }, "loopback only"},
		"relative deployment": {func(c *Config) { c.DeploymentDir = "etc/odys" }, "absolute"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := w.prepare(c.mod)
			wantRefused(t, name, err, c.want)
		})
	}
	if _, err := w.prepare(func(c *Config) { c.DeploymentDir = "" }); !errors.Is(err, ErrNeedsDeployment) {
		t.Fatalf("%v, want ErrNeedsDeployment", err)
	}
}

// TestEvalCustodyPrecedesAuthority: with the real custody self-test, a
// SEALED_EXPORT bundle on a root process fails custody before anything else.
func TestEvalCustodyPrecedesAuthority(t *testing.T) {
	w := newWorld(t, release.EnvTest)
	checkCustody = productionCustody
	_, err := w.prepare(nil)
	if err == nil || !strings.Contains(err.Error(), "custody") {
		t.Fatalf("%v, want the custody refusal first", err)
	}
}

var productionCustody = checkCustody

// TestEvalSyntheticCompatibility: synthetic bundles keep their rules (the
// --allow-synthetic requirement, the optional CLI anchor, labels), are never
// released, and the web application is served from a snapshot.
func TestEvalSyntheticCompatibility(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	web := t.TempDir()
	must(t, os.WriteFile(filepath.Join(web, "index.html"), []byte("<!doctype html>synthetic"), 0o644))
	keyFile := filepath.Join(t.TempDir(), "k")
	must(t, authz.NewKeyFile(keyFile))
	keys, err := authz.LoadKey(keyFile)
	must(t, err)
	ctx := context.Background()
	base := Config{BundleDir: dir, WebDir: web, KeyFile: keyFile, Keys: keys}
	if _, err := Prepare(ctx, base); !errors.Is(err, bundle.ErrSynthetic) {
		t.Fatalf("synthetic without --allow-synthetic: %v", err)
	}
	c := base
	c.AllowSynthetic, c.DeploymentDir = true, "/etc/odys"
	if _, err := Prepare(ctx, c); err == nil || !strings.Contains(err.Error(), "synthetic bundle is never released") {
		t.Fatalf("synthetic with --deployment: %v", err)
	}
	c = base
	c.AllowSynthetic = true
	p, err := Prepare(ctx, c)
	must(t, err)
	defer p.Close()
	if p.Release || p.Gate != nil || p.Origin != "" || !p.Eval.Synthetic || p.Eval.Descriptor.BundleKind != bundle.KindSyntheticTest {
		t.Fatalf("synthetic prepared as %+v", p)
	}
	hosts, err := httpx.NewHostPolicy("http://example.com")
	must(t, err)
	h := p.Handler(keys, httpx.DefaultLimits, httpx.OriginPolicy{}, hosts, time.Now)
	must(t, os.WriteFile(filepath.Join(web, "index.html"), []byte("<!doctype html>CHANGED"), 0o644))
	code, b := testkit.Get(t, h, "/", "")
	if code != 200 || string(b) != "<!doctype html>synthetic" {
		t.Fatalf("synthetic web: %d %q", code, b)
	}
	if code, b := testkit.Get(t, h, "/api/v1/meta", ""); code != 200 || !strings.Contains(string(b), `"synthetic":true`) {
		t.Fatalf("synthetic meta: %d %s", code, b)
	}
}

// TestCustodyPrecedesKeyOpen: for a SEALED_EXPORT bundle the custody
// self-test (bundle ownership, modes, the key file's owner and mode)
// decides before the session key is opened, so a key custody refusal is
// reported as such; and a key is never opened on a refused bundle.
func TestCustodyPrecedesKeyOpen(t *testing.T) {
	fx := testkit.SealedFixture(t, filepath.Join(t.TempDir(), "sealed"))
	saved := checkCustody
	t.Cleanup(func() { checkCustody = saved })
	refusal := errors.New("custody: TEST sentinel")
	checkCustody = func(string, string, string) error { return refusal }
	opened := false
	_, err := Prepare(context.Background(), Config{BundleDir: fx.Dir, WebDir: t.TempDir(), KeyFile: "/nonexistent/key",
		DeploymentDir: "/etc/odys", OpenKeys: func() (*authz.Keyring, error) {
			opened = true
			return nil, errors.New("key opened")
		}})
	if !errors.Is(err, refusal) {
		t.Fatalf("custody refusal not reported first: %v", err)
	}
	if opened {
		t.Fatal("the session key was opened before custody vouched for it")
	}
	// a keyring is required: neither Keys nor OpenKeys refuses before any store opens
	checkCustody = func(string, string, string) error { return nil }
	if _, err := Prepare(context.Background(), Config{BundleDir: fx.Dir, WebDir: t.TempDir(), KeyFile: "/nonexistent/key", DeploymentDir: "/etc/odys"}); err == nil || !strings.Contains(err.Error(), "no session keyring") {
		t.Fatalf("missing keyring accepted: %v", err)
	}
}
