package productionrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// SimOutcome scripts one slot of the offline harness. The zero value is a
// clean TRAINABLE + INCLUDE episode (with an observed fault effect and a
// verified harness restoration for a CONTROLLED_FAULT slot).
type SimOutcome struct {
	Disposition       string
	Fitness           string
	FitnessReasons    []string
	ScientificReasons []string
	RunnerError       string
	Archive           string // "", "incomplete", "unreadable", "checksum"
	NoTruth           bool
	TruthWrongTarget  bool
	DropCFRecord      bool
	SecondWorld       bool
	LeakWorld         bool
	// DiskFreeDuring sets the simulated free disk while the episode runs.
	DiskFreeDuring float64
	// OnRun runs inside the simulated episode (e.g. a human writing a STOP
	// request mid-episode).
	OnRun func()
	// LogicalDuration is the episode's minimum simulated wall-clock length.
	// A value beyond the sealed max episode duration scripts a genuine
	// runaway episode, which the controller must stop with H24.
	LogicalDuration time.Duration
}

// simEpisode is the simulated episode's phase. The offline clock is driven
// by the controller's poll (After) while the runner goroutine does real
// filesystem work; these phases make logical time independent of real-time
// scheduling (Day 9 A1, H24 RUNAWAY_EPISODE race).
type simEpisode int

const (
	simIdle     simEpisode = iota
	simPending             // the controller entered EPISODE_RUNNING; Run has not started yet
	simWorking             // Run is doing its real-time work: logical time is frozen
	simHolding             // work done: a scripted episode stays running until released by Observe
	simReleased            // Run was released and has not returned yet
	simReturned            // Run returned: logical time is frozen until the controller leaves EPISODE_RUNNING
)

// Sim is the completely non-live harness: no cluster, no namespace, no
// traffic, no sysctl. Its runner creates the run directory and writes the
// episode's experiment truth through experimenttruth.Write (as arena-gate
// does); its evidence reader synthesizes archive, manifest and sidecar
// from the sealed schedule slot.
type Sim struct {
	Sealed      production.Sealed
	Runtime     production.Runtime
	Authority   canary.Authority
	Outcomes    map[int64]SimOutcome
	Host        campaignrun.HostReport
	Roots       map[string]string
	Others      []string
	Clock       *campaignrun.FakeClock
	DiskFreeGiB float64
	// Pilot, when set, makes the Sim read D9 pilot schedules and leave the
	// run log and DQ sidecar as files (D9 custody seals real trees).
	Pilot *production.PilotAuthority
	// Archiver, when set (snapshot tests), writes the episode's finalized
	// archive into the run directory, as arena-gate would.
	Archiver func(p production.SlotPlan, truth experimenttruth.Record) error

	mu      sync.Mutex
	leaked  map[string]bool
	running bool
	during  float64
	Runs    map[int64]int

	cond    *sync.Cond // on mu
	ep      simEpisode
	epStart time.Time
	epHold  time.Duration
	held    int
	release chan struct{}
}

func (s *Sim) condLocked() *sync.Cond {
	if s.cond == nil {
		s.cond = sync.NewCond(&s.mu)
	}

	return s.cond
}

func (s *Sim) setEpisodeLocked(ep simEpisode) {
	s.ep = ep
	s.condLocked().Broadcast()
}

// NewSim is a healthy simulated cohort.
func NewSim(s production.Sealed, rt production.Runtime, a canary.Authority) *Sim {
	c := s.Authority
	nodes := []campaignrun.NodeStatus{}
	inotify, images := map[string]int{}, map[string]string{}
	for _, n := range c.Cohort.Nodes {
		nodes = append(nodes, campaignrun.NodeStatus{Name: n, Ready: true, Pressure: []string{}})
		inotify[n] = c.Controller.InotifyMaxUserInstances
		images[n] = a.RuntimeImageID
	}

	return &Sim{Sealed: s, Runtime: rt, Authority: a, Outcomes: map[int64]SimOutcome{}, Roots: map[string]string{"/sim/protected/freeze": "digest-freeze"},
		Host: campaignrun.HostReport{CPUs: c.Cohort.HostCPUs, MemTotalGiB: float64(c.Cohort.HostMemTotalGiBMin) + 2, MemAvailableGiB: 59,
			DiskPath: "/sim", DiskFreeGiB: 111, DiskUsedPct: 43, InotifyInstances: c.Controller.InotifyMaxUserInstances,
			InotifyWatches: 520106, NodeInotify: inotify, Nodes: nodes, KubeSystemUID: c.Cohort.KubeSystemUID, ImageOnNodes: images, PrometheusReady: true},
		Clock: campaignrun.NewFakeClock(time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)), DiskFreeGiB: 111,
		leaked: map[string]bool{}, Runs: map[int64]int{}}
}

