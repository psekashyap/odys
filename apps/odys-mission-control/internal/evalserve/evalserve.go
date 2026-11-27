// Package evalserve prepares and gates the evaluator server. A SEALED_EXPORT
// bundle is served only under a verified, pinned, unexpired release read
// from the root administrator's deployment configuration (trustconfig),
// only when the deployment's evaluator-only binding matches the bundle's
// own records (evalbind.Check), and only while that authority stays valid
// (releasegate.Gate). Synthetic bundles keep their labelled, unreleased
// behaviour.
//
// The verification policy is always release.Production(); the process
// identity comes from the kernel; the approval anchor comes from the
// deployment, never from a flag. No caller can supply any of them.
package evalserve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasegate"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/safefs"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/server"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// Unexported seams. Only this package's tests replace them (TEST policy,
// a non-root identity, no custody self-test and an injected clock); no
// flag, field or caller can.
var (
	policy          = release.Production
	processIdentity = func() (trustconfig.ServerIdentity, error) {
		uid, gids, err := server.ProcessIdentity()
		return trustconfig.ServerIdentity{UID: uid, GIDs: gids}, err
	}
	checkCustody    = server.CheckEvaluatorCustody
	gateClock       = releasegate.Clock(releasegate.SystemClock)
	refreshInterval = releasegate.ProvisionalRefreshInterval
)

// ErrNeedsDeployment refuses a SEALED_EXPORT bundle without --deployment.
var ErrNeedsDeployment = errors.New("evalserve: a SEALED_EXPORT bundle requires a verified deployment release: --deployment <absolute trust directory>")

// Config is what the operator gives on the command line. It has no
// identity, policy or pin field, and in release mode no trust-anchor
// field is accepted: the anchor is pinned by the deployment.
type Config struct {
	BundleDir        string
	WebDir           string
	DeploymentDir    string
	KeyFile          string // the session key, for the custody self-test
	AllowSynthetic   bool
	AllowNonLoopback bool
	ExternalOrigin   string
	// TrustAnchorPath and TrustAnchorSHA256 are the synthetic-mode anchor
	// flags; release mode refuses them.
	TrustAnchorPath   string
	TrustAnchorSHA256 string
	IsolationPolicy   string
	Catalogue         string
	CatalogueSums     string
	CatalogueRepoPath string
	ChunkCacheBytes   int64
	// Keys is the session keyring, or nil: then OpenKeys opens and
	// configures it after the custody self-test (the key file's owner and
	// mode are custody's to refuse, before the key is ever read).
	Keys     *authz.Keyring
	OpenKeys func() (*authz.Keyring, error)
	Now      func() time.Time
	Logf     func(format string, args ...any)
}

// Prepared is a server ready to listen.
type Prepared struct {
	Brain *brainplane.Store
	// ODYS is the bundle's own verified ODYS record set (FACTORY_V2_EPISODE,
	// Phase H), already attached to Brain; nil for any other bundle.
	ODYS *odysrec.Set
	Eval  *evalplane.Store
	Web   http.Handler // nil without a web directory
	// Gate is nil for a synthetic bundle; in release mode every response
	// passes through it.
	Gate *releasegate.Gate
	// Origin is, in release mode, the deployment's evaluator origin: the
	// only Host answered. Empty otherwise.
	Origin string
	// Release reports release mode (loopback only).
	Release bool
	// Keys is the session keyring (Config.Keys, or what OpenKeys returned).
	Keys *authz.Keyring
	// PeerOrigin is, in release mode, the deployment's Brain origin (the
	// other server's credential host). Empty otherwise.
	PeerOrigin string
	// originPolicy is, in release mode, the auth-POST Origin policy derived
	// from the verified deployment's https evaluator origin; Handler applies
	// it whatever its caller passes. Zero otherwise.
	originPolicy httpx.OriginPolicy
}

// OriginPolicy is the Origin policy release mode enforces on auth POSTs:
// the verified deployment's https evaluator origin (zero in synthetic mode,
// where the configured flags stand).
func (p *Prepared) OriginPolicy() httpx.OriginPolicy { return p.originPolicy }

