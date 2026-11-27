// Command arena-factory-production is the D7F4_CONTINUOUS_PRODUCTION_V1
// operator tool.
//
// Offline (no cluster, no episode, no world):
//
//	authority                                     print the sealed authority identity and epoch template
//	epoch-preview -generator-sha S -image-repository R -image-digest D -through N -out DIR [-params F -params-sha S]
//	epoch-verify  -dir DIR -through N -generator-sha S -image-repository R -image-digest D [-params F -params-sha S]
//	dryrun        -root DIR -slots N              the controller over the offline Sim in a new scratch DIR
//	status        -root DIR [-mode LIVE|DRY_RUN]  ledger-derived state, read-only
//	snapshot      -root DIR -out DIR -id ID [-mode M]
//	leakcheck-archives -archive-root DIR [-archive-root DIR ...]   read-only leak/allowlist/shape audit of finalized archives
//	gatea-plan    -family F -target FILE -receipts DIR -out FILE
//	gatea-calibrate -plan FILE -results FILE -cleanup FILE -gate-sha S -generator-sha S -cluster-uid U -kube-context C -out FILE
//	gatea-seal    -calibration FILE [-calibration FILE ...] -gate-sha S -generator-sha S -cluster-uid U -kube-context C -sealed-by NAME -out FILE
//
// Read-only live:
//
//	check -config F                               host/cluster preflight with the production floors
//	watch -config F [-once] [-interval D]         observational watchdog (never restarts, kills or deletes)
//
// LIVE (separately authorized human steps; not used offline):
//
//	run    -config F -authorization A -authorization-sha S -authorized-by NAME
//	resume -config F -resolution R -resolution-sha S -resolved-by NAME
//	gatea-run -plan FILE -gate BIN -kube-context C -work DIR -registry-config F -registry-config-sha S -live -i-am-the-operator NAME
//
// Day 9 (D9_MULTISEED_PILOT_V1, LW-1): d9-check, d9-status, d9-gatea, d9-run
// and d9-resume (day9_lw1.go). They never use the D7 authority above.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/gatea"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/snapshot"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// RunConfigSchema names the live controller configuration (not an
// authorization).
const RunConfigSchema = "arena.factory.production-run-config.v1"

// RunConfig is the live controller configuration.
type RunConfig struct {
	Schema            string                        `json:"schema"`
	Root              string                        `json:"root"`
	Runtime           production.Runtime            `json:"runtime"`
	ParamsPath        string                        `json:"sealed_parameters_path"`
	ParamsSHA256      string                        `json:"sealed_parameters_sha256"`
	Binaries          productionrun.Binaries        `json:"binaries"`
	Authority         canary.Authority              `json:"authority"`
	Host              campaignrun.HostProbeConfig   `json:"host"`
	Reference         factory.ReferenceSetSelection `json:"reference"`
	ReceiptDir        string                        `json:"receipt_dir"`
	WatchStallSeconds int                           `json:"watch_stall_seconds"`
}

// protectedPrefixes may never be a production, preview or dry-run output.
var protectedPrefixes = []string{
	"/home/odys/arena-day7-state/factory-v4-g1-g36-corpus-freeze-v1",
	"/home/odys/arena-day7-state/factory-v4-campaign-16vcpu-v1",
	productionrun.Day7BRoot,
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "arena-factory-production: %v\n", err)
		os.Exit(3)
	}
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func sha(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

func encode(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)

	return buf.Bytes()
}

func readJSON(path string, v any) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	return raw, dec.Decode(v)
}

// newDir creates dir, which must be absolute, clean, new and outside every
// protected root.
func newDir(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("%q must be an absolute clean path", dir)
	}
	for _, p := range protectedPrefixes {
		if dir == p || strings.HasPrefix(dir, p+"/") {
			return fmt.Errorf("refused: %s is inside protected root %s", dir, p)
		}
	}
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists: output directories are created new", dir)
	}

	return os.MkdirAll(dir, 0o755)
}

// writeEvidence writes authoritative Gate-A evidence with
// gatea.EncodeEvidence: the stored bytes are the hashed bytes. The indenting
// encode() would rewrite embedded raw receipts and break their hashes.
func writeEvidence(path string, v any) ([]byte, error) {
	raw, err := gatea.EncodeEvidence(v)
	if err != nil {
		return nil, err
	}

	return raw, writeOnce(path, raw)
}

func writeOnce(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()

		return err
	}

	return f.Close()
}