// After is the offline poll timer. Logical time advances only while no
// simulated runner work is in flight, so real-time scheduling (a loaded
// host, slow fsync, -race) can never move the simulated episode past its
// limit (Day 9 A1: this replaces 17a2e69's 1 ms sleep, which only made the
// race less likely):
//
//   - while the controller has started an episode whose runner has not
//     finished its work (simPending, simWorking) or has been released but
//     not returned (simReleased), After blocks;
//   - while a scripted episode is held after its work (simHolding), each
//     poll advances the clock by d;
//   - after the runner returned (simReturned), After never fires: the
//     controller's poll blocks until it receives the runner's result
//     (D9-014), and logical time does not move.
//
// The Sim works with any controller clock: the hold is released by
// Observe, never by After. It affects only offline simulation.
func (s *Sim) After(d time.Duration) <-chan time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.ep == simPending || s.ep == simWorking || s.ep == simReleased {
		s.condLocked().Wait()
	}
	if s.ep == simReturned {
		// D9-014: the runner has returned to the Sim but its result may not
		// have reached the controller yet (a starved goroutine, a wrapper's
		// post-run work). A fired channel here let the episode poll spin,
		// appending OBSERVATION records with frozen logical time until the
		// test binary was OOM-killed. This channel never fires: the poll
		// blocks until the runner's done (or the episode context) arrives.
		// Every other After caller observes a non-episode phase first,
		// which leaves simReturned.
		return make(chan time.Time)
	}

	return s.Clock.After(d)
}

// Disk is the simulated disk probe.
func (s *Sim) Disk() (float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running && s.during > 0 {
		return s.during, nil
	}

	return s.DiskFreeGiB, nil
}

// slotOf reads the context's sealed schedule slot (D7, or the D9 pilot
// when the Sim has the pilot authority).
func (s *Sim) slotOf(ctx factory.CampaignContext) (production.Slot, error) {
	sel := ctx.ProductionSelection
	if sel == nil {
		return production.Slot{}, errors.New("sim: not a production context")
	}
	raw, err := os.ReadFile(sel.SchedulePath)
	if err != nil {
		return production.Slot{}, err
	}
	sc, err := production.DecodeSchedule(raw, sel.ScheduleSHA256)
	if err != nil && s.Pilot != nil {
		sc, err = production.DecodePilotSchedule(raw, sel.ScheduleSHA256, *s.Pilot)
	}
	if err != nil {
		return production.Slot{}, err
	}
	sl, ok := sc.SlotFor(sel.Sequence)
	if !ok {
		return production.Slot{}, errors.New("sim: no slot")
	}

	return sl, nil
}

// Run is the simulated arena-gate. Its real-time work is followed by a
// hold until the controller's release poll (see After), or until the
// episode is cancelled.
func (s *Sim) Run(ctx context.Context, p production.SlotPlan) error {
	s.mu.Lock()
	s.epStart, s.epHold, s.held, s.release = s.Clock.Now(), s.Outcomes[p.Sequence].LogicalDuration, 0, make(chan struct{})
	release := s.release
	s.setEpisodeLocked(simWorking)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.setEpisodeLocked(simReturned)
		s.mu.Unlock()
	}()
	started, err := s.work(p)
	// Only an outcome that scripts mid-episode behaviour holds the episode
	// open after its work, so the controller deterministically observes it
	// running (DiskFreeDuring) or for its LogicalDuration.
	out := s.outcome(p.Sequence)
	if !started || (out.DiskFreeDuring == 0 && out.LogicalDuration == 0) {
		return err
	}
	s.mu.Lock()
	s.setEpisodeLocked(simHolding)
	s.mu.Unlock()
	select {
	case <-release:
	case <-ctx.Done():
	}

	return err
}

