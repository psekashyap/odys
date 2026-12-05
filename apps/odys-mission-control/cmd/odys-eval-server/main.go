// Command odys-eval-server serves the evaluator-privileged plane (and the
// Brain plane, which an evaluator may also see) of one ODYS bundle. Every
// /api/v1 route except /meta and /auth requires an evaluator session.
//
// A SEALED_EXPORT bundle is served only under the release the root-owned
// deployment configuration (--deployment) pins, verified with
// release.Production() and the kernel's view of this process's identity,
// with the deployment's evaluator binding matched against the bundle's own
// records and the deployment-pinned approval anchor, and only while that
// authority stays valid (internal/evalserve).
//
//	odys-eval-server new-key      --key-file <f>
//	odys-eval-server mint-session --key-file <f> [--ttl 8h] [--subject name]
//	odys-eval-server witness      --revocation-file <f> --out <witness>   (as root, after a clean stop)
//	odys-eval-server serve        --bundle <dir> --key-file <f> [...]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalserve"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/server"
)

// defaultPeerOrigin is the Brain-safe server's default origin.
const defaultPeerOrigin = "http://127.0.0.1:8740"

// peerCheck refuses a peer origin that shares this server's credential
// host; in release mode (deploymentPeer set) --peer-origin, if given
// explicitly, must be the deployment's.
func peerCheck(public, flagPeer, deploymentPeer string) error {
	peer := flagPeer
	if deploymentPeer != "" {
		dep, err1 := httpx.NewHostPolicy(deploymentPeer)
		given, err2 := httpx.NewHostPolicy(flagPeer)
		if err1 != nil || err2 != nil {
			return fmt.Errorf("--peer-origin %q: not a valid origin", flagPeer)
		}
		if flagPeer != defaultPeerOrigin && given.Origins()[0] != dep.Origins()[0] {
			return fmt.Errorf("--peer-origin %q is not the deployment's peer origin %q", flagPeer, deploymentPeer)
		}
		peer = deploymentPeer
	}

	return httpx.DistinctCredentialHosts(public, peer)
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "odys-eval-server:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: odys-eval-server (serve|mint-session|new-key) ...")
	}
	switch args[0] {
	case "new-key":
		fs := flag.NewFlagSet("new-key", flag.ContinueOnError)
		fs.SetOutput(stderr)
		key := fs.String("key-file", "", "key file to create (0600)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if err := keyPathOK(*key); err != nil {
			return err
		}
		if _, err := os.Lstat(*key); err == nil {
			return fmt.Errorf("%s already exists", *key)
		}

		return authz.NewKeyFile(*key)
	case "mint-session":
		fs := flag.NewFlagSet("mint-session", flag.ContinueOnError)
		fs.SetOutput(stderr)
		key := fs.String("key-file", "", "session key file")
		ttl := fs.Duration("ttl", 8*time.Hour, "session lifetime (max 8h)")
		subject := fs.String("subject", "operator", "session subject")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		k, err := authz.LoadKey(*key)
		if err != nil {
			return err
		}
		tok, err := k.Mint(authz.RoleEvaluator, *subject, *ttl, time.Now())
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, tok)

		return nil
	case "witness":
		fs := flag.NewFlagSet("witness", flag.ContinueOnError)
		fs.SetOutput(stderr)
		store := fs.String("revocation-file", "", "the stopped server's revocation store")
		out := fs.String("out", "", "witness file to write (run as root; the evaluator account must not be able to write it)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *store == "" || *out == "" {
			return errors.New("--revocation-file and --out are required")
		}
		if err := authz.WriteWitness(*store, *out); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "witness written: %s\n", *out)

		return nil
	case "serve":
		return serve(args[1:], stderr)
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

// Handler builds the complete evaluator server handler without the release
// gate (used by tests of synthetic bundles).
func Handler(brain *brainplane.Store, eval *evalplane.Store, keys *authz.Keyring, web http.Handler, lim httpx.Limits, origin httpx.OriginPolicy,
	hosts httpx.HostPolicy, now func() time.Time) http.Handler {
	return evalserve.Handler(brain, eval, keys, web, lim, origin, hosts, now)
}

// configureRevocation applies the restart cutoff: every session issued
// before this start is revoked, with or without a revocation file. With a
// file the revocations and cutoffs of this run are durable, and sessions
// survive a clean restart only under a matching root-owned witness
// (--session-witness). A missing, empty or unbound store refuses startup
// unless --reset-sessions.
func configureRevocation(keys *authz.Keyring, file string, start time.Time, o authz.StoreOptions) error {
	if file == "" {
		keys.RetireAt(start)

		return keys.SetNotBefore(start)
	}

	return keys.OpenStore(file, start, o)
}

