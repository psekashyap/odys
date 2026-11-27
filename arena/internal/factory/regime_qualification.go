package factory

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// RegimeQualificationSchema identifies a source-level regime qualification
// report: what a deterministic seed sample of each regime generates, and
// which healthy load profiles each emitted world can honestly carry. It is
// produced from source alone -- no cluster, no workload, no observation --
// and is evidence about the generator, never about any episode.
const RegimeQualificationSchema = "arena.factory.regime-qualification.v1"

// Profile statuses of one world. They are decided before any episode, from
// the world's own capacity and topology, and are never telemetry states:
// INELIGIBLE and NOT_APPLICABLE say the world cannot carry the profile,
// which is not the same as a signal being MISSING after an episode.
const (
	ProfileStatusEligible      = "ELIGIBLE"
	ProfileStatusIneligible    = "INELIGIBLE"
	ProfileStatusNotApplicable = "NOT_APPLICABLE"
)

// World generation outcomes.
const (
	WorldEmitted    = "EMITTED"
	WorldFailClosed = "FAIL_CLOSED"
)

// Regime qualification thresholds. A regime is GREEN when its seed sample
// has a non-trivial population of emitted, capacity-safe worlds that can
// carry the ladder tiers; a stochastic generator may reject seeds, but it
// may not reject (almost) all of them, and it may never emit an unsafe one.
const (
	// MinEmittedWorlds and MinEmittedFraction: at least this many emitted
	// worlds, and at least this share of the attempted seeds.
	MinEmittedWorlds   = 5
	MinEmittedFraction = 0.10
	// MinTierWorlds: at least this many emitted worlds eligible for each
	// of LOW, NORMAL and HIGH.
	MinTierWorlds = 5
)

// RegimeQualificationConfig is the deterministic sample.
type RegimeQualificationConfig struct {
	Regimes            []string `json:"regimes"`
	SeedStart          int64    `json:"seed_start"`
	SeedCount          int      `json:"seed_count"`
	GeneratorSHA       string   `json:"generator_sha"`
	WorldSchemaVersion string   `json:"world_schema_version"`
	// Workers bounds concurrency; it never changes the report.
	Workers int `json:"-"`
}

// ProfileVerdict is one profile on one world.
type ProfileVerdict struct {
	Profile            string `json:"profile"`
	Status             string `json:"status"`
	Reason             string `json:"reason,omitempty"`
	TargetMilliRPS     int64  `json:"target_milli_rps,omitempty"`
	TargetPeakMilliRPS int64  `json:"target_peak_milli_rps,omitempty"`
	// CapacityAdmitted is the live preflight's verdict on the emitted
	// world requesting this profile (worldgen.CheckLoadProfileCapacity).
	CapacityAdmitted bool `json:"capacity_admitted"`
}

// WorldQualification is one seed.
type WorldQualification struct {
	Seed             int64  `json:"seed"`
	Outcome          string `json:"outcome"`
	FailClosedClass  string `json:"fail_closed_class,omitempty"`
	FailClosedDetail string `json:"fail_closed_detail,omitempty"`

	ServiceCount int            `json:"service_count,omitempty"`
	Components   int            `json:"components,omitempty"`
	EntryCount   int            `json:"entry_count,omitempty"`
	EdgeCount    int            `json:"edge_count,omitempty"`
	SyncEdges    int            `json:"sync_edges,omitempty"`
	AsyncEdges   int            `json:"async_edges,omitempty"`
	ParallelSync int            `json:"parallel_sync_edges,omitempty"`
	Queues       int            `json:"queues,omitempty"`
	MaxFanOut    int            `json:"max_sync_fan_out,omitempty"`
	MaxFanIn     int            `json:"max_sync_fan_in,omitempty"`
	Datastores   map[string]int `json:"datastore_kinds,omitempty"`
	AsyncTopo    string         `json:"async_provider,omitempty"`
	MotifKinds   map[string]int `json:"motif_kinds,omitempty"`
	// SyncCriticalPathHops is the longest chain of synchronous calls and
	// routes from the front door; WorstEntryLatencyMs the front door's
	// worst-case healthy execution (the per-request critical path).
	SyncCriticalPathHops int     `json:"sync_critical_path_hops,omitempty"`
	WorstEntryLatencyMs  float64 `json:"worst_entry_latency_ms,omitempty"`

	SafePeakMilliRPS        int64  `json:"safe_peak_milli_rps,omitempty"`
	LimitingCause           string `json:"limiting_cause,omitempty"`
	TraceRetainableMilliRPS int64  `json:"trace_retainable_milli_rps,omitempty"`
	// CapacitySafe: the emitted world meets every executable bound
	// (timeout headroom, admission, async consumers, trace retention at
	// its peak, the 1 rps minimum) and every eligible profile is admitted
	// by its capacity; CapacityViolations names any that are not.
	CapacitySafe       bool             `json:"capacity_safe"`
	CapacityViolations []string         `json:"capacity_violations,omitempty"`
	Profiles           []ProfileVerdict `json:"profiles,omitempty"`
}