// work is the simulated runner's real filesystem work. started reports
// whether the run directory was created (the episode began).
func (s *Sim) work(p production.SlotPlan) (bool, error) {
	if err := os.Mkdir(p.RunDir, 0o700); err != nil {
		return false, fmt.Errorf("run dir %s must not exist yet: %w", p.RunDir, err)
	}
	s.mu.Lock()
	s.Runs[p.Sequence]++
	out := s.Outcomes[p.Sequence]
	s.running, s.during = true, out.DiskFreeDuring
	if out.LeakWorld {
		s.leaked["arena-"+p.EpisodeID] = true
	}
	s.mu.Unlock()
	if out.OnRun != nil {
		out.OnRun()
	}
	if out.RunnerError != "" {
		return true, errors.New(out.RunnerError)
	}
	if out.NoTruth {
		return true, nil
	}
	sl, err := s.slotOf(p.Context)
	if err != nil {
		return true, err
	}
	ctx := p.Context
	if out.TruthWrongTarget && ctx.ControlledFault != nil {
		cf := *ctx.ControlledFault
		cf.TargetService = "svc-999"
		ctx.ControlledFault = &cf
	}
	t0 := s.Clock.Now()
	in := experimenttruth.Input{CampaignID: s.Sealed.Authority.CampaignID, Sequence: p.Sequence, EpisodeID: p.EpisodeID, Context: ctx,
		WindowStart: t0, WindowEnd: t0.Add(720 * time.Second), BaselineStart: t0.Add(-157 * time.Second), BaselineEnd: t0.Add(-37 * time.Second),
		TruthSeal: "sha256:" + digest("truth-"+p.EpisodeID), ScenarioDigest: "sha256:" + digest("scenario-"+p.EpisodeID),
		ScientificManifestSHA256: digest("manifest-" + p.EpisodeID)}
	if sl.Fault != nil {
		// Harness instants are wall-clock (nanosecond) readings, never on
		// the 15 s metric grid.
		applied := t0.Add(200*time.Second + 123456789*time.Nanosecond)
		in.Fault = &experimenttruth.FaultRun{RecoveryMode: "TARGET_NATIVE_TTL", InjectStartedAt: applied, AppliedAt: applied,
			ActuationConfirmedAt: applied.Add(time.Second), ActuationApplied: true, EffectEnd: applied.Add(240 * time.Second),
			EffectRecordedAt: applied.Add(90 * time.Second), RecoveryRequestedAt: applied.Add(240 * time.Second), RemovedAt: applied.Add(240 * time.Second),
			RecoveryEnd: applied.Add(280*time.Second + 7654321*time.Nanosecond), RecoveryOutcome: "RECOVERED", Outcome: "APPLIED/OBSERVED/RECOVERED",
			PlannedOffset: 180 * time.Second, OnsetShift: 20 * time.Second, TTL: 240 * time.Second}
	}
	if sl.FaultB != nil && ctx.ControlledFaultB != nil {
		// C14-COMPOUND: member B, applied 120 s after member A (DC-1).
		applied := t0.Add(320*time.Second + 223456789*time.Nanosecond)
		in.FaultB = &experimenttruth.FaultRun{RecoveryMode: "CONTROLLER_RECONCILE", InjectStartedAt: applied, AppliedAt: applied,
			ActuationConfirmedAt: applied.Add(time.Second), ActuationApplied: true, EffectEnd: applied.Add(75 * time.Second),
			EffectRecordedAt: applied.Add(75 * time.Second), RecoveryRequestedAt: applied.Add(75 * time.Second), RemovedAt: applied.Add(2 * time.Second),
			RecoveryEnd: applied.Add(160 * time.Second), RecoveryOutcome: "RECOVERED", Outcome: "APPLIED/OBSERVED/RECOVERED",
			PlannedOffset: 240 * time.Second, OnsetShift: 60 * time.Second, TTL: 240 * time.Second}
	}
	rec, err := experimenttruth.Build(in)
	if err != nil {
		return true, err
	}
	if _, err := experimenttruth.Write(p.ExperimentTruthRoot, rec); err != nil {
		return true, err
	}
	if s.Archiver != nil {
		if err := s.Archiver(p, rec); err != nil {
			return true, err
		}
	}
	if s.Pilot != nil {
		// As arena-gate does: the run log and the DQ sidecar are files in
		// the sealed trees (custody refuses empty directories).
		if err := os.WriteFile(filepath.Join(p.RunDir, "arena-gate-run.log"), []byte("simulated arena-gate run "+p.EpisodeID+"\n"), 0o600); err != nil {
			return true, err
		}
		side, _, err := s.Sidecar(p.DQSidecarRoot, p.EpisodeID)
		if err != nil {
			return true, err
		}
		raw, err := json.Marshal(side)
		if err != nil {
			return true, err
		}
		if err := os.WriteFile(filepath.Join(p.DQSidecarRoot, p.EpisodeID+".json"), raw, 0o600); err != nil {
			return true, err
		}
	}

	return true, nil
}