func loadParams(s production.Sealed, path, pin string) (*production.SealedParametersFile, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if sha(raw) != pin {
		return nil, fmt.Errorf("sealed parameters %s sha256 %s, pinned %s", path, sha(raw), pin)
	}
	p, err := production.DecodeSealedParameters(raw, s)
	if err != nil {
		return nil, err
	}

	return &p, nil
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 1 {
		return errors.New("usage: arena-factory-production authority|epoch-preview|epoch-verify|dryrun|status|snapshot|leakcheck-archives|check|watch|run|resume|gatea-plan|gatea-run|gatea-calibrate|gatea-seal|d9-check|d9-status|d9-gatea|d9-run|d9-resume|qual-check|qual-status|qual-run ...")
	}
	// Day 9 (LW-1): its own flag set and configuration, before the D7 one.
	if strings.HasPrefix(args[0], "qual-") {
		return qualCommand(ctx, args, out)
	}
	if strings.HasPrefix(args[0], "d9-") {
		return d9Command(ctx, args, out)
	}
	fs := flag.NewFlagSet("arena-factory-production "+args[0], flag.ContinueOnError)
	genSHA := fs.String("generator-sha", "", "runtime generator SHA")
	imageRepo := fs.String("image-repository", "", "runtime image repository")
	imageDigest := fs.String("image-digest", "", "runtime image digest")
	through := fs.Int64("through", 1, "last epoch")
	outDir := fs.String("out", "", "output directory or file")
	dir := fs.String("dir", "", "epoch-verify: preview directory")
	paramsPath := fs.String("params", "", "sealed Gate-A parameters")
	paramsSHA := fs.String("params-sha", "", "sealed parameters SHA-256")
	root := fs.String("root", "", "production (or dry-run) root")
	mode := fs.String("mode", productionrun.ModeLive, "ledger mode")
	slots := fs.Int("slots", 48, "dryrun: slots")
	id := fs.String("id", "", "snapshot id")
	configPath := fs.String("config", "", "run configuration")
	authPath := fs.String("authorization", "", "run: human authorization")
	authSHA := fs.String("authorization-sha", "", "run: pinned authorization SHA-256")
	authorizedBy := fs.String("authorized-by", "", "run: the human starting the production")
	resolution := fs.String("resolution", "", "resume: human resolution")
	resolutionSHA := fs.String("resolution-sha", "", "resume: pinned resolution SHA-256")
	resolvedBy := fs.String("resolved-by", "", "resume: the human resolving the stop")
	once := fs.Bool("once", false, "watch: one observation")
	interval := fs.Duration("interval", 60*time.Second, "watch: interval")
	family := fs.String("family", "", "gatea: fault family")
	targetPath := fs.String("target", "", "gatea-plan: qualification target file")
	receipts := fs.String("receipts", "", "gatea-plan: receipt root")
	planPath := fs.String("plan", "", "gatea: ladder plan")
	resultsPath := fs.String("results", "", "gatea-calibrate: rung results")
	cleanupPath := fs.String("cleanup", "", "gatea-calibrate: zero-world cleanup proof")
	gate := fs.String("gate", "", "gatea-run: arena-gate binary")
	kubeContext := fs.String("kube-context", "", "gatea: kube context")
	work := fs.String("work", "", "gatea-run: work directory")
	gateSHA := fs.String("gate-sha", "", "gatea: arena-gate SHA-256")
	clusterUID := fs.String("cluster-uid", "", "gatea: cluster uid")
	sealedBy := fs.String("sealed-by", "", "gatea-seal: the human sealing")
	liveFlag := fs.Bool("live", false, "gatea-run: acknowledge a LIVE Gate-A run")
	operator := fs.String("i-am-the-operator", "", "gatea-run: the operator")
	registryConfig := fs.String("registry-config", "", "gatea-run: sealed Gate-A run configuration (D9-010)")
	registryConfigSHA := fs.String("registry-config-sha", "", "gatea-run: pinned run configuration SHA-256")
	var archiveRoots, calibrations multi
	fs.Var(&archiveRoots, "archive-root", "leakcheck-archives: archive root (repeatable)")
	fs.Var(&calibrations, "calibration", "gatea-seal: calibration file (repeatable)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	s, err := production.Load()
	if err != nil {
		return err
	}
	rt := production.Runtime{GeneratorSHA: *genSHA, ArenaImageRepository: *imageRepo, ArenaImageDigest: *imageDigest}
	build := gatea.Build{ArenaGateSHA256: *gateSHA, GeneratorSHA: *genSHA, KubeContext: *kubeContext, ClusterUID: *clusterUID}

	switch args[0] {
	case "authority":
		tpl, _ := s.Authority.Template(1)
		_, _ = out.Write(encode(map[string]any{"campaign_id": s.Authority.CampaignID, "production_authority_sha256": s.SHA256,
			"selector_version": production.SelectorVersion, "epoch_size": production.EpochSize, "healthy_slots": production.HealthySlots,
			"controlled_fault_slots": production.FaultSlots, "base_corpus_worlds": len(s.Base), "epoch_1_template": tpl}))

		return nil
	case "epoch-preview":
		return epochPreview(out, s, rt, *paramsPath, *paramsSHA, *through, *outDir)
	case "epoch-verify":
		return epochVerify(out, s, rt, *paramsPath, *paramsSHA, *through, *dir)
	case "dryrun":
		return dryrun(ctx, out, s, *root, *slots)
	case "status":
		st, l, err := productionrun.Status(*root, *mode)
		if err != nil {
			return err
		}
		_, _ = out.Write(encode(map[string]any{"next_sequence": st.NextSequence(), "last_closed": st.LastClosed(), "epochs_sealed": len(st.Epochs),
			"aborted": st.Aborted, "terminated": st.Terminated, "unresolved": st.Unresolved, "unresolved_stop_ledger_seq": st.UnresolvedLedgerSeq,
			"replay_stop": st.ReplayStop, "gate_a_credentials_rejected": st.CredentialsRejected, "in_flight": st.InFlight() != nil,
			"ledger_entries": l.Len(), "ledger_segments": l.Segment(), "ledger_head_sha256": l.HeadSHA256()}))

		return nil
	case "snapshot":
		res, err := snapshot.Build(snapshot.Config{ProductionRoot: *root, Mode: *mode, OutRoot: *outDir, Sealed: s, ID: *id})
		_, _ = out.Write(encode(map[string]any{"published": res.Published, "dir": res.Dir, "evaluator_truth_leak_count": res.Record.EvaluatorTruthLeakCount,
			"sentinel_self_test": res.Record.SentinelSelfTest, "through_sequence": res.Record.ThroughSequence, "stats": res.Record.Stats}))

		return err
	case "leakcheck-archives":
		return leakcheckArchives(out, s, archiveRoots)
	case "check":
		return check(ctx, out, s, *configPath)
	case "watch":
		return watch(ctx, out, s, *configPath, *once, *interval)
	case "run":
		return live(ctx, out, s, *configPath, *authPath, *authSHA, *authorizedBy)
	case "resume":
		rc, c, err := liveController(s, *configPath)
		if err != nil {
			return err
		}
		_ = rc
		if err := c.Resume(*resolution, *resolutionSHA, *resolvedBy); err != nil {
			return err
		}
		fmt.Fprintln(out, "production\tRESUME_RECORDED")

		return nil
	case "gatea-plan":
		var t gatea.QualificationTarget
		if _, err := readJSON(*targetPath, &t); err != nil {
			return fmt.Errorf("target: %w", err)
		}
		p, err := gatea.BuildPlan(s, *family, t, *receipts)
		if err != nil {
			return err
		}
		raw, err := writeEvidence(*outDir, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "gatea\tPLAN\t%s\trungs=%d\tsha256=%s\n", p.Family, len(p.Rungs), sha(raw))

		return nil
	case "gatea-run":
		if !*liveFlag || *operator == "" {
			return errors.New("gatea-run is LIVE: it needs -live and -i-am-the-operator (a separately authorized human step)")
		}
		var p gatea.Plan
		if _, err := readJSON(*planPath, &p); err != nil {
			return err
		}
		if err := os.MkdirAll(*work, 0o700); err != nil {
			return err
		}
		// D9-010: the attempt registry is named by a sealed (pinned) run
		// configuration, guarded to the Day 9 state root, and witnessed by
		// an external hash-chained ledger; never a compiled-in default.
		regCfg, err := loadGateARunConfig(*registryConfig, *registryConfigSHA)
		if err != nil {
			return err
		}
		observer := gatea.Observer{Kube: kubectl.ExecRunner{ContextName: *kubeContext, RequireExplicitContext: true}, HTTP: &http.Client{Timeout: 5 * time.Second}}
		results, err := runGateAWitnessed(ctx, regCfg, p, build, observer.Prober(60),
			gatea.ArenaGateQualifier(*gate, *kubeContext, *work), observer.Cleaner())
		if err != nil {
			return err
		}
		raw, err := writeEvidence(filepath.Join(*work, p.Family+"-RUNG-RESULTS.json"), results)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "gatea\tRUN\t%s\trungs_run=%d\tsha256=%s\n", p.Family, len(results), sha(raw))

		return nil
	case "gatea-cleanup-observe":
		var p gatea.Plan
		var results []gatea.RungResult
		if _, err := readJSON(*planPath, &p); err != nil {
			return err
		}
		if _, err := readJSON(*resultsPath, &results); err != nil {
			return err
		}
		if len(results) == 0 {
			return errors.New("no rung restoration evidence")
		}
		if err := p.Validate(); err != nil {
			return err
		}
		if *kubeContext != p.Target.Identity.Build.KubeContext {
			return errors.New("cleanup context differs from plan")
		}
		observer := gatea.Observer{Kube: kubectl.ExecRunner{ContextName: *kubeContext, RequireExplicitContext: true}}
		cleanup, err := observer.FinalCleanup(ctx, p, results[len(results)-1])
		if err != nil {
			return err
		}
		_, err = writeEvidence(*outDir, cleanup)

		return err
	case "gatea-calibrate":
		var p gatea.Plan
		var results []gatea.RungResult
		var cleanup gatea.CleanupProof
		if _, err := readJSON(*planPath, &p); err != nil {
			return err
		}
		if _, err := readJSON(*resultsPath, &results); err != nil {
			return err
		}
		if _, err := readJSON(*cleanupPath, &cleanup); err != nil {
			return err
		}
		cal, err := gatea.Calibrate(p, build, results, cleanup)
		if err != nil {
			return err
		}
		raw, err := writeEvidence(*outDir, cal)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "gatea\tCALIBRATION\t%s\tverdict=%s\tsha256=%s\n", cal.Family, cal.Verdict, sha(raw))

		return nil
	case "gatea-seal":
		var cals []gatea.Calibration
		raws := map[string][]byte{}
		for _, path := range calibrations {
			var c gatea.Calibration
			raw, err := readJSON(path, &c)
			if err != nil {
				return err
			}
			cals = append(cals, c)
			raws[c.Family] = raw
		}
		p, err := gatea.Seal(s, build, cals, raws, *sealedBy, time.Now())
		if err != nil {
			return err
		}
		raw, err := writeEvidence(*outDir, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "gatea\tSEALED\tfamilies=%d\tsha256=%s\n", len(p.Families), sha(raw))

		return nil
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func epochPreview(out io.Writer, s production.Sealed, rt production.Runtime, paramsPath, paramsSHA string, through int64, dir string) error {
	params, err := loadParams(s, paramsPath, paramsSHA)
	if err != nil {
		return err
	}
	if err := newDir(dir); err != nil {
		return err
	}
	l := production.Layout{Root: dir}
	prior := ""
	judge := production.WorldJudge{Authority: s.Authority, Runtime: rt}
	for e := int64(1); e <= through; e++ {
		sc, shaE, err := productionrun.SealEpoch(l, s, rt, params, e, prior, judge)
		if err != nil {
			return err
		}
		empty, faults := 0, 0
		for _, sl := range sc.Slots {
			if sl.Empty {
				empty++
			}
			if sl.Fault != nil {
				faults++
			}
		}
		fmt.Fprintf(out, "epoch\t%s\t%s\tP%06d-P%06d\tempty=%d\tfault_slots_selected=%d\tsha256=%s\n", sc.EpochID, sc.Status, sc.FirstSequence, sc.LastSequence, empty, faults, shaE)
		prior = shaE
	}

	return nil
}

func epochVerify(out io.Writer, s production.Sealed, rt production.Runtime, paramsPath, paramsSHA string, through int64, dir string) error {
	params, err := loadParams(s, paramsPath, paramsSHA)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "epoch-verify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	l, v := production.Layout{Root: dir}, production.Layout{Root: scratch}
	prior := ""
	judge := production.WorldJudge{Authority: s.Authority, Runtime: rt}
	for e := int64(1); e <= through; e++ {
		want, err := os.ReadFile(l.SchedulePath(e))
		if err != nil {
			return err
		}
		_, got, err := productionrun.SealEpoch(v, s, rt, params, e, prior, judge)
		if err != nil {
			return err
		}
		if got != sha(want) {
			return fmt.Errorf("E%04d re-derives to %s, the file is %s", e, got, sha(want))
		}
		fmt.Fprintf(out, "epoch\t%s\tREPLAY_IDENTICAL\tsha256=%s\n", production.EpochID(e), got)
		prior = got
	}

	return nil
}

// dryrun runs the controller over the offline Sim (fake judge-free: the
// real world generator is used for epoch sealing).
func dryrun(ctx context.Context, out io.Writer, s production.Sealed, root string, slots int) error {
	if slots < 1 {
		return errors.New("dryrun needs a positive -slots count")
	}
	if strings.Contains(root, "/arena-day7-state/") {
		return errors.New("refused: a dry-run root is scratch state, never under arena-day7-state")
	}
	if err := newDir(root); err != nil {
		return err
	}
	rt := production.Runtime{GeneratorSHA: strings.Repeat("0", 40), ArenaImageRepository: "dryrun.invalid/arena-runtime", ArenaImageDigest: "sha256:" + strings.Repeat("0", 64)}
	p := production.SealedParameters{Schema: production.SealedParametersSchema, CampaignID: production.CampaignID, AuthoritySHA256: s.SHA256,
		ArenaGateSHA256: strings.Repeat("1", 64), GeneratorSHA: rt.GeneratorSHA, KubeContext: "dryrun", ClusterUID: s.Authority.Cohort.KubeSystemUID, SealedBy: "DRY-RUN", SealedAt: time.Unix(0, 0).UTC()}
	recDir := filepath.Join(root, "dryrun-receipts")
	_ = os.MkdirAll(recDir, 0o700)
	receipts := map[string]string{}
	canonical := map[string]string{}
	gateBuild := qualification.BuildIdentity{ExecutableSHA256: p.ArenaGateSHA256, VCSRevision: rt.GeneratorSHA, GoVersion: "go1.22.12"}
	var families []string
	for _, f := range s.Authority.FaultFamilies {
		raw, err := productionrun.SimReceipt(f.ActuatorID, qualification.Binding{Build: gateBuild, Environment: qualification.EnvironmentIdentity{KubeContext: p.KubeContext, ClusterUID: p.ClusterUID}})
		if err != nil {
			return err
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return err
		}
		_ = os.WriteFile(filepath.Join(recDir, f.ActuatorID+".json"), raw, 0o400)
		receipts[f.ActuatorID] = sha(compact.Bytes())
		canonical[f.ActuatorID] = sha(raw)
		p.Families = append(p.Families, production.SealedFamily{Family: f.Family, ActuatorID: f.ActuatorID, Params: f.Ladder[0], ReceiptSHA256: receipts[f.ActuatorID], CalibrationSHA256: strings.Repeat("2", 64)})
		families = append(families, f.Family)
	}
	sortStrings(families)
	sortFamilies(p.Families)
	praw, _ := json.Marshal(p)
	params, err := production.DecodeSealedParameters(praw, s)
	if err != nil {
		return err
	}
	ca := canary.Authority{SourceManifestSHA256: strings.Repeat("4", 64), ArenaGateSHA256: strings.Repeat("1", 64), ArenaCtlSHA256: strings.Repeat("2", 64),
		RuntimeImageID: "sha256:" + strings.Repeat("5", 64), FrozenDatasets: map[string]map[string]string{"dataset-v1": {"SHA256SUMS": "a"}}}
	bins := productionrun.Binaries{ArenaGateSHA256: strings.Repeat("1", 64), ArenaCtlSHA256: strings.Repeat("2", 64), ArenaProductionSHA256: strings.Repeat("3", 64)}
	sim := productionrun.NewSim(s, rt, ca)
	auth := productionrun.Authorization{Schema: productionrun.AuthorizationSchema, Mode: productionrun.ModeDryRun, CampaignID: production.CampaignID,
		ProductionAuthoritySHA256: s.SHA256, Runtime: rt, Binaries: bins, SealedParametersSHA256: params.SHA256, GateAReceipts: receipts, QualificationReceipts: canonical,
		EpisodeModes: []factory.EpisodeMode{factory.EpisodeModeHealthy, factory.EpisodeModeControlledFault}, FaultFamilies: families,
		ControlledFaultSlotPolicy: production.SlotPolicyPause, CanaryReviewRef: "DRY-RUN-SIMULATED-REVIEW", QualificationMode: "NONE", FirstSequence: 1,
		AuthorizedBy: "DRY-RUN-SIMULATED-HUMAN", AuthorizedAt: time.Unix(0, 0).UTC()}
	araw := encode(auth)
	ctl := &productionrun.Controller{Cfg: productionrun.Config{Root: root, Mode: productionrun.ModeDryRun, Sealed: s, Runtime: rt, Params: &params, Binaries: bins,
		Canary: ca, Reference: factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty}, ReceiptDir: recDir, GateBuild: gateBuild, Disk: sim.Disk,
		PID: os.Getpid(), Host: "dryrun", Now: sim.Clock.Now, After: sim.After, StopAfter: slots}, Observer: sim, Runner: sim, Evidence: sim}
	res, err := ctl.Run(ctx, auth, sha(araw))
	if err != nil {
		return err
	}
	st, l, err := productionrun.Status(root, productionrun.ModeDryRun)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "dryrun\tclosed=%d\tnext=P%06d\tepochs=%d\tledger_entries=%d\tsegments=%d\thead=%s\n", len(res.Closed), st.NextSequence(), len(st.Epochs), l.Len(), l.Segment(), l.HeadSHA256())

	return nil
}

