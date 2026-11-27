// Command arena-factory-campaign-run is the bounded multi-generation
// Factory-v4 campaign controller (internal/factory/campaignrun).
//
//	preview -campaign ID -generator-sha S -image-repository R -image-digest D -through N -out DIR
//	    Offline, outcome-blind selection of G1..GN (no cluster, no outcome).
//	    Writes the preview and every freeze write-once into a new DIR. A
//	    preview is never an authorization.
//	check -host-config F [-campaign ID]
//	    One read-only host/cluster preflight (inotify, disk, memory, nodes,
//	    worlds, controllers). It inspects and never repairs.
//	status -config F
//	    The ledger-derived campaign state, read-only.
//	dryrun -root DIR -campaign ID -freezes DIR [-outcomes F]
//	    The controller over the offline Sim (no cluster, no episode) in a
//	    new scratch DIR, block by block with a simulated human gate.
//	verify-evidence -run-dir D -episode E -sidecar-root S -freeze F
//	    Read-only archive/manifest/sidecar verification of a finished episode.
//	run -config F -authorization A -authorization-sha S -authorized-by NAME
//	    LIVE: drives one human-authorized block. Not used offline.
//	resume -config F -resolution R -resolution-sha S -resolved-by NAME
//	    Records a human resolution of a non-ABORT stop.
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
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// RunConfigSchema names the live controller configuration.
const RunConfigSchema = "arena.factory.campaign-run-config.v1"