// Observe returns the simulated read-only observation.
func (s *Sim) Observe(_ context.Context, phase, floors string, withRoots bool) campaignrun.Observation {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The controller's first EPISODE_RUNNING observation follows the start of
	// the runner goroutine, which may not have been scheduled yet: freeze
	// logical time until Run begins. Any other phase means the controller
	// has left the episode loop.
	switch {
	case phase == canary.PhaseEpisode && s.ep == simIdle:
		s.setEpisodeLocked(simPending)
	case phase == canary.PhaseEpisode && s.ep == simHolding:
		// A held episode is released at the second observation after its
		// work: at least one full observation (and disk probe) of the
		// finished-but-running episode, and its LogicalDuration elapsed.
		s.held++
		if s.held >= 2 && s.Clock.Now().Sub(s.epStart) >= s.epHold {
			close(s.release)
			s.setEpisodeLocked(simReleased)
		}
	case phase != canary.PhaseEpisode && (s.ep == simReturned || s.ep == simPending):
		s.setEpisodeLocked(simIdle)
	}
	o := canary.Observation{At: s.Clock.Now(), Phase: phase, Worlds: []string{}, Terminating: []string{},
		SourceManifestSHA256: s.Authority.SourceManifestSHA256, ArenaGateSHA256: s.Authority.ArenaGateSHA256,
		ArenaCtlSHA256: s.Authority.ArenaCtlSHA256, RuntimeImageID: s.Authority.RuntimeImageID, FrozenDatasets: s.Authority.FrozenDatasets,
		OldCampaignPaused: true}
	for w := range s.leaked {
		if phase != canary.PhaseEpisode {
			o.Worlds = append(o.Worlds, w)
		}
	}
	obs := campaignrun.Observation{Canary: o, OtherControllers: s.Others}
	if floors != "" {
		h := s.Host
		obs.Host = &h
	}
	if withRoots {
		obs.ProtectedRoots = map[string]string{}
		for k, v := range s.Roots {
			obs.ProtectedRoots[k] = v
		}
	}

	return obs
}

func digest(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

func (s *Sim) outcome(seq int64) SimOutcome {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.Outcomes[seq]
}

func contextOfRunDir(runDir string) (factory.CampaignContext, error) {
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(runDir), "plan", "context.json"))
	if err != nil {
		return factory.CampaignContext{}, err
	}

	return factory.LoadCampaignContextBytes(raw)
}

// Manifest synthesizes the episode's dataset manifest.
func (s *Sim) Manifest(runDir, episodeID string) (dataset.Manifest, string, error) {
	ctx, err := contextOfRunDir(runDir)
	if err != nil {
		return dataset.Manifest{}, "", err
	}
	sl, err := s.slotOf(ctx)
	if err != nil {
		return dataset.Manifest{}, "", err
	}
	out := s.outcome(sl.Sequence)
	disp := out.Disposition
	if disp == "" {
		disp = string(dataset.Trainable)
	}
	m := dataset.Manifest{Schema: "arena.dataset.manifest.v1", EpisodeID: episodeID, EpisodeSeed: sl.Seed,
		ArchiveSHA256: digest("archive-" + episodeID), ArchiveComplete: out.Archive != "incomplete", EpisodeState: "ARCHIVED", CleanupState: "COMPLETE",
		TruthSeal: "sha256:" + digest("truth-"+episodeID), BrainViewSHA256: digest("brain-" + episodeID),
		Decision: dataset.Decision{Disposition: dataset.Disposition(disp), Reasons: []dataset.Reason{}}}
	for _, r := range out.ScientificReasons {
		m.Decision.Reasons = append(m.Decision.Reasons, dataset.Reason(r))
	}

	return m, digest(m), nil
}