func sortStrings(xs []string) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}

func sortFamilies(xs []production.SealedFamily) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j].Family < xs[j-1].Family; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}

var episodeDir = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)

// leakcheckArchives audits finalized archives read-only: the brain-only
// export, the canonical allowlist, the evaluator vocabulary scan and the
// structural invariants (no truth values: these archives carry no
// production experiment truth).
func leakcheckArchives(out io.Writer, s production.Sealed, roots []string) error {
	vocab := snapshot.Vocabulary(s.Authority)
	inv := snapshot.StructuralInvariants{WindowSeconds: 720, StepSeconds: 15, SchemaVersion: "arena.brainview.v1"}
	total, leaks := 0, 0
	for _, r := range roots {
		entries, err := os.ReadDir(filepath.Join(r, "episodes"))
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !episodeDir.MatchString(e.Name()) {
				continue
			}
			exp, err := brainexport.ReadBrainView(r, e.Name())
			if err != nil {
				fmt.Fprintf(out, "leakcheck\t%s\tEXPORT_REFUSED\t%v\n", e.Name(), err)
				leaks++

				continue
			}
			found := snapshot.ScanBrainView(e.Name(), exp.Raw, nil, vocab)
			st, err := brainexport.StructureOf(exp.Raw)
			if err != nil {
				return err
			}
			found = append(found, snapshot.CheckStructure(e.Name(), st, inv)...)
			total++
			leaks += len(found)
			fmt.Fprintf(out, "leakcheck\t%s\tleaks=%d\twindow=%.0fs\tseries=%d\tsteps=%v\n", e.Name(), len(found), st.WindowSeconds, st.MetricSeries, st.SampleStepsSeconds)
			for _, l := range found {
				fmt.Fprintf(out, "leak\t%s\t%s\t%s\n", l.EpisodeID, l.Defense, l.Detail)
			}
		}
	}
	missed := snapshot.SelfTest(vocab)
	fmt.Fprintf(out, "LEAKCHECK_ARCHIVES=%d\nEVALUATOR_TRUTH_LEAK_COUNT=%d\nSENTINEL_SELF_TEST=%s\n", total, leaks, map[bool]string{true: "PASSED", false: "FAILED"}[len(missed) == 0])
	if leaks > 0 || len(missed) > 0 {
		return fmt.Errorf("leak check failed")
	}

	return nil
}