// Distribution summarizes integer samples.
type Distribution struct {
	N   int     `json:"n"`
	Min float64 `json:"min"`
	P10 float64 `json:"p10"`
	P50 float64 `json:"p50"`
	P90 float64 `json:"p90"`
	Max float64 `json:"max"`
}

// ProfileSummary is one profile across a regime's emitted worlds.
type ProfileSummary struct {
	Eligible      int            `json:"eligible"`
	Ineligible    map[string]int `json:"ineligible"`
	NotApplicable int            `json:"not_applicable"`
	// Status is AVAILABLE when some emitted world carries the profile,
	// INELIGIBLE when worlds have the topology but no distinct, safe and
	// observable target, NOT_APPLICABLE when no world has the topology.
	Status string `json:"status"`
}

// RegimeSummary is one regime.
type RegimeSummary struct {
	Regime            string                    `json:"regime"`
	Attempted         int                       `json:"attempted"`
	Emitted           int                       `json:"emitted"`
	FailClosed        int                       `json:"fail_closed"`
	FailClosedClasses map[string]int            `json:"fail_closed_classes"`
	CapacityUnsafe    int                       `json:"emitted_capacity_unsafe"`
	SafePeakMilliRPS  Distribution              `json:"safe_peak_milli_rps"`
	ServiceCount      Distribution              `json:"service_count"`
	EdgesPerService   Distribution              `json:"edges_per_service"`
	CriticalPathHops  Distribution              `json:"sync_critical_path_hops"`
	WorstEntryLatency Distribution              `json:"worst_entry_latency_ms"`
	LimitingCauses    map[string]int            `json:"limiting_causes"`
	AsyncProviders    map[string]int            `json:"async_providers"`
	Profiles          map[string]ProfileSummary `json:"profiles"`
	// DerivationSpotCheck: for the first emitted world, a full Generate per
	// profile recorded exactly the request this report derived.
	DerivationSpotCheck string   `json:"derivation_spot_check"`
	Verdict             string   `json:"verdict"`
	VerdictReasons      []string `json:"verdict_reasons"`
}

// RegimeQualificationReport is the whole report.
type RegimeQualificationReport struct {
	Schema                  string                          `json:"schema"`
	GenerationConfigVersion string                          `json:"generation_config_version"`
	LoadTargetDerivation    string                          `json:"load_target_derivation"`
	LoadEvidenceRule        string                          `json:"load_evidence_rule"`
	Config                  RegimeQualificationConfig       `json:"config"`
	Thresholds              map[string]float64              `json:"thresholds"`
	Regimes                 []RegimeSummary                 `json:"regimes"`
	Matrix                  map[string]map[string]string    `json:"matrix"`
	Worlds                  map[string][]WorldQualification `json:"worlds"`
	Verdict                 string                          `json:"verdict"`
}

