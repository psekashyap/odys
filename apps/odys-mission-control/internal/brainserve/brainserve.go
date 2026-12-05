// Package brainserve prepares and gates the Brain server. A SEALED_EXPORT
// bundle is served only under a verified, pinned, unexpired release read
// from the root administrator's deployment configuration (trustconfig),
// and only while that authority stays valid (releasegate.Gate). Synthetic bundles keep
// their labelled, unreleased behaviour.
//
// The package is Brain-safe: it never opens the evaluator partition or an
// evaluator-only trust file, and imports no evaluator code (pinned by
// internal/boundary_test.go). The verification policy is always
// release.Production(); no caller can supply another.
package brainserve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasegate"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/safefs"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/server"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// Unexported seams. Only this package's tests replace them (TEST policy,
// a non-root identity and an injected clock); no flag, field or caller can.
var (
	policy          = release.Production
	processIdentity = func() (trustconfig.ServerIdentity, error) {
		uid, gids, err := server.ProcessIdentity()
		return trustconfig.ServerIdentity{UID: uid, GIDs: gids}, err
	}
	checkIsolation  = server.CheckBrainIsolation
	gateClock       = releasegate.Clock(releasegate.SystemClock)
	refreshInterval = releasegate.ProvisionalRefreshInterval
)

// ErrNeedsDeployment refuses a SEALED_EXPORT bundle without --deployment.
var ErrNeedsDeployment = errors.New("brainserve: a SEALED_EXPORT bundle requires a verified deployment release: --deployment <absolute trust directory>")

// Config is what the operator gives on the command line. It has no
// identity, policy, trust-anchor or pin field: identity comes from the
// kernel, policy is Production, and every pin comes from the deployment.
type Config struct {
	BundleDir        string
	WebDir           string
	DeploymentDir    string
	AllowSynthetic   bool
	AllowNonLoopback bool
	ExternalOrigin   string
	RequireIsolation bool
	AssertUnreadable []string
	IsolationPolicy  string
	ChunkCacheBytes  int64
	Logf             func(format string, args ...any)
}

// Prepared is a server ready to listen.
type Prepared struct {
	Store *brainplane.Store
	Web   http.Handler // nil without a web directory
	// Gate is nil for a synthetic bundle; in release mode every response
	// passes through it.
	Gate *releasegate.Gate
	// Origin is, in release mode, the deployment's Brain origin: the only
	// Host answered. Empty otherwise (the listener or --external-origin).
	Origin string
	// Release reports release mode (loopback only).
	Release bool
	// PeerOrigin is, in release mode, the deployment's evaluator origin
	// (the other server's credential host). Empty otherwise.
	PeerOrigin string
	// ODYS is set for a FACTORY_V2_EPISODE bundle (Phase H): the ODYS
	// records the release binds, loaded from the sealed Brain partition and
	// already attached to Store. The --odys-records flags stay refused in
	// release mode and may not be combined with a bundle that binds its own.
	ODYS *odysrec.Set
}

// Handler is the complete handler: in release mode the gate is outermost,
// outside the Host guard, so every route (static, meta, operator, 404)
// is behind it.
func (p *Prepared) Handler(lim httpx.Limits, hosts httpx.HostPolicy) http.Handler {
	h := Handler(p.Store, p.Web, lim, hosts)
	if p.Gate != nil {
		h = p.Gate.Wrap(h)
	}

	return h
}

// sessionCookies are the evaluator session cookie names (authz.CookieName,
// authz.SecureCookieName; pinned by a test). The Brain server imports no
// session code, so it names them here, only to refuse them.
var sessionCookies = []string{"odys_session", "__Host-odys_session"}

// credentialHeaders are refused on the Brain-safe server (H-2 B-3).
var credentialHeaders = []string{"Authorization", "Proxy-Authorization"}

// SessionCookieNames is a copy of the refused cookie names (for tests that
// pin them to authz's).
func SessionCookieNames() []string { return append([]string(nil), sessionCookies...) }

