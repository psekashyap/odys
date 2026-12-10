// Command odys-brain-server serves the Brain-safe plane of one ODYS bundle
// and the web application. It opens only <bundle>/brain (through os.Root),
// has no evaluator route, no session key and no evaluator import (pinned by
// internal/boundary_test.go), and binds loopback unless told otherwise.
//
// A SEALED_EXPORT bundle is served only under the release the root-owned
// deployment configuration (--deployment) pins, verified with
// release.Production() and the kernel's view of this process's identity,
// and only while that authority stays valid (internal/brainserve).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainserve"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/server"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// defaultPeerOrigin is the evaluator server's default origin.
const defaultPeerOrigin = "http://127.0.0.2:8741"

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "odys-brain-server:", err)
		os.Exit(1)
	}
}

// Handler builds the complete Brain server handler without the release
// gate (used by tests of synthetic bundles).
func Handler(store *brainplane.Store, web http.Handler, lim httpx.Limits, hosts httpx.HostPolicy) http.Handler {
	return brainserve.Handler(store, web, lim, hosts)
}

// approvalsRootEnv names the one approvals root (factory/connector/approvals.py ROOT_ENV).
const approvalsRootEnv = "ODYS_APPROVALS_DIR"

// incidentReportsEnv names the reports directory of the post-seal output
// being served (<post-seal dir>/reports, apps/odys-reports).
const incidentReportsEnv = "ODYS_INCIDENT_REPORTS"