// QualifyRegimes generates the deterministic seed sample of every regime
// and qualifies each emitted world for every healthy load profile. Worlds
// are generated exactly as a live episode generates them (TraceSink set).
func QualifyRegimes(cfg RegimeQualificationConfig) (RegimeQualificationReport, error) {
	if len(cfg.Regimes) == 0 || cfg.SeedCount < 1 || cfg.GeneratorSHA == "" || cfg.WorldSchemaVersion == "" {
		return RegimeQualificationReport{}, fmt.Errorf("factory: regime qualification needs regimes, seeds, a generator SHA and a world schema version")
	}
	workers := cfg.Workers
	if workers < 1 {
		workers = runtime.GOMAXPROCS(0)
	}

	report := RegimeQualificationReport{
		Schema:                  RegimeQualificationSchema,
		GenerationConfigVersion: worldgen.GenerationConfigVersion,
		LoadTargetDerivation:    worldgen.LoadTargetDerivation,
		LoadEvidenceRule:        worldgen.LoadEvidenceRule,
		Config:                  cfg,
		Thresholds: map[string]float64{
			"min_emitted_worlds":   MinEmittedWorlds,
			"min_emitted_fraction": MinEmittedFraction,
			"min_tier_worlds":      MinTierWorlds,
		},
		Matrix:  map[string]map[string]string{},
		Worlds:  map[string][]WorldQualification{},
		Verdict: "GREEN",
	}

	for _, regime := range cfg.Regimes {
		worlds := make([]WorldQualification, cfg.SeedCount)
		errs := make([]error, cfg.SeedCount)
		jobs := make(chan int)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					worlds[i], errs[i] = qualifyWorld(cfg, regime, cfg.SeedStart+int64(i))
				}
			}()
		}
		for i := 0; i < cfg.SeedCount; i++ {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return RegimeQualificationReport{}, err
			}
		}

		summary := summarizeRegime(regime, worlds)
		summary.DerivationSpotCheck = spotCheckDerivation(cfg, regime, worlds)
		if summary.DerivationSpotCheck != "PASS" && summary.DerivationSpotCheck != "NO_EMITTED_WORLD" {
			summary.Verdict = "RED"
			summary.VerdictReasons = append(summary.VerdictReasons, "derivation spot check: "+summary.DerivationSpotCheck)
		}
		if summary.Verdict != "GREEN" {
			report.Verdict = "RED"
		}
		report.Regimes = append(report.Regimes, summary)
		report.Worlds[regime] = worlds
		row := map[string]string{}
		for p, s := range summary.Profiles {
			row[p] = s.Status
		}
		report.Matrix[regime] = row
	}

	return report, nil
}

func generationInput(cfg RegimeQualificationConfig, regime string, seed int64, p worldgen.HealthyLoadProfile) worldgen.GenerationInput {
	return worldgen.GenerationInput{
		Seed:                    seed,
		Regime:                  regime,
		GeneratorSHA:            cfg.GeneratorSHA,
		WorldSchemaVersion:      cfg.WorldSchemaVersion,
		GenerationConfigVersion: worldgen.GenerationConfigVersion,
		LoadProfile:             p,
		TraceSink:               true,
	}
}

// failClosedClass names which executable bound a fail-closed seed broke.
func failClosedClass(err error) string {
	msg := err.Error()
	switch {
	case errors.Is(err, worldgen.ErrTraceEvidenceUnretainable) || strings.Contains(msg, "trace"):
		return "trace_retention"
	case strings.Contains(msg, "worst case, over"):
		return "timeout_headroom"
	case strings.Contains(msg, "admission bound"):
		return "admission"
	case strings.Contains(msg, "async queue subset") || strings.Contains(msg, "minimum executable"):
		return "async_minimum"
	case strings.Contains(msg, "below the 1 rps executable minimum"):
		return "executable_minimum"
	default:
		return "other_infeasible"
	}
}