// Handler builds the Brain server's routes. Requests whose Host is not in
// hosts are refused first; requests that carry an evaluator session cookie
// (any spelling of the Cookie header) or an Authorization or
// Proxy-Authorization header are refused next: no credential belongs on
// the Brain-safe server.
func Handler(store *brainplane.Store, web http.Handler, lim httpx.Limits, hosts httpx.HostPolicy) http.Handler {
	mux := http.NewServeMux()
	synthetic := store.Synthetic
	mux.HandleFunc("GET /api/v1/meta", func(w http.ResponseWriter, _ *http.Request) {
		server.WriteMeta(w, server.Meta{ServerKind: server.KindBrain, BundleID: store.BundleID, BundleKind: store.Kind,
			Synthetic: &synthetic, Authenticated: false})
	})
	store.Register(mux)
	server.RegisterOperator(mux)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		envelope.WriteError(w, http.StatusNotFound, "not_found")
	})
	if web != nil {
		mux.Handle("/", web)
	}

	return httpx.HostGuard(httpx.Harden(httpx.RefuseCookies(httpx.RefuseHeaders(httpx.Bound(mux, lim), credentialHeaders...), sessionCookies...),
		allowPost), hosts)
}

// allowPost admits POST only to the operator surface (501) and to the
// approval decisions of the live remediation state, which check the
// request's origin and content type themselves (brainplane.decideApproval)
// and exist only when the server was started with a writable approvals
// directory (loopback, not in release mode).
func allowPost(p string) bool {
	return server.IsOperatorPath(p) || brainplane.IsApprovalPath(p)
}

func refuse(format string, args ...any) error { return fmt.Errorf("brainserve: "+format, args...) }