// Close releases the partitions.
func (p *Prepared) Close() error {
	if p.Brain != nil {
		return p.Brain.Close()
	}

	return nil
}

// Handler is the complete handler: in release mode the gate is outermost,
// outside the Host guard, so every route (static, meta, auth, evaluator,
// Brain, operator, 404) is behind it. Sessions are untouched.
//
// In release mode the verified deployment decides the Origin an auth POST
// must carry and the cookie mode, not the caller: the Origin policy is the
// deployment's https evaluator origin (a given --external-origin has
// already been required to equal it) and the keyring issues the Secure
// __Host- cookie only. Omitting a flag can therefore never let a plain-http
// Origin authenticate or a non-Secure cookie be minted (N-5, CC-4).
//
// The keyring that receives the Secure enforcement is the one this server
// opened under custody (Prepared.Keys), the only keyring that signs and
// verifies sessions here (F-10). In release mode a caller passing any other
// keyring gets a handler that answers every request with a constant 503:
// a decoy could otherwise be switched to Secure while the active keyring
// kept minting the non-Secure cookie.
func (p *Prepared) Handler(keys *authz.Keyring, lim httpx.Limits, origin httpx.OriginPolicy, hosts httpx.HostPolicy, now func() time.Time) http.Handler {
	if p.Release {
		origin = p.originPolicy
		if p.Keys == nil || keys != p.Keys {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hd := w.Header()
				httpx.SecurityHeaders(hd)
				hd.Set("Cache-Control", "no-store")
				envelope.WriteError(w, http.StatusServiceUnavailable, "keyring_not_active")
			})
		}
		keys.Secure = true
	}
	h := Handler(p.Brain, p.Eval, keys, p.Web, lim, origin, hosts, now)
	if p.Gate != nil {
		h = p.Gate.Wrap(h)
	}

	return h
}

func refuse(format string, args ...any) error { return fmt.Errorf("evalserve: "+format, args...) }