func loadRunConfig(s production.Sealed, path string) (RunConfig, *production.SealedParametersFile, error) {
	var rc RunConfig
	if _, err := readJSON(path, &rc); err != nil || rc.Schema != RunConfigSchema {
		return rc, nil, fmt.Errorf("config %s: schema %q: %v", path, rc.Schema, err)
	}
	params, err := loadParams(s, rc.ParamsPath, rc.ParamsSHA256)
	if err != nil {
		return rc, nil, err
	}
	for _, p := range protectedPrefixes {
		if rc.Root == p || strings.HasPrefix(rc.Root, p+"/") {
			return rc, nil, fmt.Errorf("refused: production root %s is inside protected root %s", rc.Root, p)
		}
	}

	return rc, params, nil
}

func liveController(s production.Sealed, path string) (RunConfig, *productionrun.Controller, error) {
	rc, params, err := loadRunConfig(s, path)
	if err != nil {
		return rc, nil, err
	}
	gateBuild, err := qualification.ExecutableBuild(rc.Host.ArenaGatePath)
	if err != nil {
		return rc, nil, fmt.Errorf("arena-gate executable identity: %w", err)
	}
	if rc.Host.KubeContext != params.Params.KubeContext {
		return rc, nil, fmt.Errorf("arena-gate kube context differs from Gate-A binding")
	}
	host, _ := os.Hostname()
	grace := time.Duration(s.Authority.Controller.CleanupGraceSeconds) * time.Second
	c := &productionrun.Controller{
		Cfg: productionrun.Config{Root: rc.Root, Mode: productionrun.ModeLive, Sealed: s, Runtime: rc.Runtime, Params: params, Binaries: rc.Binaries,
			Canary: rc.Authority, ProtectedRoots: rc.Host.ProtectedRoots, Reference: rc.Reference, ReceiptDir: rc.ReceiptDir, GateBuild: gateBuild,
			Disk: func() (float64, error) { return productionrun.StatfsFreeGiB(rc.Host.DiskPath) }, PID: os.Getpid(), Host: host},
		Observer: productionrun.HostProbeObserver{Probe: &campaignrun.HostProbe{Cfg: rc.Host}},
		Runner:   &gateRunner{gate: rc.Host.ArenaGatePath, kube: rc.Host.KubeContext, prometheus: rc.Host.PrometheusURL, clusterUID: s.Authority.Cohort.KubeSystemUID, grace: grace},
		Evidence: productionrun.FileEvidence{},
	}

	return rc, c, nil
}

