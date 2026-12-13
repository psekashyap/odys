//go:build linux && (amd64 || arm64)

package brainserve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/server"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// These tests run in the ordinary (untagged) build, where the only policy
// that exists is release.Production().

// productionIdentity is the identity seam as the server has it, captured
// before any test replaces it.
var productionIdentity = processIdentity

// TestProductionRefusesTestAuthority: a complete, correctly signed TEST
// deployment never yields a served SEALED_EXPORT under the server's policy.
func TestProductionRefusesTestAuthority(t *testing.T) {
	w := newWorld(t, release.EnvTest)
	p, err := w.prepare(nil)
	if err == nil {
		t.Fatalf("TEST authority served under Production: %+v", p)
	}
	if release.CodeOf(err) != release.CodeTestAuthority {
		t.Fatalf("%v, want %s", err, release.CodeTestAuthority)
	}
}

// TestKernelIdentityRoot: the identity is the kernel's; this test process
// runs as root (as the gate does), which is refused.
func TestKernelIdentityRoot(t *testing.T) {
	w := newWorld(t, release.EnvTest)
	processIdentity = productionIdentity
	_, err := w.prepare(nil)
	if err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("root identity: %v", err)
	}
}

// TestSealedRequiresDeployment: a SEALED_EXPORT bundle is never served
// without a deployment, and release mode is loopback only; both refusals
// come before any authority or content is read. Synthetic bundles are
// never released.
func TestSealedRequiresDeployment(t *testing.T) {
	w := newWorld(t, release.EnvTest)
	for name, c := range map[string]struct {
		mod  func(*Config)
		want string
	}{
		"no deployment":        {func(c *Config) { c.DeploymentDir = "" }, "requires a verified deployment release: --deployment"},
		"no deployment or web": {func(c *Config) { c.DeploymentDir, c.WebDir = "", "" }, "requires a verified deployment release"},
		"non-loopback":         {func(c *Config) { c.AllowNonLoopback = true }, "loopback only"},
		"relative deployment":  {func(c *Config) { c.DeploymentDir = "etc/odys" }, "absolute"},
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

// TestIsolationPrecedesAuthority: with the real self-test, a SEALED_EXPORT
// bundle on a root process fails isolation before anything else.
func TestIsolationPrecedesAuthority(t *testing.T) {
	w := newWorld(t, release.EnvTest)
	checkIsolation = server.CheckBrainIsolation
	if _, err := w.prepare(nil); !errors.Is(err, server.ErrIsolation) {
		t.Fatalf("%v, want the isolation refusal first", err)
	}
}

// TestSyntheticCompatibility: synthetic bundles keep their rules and are
// never released; the web application is served from a snapshot.
func TestSyntheticCompatibility(t *testing.T) {
	dir := testkit.Bundle(t, synth.Default)
	web := t.TempDir()
	must(t, os.WriteFile(filepath.Join(web, "index.html"), []byte("<!doctype html>synthetic"), 0o644))
	ctx := context.Background()
	if _, err := Prepare(ctx, Config{BundleDir: dir, WebDir: web}); !errors.Is(err, bundle.ErrSynthetic) {
		t.Fatalf("synthetic without --allow-synthetic: %v", err)
	}
	if _, err := Prepare(ctx, Config{BundleDir: dir, WebDir: web, AllowSynthetic: true, DeploymentDir: "/etc/odys"}); err == nil ||
		!strings.Contains(err.Error(), "synthetic bundle is never released") {
		t.Fatalf("synthetic with --deployment: %v", err)
	}
	p, err := Prepare(ctx, Config{BundleDir: dir, WebDir: web, AllowSynthetic: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Store.Close()
	if p.Release || p.Gate != nil || p.Origin != "" || !p.Store.Synthetic || p.Store.Kind != bundle.KindSyntheticTest {
		t.Fatalf("synthetic prepared as %+v", p)
	}
	hosts, err := httpx.NewHostPolicy("http://example.com")
	must(t, err)
	h := p.Handler(httpx.DefaultLimits, hosts)
	must(t, os.WriteFile(filepath.Join(web, "index.html"), []byte("<!doctype html>CHANGED"), 0o644))
	code, b := testkit.Get(t, h, "/", "")
	if code != 200 || string(b) != "<!doctype html>synthetic" {
		t.Fatalf("synthetic web: %d %q", code, b)
	}
	if code, b := testkit.Get(t, h, "/api/v1/meta", ""); code != 200 || !strings.Contains(string(b), `"synthetic":true`) {
		t.Fatalf("synthetic meta: %d %s", code, b)
	}
}
