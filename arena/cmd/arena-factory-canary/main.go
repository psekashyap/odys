// Command arena-factory-canary is the Factory-v4 canary safety controller
// (internal/factory/canary) with its real cluster probe and episode runner.
//
//	arena-factory-canary check -config C [-phase PREFLIGHT]
//	    One read-only observation and its verdict. It reads the cluster
//	    (kubectl get namespaces), files, binaries, the runtime image and
//	    /proc; it never mutates anything and never starts an episode.
//
//	arena-factory-canary run -config C -plan P -authorized-by NAME
//	    Runs the plan's candidates strictly sequentially under the
//	    controller. It refuses to start without an explicit human
//	    authorization name, with a STOP latch present, or with any
//	    preflight violation, and stops before the next candidate on the
//	    first violation.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// Config is the controller's sealed configuration.
type Config struct {
	Schema    string           `json:"schema"`
	Authority canary.Authority `json:"authority"`
	// FrozenDatasetDirs maps each sealed frozen dataset to its directory.
	FrozenDatasetDirs map[string]string `json:"frozen_dataset_dirs"`
	// SourceRoot/SourceManifestPath: the exported build source and its
	// "<sha256>  <relpath>" manifest, whose digest is the sealed source
	// identity; every listed file is re-hashed on every observation.
	SourceRoot         string `json:"source_root"`
	SourceManifestPath string `json:"source_manifest_path"`
	ArenaGatePath      string `json:"arena_gate_path"`
	ArenaCtlPath       string `json:"arena_ctl_path"`
	RuntimeImageRef    string `json:"runtime_image_ref"`
	KubeContext        string `json:"kube_context"`
	WorldNamespaceRE   string `json:"world_namespace_regex"`
	PrometheusURL      string `json:"prometheus_url"`
	// OldCampaignPausedMarker must exist; OldCampaignDir names the Day-6
	// campaign whose supervisor/watchdog must not run.
	OldCampaignPausedMarker string        `json:"old_campaign_paused_marker"`
	OldCampaignDir          string        `json:"old_campaign_dir"`
	LatchPath               string        `json:"latch_path"`
	LedgerPath              string        `json:"ledger_path"`
	Limits                  canary.Limits `json:"limits"`
}

// ConfigSchema names the controller configuration.
const ConfigSchema = "arena.factory.canary-config.v1"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "arena-factory-canary: %v\n", err)
		os.Exit(3)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) < 1 {
		return errors.New("usage: arena-factory-canary check|run ...")
	}
	if args[0] == "targeted-plan" || args[0] == "targeted-check" {
		return runTargeted(args, stdout)
	}
	flags := flag.NewFlagSet("arena-factory-canary "+args[0], flag.ContinueOnError)
	configPath := flags.String("config", "", "controller configuration (required)")
	phase := flags.String("phase", canary.PhasePreflight, "check: the phase to evaluate")
	planPath := flags.String("plan", "", "run: the canary run plan")
	authorizedBy := flags.String("authorized-by", "", "run: the human who authorized this canary (required)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	probe := &hostProbe{cfg: cfg}

	switch args[0] {
	case "check":
		o := probe.Observe(ctx, *phase, nil)
		vs := canary.Evaluate(cfg.Authority, cfg.Limits, o)
		raw, _ := json.MarshalIndent(map[string]any{"observation": o, "violations": vs}, "", "  ")
		fmt.Fprintln(stdout, string(raw))
		if len(vs) > 0 {
			return fmt.Errorf("%d violation(s)", len(vs))
		}

		return nil
	case "run":
		if strings.TrimSpace(*authorizedBy) == "" {
			return errors.New("run needs -authorized-by: a live canary is a separately authorized human step")
		}
		raw, err := os.ReadFile(*planPath)
		if err != nil {
			return err
		}
		var plan canary.RunPlan
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&plan); err != nil {
			return fmt.Errorf("run plan: %w", err)
		}
		c := &canary.Controller{Authority: cfg.Authority, Limits: cfg.Limits, Probe: probe,
			Runner: &gateRunner{cfg: cfg}, LatchPath: cfg.LatchPath, LedgerPath: cfg.LedgerPath}
		sum := sha256.Sum256(raw)
		fmt.Fprintf(stdout, "canary\tSTART\tplan_sha256=%s\tauthorized_by=%s\tcandidates=%d\n", hex.EncodeToString(sum[:]), *authorizedBy, len(plan.Candidates))
		res, err := c.Run(ctx, plan)
		out, _ := json.Marshal(res)
		fmt.Fprintf(stdout, "canary\tRESULT\t%s\n", out)

		return err
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func loadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	if cfg.Schema != ConfigSchema || cfg.KubeContext == "" || cfg.WorldNamespaceRE == "" || cfg.LatchPath == "" || cfg.LedgerPath == "" {
		return Config{}, errors.New("config: schema, kube_context, world_namespace_regex, latch_path and ledger_path are required")
	}
	if _, err := regexp.Compile(cfg.WorldNamespaceRE); err != nil {
		return Config{}, err
	}
	if cfg.Limits.MaxConcurrentWorlds != 1 || cfg.Limits.MaxEpisodeDuration <= 0 || cfg.Limits.CleanupGrace <= 0 || cfg.Limits.PollInterval <= 0 {
		return Config{}, errors.New("config: limits must allow exactly one world and positive durations")
	}

	return cfg, nil
}

