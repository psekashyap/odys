package campaignrun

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
	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
)

// SimOutcome scripts one generation of the offline harness. The zero value
// is a clean TRAINABLE + INCLUDE episode.
type SimOutcome struct {
	Disposition             string   // TRAINABLE (default) or NOT_TRAINABLE
	Fitness                 string   // INCLUDE (default) / REVIEW / EXCLUDE
	FitnessReasons          []string // DQ reasons
	ScientificReasons       []string
	RunnerError             string
	Archive                 string // "", "incomplete", "unreadable", "checksum"
	ManifestSidecarMismatch bool
	VerdictRewrite          bool
	ZeroFill                bool
	MissingCPU              bool
	CollectionFailed        bool
	LeakWorld               bool
	SecondWorld             bool
	EnvelopeNotClean        bool
	DQContract              string // non-empty: the sidecar names this DQ contract
}

// Sim is the completely non-live offline harness: an in-memory world, a
// runner that only creates the run directory, a read-only observer of the
// simulated host, and an evidence reader that synthesizes the episode's
// evidence from the freeze the controller wrote. It never touches a
// cluster, a namespace, a sysctl or traffic.
type Sim struct {
	Sealed     campaign.SealedConfigV2
	Authority  canary.Authority
	Outcomes   map[int64]SimOutcome
	Host       HostReport
	Roots      map[string]string
	Frozen     map[string]map[string]string
	Others     []string
	PausedDay6 bool
	Clock      *FakeClock

	mu      sync.Mutex
	running map[string]bool
	leaked  map[string]bool
	Runs    map[int64]int
}

// NewSim is a healthy simulated cohort for s.
func NewSim(s campaign.SealedConfigV2, a canary.Authority) *Sim {
	c := s.Config
	nodes := []NodeStatus{}
	inotify, images := map[string]int{}, map[string]string{}
	for _, n := range c.Cohort.Nodes {
		nodes = append(nodes, NodeStatus{Name: n, Ready: true, Pressure: []string{}})
		inotify[n] = c.Controller.HostFloors.InotifyMaxUserInstances
		images[n] = a.RuntimeImageID
	}
	frozen := map[string]map[string]string{}
	for k, v := range a.FrozenDatasets {
		frozen[k] = map[string]string{}
		for f, d := range v {
			frozen[k][f] = d
		}
	}

	return &Sim{Sealed: s, Authority: a, Outcomes: map[int64]SimOutcome{}, PausedDay6: true, Frozen: frozen,
		Roots: map[string]string{"/sim/protected/a": "digest-a"},
		Host: HostReport{CPUs: c.Cohort.HostCPUs, MemTotalGiB: float64(c.Cohort.HostMemTotalGiBMin) + 2, MemAvailableGiB: 59,
			DiskPath: "/sim", DiskFreeGiB: 28, DiskUsedPct: 72, InotifyInstances: c.Controller.HostFloors.InotifyMaxUserInstances,
			InotifyWatches: 520106, NodeInotify: inotify, Nodes: nodes, KubeSystemUID: c.Cohort.KubeSystemUID, ImageOnNodes: images, PrometheusReady: true},
		running: map[string]bool{}, leaked: map[string]bool{}, Runs: map[int64]int{},
		Clock: NewFakeClock(time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC))}
}

// FakeClock is a deterministic clock: After(d) advances it by d and fires
// immediately, so no offline test waits a real poll interval.
type FakeClock struct {
	mu sync.Mutex
	t  time.Time
}

// NewFakeClock starts a fake clock at t.
func NewFakeClock(t time.Time) *FakeClock { return &FakeClock{t: t} }

// Now is the fake time.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

// After advances the clock by d and returns a fired channel.
func (c *FakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.t = c.t.Add(d)
	t := c.t
	c.mu.Unlock()
	ch := make(chan time.Time, 1)
	ch <- t

	return ch
}

func freezeOfRunDir(runDir string) (campaign.FreezeV2, error) {
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(runDir)), "selection", "FREEZE.json"))
	if err != nil {
		return campaign.FreezeV2{}, err
	}

	return campaign.DecodeFreezeV2(raw)
}