func live(ctx context.Context, out io.Writer, s production.Sealed, path, authPath, authSHA, by string) error {
	if strings.TrimSpace(by) == "" {
		return errors.New("run needs -authorized-by: the production is a separately authorized human step")
	}
	_, c, err := liveController(s, path)
	if err != nil {
		return err
	}
	a, gotSHA, err := productionrun.LoadAuthorization(authPath, authSHA)
	if err != nil {
		return err
	}
	if a.AuthorizedBy != by {
		return fmt.Errorf("authorization names %q, not %q", a.AuthorizedBy, by)
	}
	fmt.Fprintf(out, "production\tSTART\tauthorization_sha256=%s\tauthorized_by=%s\tpid=%d\n", gotSHA, by, os.Getpid())
	res, err := c.Run(ctx, a, gotSHA)
	_, _ = out.Write(encode(res))

	return err
}

// gateRunner runs one slot's episode through arena-gate exactly as the
// qualified campaign runner does, with the production context.
type gateRunner struct {
	gate, kube, prometheus string
	// clusterUID is the cohort's kube-system UID (ARENA_D9_CLUSTER_UID for
	// a D9 pilot fault slot).
	clusterUID string
	grace      time.Duration
}

var runEvidenceRoots = []string{"world-artifacts", "telemetry", "logs", "proof"}