// Archive synthesizes consistent archive evidence unless scripted.
func (s *Sim) Archive(runDir, episodeID string, m *dataset.Manifest) campaignrun.ArchiveEvidence {
	ctx, _ := contextOfRunDir(runDir)
	var out SimOutcome
	if sl, err := s.slotOf(ctx); err == nil {
		out = s.outcome(sl.Sequence)
	}
	sha := digest("archive-" + episodeID)
	ev := campaignrun.ArchiveEvidence{EpisodeID: episodeID, Present: true, SHA256: sha, Size: 11913139, SHAFile: sha, CompleteMarker: true,
		CompleteSHA256: sha, CompleteSize: 11913139, CompleteEpisode: episodeID, EnvelopeState: "COMPLETE", EnvelopeCleanup: "CLEAN",
		EnvelopeHistory: []string{"ARCHIVED", "DESTROYING", "DESTROYED", "COMPLETE"}, EnvelopeSHA256: sha, Readable: true, Members: 10,
		InternalEntries: 9, EntryMismatches: []string{}, InternalTruthSeal: "sha256:" + digest("truth-"+episodeID), InternalBrainViewSHA256: digest("brain-" + episodeID)}
	if m != nil {
		ev.ManifestArchiveSHA256, ev.ManifestArchiveComplete = m.ArchiveSHA256, m.ArchiveComplete
		ev.ManifestTruthSeal, ev.ManifestBrainViewSHA256 = m.TruthSeal, m.BrainViewSHA256
	}
	switch out.Archive {
	case "incomplete":
		ev.CompleteMarker = false
	case "unreadable":
		ev.Readable, ev.ReadError = false, "zstd: invalid input"
	case "checksum":
		ev.SHA256 = digest("tampered")
	}

	return ev
}

// ExperimentTruth reads the record the simulated runner wrote.
func (s *Sim) ExperimentTruth(root, episodeID string) (experimenttruth.Record, string, error) {
	return FileEvidence{}.ExperimentTruth(root, episodeID)
}