func run(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("odys-brain-server", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bundleDir := fs.String("bundle", "", "ODYS bundle directory (only its brain/ partition is opened)")
	webDir := fs.String("web-dir", "", "built web application directory (required for SEALED_EXPORT; served from an immutable snapshot)")
	deployment := fs.String("deployment", "", "absolute root-owned deployment trust directory (odys.deployment.v1); required for SEALED_EXPORT")
	addr := fs.String("addr", "127.0.0.1:8740", "listen address (loopback only unless --allow-non-loopback)")
	allowSynthetic := fs.Bool("allow-synthetic", false, "serve a SYNTHETIC_TEST bundle (labeled in every response)")
	allowRemote := fs.Bool("allow-non-loopback", false, "allow a non-loopback bind for a synthetic bundle (only behind an authenticating proxy; requires --external-origin); refused in release mode")
	externalOrigin := fs.String("external-origin", "", "public origin (scheme://host[:port]) behind a reverse proxy: the only Host served; in release mode it must equal the deployment's Brain origin")
	peerOrigin := fs.String("peer-origin", defaultPeerOrigin, "the evaluator server's origin: it must not share this server's credential host (cookies ignore ports); in release mode it must equal the deployment's evaluator origin")
	requireIsolation := fs.Bool("require-os-isolation", false, "refuse to start unless OS isolation holds (always on for SEALED_EXPORT)")
	remPolicy := fs.String("remediation-policy", os.Getenv("ODYS_REMEDIATION_POLICY"), "the remediation policy file (odys.remediation-policy.v1): the TTL and cooldown of the action a live decision selected, shown beside it (default $ODYS_REMEDIATION_POLICY)")
	liveLane := fs.String("live-lane", os.Getenv("ODYS_LIVE_LANE"), "the executor's live lane root (<local home>/live-lane, one directory per episode): the newest Brain-safe live view of an episode is measured per service on /api/v1/brain/odys/live/world (default $ODYS_LIVE_LANE); refused in release mode")
	liveObs := fs.String("live-observations", "", "odys-live-v1: a live observer output directory (LIVE-OBSERVER.jsonl) or the live root of a campaign (<post-seal dir>/live, one directory per episode written by the live loop; it may not exist yet when its parent does), served as LIVE_NOT_VERIFIED on /api/v1/brain/odys/live and read again at most every 5 s while an episode runs; an executed decision is labelled LIVE only from the verified --connector-state journal")
	liveOps := fs.String("live-operations", "", "odys.live-operation.v1: a governance.py operations output directory (LIVE-OPERATIONS.jsonl), served read-only as LIVE_NOT_VERIFIED on /api/v1/brain/odys/live-operations")
	liveOpsState := fs.String("live-operations-state", "", "absolute: a persistent governance state (<cluster home>/connector/governance); its odys.live-operation.v1 records are produced by `<--live-operations-producer> govern operations` into --live-operations-work at most every 15 s while the route is asked, verified like --live-operations and served LIVE_NOT_VERIFIED; refused in release mode and with --live-operations")
	liveOpsProducer := fs.String("live-operations-producer", "", "absolute path of the odys entry point that projects --live-operations-state (run as the OS user of this server)")
	liveOpsWork := fs.String("live-operations-work", "", "absolute: a private directory of this server where each produced projection is written (default: a new temporary directory)")
	incident := fs.String("incident-reports", "", "odys.incident-report.v1: a post-seal reports directory (<post-seal dir>/reports, default: $"+incidentReportsEnv+"), each report served on /api/v1/brain/odys/incident-reports/{decision id} in its decision's data state, only bound to that decision; refused in release mode")
	approvals := fs.String("approvals", "", "the one approvals root of HIGH remediation actions (default: $"+approvalsRootEnv+"; the root governance.py approvals-root prints: "+approvalsRootEnv+", else <local home>/connector/approvals): pending requests served LIVE on /api/v1/brain/odys/approvals; a request is decided by `./odys approve|deny <decision_hash>` as the OS user who runs it, or here with --approvals-writer; a root that does not exist yet holds no requests")
	approvalsWriter := fs.String("approvals-writer", "", "absolute path of the odys entry point: with --approval-token-file, approve/deny is served on this loopback server for this session, each decision written by `<writer> approve|deny <decision_hash> [--reason TEXT]` (the one approvals writer, as the OS user running this server); refused in release mode, with --allow-non-loopback and with --external-origin")
	approvalTokenFile := fs.String("approval-token-file", "", "absolute path: the random per-session token every approve/deny POST must carry (header "+brainplane.ApprovalTokenHeader+") is written here, mode 0600, for `./odys ui` to print the URL; never logged")
	selfTel := fs.String("self-telemetry", "", "odys.self-telemetry.v1: an ODYS self-telemetry directory (<run>/self-telemetry, SELF-TELEMETRY.json), served on /api/v1/brain/odys/self-telemetry in the data state it states (LIVE as LIVE_NOT_VERIFIED; SYNTHETIC only with --allow-synthetic); refused in release mode")
	connectorState := fs.String("connector-state", "", "the connector Engine state directory (AUDIT.jsonl, verified per request): its answers served LIVE on /api/v1/brain/odys/live-episode")
	var unreadable multi
	var odys odysrec.Flags
	odys.Register(fs)
	var lim httpx.Limits
	var policy string
	server.PolicyFlag(fs, &policy)
	var refusalCounts string
	server.RefusalFlag(fs, &refusalCounts)
	var memLimit int64
	httpx.LimitFlags(fs, &lim)
	server.MemoryFlag(fs, &memLimit)
	fs.Var(&unreadable, "assert-unreadable", "path the isolation self-test must find permission-denied, e.g. the evaluator session key (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *bundleDir == "" {
		return errors.New("--bundle is required")
	}
	if *allowRemote && *externalOrigin == "" {
		return errors.New("--allow-non-loopback requires --external-origin: the public origin is the only Host this server answers")
	}
	if *externalOrigin != "" {
		if _, err := httpx.NewHostPolicy(*externalOrigin); err != nil {
			return err
		}
	}
	server.ApplyMemoryLimit(memLimit)
	// Isolation and the release authority are decided and verified before
	// any partition content is read or anything is served (brainserve).
	p, err := brainserve.Prepare(context.Background(), brainserve.Config{BundleDir: *bundleDir, WebDir: *webDir, DeploymentDir: *deployment,
		AllowSynthetic: *allowSynthetic, AllowNonLoopback: *allowRemote, ExternalOrigin: *externalOrigin,
		RequireIsolation: *requireIsolation, AssertUnreadable: unreadable, IsolationPolicy: policy, Logf: log.Printf})
	if err != nil {
		return err
	}
	if p.ODYS != nil {
		if odys.Configured() {
			return errors.New("the bundle binds its own ODYS records (FACTORY_V2_EPISODE): --odys-records, --replay-index and --governance are refused")
		}
		log.Printf("odys-brain-server: bundle-bound ODYS records: %s", p.ODYS.Summary())
	}
	if odys.Configured() {
		set, err := odys.Load(p.Release, *allowSynthetic)
		if err != nil {
			return err
		}
		reg := providers.Default()
		reg.ODYS = set
		p.Store.SetProviders(reg)
		log.Printf("odys-brain-server: %s", set.Summary())
		for _, l := range set.RefusalLog() {
			log.Printf("odys-brain-server: %s", l)
		}
	}
	l, err := liveObservations(*liveObs, p.Release)
	if err != nil {
		return err
	}
	if l != nil {
		p.Store.SetLiveObservations(l)
	}
	if *liveLane != "" {
		if p.Release {
			return errors.New("--live-lane is refused in release mode")
		}
		if !filepath.IsAbs(*liveLane) {
			return errors.New("--live-lane must be an absolute path")
		}
		p.Store.SetLiveLane(*liveLane)
	}
	if *remPolicy != "" && filepath.IsAbs(*remPolicy) {
		p.Store.SetRemediationPolicy(*remPolicy)
	}
	ops, err := liveOperations(liveOpsConfig{static: *liveOps, state: *liveOpsState, producer: *liveOpsProducer, work: *liveOpsWork, release: p.Release})
	if err != nil {
		return err
	}
	if ops != nil {
		p.Store.SetLiveOperationsSource(ops)
	}
	if *selfTel != "" {
		if p.Release {
			return errors.New("--self-telemetry is refused in release mode")
		}
		t, state, err := odysrec.LoadSelfTelemetry(*selfTel)
		if err != nil {
			return err
		}
		if state == "SYNTHETIC" && !*allowSynthetic {
			return errors.New("--self-telemetry: a SYNTHETIC record needs --allow-synthetic")
		}
		p.Store.SetSelfTelemetry(t, state)
		log.Printf("odys-brain-server: self telemetry of %d episodes served (%s)", t.Episodes, state)
	}
	ir, err := incidentReports(*incident, p.Release, os.Getenv)
	if err != nil {
		return err
	}
	if ir != nil {
		p.Store.SetIncidentReports(ir)
	}
	lr, err := liveRemediation(*approvals, *connectorState, p.Release, os.Getenv)
	if err != nil {
		return err
	}
	if lr != nil {
		p.Store.SetLiveRemediation(lr)
	}
	ln, err := httpx.Listen(*addr, *allowRemote && !p.Release)
	if err != nil {
		return err
	}
	if err := enableDecisions(lr, decisionsConfig{writer: *approvalsWriter, tokenFile: *approvalTokenFile, release: p.Release,
		allowRemote: *allowRemote, externalOrigin: *externalOrigin}, ln); err != nil {
		_ = ln.Close()
		return err
	}
	public := httpx.ListenerOrigin(ln)
	switch {
	case p.Release:
		public = p.Origin
	case *externalOrigin != "":
		public = *externalOrigin
	}
	hosts, err := httpx.NewHostPolicy(public)
	if err != nil {
		return err
	}
	// the two servers never share a credential host (H-2 B-1): the peer is
	// the deployment's evaluator origin in release mode, else --peer-origin
	if err := peerCheck(public, *peerOrigin, p.PeerOrigin); err != nil {
		_ = ln.Close()
		return err
	}
	stopCounts, err := server.StartRefusalCounts(refusalCounts, "brain", 10*time.Second)
	if err != nil {
		_ = ln.Close()
		return err
	}
	defer stopCounts()
	log.Printf("odys-brain-server: bundle %s (%s) on http://%s, answering Host of %s only", p.Store.BundleID[:16], p.Store.Kind, ln.Addr(), hosts.Origins()[0])

	return httpx.Server(p.Handler(lim, hosts)).Serve(ln)
}

// liveRescan is how often the live records are read again while asked for.
const liveRescan = 5 * time.Second

// liveObservations opens --live-observations (nil when not given; refused
// in release mode): an observer output or a campaign's live root, read
// again at most every liveRescan.
func liveObservations(dir string, release bool) (*brainplane.LiveObservations, error) {
	if dir == "" {
		return nil, nil
	}
	if release {
		return nil, errors.New("--live-observations is refused in release mode")
	}
	l, err := brainplane.OpenLiveObservations(brainplane.LiveObservationsConfig{Dir: dir, Rescan: liveRescan})
	if err != nil {
		return nil, err
	}
	log.Printf("odys-brain-server: %d live observations of %d episodes served (LIVE_NOT_VERIFIED), %d refused; read again at most every %s",
		len(l.Set().Observations), len(l.Set().Episodes), len(l.Set().Refusals), liveRescan)

	return l, nil
}

type liveOpsConfig struct {
	static, state, producer, work string
	release                       bool
}

// liveOperations configures the live operations: a fixed --live-operations
// output, or the records of a persistent governance state produced while
// the route is asked (--live-operations-state with its producer). nil when
// neither is given; both are refused in release mode, and together.
func liveOperations(c liveOpsConfig) (brainplane.LiveOperationsSource, error) {
	if c.static == "" && c.state == "" {
		if c.producer != "" || c.work != "" {
			return nil, errors.New("--live-operations-producer and --live-operations-work need --live-operations-state")
		}
		return nil, nil
	}
	switch {
	case c.release:
		return nil, errors.New("--live-operations and --live-operations-state are refused in release mode")
	case c.static != "" && c.state != "":
		return nil, errors.New("--live-operations and --live-operations-state are exclusive: one source of live operations")
	case c.static != "":
		ops, err := odysrec.LoadLiveOperations(c.static)
		if err != nil {
			return nil, err
		}
		log.Printf("odys-brain-server: %d live operations served (LIVE_NOT_VERIFIED), %d refused", len(ops.Operations), len(ops.Refusals))
		return fixedOperations{&ops}, nil
	case c.producer == "":
		return nil, errors.New("--live-operations-state needs --live-operations-producer (the odys entry point)")
	}
	work := c.work
	if work == "" {
		d, err := os.MkdirTemp("", "odys-live-operations-")
		if err != nil {
			return nil, err
		}
		work = d
	}
	p, err := newOpsProducer(c.producer, c.state, work)
	if err != nil {
		return nil, err
	}
	// the first projection before the server answers, so that a page opened at once shows them
	if _, err := p.Current(); err != nil && !errors.Is(err, brainplane.ErrLiveOperationsNotYet) {
		return nil, err
	}
	p.wait()
	log.Printf("odys-brain-server: live operations of the governance state %q produced by %q, verified and served (LIVE_NOT_VERIFIED); refreshed at most every %s", c.state, c.producer, p.every)

	return p, nil
}

type fixedOperations struct{ set *providers.LiveOperationSet }

func (f fixedOperations) Current() (*providers.LiveOperationSet, error) { return f.set, nil }

// incidentReports loads the incident reports (--incident-reports, else
// $ODYS_INCIDENT_REPORTS). A directory the environment names that does not
// exist yet holds no reports (a post-seal output without reports); a named
// one must exist. nil when neither is set; refused in release mode, where the
// environment is not read.
func incidentReports(dir string, release bool, getenv func(string) string) (*providers.IncidentReports, error) {
	fromEnv := false
	if dir == "" && !release {
		dir, fromEnv = getenv(incidentReportsEnv), true
	}
	if dir == "" {
		return nil, nil
	}
	if release {
		return nil, errors.New("--incident-reports is refused in release mode")
	}
	if _, err := os.Lstat(dir); fromEnv && errors.Is(err, os.ErrNotExist) {
		log.Printf("odys-brain-server: no incident reports yet in %q", dir)
		return &providers.IncidentReports{Reports: map[string]providers.IncidentReport{}, Refusals: []providers.IncidentReportRefusal{}}, nil
	}
	set, err := odysrec.LoadIncidentReports(dir)
	if err != nil {
		return nil, err
	}
	log.Printf("odys-brain-server: %d incident reports served, %d refused", len(set.Reports), len(set.Refusals))

	return &set, nil
}

// liveRemediation is the live remediation state: the approvals
// root (--approvals, else $ODYS_APPROVALS_DIR, the root governance and the
// connector Engine use; absolute, and it may not exist yet: a fresh host has
// no requests) and the connector state (--connector-state). nil when
// neither is configured; both are refused in release mode.
func liveRemediation(approvals, connectorState string, release bool, getenv func(string) string) (*brainplane.LiveRemediation, error) {
	if approvals == "" && !release {
		approvals = getenv(approvalsRootEnv)
	}
	if approvals == "" && connectorState == "" {
		return nil, nil
	}
	if release {
		return nil, errors.New("--approvals and --connector-state are refused in release mode")
	}
	lr, err := brainplane.NewLiveRemediation(brainplane.LiveRemediationConfig{ApprovalsDir: approvals, ConnectorState: connectorState})
	if err != nil {
		return nil, err
	}
	log.Printf("odys-brain-server: live remediation state served (LIVE): approvals %q, connector state %q", approvals, connectorState)

	return lr, nil
}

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