// hostProbe observes the real host read-only.
type hostProbe struct{ cfg Config }

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// observeTimeout bounds every cluster or docker read of one observation.
const observeTimeout = 60 * time.Second

func (p *hostProbe) Observe(ctx context.Context, phase string, c *canary.Candidate) canary.Observation {
	o := canary.Observation{At: time.Now().UTC(), Phase: phase, Worlds: []string{}, Terminating: []string{}}
	fail := func(format string, args ...any) { o.Errors = append(o.Errors, fmt.Sprintf(format, args...)) }

	// Arena worlds, through the shared kubectl adapter.
	readCtx, cancel := context.WithTimeout(ctx, observeTimeout)
	defer cancel()
	if worlds, err := liveworld.ListArenaNamespaces(readCtx, p.cfg.KubeContext, regexp.MustCompile(p.cfg.WorldNamespaceRE)); err != nil {
		fail("list arena namespaces: %v", err)
	} else {
		for _, ns := range worlds {
			o.Worlds = append(o.Worlds, ns.Name)
			if ns.Terminating {
				o.Terminating = append(o.Terminating, ns.Name)
			}
		}
		sort.Strings(o.Worlds)
	}

	// Source: the manifest's digest, and every file it lists.
	if sum, err := sha256File(p.cfg.SourceManifestPath); err != nil {
		fail("source manifest: %v", err)
	} else {
		o.SourceManifestSHA256 = sum
		if bad := p.verifySource(); bad != "" {
			o.SourceManifestSHA256 = "MUTATED:" + bad
		}
	}
	var err error
	if o.ArenaGateSHA256, err = sha256File(p.cfg.ArenaGatePath); err != nil {
		fail("arena-gate: %v", err)
	}
	if o.ArenaCtlSHA256, err = sha256File(p.cfg.ArenaCtlPath); err != nil {
		fail("arena-ctl: %v", err)
	}
	if id, err := liveworld.RuntimeImageID(readCtx, p.cfg.RuntimeImageRef); err != nil {
		fail("runtime image: %v", err)
	} else {
		o.RuntimeImageID = id
	}

	// Frozen datasets: every regular file's digest.
	o.FrozenDatasets = map[string]map[string]string{}
	for name, dir := range p.cfg.FrozenDatasetDirs {
		files := map[string]string{}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(dir, path)
			sum, err := sha256File(path)
			files[rel] = sum

			return err
		})
		if err != nil {
			fail("frozen dataset %s: %v", name, err)
		}
		o.FrozenDatasets[name] = files
	}

	// The Day-6 campaign stays paused and stopped; no other gate runs.
	if _, err := os.Stat(p.cfg.OldCampaignPausedMarker); err == nil {
		o.OldCampaignPaused = true
	}
	o.OldSupervisorRunning, o.OtherArenaGateRunning = p.scanProcesses()

	if phase == canary.PhasePostflight && c != nil {
		o.Evidence = p.evidence(*c)
	}

	return o
}

// verifySource re-hashes every file the source manifest lists; it returns
// the first mismatch, or "".
func (p *hostProbe) verifySource() string {
	f, err := os.Open(p.cfg.SourceManifestPath)
	if err != nil {
		return "unreadable manifest"
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		fields := strings.SplitN(sc.Text(), "  ", 2)
		if len(fields) != 2 {
			return "malformed manifest line"
		}
		got, err := sha256File(filepath.Join(p.cfg.SourceRoot, fields[1]))
		if err != nil || got != fields[0] {
			return fields[1]
		}
	}

	return ""
}

// scanProcesses reports a running Day-6 supervisor/watchdog and any
// running arena-gate run.
func (p *hostProbe) scanProcesses() (oldSupervisor, gate bool) {
	entries, _ := os.ReadDir("/proc")
	self := os.Getpid()
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		cmd := strings.ReplaceAll(string(raw), "\x00", " ")
		if p.cfg.OldCampaignDir != "" && strings.Contains(cmd, p.cfg.OldCampaignDir) &&
			(strings.Contains(cmd, "supervisor") || strings.Contains(cmd, "watchdog")) {
			oldSupervisor = true
		}
		if strings.Contains(cmd, "arena-gate run ") {
			gate = true
		}
	}

	return oldSupervisor, gate
}