// QualifyWorld qualifies one seed of one regime exactly as QualifyRegimes
// does: the same generation, executable bounds and per-profile eligibility
// and capacity admission. It is the one eligibility rule a campaign
// selector may apply to a candidate world.
func QualifyWorld(cfg RegimeQualificationConfig, regime string, seed int64) (WorldQualification, error) {
	if cfg.GeneratorSHA == "" || cfg.WorldSchemaVersion == "" {
		return WorldQualification{}, fmt.Errorf("factory: world qualification needs a generator SHA and a world schema version")
	}

	return qualifyWorld(cfg, regime, seed)
}

func qualifyWorld(cfg RegimeQualificationConfig, regime string, seed int64) (WorldQualification, error) {
	q := WorldQualification{Seed: seed}
	bundle, err := worldgen.Generate(generationInput(cfg, regime, seed, worldgen.LoadProfileHealthyNormal))
	if errors.Is(err, worldgen.ErrWorldInfeasible) {
		q.Outcome = WorldFailClosed
		q.FailClosedClass = failClosedClass(err)
		q.FailClosedDetail = err.Error()
		if len(q.FailClosedDetail) > 240 {
			q.FailClosedDetail = q.FailClosedDetail[:240]
		}

		return q, nil
	}
	if err != nil {
		// Anything but a fail-closed infeasibility is a generator defect.
		return q, fmt.Errorf("factory: %s seed %d: generation failed without ErrWorldInfeasible: %w", regime, seed, err)
	}
	world := bundle.World
	q.Outcome = WorldEmitted
	describeTopology(&q, world)

	capacity, err := worldgen.EvaluateWorldExecutionCapacity(world)
	if err != nil {
		return q, err
	}
	q.SafePeakMilliRPS = capacity.SafePeakMilliRPS
	q.LimitingCause = capacity.LimitingCause
	q.TraceRetainableMilliRPS = capacity.TraceRetainableMilliRPS
	if amp, err := worldgen.EvaluateWorldRequestAmplification(world); err == nil && len(world.Traffic.EntryServices) == 1 {
		q.WorstEntryLatencyMs = amp.HTTPWorstLatencyMs[world.Traffic.EntryServices[0]]
	}

	violation := func(format string, args ...any) {
		q.CapacityViolations = append(q.CapacityViolations, fmt.Sprintf(format, args...))
	}
	if !capacity.Feasible || capacity.RawSafePeakRPS < 1 {
		violation("below the 1 rps executable minimum (%d milli-rps)", capacity.SafePeakMilliRPS)
	}
	for _, call := range capacity.TimeoutViolations {
		violation("timeout headroom %s -> %s", call.Caller, call.Target)
	}
	if capacity.Async.HasQueues && capacity.Async.RawSafePeakRPS < 1 {
		violation("async consumer %s below 1 rps", capacity.Async.LimitingQueue)
	}
	if _, err := worldgen.TraceSinkContractForWorld(world); err != nil {
		violation("trace contract: %v", err)
	}

	for _, p := range worldgen.HealthyLoadProfiles() {
		req, err := worldgen.DeriveWorldLoadProfile(p, world)
		if err != nil {
			return q, err
		}
		v := ProfileVerdict{Profile: string(p), Status: ProfileStatusEligible}
		switch {
		case req.Eligible():
			v.TargetMilliRPS, v.TargetPeakMilliRPS = req.TargetMilliRPS, req.TargetPeakMilliRPS
			c, err := worldgen.CheckLoadProfileCapacity(worldgen.WithLoadProfile(world, req))
			v.CapacityAdmitted = err == nil && c.Admitted
			if !v.CapacityAdmitted {
				violation("%s eligible but not admitted by capacity: %v", p, err)
			}
			if req.TargetPeakMilliRPS > capacity.SafePeakMilliRPS {
				violation("%s peak %d above safe peak %d", p, req.TargetPeakMilliRPS, capacity.SafePeakMilliRPS)
			}
		case req.IneligibleReason == worldgen.IneligibleTopologyNotApplicable:
			v.Status, v.Reason = ProfileStatusNotApplicable, req.IneligibleReason
		default:
			v.Status, v.Reason = ProfileStatusIneligible, req.IneligibleReason
		}
		q.Profiles = append(q.Profiles, v)
	}
	q.CapacitySafe = len(q.CapacityViolations) == 0

	return q, nil
}