func serve(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bundleDir := fs.String("bundle", "", "ODYS bundle directory")
	keyFile := fs.String("key-file", "", "session key file (0400/0600)")
	webDir := fs.String("web-dir", "", "built web application directory (required for SEALED_EXPORT; served from an immutable snapshot)")
	deployment := fs.String("deployment", "", "absolute root-owned deployment trust directory (odys.deployment.v1); required for SEALED_EXPORT")
	addr := fs.String("addr", "127.0.0.2:8741", "listen address (loopback only unless --allow-non-loopback); its own host, never the Brain server's: cookies ignore ports")
	allowSynthetic := fs.Bool("allow-synthetic", false, "serve a SYNTHETIC_TEST bundle (labeled in every response)")
	allowRemote := fs.Bool("allow-non-loopback", false, "allow a non-loopback bind (only behind an authenticating TLS proxy; implies --cookie-secure)")
	cookieSecure := fs.Bool("cookie-secure", false, "Secure, __Host- prefixed session cookie (TLS deployments)")
	previousKey := fs.String("previous-key-file", "", "previous session key, accepted for verification only during a rotation")
	notBefore := fs.String("sessions-not-before", "", "revoke every session issued before this RFC3339 time")
	revocationFile := fs.String("revocation-file", "", "durable revocation store (0600, outside the bundle; odys.revocation-store.v1); every start revokes earlier sessions unless --session-witness vouches for the store")
	resetSessions := fs.Bool("reset-sessions", false, "create a fresh revocation store when it is missing, empty or unbound (every earlier session is revoked)")
	witness := fs.String("session-witness", "", "root-owned continuity witness written by `odys-eval-server witness` after a clean stop; a matching witness lets sessions survive this restart")
	externalOrigin := fs.String("external-origin", "", "trusted public origin behind a reverse proxy (scheme://host[:port]); required with --allow-non-loopback")
	peerOrigin := fs.String("peer-origin", defaultPeerOrigin, "the Brain-safe server's origin: it must not share this server's credential host (cookies ignore ports); in release mode it must equal the deployment's Brain origin")
	var lim httpx.Limits
	var policy string
	server.PolicyFlag(fs, &policy)
	var refusalCounts string
	server.RefusalFlag(fs, &refusalCounts)
	var memLimit int64
	httpx.LimitFlags(fs, &lim)
	server.MemoryFlag(fs, &memLimit)
	catalogue := fs.String("catalogue", "", "committed factory catalogue JSON (optional)")
	catalogueSums := fs.String("catalogue-sums", "", "SHA256SUMS that seals --catalogue")
	catalogueRepo := fs.String("catalogue-repo-path", "", "repository-relative display path of --catalogue")
	trustAnchor := fs.String("trust-anchor", "", "operator trust anchor (odys.trust-anchor.v1) for a synthetic bundle, held outside the bundle; in release mode the anchor is pinned by the deployment and this flag is refused")
	trustAnchorSHA := fs.String("trust-anchor-sha256", "", "pinned sha256 of --trust-anchor")
	var odys odysrec.Flags
	odys.Register(fs)
	evalRecords := fs.String("eval-records", "", "directory of odys.decision.evaluation.v1 records (evaluator-only); each is served only when its subject is a verified decision from --odys-records")
	scienceRecords := fs.String("science-records", "", "directory of episode science records (EPISODE-SCIENCE-STEP.json, Q1/Q2; evaluator-only); each episode row is served only when its episode has verified records from --odys-records")
	scorecards := fs.String("scorecards", "", "directory of evaluator scorecards (<run>/<episode>/SCORECARD.json and <run>/CAMPAIGN-SCORECARD.json from ops/factory/v2/decision_eval.py; evaluator-only); each episode scorecard is served only when its episode has verified records from --odys-records")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *scorecards != "" && !odys.Configured() {
		return errors.New("--scorecards needs --odys-records: a scorecard is served only beside the verified records of its episode")
	}
	if *scienceRecords != "" && !odys.Configured() {
		return errors.New("--science-records needs --odys-records: a Q1/Q2 verdict is served only beside the verified records of its episode")
	}
	if *evalRecords != "" && !odys.Configured() {
		return errors.New("--eval-records needs --odys-records: an evaluation is served only beside the verified decision it scores")
	}
	if *bundleDir == "" || *keyFile == "" {
		return errors.New("--bundle and --key-file are required")
	}
	server.ApplyMemoryLimit(memLimit)
	origin := httpx.OriginPolicy{}
	var err error
	switch {
	case *externalOrigin != "":
		if origin, err = httpx.ParseExternalOrigin(*externalOrigin); err != nil {
			return err
		}
	case *allowRemote:
		return errors.New("--allow-non-loopback requires --external-origin: the trusted public origin is configured, never taken from forwarded headers")
	}
	// Sessions are configured once the SEALED_EXPORT custody self-test has
	// vouched for the key file (evalserve opens the key through this, after
	// custody and before any partition content is read).
	if *witness != "" && *revocationFile == "" {
		return errors.New("--session-witness needs --revocation-file")
	}
	openKeys := func() (*authz.Keyring, error) {
		keys, err := authz.LoadKey(*keyFile)
		if err != nil {
			return nil, err
		}
		keys.Secure = *cookieSecure || *allowRemote || origin.Secure()
		// the previous key is loaded before the store so that its rotation
		// instant is recorded (or found) there
		if *previousKey != "" {
			if err := keys.AddVerifyOnly(*previousKey); err != nil {
				return nil, err
			}
		}
		if err := configureRevocation(keys, *revocationFile, time.Now(), authz.StoreOptions{Reset: *resetSessions, Witness: *witness}); err != nil {
			return nil, err
		}
		switch r := keys.CutoffReason(); {
		case *revocationFile == "":
			log.Printf("odys-eval-server: sessions issued before this start are revoked (no revocation store)")
		case r != "":
			log.Printf("odys-eval-server: sessions issued before this start are revoked (%s)", r)
		default:
			log.Printf("odys-eval-server: sessions continued under the witness %s", *witness)
		}
		if *notBefore != "" {
			t, err := time.Parse(time.RFC3339, *notBefore)
			if err != nil {
				return nil, fmt.Errorf("--sessions-not-before: %w", err)
			}
			if err := keys.SetNotBefore(t); err != nil {
				return nil, err
			}
		}

		return keys, nil
	}
	// Custody and the release authority are decided and verified before
	// any partition content is read or anything is served (evalserve). In
	// release mode the approval anchor is the deployment's: the flags are
	// refused.
	p, err := evalserve.Prepare(context.Background(), evalserve.Config{BundleDir: *bundleDir, WebDir: *webDir, DeploymentDir: *deployment,
		KeyFile: *keyFile, AllowSynthetic: *allowSynthetic, AllowNonLoopback: *allowRemote, ExternalOrigin: *externalOrigin,
		TrustAnchorPath: *trustAnchor, TrustAnchorSHA256: *trustAnchorSHA, IsolationPolicy: policy, Catalogue: *catalogue,
		CatalogueSums: *catalogueSums, CatalogueRepoPath: *catalogueRepo, OpenKeys: openKeys, Now: time.Now, Logf: log.Printf})
	if err != nil {
		return err
	}
	keys, eval := p.Keys, p.Eval
	if p.ODYS != nil {
		if odys.Configured() || *evalRecords != "" || *scienceRecords != "" || *scorecards != "" {
			return errors.New("the bundle binds its own ODYS records (FACTORY_V2_EPISODE): --odys-records, --replay-index, --governance, --eval-records, --science-records and --scorecards are refused")
		}
		log.Printf("odys-eval-server: bundle-bound ODYS records: %s", p.ODYS.Summary())
	}
	if odys.Configured() {
		set, err := odys.Load(p.Release, *allowSynthetic)
		if err != nil {
			return err
		}
		reg := providers.Default()
		reg.ODYS = set
		p.Brain.SetProviders(reg)
		log.Printf("odys-eval-server: %s", set.Summary())
		for _, l := range set.RefusalLog() {
			log.Printf("odys-eval-server: %s", l)
		}
		if *evalRecords != "" {
			ev, err := evalplane.LoadEvaluations(*evalRecords, set.DecisionSeal)
			if err != nil {
				return err
			}
			eval.SetEvaluationFiles(ev)
			log.Printf("odys-eval-server: %d decision evaluations served, %d refused", len(ev.Set().Evaluations), len(ev.Set().Refusals))
		}
		if *scienceRecords != "" {
			sc, err := evalplane.LoadScience(*scienceRecords, set.EpisodeState)
			if err != nil {
				return err
			}
			eval.SetScienceFiles(sc)
			log.Printf("odys-eval-server: %d episode science step(s) served, %d refusal(s)", len(sc.Set().Steps), len(sc.Set().Refusals))
		}
		if *scorecards != "" {
			sc, err := evalplane.LoadScorecards(*scorecards, set.EpisodeState)
			if err != nil {
				return err
			}
			eval.SetScorecardFiles(sc)
			log.Printf("odys-eval-server: %d episode scorecard(s) and %d campaign scorecard(s) served, %d refusal(s)",
				len(sc.Set().Episodes), len(sc.Set().Campaigns), len(sc.Set().Refusals))
		}
	}
	// In release mode p.Handler applies the verified deployment's https
	// evaluator origin to auth POSTs and the Secure __Host- cookie mode,
	// whatever the flags carried (evalserve.Prepared.Handler, CC-4).
	ln, err := httpx.Listen(*addr, *allowRemote && !p.Release)
	if err != nil {
		return err
	}
	// the only Host answered: the deployment's evaluator origin in release
	// mode, else the configured public origin, else the address actually
	// bound; never localhost or any other alias
	public := httpx.ListenerOrigin(ln)
	switch {
	case p.Release:
		public = p.Origin
	case origin.External != "":
		public = origin.External
	}
	hosts, err := httpx.NewHostPolicy(public)
	if err != nil {
		_ = ln.Close()
		return err
	}
	// the two servers never share a credential host (H-2 B-1): the peer is
	// the deployment's Brain origin in release mode, else --peer-origin
	if err := peerCheck(public, *peerOrigin, p.PeerOrigin); err != nil {
		_ = ln.Close()
		return err
	}
	stopCounts, err := server.StartRefusalCounts(refusalCounts, "eval", 10*time.Second)
	if err != nil {
		_ = ln.Close()
		return err
	}
	defer stopCounts()
	log.Printf("odys-eval-server: bundle %s (%s) on http://%s, answering Host of %s only", eval.BundleID[:16], eval.Descriptor.BundleKind, ln.Addr(), hosts.Origins()[0])

	srv := httpx.Server(p.Handler(keys, lim, origin, hosts, time.Now))
	// a file-size limit must surface as a write error (and a refused
	// sign-out), never kill the server mid-write
	signal.Ignore(syscall.SIGXFSZ)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	if err := lifecycle(srv, ln, keys, stop, shutdownTimeout, time.Now); err != nil {
		return err
	}
	log.Printf("odys-eval-server: stopped cleanly")

	return nil
}