// Prepare verifies everything before anything is served, in this order:
//  1. BUNDLE.json read once through the bundle root and parsed from those
//     exact bytes;
//  2. mode: SEALED_EXPORT or --deployment means release mode; a synthetic
//     bundle is never released;
//  3. evaluator custody (unchanged; always for SEALED_EXPORT);
//  4. release mode is loopback only and takes no trust-anchor flag;
//  5. the deployment authority (trustconfig, Production policy, kernel
//     identity, evaluator role), then the external origin against it;
//  6. the release bound to those descriptor bytes, kind and seals;
//  7. the deployment-pinned approval anchor and evaluator binding;
//  8. both partitions opened from the same bundle root; the evaluator plane
//     cross-checks binding, approval, provenance and oracle identity;
//  9. the web snapshot (required in release mode) bound to the release;
//  10. the gate granted by a fresh verification of the same authority, then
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
	if server.IsolationRequired(d.BundleKind) {
		if err := checkCustody(c.BundleDir, c.KeyFile, c.IsolationPolicy); err != nil {
			return nil, err
		}
	}
	// the key is opened only after custody vouched for it
	if c.Keys == nil {
		if c.OpenKeys == nil {
			return nil, refuse("no session keyring")
		}
		if c.Keys, err = c.OpenKeys(); err != nil {
			return nil, err
		}
	}
	if !releaseMode {
		return prepareSynthetic(c, root, d, id)
	}
	switch {
	case c.AllowNonLoopback:
		return nil, refuse("release mode serves loopback only; hosted serving (reverse proxy, TLS termination) awaits a separate assessment")
	case c.TrustAnchorPath != "" || c.TrustAnchorSHA256 != "":
		return nil, refuse("release mode takes no --trust-anchor or --trust-anchor-sha256: the approval anchor is pinned by the deployment")
	case c.Catalogue != "" || c.CatalogueSums != "" || c.CatalogueRepoPath != "":
		return nil, refuse("release mode takes no --catalogue, --catalogue-sums or --catalogue-repo-path: a CLI-selected record is not bound to the release (a catalogue binding is a pending decision)")
	case c.DeploymentDir == "":
		return nil, ErrNeedsDeployment
	case !filepath.IsAbs(c.DeploymentDir):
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
	auth, err := trustconfig.Load(c.DeploymentDir, trustconfig.RoleEvaluator, ident, policy(), eff)
	if err != nil {
		return nil, err
	}
	dep := auth.Deployment()
	if c.ExternalOrigin != "" {
		ext, err1 := httpx.NewHostPolicy(c.ExternalOrigin)
		own, err2 := httpx.NewHostPolicy(dep.Origins.Evaluator)
		if err1 != nil || err2 != nil || ext.Origins()[0] != own.Origins()[0] {
			return nil, refuse("--external-origin %q is not the deployment's evaluator origin", c.ExternalOrigin)
		}
	}
	// the verified deployment's https origin is the one auth POSTs must
	// carry; Handler applies it and the Secure cookie mode (CC-4)
	originPolicy, err := httpx.ParseExternalOrigin(dep.Origins.Evaluator)
	if err != nil || !originPolicy.Secure() {
		return nil, refuse("deployment evaluator origin %q is not an https origin", dep.Origins.Evaluator)
	}
	rel := auth.Release()
	if err := rel.BindBundle(raw, d.BundleKind, d.Partitions.Brain, d.Partitions.Evaluator); err != nil {
		return nil, err
	}
	anchorRaw, err := auth.ReadPinned(trustconfig.PinnedApprovalAnchor)
	if err != nil {
		return nil, err
	}
	anchor, anchorSHA, err := approval.ParseAnchor(anchorRaw, dep.ApprovalAnchorSHA256)
	if err != nil {
		return nil, err
	}
	bindRaw, err := auth.ReadPinned(trustconfig.PinnedEvaluatorBinding)
	if err != nil {
		return nil, err
	}
	vb, err := evalbind.Verify(bindRaw, rel)
	if err != nil {
		return nil, err
	}
	purpose, err := approval.PurposeForEnvironment(dep.Environment)
	if err != nil {
		return nil, err
	}
	part, err := bundle.OpenPartitionAt(root, bundle.PartitionBrain, d)
	if err != nil {
		return nil, err
	}
	brain, err := brainplane.OpenVerified(part, d, id, false, brainplane.OpenOptions{ChunkCacheBytes: c.ChunkCacheBytes, OnIntegrityFailure: gate.Fail})
	if err != nil {
		return nil, err
	}
	set, err := odysrec.Attach(brain, c.BundleDir, false)
	if err != nil {
		brain.Close()
		return nil, err
	}
	eval, err := evalplane.OpenAt(root, d, id, evalplane.Options{Catalogue: c.Catalogue, CatalogueSums: c.CatalogueSums,
		CatalogueRepoPath: c.CatalogueRepoPath, Keys: c.Keys, Now: c.Now, TrustAnchor: anchor, TrustAnchorSHA256: anchorSHA,
		Binding: vb, RequiredApprovalPurpose: purpose, ODYS: set})
	if err != nil {
		brain.Close()
		return nil, err
	}
	facts, err := eval.Facts()
	if err != nil {
		brain.Close()
		return nil, err
	}
	web, digest, err := releasegate.Web(c.WebDir)
	if err == nil {
		err = rel.BindWebAssets(digest)
	}
	if err != nil {
		brain.Close()
		return nil, err
	}
	// every later verification must reach the same bundle, web, origins,
	// anchor and a binding that still matches the served records
	st.origins, st.raw, st.d, st.digest, st.anchorRaw, st.facts = dep.Origins, raw, d, digest, anchorRaw, facts
	// the grant comes from a fresh verification, after every check above,
	// through the same serialized path as every reload
	if err := gate.Reload(); err != nil {
		brain.Close()
		return nil, err
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		defer signal.Stop(hup)
		gate.Run(ctx, interval, hup)
	}()

	return &Prepared{Brain: brain, Eval: eval, Web: web, Gate: gate, Origin: dep.Origins.Evaluator, Release: true, Keys: c.Keys, PeerOrigin: dep.Origins.Brain,
		originPolicy: originPolicy, ODYS: set}, nil
}