// describeTopology records the structural shape of an emitted world.
func describeTopology(q *WorldQualification, w worldgen.WorldSpec) {
	q.ServiceCount = len(w.Services)
	q.Components = len(w.Components)
	q.EdgeCount = len(w.Edges)
	q.Queues = len(w.Queues)
	q.Datastores = map[string]int{}
	q.MotifKinds = map[string]int{}
	if w.AsyncTransport != nil {
		q.AsyncTopo = w.AsyncTransport.Provider
	} else if len(w.Queues) > 0 {
		q.AsyncTopo = "legacy_redis_streams"
	}
	for _, d := range w.Datastores {
		q.Datastores[d.Kind]++
	}
	entries := map[string]bool{}
	for _, c := range w.Components {
		for _, e := range c.EntryServices {
			entries[e] = true
		}
	}
	q.EntryCount = len(entries)

	succ := map[string][]string{}
	fanIn := map[string]int{}
	for _, e := range w.Edges {
		switch e.Kind {
		case "sync":
			q.SyncEdges++
			if e.Parallel {
				q.ParallelSync++
			}
			succ[e.From] = append(succ[e.From], e.To)
			fanIn[e.To]++
		case "async":
			q.AsyncEdges++
		}
	}
	for _, m := range w.MotifInstances {
		q.MotifKinds[m.Kind]++
		if m.Kind == "FrontDoor" && len(m.Actors) > 1 {
			succ[m.Actors[0]] = append(succ[m.Actors[0]], m.Actors[1:]...)
		}
	}
	for from, to := range succ {
		if from != "" && len(to) > q.MaxFanOut {
			q.MaxFanOut = len(to)
		}
	}
	for _, n := range fanIn {
		q.MaxFanIn = max(q.MaxFanIn, n)
	}

	// Longest synchronous path from the traffic entry (the sync call graph
	// is a DAG: generation refuses a cycle).
	memo := map[string]int{}
	var depth func(string, int) int
	depth = func(n string, guard int) int {
		if v, ok := memo[n]; ok {
			return v
		}
		if guard > len(w.Services)+1 {
			return 0
		}
		best := 0
		for _, t := range succ[n] {
			best = max(best, 1+depth(t, guard+1))
		}
		memo[n] = best

		return best
	}
	for _, e := range w.Traffic.EntryServices {
		q.SyncCriticalPathHops = max(q.SyncCriticalPathHops, depth(e, 0))
	}
}

// spotCheckDerivation regenerates the first emitted world once per profile
// with a full Generate and requires the recorded request to be exactly the
// one this report derived.
func spotCheckDerivation(cfg RegimeQualificationConfig, regime string, worlds []WorldQualification) string {
	for _, q := range worlds {
		if q.Outcome != WorldEmitted {
			continue
		}
		for _, v := range q.Profiles {
			b, err := worldgen.Generate(generationInput(cfg, regime, q.Seed, worldgen.HealthyLoadProfile(v.Profile)))
			if err != nil {
				return fmt.Sprintf("seed %d %s: %v", q.Seed, v.Profile, err)
			}
			r := b.World.LoadProfile
			status := ProfileStatusEligible
			if !r.Eligible() {
				status = ProfileStatusIneligible
				if r.IneligibleReason == worldgen.IneligibleTopologyNotApplicable {
					status = ProfileStatusNotApplicable
				}
			}
			if status != v.Status || r.TargetMilliRPS != v.TargetMilliRPS || r.TargetPeakMilliRPS != v.TargetPeakMilliRPS ||
				(v.Reason != "" && r.IneligibleReason != v.Reason) {
				return fmt.Sprintf("seed %d %s: generated %+v, derived %+v", q.Seed, v.Profile, *r, v)
			}
		}

		return "PASS"
	}

	return "NO_EMITTED_WORLD"
}