// Run is the simulated arena-gate: it creates the run directory exactly
// once (as the real runner does) and finishes the episode in memory.
func (s *Sim) Run(_ context.Context, c canary.Candidate) error {
	f, err := freezeOfRunDir(c.RunDir)
	if err != nil {
		return err
	}
	if err := os.Mkdir(c.RunDir, 0o700); err != nil {
		return fmt.Errorf("run dir %s must not exist yet: %w", c.RunDir, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Runs[f.CampaignGeneration]++
	out := s.Outcomes[f.CampaignGeneration]
	if out.LeakWorld {
		s.leaked["arena-"+c.EpisodeID] = true
	}
	if out.RunnerError != "" {
		return errors.New(out.RunnerError)
	}

	return nil
}

// Observe returns the simulated read-only observation.
func (s *Sim) Observe(_ context.Context, phase, floors string, cand *canary.Candidate, withRoots bool) Observation {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := canary.Observation{At: s.Clock.Now(), Phase: phase, Worlds: []string{}, Terminating: []string{},
		SourceManifestSHA256: s.Authority.SourceManifestSHA256, ArenaGateSHA256: s.Authority.ArenaGateSHA256,
		ArenaCtlSHA256: s.Authority.ArenaCtlSHA256, RuntimeImageID: s.Authority.RuntimeImageID, FrozenDatasets: s.Frozen,
		OldCampaignPaused: s.PausedDay6}
	if cand != nil && phase == canary.PhaseEpisode {
		o.Worlds = append(o.Worlds, "arena-"+cand.EpisodeID)
		if f, err := freezeOfRunDir(cand.RunDir); err == nil && s.Outcomes[f.CampaignGeneration].SecondWorld {
			o.Worlds = append(o.Worlds, "arena-ep-intruder000000000000")
		}
	}
	for w := range s.leaked {
		if phase != canary.PhaseEpisode {
			o.Worlds = append(o.Worlds, w)
		}
	}
	obs := Observation{Canary: o, OtherControllers: s.Others}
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

func (s *Sim) outcomeOf(runDir string) (campaign.FreezeV2, SimOutcome, error) {
	f, err := freezeOfRunDir(runDir)
	if err != nil {
		return campaign.FreezeV2{}, SimOutcome{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	return f, s.Outcomes[f.CampaignGeneration], nil
}

func (o SimOutcome) disposition() string {
	if o.Disposition == "" {
		return string(dataset.Trainable)
	}

	return o.Disposition
}

// Manifest synthesizes the episode's dataset manifest.
func (s *Sim) Manifest(runDir, episodeID string) (dataset.Manifest, string, error) {
	f, out, err := s.outcomeOf(runDir)
	if err != nil {
		return dataset.Manifest{}, "", err
	}
	archiveSHA := digest("archive-" + episodeID)
	m := dataset.Manifest{Schema: "arena.dataset.manifest.v1", EpisodeID: episodeID, EpisodeSeed: f.Selected.Seed,
		ArchiveSHA256: archiveSHA, ArchiveComplete: out.Archive != "incomplete", EpisodeState: "ARCHIVED", CleanupState: "COMPLETE",
		TruthSeal: "sha256:" + digest("truth-"+episodeID), BrainViewSHA256: digest("brain-" + episodeID),
		Decision: dataset.Decision{Disposition: dataset.Disposition(out.disposition()), Reasons: []dataset.Reason{}}}
	for _, r := range out.ScientificReasons {
		m.Decision.Reasons = append(m.Decision.Reasons, dataset.Reason(r))
	}

	return m, digest(m), nil
}

// Archive synthesizes the archive evidence (consistent unless scripted).
func (s *Sim) Archive(runDir, episodeID string, m *dataset.Manifest) ArchiveEvidence {
	_, out, _ := s.outcomeOf(runDir)
	sha := digest("archive-" + episodeID)
	ev := ArchiveEvidence{EpisodeID: episodeID, Present: true, SHA256: sha, Size: 13617613, SHAFile: sha, CompleteMarker: true,
		CompleteSHA256: sha, CompleteSize: 13617613, CompleteEpisode: episodeID, EnvelopeState: "COMPLETE", EnvelopeCleanup: "CLEAN",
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
	if out.EnvelopeNotClean {
		ev.EnvelopeCleanup = "DIRTY"
	}

	return ev
}

// Sidecar synthesizes the episode's DQ sidecar from the freeze.
func (s *Sim) Sidecar(sidecarRoot, episodeID string) (factory.DQSidecar, string, error) {
	runRoot := filepath.Join(filepath.Dir(sidecarRoot), "run")
	entries, err := os.ReadDir(runRoot)
	if err != nil || len(entries) != 1 {
		return factory.DQSidecar{}, "", fmt.Errorf("sim: no run under %s", runRoot)
	}
	runDir := filepath.Join(runRoot, entries[0].Name())
	f, out, err := s.outcomeOf(runDir)
	if err != nil {
		return factory.DQSidecar{}, "", err
	}
	m, manifestSHA, _ := s.Manifest(runDir, episodeID)
	g := f.CampaignGeneration
	cov := 100.0
	sigs := []factory.SignalCompleteness{}
	for _, name := range []string{"cpu_usage/ds-001", "memory_working_set/ds-001", "cpu_usage/svc-001", "memory_working_set/svc-001", "ingress_http_requests/svc-000"} {
		c := cov
		resets := 0
		sigs = append(sigs, factory.SignalCompleteness{Signal: name, State: factory.SignalObservedValue, SampleCount: 48, ExpectedSampleCount: 37, CoveragePct: &c, CounterResetCount: &resets})
	}
	if out.MissingCPU {
		sigs[0].State, sigs[0].SampleCount, sigs[0].CoveragePct = factory.SignalMissing, 0, nil
	}
	if out.CollectionFailed {
		sigs[2].State, sigs[2].Reason = factory.SignalCollectionFailed, "fetch failed"
	}
	sum := factory.TelemetryCompletenessSummary{}
	var minCov *float64
	for _, sg := range sigs {
		sum.Expected++
		switch sg.State {
		case factory.SignalObservedValue:
			sum.ObservedValue++
		case factory.SignalMissing:
			sum.Missing++
		case factory.SignalCollectionFailed:
			sum.CollectionFailed++
		}
		if sg.CoveragePct != nil && (minCov == nil || *sg.CoveragePct < *minCov) {
			v := *sg.CoveragePct
			minCov = &v
		}
	}
	sum.MinCoveragePct = minCov
	one := 1.0
	val := factory.EvidenceValue{State: factory.SignalObservedValue, Value: &one}
	na := factory.EvidenceValue{State: factory.SignalNotApplicable, Reason: "no limit declared"}
	w := factory.WorkloadResourceUsage{Workload: "ds-001", CPUMeanCores: val, CPUPeakCores: val, MemoryMeanBytes: val, MemoryPeakBytes: val,
		CPURequestCores: val, CPULimitCores: na, MemoryRequestBytes: val, MemoryLimitBytes: na, CPURequestUtil: val,
		CPULimitSaturation: na, MemoryRequestUtil: val, MemoryLimitSaturation: na}
	if out.ZeroFill {
		zero := 0.0
		w.CPULimitCores = factory.EvidenceValue{State: factory.SignalMissing, Value: &zero, Reason: "zero-filled"}
	}
	res := &factory.ResourceUsageRecord{Namespace: "arena-" + episodeID, Workloads: []factory.WorkloadResourceUsage{w},
		TotalCPUMeanCores: val, TotalMemoryMeanBytes: val, CPUPressure: na, MemoryPressure: na}
	gen := g
	verdict := m.Decision.Disposition
	if out.VerdictRewrite {
		verdict = dataset.Trainable
		if m.Decision.Disposition == dataset.Trainable {
			verdict = dataset.NotTrainable
		}
	}
	if out.ManifestSidecarMismatch {
		manifestSHA = digest("another manifest")
	}
	fitness := out.Fitness
	if fitness == "" {
		fitness = string(factory.FitnessInclude)
		if verdict == dataset.NotTrainable {
			fitness = string(factory.FitnessExclude)
		}
	}
	reasons := []factory.DQReason{}
	if verdict == dataset.NotTrainable {
		// As factory.EvaluateDQ does: NOT_TRAINABLE always carries this
		// EXCLUDE reason.
		reasons = append(reasons, factory.DQScientificallyNotTrainable)
	}
	qualified := factory.LoadQualifiedYes
	for _, r := range out.FitnessReasons {
		reasons = append(reasons, factory.DQReason(r))
		if r == string(factory.DQLoadProfileNotQualified) {
			qualified = factory.LoadQualifiedNo
		}
	}
	nearest := f.Selected.NearestWorld
	side := factory.DQSidecar{Schema: factory.DQSidecarSchema, DatasetQualityContract: factory.DatasetQualityContract, EpisodeID: episodeID,
		ScientificVerdict: verdict, ScientificManifestSHA256: manifestSHA, GenerationConfigVersion: factory.GenerationConfigVersion,
		Provenance: &factory.ProvenanceV2{Schema: factory.ProvenanceSchema, Program: f.Program, CampaignOrigin: f.CampaignID,
			CampaignGeneration: &gen, SelectionMode: factory.SelectionCampaignSampling, QualificationMode: factory.QualificationNone,
			GeneratorSHA: f.Runtime.GeneratorSHA, GeneratorConfigVersion: f.GenerationConfigVersion, WorldSchemaVersion: f.WorldSchemaVersion,
			CampaignAuthoritySHA256: f.SelectorConfigSHA256, RuntimeCohortID: f.RuntimeCohortID},
		LoadProfile:           &factory.LoadProfileRecord{LoadProfileQualified: qualified},
		TelemetryCompleteness: &factory.TelemetryCompletenessReport{Schema: factory.TelemetryCompletenessSchema, Signals: sigs},
		TelemetrySummary:      &sum, ResourceUsage: res,
		Topology: &factory.TopologyDiversity{TopologyFingerprint: f.Selected.Fingerprint, CorpusSize: 53, NearestExistingWorld: &nearest,
			NearDuplicateScore: f.Selected.NearestDuplicateScore, NoveltyScore: f.Selected.NoveltyScore},
		DatasetFitness: factory.DatasetFitness(fitness), FitnessReasons: reasons}
	if out.CollectionFailed {
		res.FailedFetches = 1
	}
	if out.DQContract != "" {
		side.DatasetQualityContract = out.DQContract
	}

	return side, digest(side), nil
}

// Interface checks.
var (
	_ canary.Runner = (*Sim)(nil)
	_ Observer      = (*Sim)(nil)
	_ Evidence      = (*Sim)(nil)
)