// Sidecar synthesizes the episode's DQ sidecar from the sealed slot.
func (s *Sim) Sidecar(sidecarRoot, episodeID string) (factory.DQSidecar, string, error) {
	private := filepath.Dir(sidecarRoot) // <root>/evaluator-private/Pn
	runDir := filepath.Join(filepath.Dir(filepath.Dir(private)), "episodes", filepath.Base(private), "run")
	ctx, err := contextOfRunDir(runDir)
	if err != nil {
		return factory.DQSidecar{}, "", err
	}
	sl, err := s.slotOf(ctx)
	if err != nil {
		return factory.DQSidecar{}, "", err
	}
	out := s.outcome(sl.Sequence)
	m, manifestSHA, _ := s.Manifest(runDir, episodeID)
	cov := 100.0
	resets := 0
	sigs := []factory.SignalCompleteness{}
	for _, name := range []string{"cpu_usage/ds-001", "memory_working_set/ds-001", "ingress_http_requests/svc-000"} {
		c := cov
		sigs = append(sigs, factory.SignalCompleteness{Signal: name, State: factory.SignalObservedValue, SampleCount: 48, ExpectedSampleCount: 48, CoveragePct: &c, CounterResetCount: &resets})
	}
	sum := factory.TelemetryCompletenessSummary{Expected: 3, ObservedValue: 3, MinCoveragePct: &cov}
	one := 1.0
	val := factory.EvidenceValue{State: factory.SignalObservedValue, Value: &one}
	na := factory.EvidenceValue{State: factory.SignalNotApplicable, Reason: "no limit declared"}
	w := factory.WorkloadResourceUsage{Workload: "ds-001", CPUMeanCores: val, CPUPeakCores: val, MemoryMeanBytes: val, MemoryPeakBytes: val,
		CPURequestCores: val, CPULimitCores: na, MemoryRequestBytes: val, MemoryLimitBytes: na, CPURequestUtil: val,
		CPULimitSaturation: na, MemoryRequestUtil: val, MemoryLimitSaturation: na}
	res := &factory.ResourceUsageRecord{Namespace: "arena-" + episodeID, Workloads: []factory.WorkloadResourceUsage{w},
		TotalCPUMeanCores: val, TotalMemoryMeanBytes: val, CPUPressure: na, MemoryPressure: na}
	gen := sl.Sequence
	verdict := m.Decision.Disposition
	fitness := out.Fitness
	if fitness == "" {
		fitness = string(factory.FitnessInclude)
		if verdict == dataset.NotTrainable {
			fitness = string(factory.FitnessExclude)
		}
	}
	reasons := []factory.DQReason{}
	if verdict == dataset.NotTrainable {
		reasons = append(reasons, factory.DQScientificallyNotTrainable)
	}
	for _, r := range out.FitnessReasons {
		reasons = append(reasons, factory.DQReason(r))
	}
	nearest := sl.Novelty.NearestWorld
	side := factory.DQSidecar{Schema: factory.DQSidecarSchema, DatasetQualityContract: factory.DatasetQualityContract, EpisodeID: episodeID,
		ScientificVerdict: verdict, ScientificManifestSHA256: manifestSHA, GenerationConfigVersion: factory.GenerationConfigVersion,
		Provenance: &factory.ProvenanceV2{Schema: factory.ProvenanceSchema, Program: s.Sealed.Authority.Program, CampaignOrigin: s.Sealed.Authority.CampaignID,
			CampaignGeneration: &gen, SelectionMode: factory.SelectionCampaignSampling, QualificationMode: ctx.QualificationMode,
			GeneratorSHA: s.Runtime.GeneratorSHA, GeneratorConfigVersion: "v4", WorldSchemaVersion: "v1",
			CampaignAuthoritySHA256: s.Sealed.SHA256, RuntimeCohortID: s.Sealed.Authority.Cohort.ID},
		LoadProfile:           &factory.LoadProfileRecord{LoadProfileQualified: factory.LoadQualifiedYes},
		TelemetryCompleteness: &factory.TelemetryCompletenessReport{Schema: factory.TelemetryCompletenessSchema, Signals: sigs},
		TelemetrySummary:      &sum, ResourceUsage: res,
		Topology: &factory.TopologyDiversity{TopologyFingerprint: *sl.Fingerprint, CorpusSize: 53, NearestExistingWorld: &nearest,
			NearDuplicateScore: sl.Novelty.NearestDuplicateScore, NoveltyScore: sl.Novelty.NoveltyScore},
		DatasetFitness: factory.DatasetFitness(fitness), FitnessReasons: reasons}
	if rs, err := ctx.LoadReference(); err == nil {
		r := rs.Record()
		side.TopologyReferenceSet = &r
	}
	if sl.Fault != nil && !out.DropCFRecord {
		rps := 2.5
		side.ControlledFaultLoad = &factory.ControlledFaultLoadRecord{Version: factory.ControlledFaultLoadQualificationVersion, TargetService: sl.Fault.TargetService,
			TargetObservedRPS: &rps, MinTargetRPS: factory.ControlledFaultMinTargetRPS, PreInjectionLoadQualified: factory.LoadQualifiedYes,
			Verdict: factory.LoadQualifiedYes, Reasons: []factory.ControlledFaultLoadReason{}}
		if sl.FaultB != nil {
			// C14-COMPOUND: member B on member A's pre-fault segment.
			rb := 1.6
			cb := *side.ControlledFaultLoad
			cb.TargetService, cb.TargetObservedRPS = sl.FaultB.TargetService, &rb
			side.CompoundFaultLoad = &cb
		}
	}

	return side, digest(side), nil
}

// Interface checks.
var (
	_ Runner   = (*Sim)(nil)
	_ Observer = (*Sim)(nil)
	_ Evidence = (*Sim)(nil)
)