func distribution(xs []float64) Distribution {
	if len(xs) == 0 {
		return Distribution{}
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	at := func(p float64) float64 { return s[int(math.Round(p*float64(len(s)-1)))] }

	return Distribution{N: len(s), Min: s[0], P10: at(0.10), P50: at(0.50), P90: at(0.90), Max: s[len(s)-1]}
}

func summarizeRegime(regime string, worlds []WorldQualification) RegimeSummary {
	s := RegimeSummary{
		Regime:            regime,
		Attempted:         len(worlds),
		FailClosedClasses: map[string]int{},
		LimitingCauses:    map[string]int{},
		AsyncProviders:    map[string]int{},
		Profiles:          map[string]ProfileSummary{},
		Verdict:           "GREEN",
		VerdictReasons:    []string{},
	}
	var peaks, services, density, hops, latency []float64
	for _, p := range worldgen.HealthyLoadProfiles() {
		s.Profiles[string(p)] = ProfileSummary{Ineligible: map[string]int{}}
	}
	for _, q := range worlds {
		if q.Outcome == WorldFailClosed {
			s.FailClosed++
			s.FailClosedClasses[q.FailClosedClass]++

			continue
		}
		s.Emitted++
		if !q.CapacitySafe {
			s.CapacityUnsafe++
		}
		s.LimitingCauses[q.LimitingCause]++
		if q.AsyncTopo != "" {
			s.AsyncProviders[q.AsyncTopo]++
		}
		peaks = append(peaks, float64(q.SafePeakMilliRPS))
		services = append(services, float64(q.ServiceCount))
		density = append(density, float64(q.EdgeCount)/float64(max(q.ServiceCount, 1)))
		hops = append(hops, float64(q.SyncCriticalPathHops))
		latency = append(latency, q.WorstEntryLatencyMs)
		for _, v := range q.Profiles {
			ps := s.Profiles[v.Profile]
			switch v.Status {
			case ProfileStatusEligible:
				ps.Eligible++
			case ProfileStatusNotApplicable:
				ps.NotApplicable++
			default:
				ps.Ineligible[v.Reason]++
			}
			s.Profiles[v.Profile] = ps
		}
	}
	s.SafePeakMilliRPS = distribution(peaks)
	s.ServiceCount = distribution(services)
	s.EdgesPerService = distribution(density)
	s.CriticalPathHops = distribution(hops)
	s.WorstEntryLatency = distribution(latency)
	for p, ps := range s.Profiles {
		switch {
		case ps.Eligible > 0:
			ps.Status = "AVAILABLE"
		case len(ps.Ineligible) > 0:
			reasons := make([]string, 0, len(ps.Ineligible))
			for r := range ps.Ineligible {
				reasons = append(reasons, r)
			}
			sort.Strings(reasons)
			ps.Status = "INELIGIBLE(" + strings.Join(reasons, ",") + ")"
		case ps.NotApplicable > 0:
			ps.Status = "NOT_APPLICABLE(" + worldgen.IneligibleTopologyNotApplicable + ")"
		default:
			ps.Status = "NO_EMITTED_WORLD"
		}
		s.Profiles[p] = ps
	}

	red := func(format string, args ...any) {
		s.Verdict = "RED"
		s.VerdictReasons = append(s.VerdictReasons, fmt.Sprintf(format, args...))
	}
	if s.Emitted < MinEmittedWorlds || float64(s.Emitted) < MinEmittedFraction*float64(s.Attempted) {
		red("only %d of %d seeds emitted a world", s.Emitted, s.Attempted)
	}
	if s.CapacityUnsafe > 0 {
		red("%d emitted worlds are not capacity-safe", s.CapacityUnsafe)
	}
	for _, p := range []worldgen.HealthyLoadProfile{worldgen.LoadProfileHealthyLow, worldgen.LoadProfileHealthyNormal, worldgen.LoadProfileHealthyHigh} {
		if n := s.Profiles[string(p)].Eligible; n < MinTierWorlds {
			red("%s eligible on only %d emitted worlds", p, n)
		}
	}

	return s
}