// shutdownTimeout bounds the drain of in-flight requests on a signal.
const shutdownTimeout = 10 * time.Second

// httpServer is the part of *http.Server the lifecycle drives.
type httpServer interface {
	Serve(net.Listener) error
	Shutdown(context.Context) error
	Close() error
}

// lifecycle serves until a stop signal, then drains. Only a complete drain
// (every request finished, so no revocation can still be in flight) closes
// the revocation store cleanly. A drain that times out, and any end of
// serving that was not asked for, close it uncleanly: no clean-shutdown
// record, so the next start revokes every earlier session, and a request
// still running is refused any further persistence (Keyring.Revoke).
func lifecycle(srv httpServer, ln net.Listener, keys *authz.Keyring, stop <-chan os.Signal, drain time.Duration, now func() time.Time) error {
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	select {
	case err := <-served:
		cerr := keys.CloseUnclean(now())

		return errors.Join(fmt.Errorf("serving ended unexpectedly (unclean: the next start revokes earlier sessions): %w", err), cerr)
	case sig := <-stop:
		ctx, cancel := context.WithTimeout(context.Background(), drain)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
			cerr := keys.CloseUnclean(now())

			return errors.Join(fmt.Errorf("shutdown on %v did not drain in-flight requests (unclean: the next start revokes earlier sessions): %w", sig, err), cerr)
		}
		if err := keys.Close(now()); err != nil {
			return fmt.Errorf("shutdown on %v: clean-shutdown record not persisted (the next start revokes earlier sessions): %w", sig, err)
		}
		log.Printf("odys-eval-server: drained on %v", sig)

		return nil
	}
}

// keyPathOK refuses a session key file that is not an absolute path, lies
// inside a git checkout, or sits under a directory writable by group or
// others (a shared temporary directory): the same rule odys-release and
// odys-approve apply to their keys (F-3). Nothing is created or repaired.
func keyPathOK(p string) error {
	if p == "" {
		return errors.New("--key-file is required")
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("--key-file %q must be an absolute path", p)
	}
	if insideGit(p) {
		return fmt.Errorf("%s lies inside a git checkout; session keys never enter a repository", p)
	}
	fi, err := os.Lstat(filepath.Dir(p))
	if err != nil {
		return fmt.Errorf("--key-file: %v", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%s: the key's directory must be a real directory", filepath.Dir(p))
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s: the key's directory must not be writable by group or others", filepath.Dir(p))
	}

	return nil
}

// insideGit reports whether p's nearest existing ancestor (resolved
// physically) lies inside a git checkout.
func insideGit(p string) bool {
	d := filepath.Dir(p)
	for {
		if _, err := os.Lstat(d); err == nil {
			break
		}
		if parent := filepath.Dir(d); parent != d {
			d = parent
			continue
		}

		return true
	}
	real, err := filepath.EvalSymlinks(d)
	if err != nil {
		return true
	}
	for d := real; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}