// Prepare verifies everything before anything is served, in this order:
//  1. BUNDLE.json read once through the bundle root and parsed from those
//     exact bytes;
//  2. mode: SEALED_EXPORT or --deployment means release mode; a synthetic
//     bundle is never released;
//  3. OS isolation (unchanged; always for SEALED_EXPORT);
//  4. release mode is loopback only;
//  5. the deployment authority (trustconfig, Production policy, kernel
//     identity), then the external origin against it;
//  6. the release bound to those descriptor bytes, kind and seals;
//  7. the brain partition opened from the same bundle root;
//  8. the web snapshot (required in release mode) bound to the release;
//  9. the gate granted by a fresh verification of the same authority, then
//     re-verified on every SIGHUP and every refresh interval until ctx ends.
func Prepare(ctx context.Context, c Config) (*Prepared, error) {
	root, err := os.OpenRoot(c.BundleDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, id, raw, err := bundle.ReadDescriptorAt(root)
	if err != nil {
		return nil, err
	}
	releaseMode := d.BundleKind == release.KindSealedExport || c.DeploymentDir != ""
	if releaseMode && d.Synthetic {
		return nil, refuse("a synthetic bundle is never released: drop --deployment")
	}
	if c.RequireIsolation || server.IsolationRequired(d.BundleKind) {
		if err := checkIsolation(c.BundleDir, c.AssertUnreadable, c.IsolationPolicy); err != nil {
			return nil, err
		}
	}
	if !releaseMode {
		return prepareSynthetic(c, root, d, id)
	}
	if c.AllowNonLoopback {
		return nil, refuse("release mode serves loopback only; hosted serving (reverse proxy, TLS termination) awaits a separate assessment")
	}
	if c.DeploymentDir == "" {
		return nil, ErrNeedsDeployment
	}
	if !filepath.IsAbs(c.DeploymentDir) {
		return nil, refuse("--deployment must be an absolute directory")
	}
	ident, err := processIdentity()
	if err != nil {
		return nil, refuse("process identity: %v", err)
	}
	interval := refreshInterval
	st := &releaseState{dir: c.DeploymentDir, ident: ident}
	gate := releasegate.New(st.load, gateClock, releasegate.MaxAge(interval), c.Logf)
	eff, _ := gate.Now()
	auth, err := trustconfig.Load(c.DeploymentDir, trustconfig.RoleBrain, ident, policy(), eff)
	if err != nil {
		return nil, err
	}
	origins := auth.Deployment().Origins
	if c.ExternalOrigin != "" {
		ext, err1 := httpx.NewHostPolicy(c.ExternalOrigin)
		dep, err2 := httpx.NewHostPolicy(origins.Brain)
		if err1 != nil || err2 != nil || ext.Origins()[0] != dep.Origins()[0] {
			return nil, refuse("--external-origin %q is not the deployment's Brain origin", c.ExternalOrigin)
		}
	}
	rel := auth.Release()
	if err := rel.BindBundle(raw, d.BundleKind, d.Partitions.Brain, d.Partitions.Evaluator); err != nil {
		return nil, err
	}
	part, err := bundle.OpenPartitionAt(root, "brain", d)
	if err != nil {
		return nil, err
	}
	store, err := brainplane.OpenVerified(part, d, id, false, brainplane.OpenOptions{ChunkCacheBytes: c.ChunkCacheBytes, OnIntegrityFailure: gate.Fail})
	if err != nil {
		return nil, err
	}
	set, err := attachODYS(store, c.BundleDir, false)
	if err != nil {
		store.Close()
		return nil, err
	}
	web, digest, err := releasegate.Web(c.WebDir)
	if err == nil {
		err = rel.BindWebAssets(digest)
	}
	if err != nil {
		store.Close()
		return nil, err
	}
	// every later verification must reach the same bundle, web and origins
	st.origins, st.raw, st.d, st.digest = origins, raw, d, digest
	// the grant comes from a fresh verification, after the partition and
	// web checks, through the same serialized path as every reload: its
	// age is counted from now, not from before the partition was hashed
	if err := gate.Reload(); err != nil {
		store.Close()
		return nil, err
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		defer signal.Stop(hup)
		gate.Run(ctx, interval, hup)
	}()

	return &Prepared{Store: store, Web: web, Gate: gate, Origin: origins.Brain, Release: true, PeerOrigin: origins.Evaluator, ODYS: set}, nil
}

// attachODYS loads the ODYS records a FACTORY_V2_EPISODE bundle binds into
// its Brain partition (odysrec.Attach: every member verified, every byte
// the sealed byte) and attaches them as the store's ODYS provider.
func attachODYS(store *brainplane.Store, bundleDir string, allowSynthetic bool) (*odysrec.Set, error) {
	return odysrec.Attach(store, bundleDir, allowSynthetic)
}

// releaseState is what every re-verification must find unchanged: the
// deployment directory and identity, the origins, the exact descriptor
// bytes and the served web digest. It is filled before the first Reload.
type releaseState struct {
	dir     string
	ident   trustconfig.ServerIdentity
	origins release.Origins
	raw     []byte
	d       bundle.Descriptor
	digest  string
}

// load is the gate's verification: a fresh trustconfig load for the Brain
// role, then the release bound to the served bundle and web.
func (s *releaseState) load(now time.Time) (releasegate.Grant, error) {
	a, err := trustconfig.Load(s.dir, trustconfig.RoleBrain, s.ident, policy(), now)
	if err != nil {
		return releasegate.Grant{}, err
	}
	if a.Deployment().Origins != s.origins {
		return releasegate.Grant{}, refuse("the deployment's origins changed; restart to serve new origins")
	}
	r := a.Release()
	if err := r.BindBundle(s.raw, s.d.BundleKind, s.d.Partitions.Brain, s.d.Partitions.Evaluator); err != nil {
		return releasegate.Grant{}, err
	}
	if err := r.BindWebAssets(s.digest); err != nil {
		return releasegate.Grant{}, err
	}

	return releasegate.GrantOf(a)
}

// prepareSynthetic keeps the synthetic rules (--allow-synthetic, labels)
// and serves the web application from a snapshot, without release binding.
func prepareSynthetic(c Config, root *os.Root, d bundle.Descriptor, id string) (*Prepared, error) {
	part, err := bundle.OpenPartitionAt(root, "brain", d)
	if err != nil {
		return nil, err
	}
	store, err := brainplane.OpenVerified(part, d, id, c.AllowSynthetic, brainplane.OpenOptions{ChunkCacheBytes: c.ChunkCacheBytes})
	if err != nil {
		return nil, err
	}
	p := &Prepared{Store: store}
	if p.ODYS, err = attachODYS(store, c.BundleDir, c.AllowSynthetic); err != nil {
		store.Close()
		return nil, err
	}
	if c.WebDir != "" {
		snap, err := safefs.Take(c.WebDir, safefs.DefaultLimits)
		if err == nil {
			p.Web, err = httpx.StaticFS(snap)
		}
		if err != nil {
			store.Close()
			return nil, err
		}
	}

	return p, nil
}