func (r *gateRunner) Run(ctx context.Context, p production.SlotPlan) error {
	if err := os.Mkdir(p.RunDir, 0o700); err != nil {
		return fmt.Errorf("run dir %s must not exist yet: %w", p.RunDir, err)
	}
	for _, d := range runEvidenceRoots {
		if err := os.Mkdir(filepath.Join(p.RunDir, d), 0o700); err != nil {
			return err
		}
	}
	logFile, err := os.OpenFile(filepath.Join(p.RunDir, "arena-gate-run.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	env := []string{
		"PATH=" + filepath.Dir(r.gate) + ":" + os.Getenv("PATH"),
		"ARENA_QUALIFY_TARGETS=" + p.TargetsPath, "ARENA_QUALIFY_KUBE_CONTEXT=" + r.kube, "ARENA_KUBECTL_CONTEXT=" + r.kube,
		"ARENA_WORLD_ARTIFACT_ROOT=" + filepath.Join(p.RunDir, "world-artifacts"), "ARENA_EPISODE_TELEMETRY_ROOT=" + filepath.Join(p.RunDir, "telemetry"),
		"ARENA_EPISODE_LOG_ROOT=" + filepath.Join(p.RunDir, "logs"), "ARENA_EPISODE_PROOF_ROOT=" + filepath.Join(p.RunDir, "proof"),
		"ARENA_EPISODE_JOURNAL_DIR=" + filepath.Join(p.RunDir, "journal"), "ARENA_EPISODE_ARCHIVE_DIR=" + filepath.Join(p.RunDir, "archive"),
		"ARENA_DATASET_DIR=" + filepath.Join(p.RunDir, "dataset"), "ARENA_PROMETHEUS_URL=" + r.prometheus,
		"ARENA_FACTORY_V4_CONTEXT=" + p.ContextPath,
	}
	// D9 pilot fault slot: arena-gate re-admits exactly the slot Gate-A
	// receipt envelope the controller admitted (A3 pilotgate).
	if envelope := productionrun.GateAEnvelopePath(p.RunDir); fileExists(envelope) {
		if r.clusterUID == "" {
			return fmt.Errorf("D9 slot Gate-A envelope %s present but no cluster UID configured", envelope)
		}
		env = append(env, "ARENA_D9_SLOT_GATE_A_RECEIPT="+envelope, "ARENA_D9_CLUSTER_UID="+r.clusterUID)
	}
	// A7-F4: the gate loads the per-slot write-once copy of the credential
	// the controller admitted at PREFLIGHT, never the mutable receipt store.
	args := append([]string{"run", p.ScenarioID, productionrun.CredentialDir(p.RunDir), p.EpisodeID, strconv.FormatInt(p.Seed, 10)}, p.FaultIDs...)

	return liveworld.RunArenaGateProcess(ctx, r.gate, args, env, logFile, r.grace)
}

func check(ctx context.Context, out io.Writer, s production.Sealed, path string) error {
	rc, _, err := loadRunConfig(s, path)
	if err != nil {
		return err
	}
	probe := &campaignrun.HostProbe{Cfg: rc.Host}
	o := probe.Observe(ctx, canary.PhasePreflight, campaignrun.FloorsPreflight, nil, false)
	stops := productionrun.EvaluateObservation(s.Authority, rc.Authority, canary.Limits{MaxConcurrentWorlds: 1}, o, nil, 0, campaignrun.FloorsPreflight)
	free := 0.0
	if o.Host != nil {
		free = o.Host.DiskFreeGiB
	}
	disk := productionrun.DiskVerdict(s.Authority.Controller.Disk, free)
	verdict := "GREEN"
	if len(stops) > 0 || len(o.Canary.Worlds) > 0 || disk == productionrun.DiskPause || disk == productionrun.DiskHardStop {
		verdict = "RED"
	}
	_, _ = out.Write(encode(map[string]any{"schema": "arena.factory.production-host-preflight.v1", "mode": "READ_ONLY_CHECK", "host": o.Host,
		"arena_worlds": o.Canary.Worlds, "other_controllers": o.OtherControllers, "stops": stops, "disk_verdict": disk, "host_preflight": verdict}))

	return nil
}

func watch(ctx context.Context, out io.Writer, s production.Sealed, path string, once bool, every time.Duration) error {
	rc, _, err := loadRunConfig(s, path)
	if err != nil {
		return err
	}
	cfg := productionrun.WatchConfig{Root: rc.Root, Mode: productionrun.ModeLive, StallAfter: time.Duration(rc.WatchStallSeconds) * time.Second}
	d := s.Authority.Controller.Disk
	cfg.Floors.Warning, cfg.Floors.Pause, cfg.Floors.Hard = d.WarningFreeGiB, d.PauseAtBoundaryFreeGiB, d.HardStopFreeGiB
	re := regexp.MustCompile(rc.Host.WorldNamespaceRE)
	deps := productionrun.WatchDeps{Processes: productionrun.ProcScan,
		Worlds: func(ctx context.Context) ([]string, error) {
			ns, err := liveworld.ListArenaNamespaces(ctx, rc.Host.KubeContext, re)
			var names []string
			for _, n := range ns {
				names = append(names, n.Name)
			}

			return names, err
		},
		Disk: func() (float64, error) { return productionrun.StatfsFreeGiB(rc.Host.DiskPath) }}
	for {
		r := productionrun.Watch(ctx, cfg, deps, productionrun.ProcessAlive)
		if _, err := productionrun.AppendWatchReport(rc.Root, r); err != nil {
			return err
		}
		fmt.Fprintf(out, "watch\t%s\tverdict=%s\tcontrollers=%d\tdetached=%t\tworlds=%d\tdisk_free_gib=%.1f\talerts=%v\n",
			r.At.Format(time.RFC3339), r.Verdict, r.ControllerCount, r.SessionDetached, len(r.Worlds), r.DiskFreeGiB, r.Alerts)
		if once {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)

	return err == nil && st.Mode().IsRegular()
}