// RunConfig is the live controller configuration (not an authorization).
type RunConfig struct {
	Schema        string                          `json:"schema"`
	CampaignID    string                          `json:"campaign_id"`
	Root          string                          `json:"root"`
	PreviewPath   string                          `json:"preview_path"`
	PreviewSHA256 string                          `json:"preview_sha256"`
	Runtime       campaign.Runtime                `json:"runtime"`
	Authority     canary.Authority                `json:"authority"`
	Host          campaignrun.HostProbeConfig     `json:"host"`
	Reference     *campaignrun.ReferenceSelection `json:"reference"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "arena-factory-campaign-run: %v\n", err)
		os.Exit(3)
	}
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

func sha(raw []byte) string {
	s := sha256.Sum256(raw)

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

// newDir creates dir, which must be absolute, clean, new and outside Day7B.
func newDir(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("%q must be an absolute clean path", dir)
	}
	if dir == campaignrun.Day7BRoot || strings.HasPrefix(dir, campaignrun.Day7BRoot+"/") {
		return errors.New("refused: Day7B is never written")
	}
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists: output directories are created new", dir)
	}

	return os.MkdirAll(dir, 0o755)
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 1 {
		return errors.New("usage: arena-factory-campaign-run preview|check|status|dryrun|verify-evidence|run|resume ...")
	}
	fs := flag.NewFlagSet("arena-factory-campaign-run "+args[0], flag.ContinueOnError)
	campaignID := fs.String("campaign", "D7F4_BOUNDED_16VCPU_CAMPAIGN_V1", "sealed v2 campaign")
	generatorSHA := fs.String("generator-sha", "", "preview: build generator SHA")
	imageRepo := fs.String("image-repository", "", "preview: runtime image repository")
	imageDigest := fs.String("image-digest", "", "preview: runtime image digest")
	through := fs.Int64("through", 0, "preview: last generation (default MAX)")
	outDir := fs.String("out", "", "preview: new output directory")
	hostConfig := fs.String("host-config", "", "check: host probe configuration")
	configPath := fs.String("config", "", "run/resume/status: controller configuration")
	root := fs.String("root", "", "dryrun: new scratch campaign root")
	freezesDir := fs.String("freezes", "", "dryrun: directory of preview freezes G%06d.json")
	outcomes := fs.String("outcomes", "", "dryrun: optional outcomes fixture (generation -> SimOutcome)")
	runDir := fs.String("run-dir", "", "verify-evidence: episode run directory")
	episode := fs.String("episode", "", "verify-evidence: episode id")
	sidecarRoot := fs.String("sidecar-root", "", "verify-evidence: DQ sidecar root")
	authPath := fs.String("authorization", "", "run: human authorization record")
	authSHA := fs.String("authorization-sha", "", "run: pinned authorization SHA-256")
	authorizedBy := fs.String("authorized-by", "", "run: the human starting this block")
	resolution := fs.String("resolution", "", "resume: human resolution record")
	resolutionSHA := fs.String("resolution-sha", "", "resume: pinned resolution SHA-256")
	resolvedBy := fs.String("resolved-by", "", "resume: the human resolving the stop")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "preview":
		return preview(out, *campaignID, campaign.Runtime{GeneratorSHA: *generatorSHA, ArenaImageRepository: *imageRepo, ArenaImageDigest: *imageDigest}, *through, *outDir)
	case "check":
		return check(ctx, out, *campaignID, *hostConfig)
	case "status":
		return status(out, *configPath)
	case "dryrun":
		return dryrun(ctx, out, *campaignID, *root, *freezesDir, *outcomes)
	case "verify-evidence":
		return verifyEvidence(out, *runDir, *episode, *sidecarRoot)
	case "run":
		return live(ctx, out, *configPath, *authPath, *authSHA, *authorizedBy)
	case "resume":
		return resume(out, *configPath, *resolution, *resolutionSHA, *resolvedBy)
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func preview(out io.Writer, id string, r campaign.Runtime, through int64, dir string) error {
	s, err := campaign.LoadSealedConfigV2(id)
	if err != nil {
		return err
	}
	if through == 0 {
		through = int64(s.Config.Bounds.MaxEpisodes)
	}
	p, freezes, err := campaignrun.BuildPreview(s, r, through)
	if err != nil {
		return err
	}
	if err := newDir(dir); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(dir, "freezes"), 0o755); err != nil {
		return err
	}
	for i, f := range freezes {
		if f == nil {
			continue
		}
		raw, _, err := f.Encode()
		if err != nil {
			return err
		}
		if err := campaign.WriteOnce(filepath.Join(dir, "freezes", fmt.Sprintf("G%06d.json", i+1)), raw); err != nil {
			return err
		}
	}
	raw := encode(p)
	if err := campaign.WriteOnce(filepath.Join(dir, "SELECTION-PREVIEW.json"), raw); err != nil {
		return err
	}
	fmt.Fprintf(out, "preview\t%s\tgenerations=%d\tsha256=%s\tstatus=%s\n", id, len(p.Generations), sha(raw), p.Status)

	return nil
}

func check(ctx context.Context, out io.Writer, id, hostConfig string) error {
	s, err := campaign.LoadSealedConfigV2(id)
	if err != nil {
		return err
	}
	var hc campaignrun.HostProbeConfig
	if _, err := readJSON(hostConfig, &hc); err != nil {
		return fmt.Errorf("host config: %w", err)
	}
	probe := &campaignrun.HostProbe{Cfg: hc}
	o := probe.Observe(ctx, canary.PhasePreflight, campaignrun.FloorsPreflight, nil, false)
	iv := campaignrun.Inotify(s.Config, *o.Host)
	stops := campaignrun.EvaluateHost(s.Config, *o.Host, campaignrun.FloorsPreflight, 0, "")
	// The image check needs the sealed runtime image ID; without it the
	// image floor is reported separately, not as a host failure.
	var hostStops []campaignrun.Stop
	for _, st := range stops {
		if st.Rule != campaignrun.H22 {
			hostStops = append(hostStops, st)
		}
	}
	if len(o.Canary.Worlds) > 0 {
		hostStops = append(hostStops, campaignrun.NewStop(campaignrun.H06, 0, "PREFLIGHT", "arena worlds present: %v", o.Canary.Worlds))
	}
	for _, other := range o.OtherControllers {
		hostStops = append(hostStops, campaignrun.NewStop(campaignrun.H07, 0, "PREFLIGHT", "%s", other))
	}
	if !o.Canary.OldCampaignPaused || o.Canary.OldSupervisorRunning {
		hostStops = append(hostStops, campaignrun.NewStop(campaignrun.H23, 0, "PREFLIGHT", "Day-6 paused=%t supervisor=%t", o.Canary.OldCampaignPaused, o.Canary.OldSupervisorRunning))
	}
	verdict := "GREEN"
	if len(hostStops) > 0 {
		verdict = "RED"
	}
	report := map[string]any{"schema": "arena.factory.campaign-host-preflight.v1", "mode": "READ_ONLY_CHECK", "campaign_id": id,
		"host": o.Host, "arena_worlds": o.Canary.Worlds, "other_controllers": o.OtherControllers,
		"old_day6_campaign_paused": o.Canary.OldCampaignPaused, "old_day6_supervisor_running": o.Canary.OldSupervisorRunning,
		"inotify": iv, "stops": hostStops, "host_preflight": verdict, "observation_errors": o.Canary.Errors}
	_, _ = out.Write(encode(report))
	fmt.Fprintf(out, "HOST_INOTIFY_CURRENT=%d\nHOST_INOTIFY_REQUIRED=%d\nHOST_INOTIFY_PREFLIGHT=%s\nHUMAN_ACTION_REQUIRED=%s\nAUTO_REMEDIATION=NO\nHOST_PREFLIGHT=%s\n",
		iv.Current, iv.Required, iv.Preflight, map[bool]string{true: "YES", false: "NO"}[iv.HumanActionRequired], verdict)

	return nil
}

func loadRunConfig(path string) (RunConfig, campaign.SealedConfigV2, *campaignrun.Preview, error) {
	var rc RunConfig
	if _, err := readJSON(path, &rc); err != nil || rc.Schema != RunConfigSchema {
		return rc, campaign.SealedConfigV2{}, nil, fmt.Errorf("config %s: schema %q: %v", path, rc.Schema, err)
	}
	s, err := campaign.LoadSealedConfigV2(rc.CampaignID)
	if err != nil {
		return rc, s, nil, err
	}
	var p campaignrun.Preview
	raw, err := readJSON(rc.PreviewPath, &p)
	if err != nil || sha(raw) != rc.PreviewSHA256 || p.AuthoritySHA256 != s.SHA256 {
		return rc, s, nil, fmt.Errorf("preview %s is not the pinned preview of this authority: %v", rc.PreviewPath, err)
	}

	return rc, s, &p, nil
}

func status(out io.Writer, path string) error {
	rc, s, _, err := loadRunConfig(path)
	if err != nil {
		return err
	}
	st, l, err := campaignrun.Status(s, rc.Root, campaignrun.ModeLive)
	if err != nil {
		return err
	}
	sc, err := campaignrun.BuildScorecard(s, l.Entries(), l.HeadSHA256(), false)
	if err != nil {
		return err
	}
	_, _ = out.Write(encode(map[string]any{"next_generation": st.NextGeneration(), "last_closed": st.LastClosed(), "aborted": st.Aborted,
		"unresolved": st.Unresolved, "in_flight": st.InFlight() != nil, "ledger_entries": l.Len(), "scorecard": sc}))

	return nil
}

func live(ctx context.Context, out io.Writer, path, authPath, authSHA, by string) error {
	if strings.TrimSpace(by) == "" {
		return errors.New("run needs -authorized-by: a live block is a separately authorized human step")
	}
	rc, s, p, err := loadRunConfig(path)
	if err != nil {
		return err
	}
	a, gotSHA, err := campaignrun.LoadAuthorization(authPath, authSHA)
	if err != nil {
		return err
	}
	if a.AuthorizedBy != by {
		return fmt.Errorf("authorization names %q, not %q", a.AuthorizedBy, by)
	}
	host, _ := os.Hostname()
	ctl := &campaignrun.Controller{
		Cfg: campaignrun.Config{Root: rc.Root, Mode: campaignrun.ModeLive, Sealed: s, PreviewSHA256: rc.PreviewSHA256, Canary: rc.Authority,
			ProtectedRoots: rc.Host.ProtectedRoots, Reference: rc.Reference, PID: os.Getpid(), Host: host},
		Selector: campaignrun.SealedSelector{Sealed: s, Runtime: rc.Runtime, Preview: p},
		Observer: &campaignrun.HostProbe{Cfg: rc.Host},
		Runner:   &gateRunner{gate: rc.Host.ArenaGatePath, kube: rc.Host.KubeContext, prometheus: rc.Host.PrometheusURL, grace: time.Duration(s.Config.Controller.CleanupGraceSeconds) * time.Second},
		Evidence: campaignrun.FileEvidence{},
	}
	fmt.Fprintf(out, "campaign\tSTART\tblock=%s\tauthorization_sha256=%s\tauthorized_by=%s\n", a.Block, gotSHA, by)
	res, err := ctl.Run(ctx, a, gotSHA)
	_, _ = out.Write(encode(res))

	return err
}

func resume(out io.Writer, path, resolution, resolutionSHA, by string) error {
	rc, s, _, err := loadRunConfig(path)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	ctl := &campaignrun.Controller{Cfg: campaignrun.Config{Root: rc.Root, Mode: campaignrun.ModeLive, Sealed: s, PreviewSHA256: rc.PreviewSHA256,
		Canary: rc.Authority, ProtectedRoots: rc.Host.ProtectedRoots, PID: os.Getpid(), Host: host}}
	if err := ctl.Resume(resolution, resolutionSHA, by); err != nil {
		return err
	}
	fmt.Fprintln(out, "campaign\tRESUME_RECORDED")

	return nil
}

// gateRunner runs one Factory-v4 episode through arena-gate exactly as the
// canary runner does (cmd/arena-factory-canary), with the campaign context.
type gateRunner struct {
	gate, kube, prometheus string
	grace                  time.Duration
}

var runEvidenceRoots = []string{"world-artifacts", "telemetry", "logs", "proof"}

func (r *gateRunner) Run(ctx context.Context, c canary.Candidate) error {
	if c.Scenario != "E1" {
		return fmt.Errorf("campaign candidates are healthy E1 episodes, not %q", c.Scenario)
	}
	if err := os.Mkdir(c.RunDir, 0o700); err != nil {
		return fmt.Errorf("run dir %s must not exist yet: %w", c.RunDir, err)
	}
	for _, root := range runEvidenceRoots {
		if err := os.Mkdir(filepath.Join(c.RunDir, root), 0o700); err != nil {
			return fmt.Errorf("run evidence root: %w", err)
		}
	}
	logFile, err := os.OpenFile(filepath.Join(c.RunDir, "arena-gate-run.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	env := []string{
		"PATH=" + filepath.Dir(r.gate) + ":" + os.Getenv("PATH"),
		"ARENA_QUALIFY_TARGETS=" + c.TargetsPath,
		"ARENA_QUALIFY_KUBE_CONTEXT=" + r.kube,
		"ARENA_KUBECTL_CONTEXT=" + r.kube,
		"ARENA_WORLD_ARTIFACT_ROOT=" + filepath.Join(c.RunDir, "world-artifacts"),
		"ARENA_EPISODE_TELEMETRY_ROOT=" + filepath.Join(c.RunDir, "telemetry"),
		"ARENA_EPISODE_LOG_ROOT=" + filepath.Join(c.RunDir, "logs"),
		"ARENA_EPISODE_PROOF_ROOT=" + filepath.Join(c.RunDir, "proof"),
		"ARENA_EPISODE_JOURNAL_DIR=" + filepath.Join(c.RunDir, "journal"),
		"ARENA_EPISODE_ARCHIVE_DIR=" + filepath.Join(c.RunDir, "archive"),
		"ARENA_DATASET_DIR=" + filepath.Join(c.RunDir, "dataset"),
		"ARENA_PROMETHEUS_URL=" + r.prometheus,
		"ARENA_FACTORY_V4_CONTEXT=" + c.ContextPath,
	}

	return liveworld.RunArenaGateProcess(ctx, r.gate,
		[]string{"run", c.Scenario, filepath.Join(c.RunDir, "receipts"), c.EpisodeID, strconv.FormatInt(c.Seed, 10)},
		env, logFile, r.grace)
}

func dryrun(ctx context.Context, out io.Writer, id, root, freezesDir, outcomesPath string) error {
	s, err := campaign.LoadSealedConfigV2(id)
	if err != nil {
		return err
	}
	if strings.Contains(root, "/arena-day7-state/") {
		return errors.New("refused: a dry-run root is scratch state, never under arena-day7-state")
	}
	if err := newDir(root); err != nil {
		return err
	}
	var freezes []*campaign.FreezeV2
	for g := int64(1); g <= int64(s.Config.Bounds.MaxEpisodes); g++ {
		raw, err := os.ReadFile(filepath.Join(freezesDir, fmt.Sprintf("G%06d.json", g)))
		if errors.Is(err, os.ErrNotExist) {
			freezes = append(freezes, nil)

			continue
		}
		if err != nil {
			return err
		}
		f, err := campaign.DecodeFreezeV2(raw)
		if err != nil {
			return err
		}
		freezes = append(freezes, &f)
	}
	auth := canary.Authority{SourceManifestSHA256: strings.Repeat("1", 64), ArenaGateSHA256: strings.Repeat("2", 64), ArenaCtlSHA256: strings.Repeat("3", 64),
		RuntimeImageID: "sha256:" + strings.Repeat("4", 64), FrozenDatasets: map[string]map[string]string{"dataset-v1": {"SHA256SUMS": "a"}, "dataset-v1.1-pre-v4": {"SHA256SUMS": "b"}}}
	sim := campaignrun.NewSim(s, auth)
	if outcomesPath != "" {
		if _, err := readJSON(outcomesPath, &sim.Outcomes); err != nil {
			return fmt.Errorf("outcomes: %w", err)
		}
	}
	previewSHA := strings.Repeat("6", 64)
	ctl := &campaignrun.Controller{
		Cfg: campaignrun.Config{Root: root, Mode: campaignrun.ModeDryRun, Sealed: s, PreviewSHA256: previewSHA, Canary: auth,
			ProtectedRoots: []string{"/sim/protected/a"}, Now: sim.Clock.Now, After: sim.Clock.After, PID: os.Getpid(), Host: "dryrun"},
		Selector: campaignrun.PinnedSelector{Sealed: s, Freezes: freezes}, Observer: sim, Runner: sim, Evidence: sim,
	}
	latch := ctl.LatchPath()
	for _, blk := range s.Config.Blocks {
		if blk.Kind == campaign.BlockKindExtension {
			cells, err := campaignrun.ExtensionEligibility(s, mustStatus(s, root))
			fmt.Fprintf(out, "dryrun\tEXTENSION\teligible_cells=%v\terr=%v\n", cells, err)
			if err != nil {
				break
			}
		}
		a := campaignrun.Authorization{Schema: campaignrun.AuthorizationSchema, Mode: campaignrun.ModeDryRun, CampaignID: s.Config.CampaignID,
			CampaignAuthoritySHA256: s.SHA256, SelectionPreviewSHA256: previewSHA, Block: blk.Name, FirstGeneration: blk.FirstGeneration,
			LastGeneration: blk.LastGeneration, AuthorizedBy: "DRY-RUN-SIMULATED-HUMAN", AuthorizedAt: sim.Clock.Now(),
			HighProfileDecision: campaignrun.HighInclude}
		if blk.Kind != campaign.BlockKindPilot {
			a.PilotReviewRef = "DRY-RUN-SIMULATED-REVIEW"
		}
		if blk.Kind == campaign.BlockKindExtension {
			a.ExtensionJustification, _ = campaignrun.ExtensionEligibility(s, mustStatus(s, root))
		}
		raw := encode(a)
		res, err := ctl.Run(ctx, a, sha(raw))
		fmt.Fprintf(out, "dryrun\tBLOCK\t%s\tclosed=%v\tresult=%v\n", blk.Name, res.Closed, err)
		if _, serr := os.Stat(latch); serr == nil {
			raw, _ := os.ReadFile(latch)
			if !bytes.Contains(raw, []byte(`"class": "TERMINAL"`)) {
				fmt.Fprintf(out, "dryrun\tSTOPPED\t%s\n", strings.ReplaceAll(string(raw), "\n", " "))

				break
			}
			// The simulated human gate: rename the terminal latch.
			if err := os.Rename(latch, latch+".simulated-human-review-"+blk.Name); err != nil {
				return err
			}
		}
	}
	st, l, err := campaignrun.Status(s, root, campaignrun.ModeDryRun)
	if err != nil {
		return err
	}
	sc, err := campaignrun.BuildScorecard(s, l.Entries(), l.HeadSHA256(), true)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, "DRYRUN-SCORECARD-FINAL.json"), encode(sc), 0o444); err != nil {
		return err
	}
	fmt.Fprintf(out, "dryrun\tFINAL\tlast_closed=%d\tledger_entries=%d\tledger_head=%s\tacceptance=%s\n", st.LastClosed(), l.Len(), l.HeadSHA256(), sc.Acceptance.Verdict)

	return nil
}

func mustStatus(s campaign.SealedConfigV2, root string) *campaignrun.State {
	st, _, err := campaignrun.Status(s, root, campaignrun.ModeDryRun)
	if err != nil {
		return &campaignrun.State{}
	}

	return st
}

func verifyEvidence(out io.Writer, runDir, episode, sidecarRoot string) error {
	ev := campaignrun.FileEvidence{}
	m, manifestSHA, err := ev.Manifest(runDir, episode)
	if err != nil {
		return err
	}
	arch := ev.Archive(runDir, episode, &m)
	stops := campaignrun.EvaluateArchive(0, arch)
	stops = append(stops, campaignrun.EvaluateCleanup(0, arch, m.CleanupState)...)
	side, sideSHA, err := ev.Sidecar(sidecarRoot, episode)
	if err != nil {
		return err
	}
	if side.ScientificManifestSHA256 != manifestSHA || string(side.ScientificVerdict) != string(m.Decision.Disposition) {
		stops = append(stops, campaignrun.NewStop(campaignrun.H13, 0, "VERIFY", "sidecar manifest %s verdict %s; manifest %s %s", side.ScientificManifestSHA256, side.ScientificVerdict, manifestSHA, m.Decision.Disposition))
	}
	verdict := "GREEN"
	if len(stops) > 0 {
		verdict = "RED"
	}
	_, _ = out.Write(encode(map[string]any{"mode": "READ_ONLY_VERIFY", "episode": episode, "manifest_sha256": manifestSHA, "sidecar_sha256": sideSHA,
		"archive": arch, "disposition": m.Decision.Disposition, "fitness": side.DatasetFitness, "stops": stops, "verdict": verdict}))

	return nil
}