// evidence reads the finished episode's manifest and DQ sidecar.
func (p *hostProbe) evidence(c canary.Candidate) *canary.EpisodeEvidence {
	ev := &canary.EpisodeEvidence{EpisodeID: c.EpisodeID}
	manifestPath := filepath.Join(c.RunDir, "dataset", c.EpisodeID+".json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		ev.ManifestError = err.Error()
	} else if m, err := dataset.Read(manifestPath); err != nil {
		ev.ManifestError = err.Error()
	} else {
		ev.ManifestRead = true
		ev.ArchiveComplete = m.ArchiveComplete
		ev.ArchiveSHA256 = m.ArchiveSHA256
		ev.ManifestVerdict = string(m.Decision.Disposition)
	}
	var ctxFile struct {
		DQSidecarRoot string `json:"dq_sidecar_root"`
	}
	ctxRaw, err := os.ReadFile(c.ContextPath)
	if err == nil {
		err = json.Unmarshal(ctxRaw, &ctxFile)
	}
	if err != nil {
		ev.SidecarError = "campaign context: " + err.Error()

		return ev
	}
	s, err := factory.ReadDQSidecar(ctxFile.DQSidecarRoot, c.EpisodeID)
	if err != nil {
		ev.SidecarError = err.Error()

		return ev
	}
	ev.SidecarValid = true
	ev.SidecarVerdict = string(s.ScientificVerdict)
	sum := sha256.Sum256(raw)
	ev.SidecarManifestOK = ev.ManifestRead && s.ScientificManifestSHA256 == hex.EncodeToString(sum[:])

	return ev
}

// runEvidenceRoots are the run directory's evidence roots that arena-gate
// writes under (ARENA_WORLD_ARTIFACT_ROOT, ARENA_EPISODE_TELEMETRY_ROOT,
// ARENA_EPISODE_LOG_ROOT, ARENA_EPISODE_PROOF_ROOT) but does not create.
var runEvidenceRoots = []string{"world-artifacts", "telemetry", "logs", "proof"}

// gateRunner runs one Factory-v4 episode through arena-gate, exactly as
// the Day-6 runner invoked it, plus the Factory-v4 campaign context.
type gateRunner struct{ cfg Config }

func (r *gateRunner) Run(ctx context.Context, c canary.Candidate) error {
	if c.Scenario != "E1" {
		return fmt.Errorf("canary candidates are healthy E1 episodes, not %q", c.Scenario)
	}
	if err := os.Mkdir(c.RunDir, 0o700); err != nil {
		return fmt.Errorf("run dir %s must not exist yet: %w", c.RunDir, err)
	}
	// arena-gate's private evidence recorders create only their own
	// subdirectory, never its parents: the roots must exist, exactly as the
	// Day-6 runner created them (D7-FV4-009).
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
		"PATH=" + filepath.Dir(r.cfg.ArenaGatePath) + ":" + os.Getenv("PATH"),
		"ARENA_QUALIFY_TARGETS=" + c.TargetsPath,
		"ARENA_QUALIFY_KUBE_CONTEXT=" + r.cfg.KubeContext,
		"ARENA_KUBECTL_CONTEXT=" + r.cfg.KubeContext,
		"ARENA_WORLD_ARTIFACT_ROOT=" + filepath.Join(c.RunDir, "world-artifacts"),
		"ARENA_EPISODE_TELEMETRY_ROOT=" + filepath.Join(c.RunDir, "telemetry"),
		"ARENA_EPISODE_LOG_ROOT=" + filepath.Join(c.RunDir, "logs"),
		"ARENA_EPISODE_PROOF_ROOT=" + filepath.Join(c.RunDir, "proof"),
		"ARENA_EPISODE_JOURNAL_DIR=" + filepath.Join(c.RunDir, "journal"),
		"ARENA_EPISODE_ARCHIVE_DIR=" + filepath.Join(c.RunDir, "archive"),
		"ARENA_DATASET_DIR=" + filepath.Join(c.RunDir, "dataset"),
		"ARENA_PROMETHEUS_URL=" + r.cfg.PrometheusURL,
		"ARENA_FACTORY_V4_CONTEXT=" + c.ContextPath,
	}
	// Cancellation interrupts arena-gate so it tears its world down; it is
	// killed only if it has not exited within the cleanup grace.
	return liveworld.RunArenaGateProcess(ctx, r.cfg.ArenaGatePath,
		[]string{"run", c.Scenario, filepath.Join(c.RunDir, "receipts"), c.EpisodeID, strconv.FormatInt(c.Seed, 10)},
		env, logFile, r.cfg.Limits.CleanupGrace)
}