// releaseState is what every re-verification must find unchanged: the
// deployment directory and identity, the origins, the exact descriptor
// bytes, the served web digest, the pinned anchor bytes and the facts the
// served records established. It is filled before the first Reload.
type releaseState struct {
	dir       string
	ident     trustconfig.ServerIdentity
	origins   release.Origins
	raw       []byte
	d         bundle.Descriptor
	digest    string
	anchorRaw []byte
	facts     evalbind.Facts
}

// load is the gate's verification: a fresh trustconfig load for the
// evaluator role, the release bound to the served bundle and web, the
// pinned anchor unchanged, and the pinned binding re-verified against the
// release and against the served records (so a legitimate rotation to a
// new release over the same bundle is accepted, and anything else is not).
func (s *releaseState) load(now time.Time) (releasegate.Grant, error) {
	a, err := trustconfig.Load(s.dir, trustconfig.RoleEvaluator, s.ident, policy(), now)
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
	anchorRaw, err := a.ReadPinned(trustconfig.PinnedApprovalAnchor)
	if err != nil {
		return releasegate.Grant{}, err
	}
	if !bytes.Equal(anchorRaw, s.anchorRaw) {
		return releasegate.Grant{}, refuse("the deployment's approval anchor changed; restart to re-verify the approval")
	}
	bindRaw, err := a.ReadPinned(trustconfig.PinnedEvaluatorBinding)
	if err != nil {
		return releasegate.Grant{}, err
	}
	vb, err := evalbind.Verify(bindRaw, r)
	if err != nil {
		return releasegate.Grant{}, err
	}
	if err := evalbind.Check(vb.Binding(), s.facts); err != nil {
		return releasegate.Grant{}, err
	}

	return releasegate.GrantOf(a)
}

// prepareSynthetic keeps the synthetic rules (--allow-synthetic, labels,
// the optional CLI trust anchor) and serves the web application from a
// snapshot, without release binding.
func prepareSynthetic(c Config, root *os.Root, d bundle.Descriptor, id string) (*Prepared, error) {
	var anchor *approval.Anchor
	var anchorSHA string
	if c.TrustAnchorPath != "" {
		var err error
		if anchor, anchorSHA, err = approval.LoadAnchor(c.TrustAnchorPath, []string{c.BundleDir}, c.TrustAnchorSHA256); err != nil {
			return nil, err
		}
	}
	part, err := bundle.OpenPartitionAt(root, bundle.PartitionBrain, d)
	if err != nil {
		return nil, err
	}
	brain, err := brainplane.OpenVerified(part, d, id, c.AllowSynthetic, brainplane.OpenOptions{ChunkCacheBytes: c.ChunkCacheBytes})
	if err != nil {
		return nil, err
	}
	set, err := odysrec.Attach(brain, c.BundleDir, c.AllowSynthetic)
	if err != nil {
		brain.Close()
		return nil, err
	}
	eval, err := evalplane.OpenAt(root, d, id, evalplane.Options{AllowSynthetic: c.AllowSynthetic, Catalogue: c.Catalogue,
		CatalogueSums: c.CatalogueSums, CatalogueRepoPath: c.CatalogueRepoPath, Keys: c.Keys, Now: c.Now,
		TrustAnchor: anchor, TrustAnchorSHA256: anchorSHA, ODYS: set})
	if err != nil {
		brain.Close()
		return nil, err
	}
	p := &Prepared{Brain: brain, Eval: eval, Keys: c.Keys, ODYS: set}
	if c.WebDir != "" {
		snap, err := safefs.Take(c.WebDir, safefs.DefaultLimits)
		if err == nil {
			p.Web, err = httpx.StaticFS(snap)
		}
		if err != nil {
			brain.Close()
			return nil, err
		}
	}

	return p, nil
}
