package worldgen

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/arrival"
	"github.com/psekashyap/odys/arena/internal/traffic"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// HealthyLoadProfile is the deterministic healthy workload class a
// generation config v4 world is asked to carry (Factory-v4 Contract B).
//
// A profile is a healthy operating condition only: it constrains the
// arrival process of the world's own traffic and nothing else. It never
// injects a fault, changes a timeout, shrinks a capacity or perturbs the
// generated topology or provider realization -- two v4 worlds that differ
// only in their profile have byte-identical services, edges, queues,
// datastores and providers, and differ only in their traffic.
//
// The requested rate is RELATIVE to the world's own safe execution peak
// (LoadTargetDerivation): every target is derived, deterministically and
// before any workload exists, from the same request amplification model
// the runtime traffic policy enforces, so a requested healthy load never
// exceeds what the world can safely carry. Rates are exact thousandths of
// a request per second (arrival.MilliRPS), so a world whose safe peak is a
// few requests per second still has distinct LOW < NORMAL < HIGH tiers
// (D7-FV4-004). The profile is still only the REQUESTED load: whether a
// live episode achieved it is decided after the episode from its observed
// load (factory.QualifyLoadProfile).
type HealthyLoadProfile string

const (
	LoadProfileHealthyLow           HealthyLoadProfile = "HEALTHY_LOW"
	LoadProfileHealthyNormal        HealthyLoadProfile = "HEALTHY_NORMAL"
	LoadProfileHealthyHigh          HealthyLoadProfile = "HEALTHY_HIGH"
	LoadProfileHealthyBurst         HealthyLoadProfile = "HEALTHY_BURST"
	LoadProfileHealthyQueuePressure HealthyLoadProfile = "HEALTHY_QUEUE_PRESSURE"
	LoadProfileHealthyDBPressure    HealthyLoadProfile = "HEALTHY_DB_PRESSURE"
)

// HealthyLoadProfiles lists every profile in its canonical order.
func HealthyLoadProfiles() []HealthyLoadProfile {
	return []HealthyLoadProfile{
		LoadProfileHealthyLow,
		LoadProfileHealthyNormal,
		LoadProfileHealthyHigh,
		LoadProfileHealthyBurst,
		LoadProfileHealthyQueuePressure,
		LoadProfileHealthyDBPressure,
	}
}

var (
	// ErrUnknownLoadProfile reports a missing or unrecognised load profile,
	// or a request that is not its own derivation.
	ErrUnknownLoadProfile = errors.New("unknown healthy load profile")

	// ErrLoadProfileIneligible reports a profile/world pair with no distinct,
	// safe and observable target: a world below the executable minimum,
	// tiers that would not be distinct, a target too thin for its
	// observation and analysis windows to hold the evidence its
	// qualification reads (LoadEvidenceRule), or a pressure profile whose
	// topology cannot carry its pressure (a queue profile on a world whose
	// binding resource is not a serialized queue consumer, a datastore
	// profile with no reachable PostgreSQL contention row). The world still
	// generates, with an explicit INELIGIBLE record; the pair is refused
	// before any workload, never mislabelled.
	ErrLoadProfileIneligible = errors.New("LOAD_PROFILE_INELIGIBLE: healthy load profile has no distinct safe target on this world")
)

// Load-profile eligibility of one profile/world pair. An INELIGIBLE pair is
// still a generated world, but its record carries no target and the reason,
// its traffic is the one-request-per-second executable floor, and it is
// refused before any Factory-v4 workload is driven.
const (
	LoadProfileEligible   = "ELIGIBLE"
	LoadProfileIneligible = "INELIGIBLE"
)

// Ineligibility reasons. INSUFFICIENT_EVIDENCE is not missing telemetry:
// it is decided before any episode, from the requested schedule alone,
// and says the profile could not be observed even if every signal were
// collected.
const (
	IneligibleInsufficientCapacity   = "INSUFFICIENT_CAPACITY"
	IneligibleTiersIndistinguishable = "TIERS_INDISTINGUISHABLE"
	IneligibleInsufficientEvidence   = "INSUFFICIENT_EVIDENCE"
	IneligibleTopologyNotApplicable  = "TOPOLOGY_NOT_APPLICABLE"
)

// LoadTargetDerivation names the target rule. With P the derivation peak --
// the world's exact fractional safe peak SafePeakMilliRPS, capped at the
// traffic driver ceiling -- every rate is floor(P * permille / 1000) in
// integer thousandths of a request per second:
//
//	HEALTHY_LOW              250   (25% of P)
//	HEALTHY_NORMAL           500   (50%)
//	HEALTHY_HIGH             750   (75%)
//	HEALTHY_BURST            base 300, peak 750 (5 s of every 60 s)
//	HEALTHY_QUEUE_PRESSURE   700   (70%)
//	HEALTHY_DB_PRESSURE      700   (70%)
//
// Eligibility: P >= 1 rps (the executable minimum every generated world
// already meets); LOW, NORMAL and HIGH need the distinct ladder LOW <
// NORMAL < HIGH (at P >= 1 rps it always is: 0.25 < 0.5 < 0.75 rps at
// least); BURST needs base < peak; a pressure profile needs NORMAL <
// target; and every profile must meet LoadEvidenceRule. Every rate is
// therefore <= 0.75 P <= the safe peak. v1 floored P and every target to
// whole requests per second, which left most worlds with no distinct tiers.
const LoadTargetDerivation = "arena.factory.load-target.v2"

// LoadEvidenceRule names the minimum-evidence rule a profile's requested
// schedule must meet before it is eligible. A profile is only scientifically
// useful if its own episode can show it was realized and carries enough
// requests to describe the world's behaviour under it:
//
//   - every window of EvidenceAnalysisWindow (the shortest window a dataset
//     consumer analyses: the Day-7B feature windows are 75 s) holds at
//     least MinAnalysisWindowRequests requests at the base rate alone. The 95th percentile of
//     fewer than 20 requests is the sample maximum, not a p95.
//   - every window of EvidenceObservationWindow (the episode's observation
//     window) holds at least MinObservationWindowRequests requests: the
//     achieved rate is read from a counter increase across the window, and
//     its edges can split at most one request each, so the count error is
//     at most 2/N. N >= 80 keeps that within a quarter of the 10% upper
//     load-qualification tolerance (factory.LoadRealizationMaxFraction).
//   - a burst adds at least MinBurstExtraRequests requests per burst
//     window over its base. The burst shape is read from per-metric-step
//     counter increases, each off by at most one request; with >= 5 extra
//     requests and >= 4 base requests per 15 s step (implied by the
//     analysis-window floor) the worst-case quantized estimate keeps
//     (1 - 2/5) * 4/5 = 0.48 of the requested excess, above the 0.4
//     realization floor (factory.MinBurstExcessFraction).
//
// Counts are guaranteed minimums over every window position
// (arrival.Plan.MinArrivalsInWindow), never averages.
const LoadEvidenceRule = "arena.factory.load-evidence.v1"

// Minimum-evidence constants (LoadEvidenceRule).
const (
	EvidenceObservationWindow    = 17 * time.Minute
	EvidenceAnalysisWindow       = 75 * time.Second
	MinObservationWindowRequests = 80
	MinAnalysisWindowRequests    = 20
	MinBurstExtraRequests        = 5
)

// Load-target fractions, per mille of the derivation peak.
const (
	lowPermille       = 250
	normalPermille    = 500
	highPermille      = 750
	burstBasePermille = 300
	burstPeakPermille = 750
	pressurePermille  = 700
)

// Arrival shapes of the in-cluster traffic driver (internal/traffic). The
// driver's "bursty" shape holds the first trafficBurstWindowSecond of every
// trafficBurstPeriodSecond at the burst peak.
const (
	trafficShapeSteady       = "steady"
	trafficShapeBursty       = "bursty"
	trafficBurstWindowSecond = 5
	trafficBurstPeriodSecond = 60
)

// minDerivationPeakMilliRPS is the executable minimum, one request per
// second: a world whose safe peak is below it never generates.
const minDerivationPeakMilliRPS = 1000

// TrafficDriverInFlightSecondsPerArrival mirrors the traffic driver's
// in-flight bound: arena-traffic holds at most (request timeout seconds + 1)
// in-flight requests per requested arrival per second
// (cmd/arena-traffic maxInFlight). It turns a requested peak rate into the
// requested concurrency ceiling.
const TrafficDriverInFlightSecondsPerArrival = 3

// LoadProfileRequest is the complete deterministic request of one healthy
// load profile for one world: everything needed to reproduce the arrival
// process the world was asked to carry and how it was derived. It is world
// semantics, serialized in the private world.json, and contains no runtime
// observation. Every rate is exact (thousandths of a request per second).
type LoadProfileRequest struct {
	Profile HealthyLoadProfile `json:"load_profile"`
	// DerivationRule is LoadTargetDerivation; EvidenceRule is
	// LoadEvidenceRule.
	DerivationRule string `json:"derivation_rule"`
	EvidenceRule   string `json:"evidence_rule"`
	// Eligibility is ELIGIBLE or INELIGIBLE; IneligibleReason says why.
	// An ineligible request has no shape and no target.
	Eligibility      string `json:"eligibility"`
	IneligibleReason string `json:"ineligible_reason,omitempty"`
	// SafePeakMilliRPS is the world's exact safe load peak the targets were
	// derived from (WorldLoadPeakMilliRPS: execution capacity and trace
	// retention); DerivationPeakMilliRPS is it capped at the driver ceiling.
	SafePeakMilliRPS       int64 `json:"safe_peak_milli_rps"`
	DerivationPeakMilliRPS int64 `json:"derivation_peak_milli_rps"`
	// TargetPermille is the target's fraction of the derivation peak;
	// BurstPeakPermille the burst peak's (bursty only).
	TargetPermille    int `json:"target_permille"`
	BurstPeakPermille int `json:"burst_peak_permille,omitempty"`
	// Shape is the traffic driver arrival shape.
	Shape string `json:"shape"`
	// TargetMilliRPS is the requested base arrival rate at the world's
	// entry; TargetPeakMilliRPS the requested peak (the base when steady).
	TargetMilliRPS     int64 `json:"target_milli_rps"`
	TargetPeakMilliRPS int64 `json:"target_peak_milli_rps"`
	// BurstMultiplier is exactly TargetPeakMilliRPS / TargetMilliRPS
	// (traffic.FractionalBurstMultiplier); 1 for a steady shape. It is
	// descriptive: the driver runs the exact peak.
	BurstMultiplier float64 `json:"burst_multiplier"`
	// BurstWindowSeconds/BurstPeriodSeconds are the driver's burst window
	// inside its period; both zero for a steady shape.
	BurstWindowSeconds int `json:"burst_window_seconds"`
	BurstPeriodSeconds int `json:"burst_period_seconds"`
	// TargetConcurrency is the requested in-flight ceiling: the most entry
	// requests the requested arrival process may hold in flight under the
	// driver's request timeout, ceil(TargetPeakMilliRPS *
	// TrafficDriverInFlightSecondsPerArrival / 1000). The driver is
	// open-loop, so this is a bound to stay under, not a set point.
	TargetConcurrency int `json:"target_concurrency"`
	// MinObservationRequests / MinAnalysisWindowRequests are the guaranteed
	// minimum requests of the schedule in any observation window and any
	// analysis window (LoadEvidenceRule); BurstExtraRequests is the burst's
	// requests per burst window above its base (bursty only).
	MinObservationRequests    int64 `json:"min_observation_requests"`
	MinAnalysisWindowRequests int64 `json:"min_analysis_window_requests"`
	BurstExtraRequests        int64 `json:"burst_extra_requests,omitempty"`
	// RequiresAsyncQueues / RequiresReachablePostgres are the structural
	// preconditions of a pressure profile.
	RequiresAsyncQueues       bool `json:"requires_async_queues"`
	RequiresReachablePostgres bool `json:"requires_reachable_postgres"`
	// PredictedQueuePressure is the capacity model's utilization of the
	// world's busiest serialized queue consumer at the target rate (queue
	// pressure only).
	PredictedQueuePressure float64 `json:"predicted_queue_pressure,omitempty"`
}

type loadProfileShape struct {
	shape          string
	permille       int
	peakPermille   int
	requiresQueues bool
	requiresPG     bool
}

var loadProfileTable = map[HealthyLoadProfile]loadProfileShape{
	LoadProfileHealthyLow:           {shape: trafficShapeSteady, permille: lowPermille},
	LoadProfileHealthyNormal:        {shape: trafficShapeSteady, permille: normalPermille},
	LoadProfileHealthyHigh:          {shape: trafficShapeSteady, permille: highPermille},
	LoadProfileHealthyBurst:         {shape: trafficShapeBursty, permille: burstBasePermille, peakPermille: burstPeakPermille},
	LoadProfileHealthyQueuePressure: {shape: trafficShapeSteady, permille: pressurePermille, requiresQueues: true},
	LoadProfileHealthyDBPressure:    {shape: trafficShapeSteady, permille: pressurePermille, requiresPG: true},
}

// CheckLoadProfile reports whether p names a known healthy load profile.
func CheckLoadProfile(p HealthyLoadProfile) error {
	if _, ok := loadProfileTable[p]; !ok {
		return fmt.Errorf("%w: %q", ErrUnknownLoadProfile, string(p))
	}

	return nil
}

func permilleOf(peak int64, permille int) int64 { return peak * int64(permille) / 1000 }

// WorldLoadPeakMilliRPS is a generation config v4 world's exact safe load
// peak, the P every load-profile target derives from: the execution
// capacity's exact safe peak -- which for a v4 world includes the
// trace-retention bound (LimitingCauseTraceRetention) -- capped at the
// traffic driver ceiling. It does not depend on the load profile.
func WorldLoadPeakMilliRPS(world WorldSpec) (int64, error) {
	peak, _, err := worldLoadPeak(world)

	return peak, err
}

// worldLoadPeak is WorldLoadPeakMilliRPS and the bound that set it.
func worldLoadPeak(world WorldSpec) (int64, string, error) {
	capacity, err := EvaluateWorldExecutionCapacity(world)
	if err != nil {
		return 0, "", err
	}

	return derivationPeak(capacity.SafePeakMilliRPS), capacity.LimitingCause, nil
}

// derivationPeak caps a fractional safe peak at the driver ceiling.
func derivationPeak(safePeakMilliRPS int64) int64 {
	return min(safePeakMilliRPS, int64(traffic.MaxRequestsPerSecond)*1000)
}

// DeriveLoadProfile is the deterministic request of profile p on a world
// whose exact safe execution peak is safePeakMilliRPS (LoadTargetDerivation,
// LoadEvidenceRule). It refuses an ineligible pair with
// ErrLoadProfileIneligible. The pressure profiles' structural
// preconditions need the world and are checked by deriveWorldLoadProfile.
func DeriveLoadProfile(p HealthyLoadProfile, safePeakMilliRPS int64) (LoadProfileRequest, error) {
	if err := CheckLoadProfile(p); err != nil {
		return LoadProfileRequest{}, err
	}
	s := loadProfileTable[p]
	ineligible := func(reason, format string, args ...any) (LoadProfileRequest, error) {
		return LoadProfileRequest{}, &IneligibleError{Profile: p, SafePeakMilliRPS: safePeakMilliRPS, Reason: reason,
			Detail: fmt.Sprintf(format, args...)}
	}
	if safePeakMilliRPS < minDerivationPeakMilliRPS {
		return ineligible(IneligibleInsufficientCapacity, "safe peak %s rps is below the one-request-per-second executable minimum",
			arrival.MilliRPS(max(safePeakMilliRPS, 0)))
	}
	peak := derivationPeak(safePeakMilliRPS)
	low, normal, high := permilleOf(peak, lowPermille), permilleOf(peak, normalPermille), permilleOf(peak, highPermille)

	req := LoadProfileRequest{
		Profile:                   p,
		DerivationRule:            LoadTargetDerivation,
		EvidenceRule:              LoadEvidenceRule,
		Eligibility:               LoadProfileEligible,
		SafePeakMilliRPS:          safePeakMilliRPS,
		DerivationPeakMilliRPS:    peak,
		TargetPermille:            s.permille,
		Shape:                     s.shape,
		TargetMilliRPS:            permilleOf(peak, s.permille),
		BurstMultiplier:           1,
		RequiresAsyncQueues:       s.requiresQueues,
		RequiresReachablePostgres: s.requiresPG,
	}
	req.TargetPeakMilliRPS = req.TargetMilliRPS

	switch p {
	case LoadProfileHealthyLow, LoadProfileHealthyNormal, LoadProfileHealthyHigh:
		if !(low < normal && normal < high) {
			return ineligible(IneligibleTiersIndistinguishable, "tiers LOW %s < NORMAL %s < HIGH %s rps are not distinct",
				arrival.MilliRPS(low), arrival.MilliRPS(normal), arrival.MilliRPS(high))
		}
	case LoadProfileHealthyBurst:
		burstPeak := permilleOf(peak, s.peakPermille)
		if burstPeak <= req.TargetMilliRPS {
			return ineligible(IneligibleTiersIndistinguishable, "burst base %s rps and peak %s rps are not a genuine burst",
				arrival.MilliRPS(req.TargetMilliRPS), arrival.MilliRPS(burstPeak))
		}
		req.BurstPeakPermille = s.peakPermille
		req.TargetPeakMilliRPS = burstPeak
		req.BurstMultiplier = traffic.FractionalBurstMultiplier(req.TargetMilliRPS, burstPeak)
		req.BurstWindowSeconds = trafficBurstWindowSecond
		req.BurstPeriodSeconds = trafficBurstPeriodSecond
		// Requests the burst window offers above its base, guaranteed.
		extra := arrival.Steady(arrival.MilliRPS(burstPeak - req.TargetMilliRPS))
		req.BurstExtraRequests = extra.ArrivalsBy(trafficBurstWindowSecond * time.Second)
	default:
		if req.TargetMilliRPS <= normal {
			return ineligible(IneligibleTiersIndistinguishable, "pressure target %s rps is not above NORMAL %s rps",
				arrival.MilliRPS(req.TargetMilliRPS), arrival.MilliRPS(normal))
		}
	}
	plan := req.arrivalPlan()
	req.MinObservationRequests = plan.MinArrivalsInWindow(EvidenceObservationWindow)
	// The analysis-window floor is the base rate's alone: a burst never
	// stands in for a thin base (LoadEvidenceRule's burst argument needs
	// the base requests of every metric step).
	req.MinAnalysisWindowRequests = arrival.Steady(arrival.MilliRPS(req.TargetMilliRPS)).MinArrivalsInWindow(EvidenceAnalysisWindow)
	req.TargetConcurrency = int((req.TargetPeakMilliRPS*TrafficDriverInFlightSecondsPerArrival + 999) / 1000)

	switch {
	case req.MinAnalysisWindowRequests < MinAnalysisWindowRequests:
		return ineligible(IneligibleInsufficientEvidence, "%s rps leaves %d requests in some %s analysis window, below %d",
			arrival.MilliRPS(req.TargetMilliRPS), req.MinAnalysisWindowRequests, EvidenceAnalysisWindow, MinAnalysisWindowRequests)
	case req.MinObservationRequests < MinObservationWindowRequests:
		return ineligible(IneligibleInsufficientEvidence, "%s rps leaves %d requests in some %s observation window, below %d",
			arrival.MilliRPS(req.TargetMilliRPS), req.MinObservationRequests, EvidenceObservationWindow, MinObservationWindowRequests)
	case req.Shape == trafficShapeBursty && req.BurstExtraRequests < MinBurstExtraRequests:
		return ineligible(IneligibleInsufficientEvidence, "a burst from %s to %s rps adds %d requests per %d s window, below %d",
			arrival.MilliRPS(req.TargetMilliRPS), arrival.MilliRPS(req.TargetPeakMilliRPS), req.BurstExtraRequests, trafficBurstWindowSecond, MinBurstExtraRequests)
	}

	return req, nil
}

// arrivalPlan is the exact plan of a derived (shaped) request.
func (r LoadProfileRequest) arrivalPlan() arrival.Plan {
	if r.Shape == trafficShapeBursty {
		return arrival.Bursty(arrival.MilliRPS(r.TargetMilliRPS), arrival.MilliRPS(r.TargetPeakMilliRPS),
			time.Duration(r.BurstWindowSeconds)*time.Second, time.Duration(r.BurstPeriodSeconds)*time.Second)
	}

	return arrival.Steady(arrival.MilliRPS(r.TargetMilliRPS))
}

// ArrivalPlan is the exact arrival plan the traffic driver runs for an
// eligible request.
func (r LoadProfileRequest) ArrivalPlan() (arrival.Plan, error) {
	if !r.Eligible() {
		return arrival.Plan{}, fmt.Errorf("%w: %s is %s (%s) and has no arrival plan", ErrLoadProfileIneligible, r.Profile, r.Eligibility, r.IneligibleReason)
	}
	plan := r.arrivalPlan()

	return plan, plan.Validate()
}

// IneligibleError is a profile/world pair with no distinct, safe and
// observable target. It is ErrLoadProfileIneligible.
type IneligibleError struct {
	Profile          HealthyLoadProfile
	SafePeakMilliRPS int64
	Reason           string
	Detail           string
}

func (e *IneligibleError) Error() string {
	return fmt.Sprintf("%v: %s at safe peak %s rps: %s: %s", ErrLoadProfileIneligible, e.Profile,
		arrival.MilliRPS(max(e.SafePeakMilliRPS, 0)), e.Reason, e.Detail)
}

func (e *IneligibleError) Is(target error) bool { return target == ErrLoadProfileIneligible }

// ineligibleRequest is the explicit record of an ineligible pair: the
// profile, the derivation it failed and why, and no shape or target.
func ineligibleRequest(p HealthyLoadProfile, safePeakMilliRPS int64, reason string) LoadProfileRequest {
	s := loadProfileTable[p]

	return LoadProfileRequest{
		Profile:                   p,
		DerivationRule:            LoadTargetDerivation,
		EvidenceRule:              LoadEvidenceRule,
		Eligibility:               LoadProfileIneligible,
		IneligibleReason:          reason,
		SafePeakMilliRPS:          safePeakMilliRPS,
		DerivationPeakMilliRPS:    derivationPeak(safePeakMilliRPS),
		TargetPermille:            s.permille,
		RequiresAsyncQueues:       s.requiresQueues,
		RequiresReachablePostgres: s.requiresPG,
	}
}

// Eligible reports whether the request has a distinct safe target.
func (r LoadProfileRequest) Eligible() bool { return r.Eligibility == LoadProfileEligible }

// Validate re-derives the request from its own recorded safe peak and
// requires it to be exactly what the derivation rule gives: a target
// rewritten after derivation -- raised, clamped, rounded or otherwise
// edited -- is refused, never interpreted.
func (r LoadProfileRequest) Validate() error {
	want, err := DeriveLoadProfile(r.Profile, r.SafePeakMilliRPS)
	if r.Eligibility == LoadProfileIneligible {
		var ie *IneligibleError
		switch {
		case errors.As(err, &ie) && r.IneligibleReason == ie.Reason:
		case err == nil && r.IneligibleReason == IneligibleTopologyNotApplicable:
		default:
			return fmt.Errorf("%w: the %s ineligible record (%s) is not its %s derivation", ErrUnknownLoadProfile, r.Profile, r.IneligibleReason, LoadTargetDerivation)
		}
		if r != ineligibleRequest(r.Profile, r.SafePeakMilliRPS, r.IneligibleReason) {
			return fmt.Errorf("%w: the %s ineligible record carries a target", ErrUnknownLoadProfile, r.Profile)
		}

		return nil
	}
	if err != nil {
		return err
	}
	predicted := r.PredictedQueuePressure
	r.PredictedQueuePressure = 0
	if r != want || predicted < 0 || math.IsNaN(predicted) || math.IsInf(predicted, 0) ||
		(predicted > 0) != r.RequiresAsyncQueues {
		return fmt.Errorf("%w: the %s request is not its %s derivation", ErrUnknownLoadProfile, r.Profile, LoadTargetDerivation)
	}

	return nil
}

// deriveWorldLoadProfile derives profile p for world from the world's own
// execution capacity and checks the profile's structural preconditions. A
// pair with no distinct safe target, or whose topology cannot carry the
// profile's pressure, is returned as an explicit INELIGIBLE record.
func deriveWorldLoadProfile(p HealthyLoadProfile, world WorldSpec) (LoadProfileRequest, error) {
	capacity, err := EvaluateWorldExecutionCapacity(world)
	if err != nil {
		return LoadProfileRequest{}, err
	}
	peak, cause, err := worldLoadPeak(world)
	if err != nil {
		return LoadProfileRequest{}, err
	}
	req, err := DeriveLoadProfile(p, peak)
	var ie *IneligibleError
	if errors.As(err, &ie) {
		return ineligibleRequest(p, peak, ie.Reason), nil
	}
	if err != nil {
		return LoadProfileRequest{}, err
	}
	if req.RequiresAsyncQueues {
		// Queue pressure is genuine only where a serialized queue consumer
		// is the world's binding resource: the target then loads that
		// consumer to the same fraction of its safe utilization.
		if len(world.Queues) == 0 || cause != LimitingCauseAsyncQueue {
			return ineligibleRequest(p, peak, IneligibleTopologyNotApplicable), nil
		}
		worst := 0.0
		for _, q := range capacity.Async.Queues {
			worst = math.Max(worst, q.UtilizationPerRPS)
		}
		req.PredictedQueuePressure = arrival.MilliRPS(req.TargetMilliRPS).RPS() * worst
	}
	if req.RequiresReachablePostgres {
		reachable := false
		for _, ok := range ContentionReachable(world, req.TargetMilliRPS) {
			reachable = reachable || ok
		}
		if !reachable {
			return ineligibleRequest(p, peak, IneligibleTopologyNotApplicable), nil
		}
	}

	return req, nil
}

// LoadProfileFloorMilliRPS is the traffic of an ineligible pair: the
// one-request-per-second executable floor, never described as the
// requested profile.
const LoadProfileFloorMilliRPS = minDerivationPeakMilliRPS

// trafficForLoadProfile is the v4 world traffic: the requested profile's
// exact fractional arrival process at the world's entry. It consumes no
// generator PRNG, so the profile can never perturb the generated topology.
func trafficForLoadProfile(
	req LoadProfileRequest,
	baselineUtilization float64,
) TrafficConfiguration {
	t := TrafficConfiguration{
		Profile:                   trafficShapeSteady,
		BaselineUtilizationTarget: baselineUtilization,
		EntryServices:             []string{frontDoorName},
		BurstMultiplier:           1,
		RequestsPerSecondMilli:    LoadProfileFloorMilliRPS,
	}
	if !req.Eligible() || req.TargetMilliRPS < 1 {
		// An ineligible pair runs no profile: its world traffic is the
		// executable floor.
		return t
	}
	t.Profile = req.Shape
	t.RequestsPerSecondMilli = req.TargetMilliRPS
	t.BurstMultiplier = req.BurstMultiplier
	if req.Shape == trafficShapeBursty {
		t.BurstPeakRequestsPerSecondMilli = req.TargetPeakMilliRPS
	}

	return t
}

// TrafficProfile is the episode traffic plan that executes the request: the
// arrival process the in-cluster driver runs, as an episode plan names it.
// A steady request is a constant-rate plan at the target rate; a bursty one
// is a BURST plan whose peak, burst window and period are exactly the
// driver's "bursty" shape. Its rates are the request's exact rates in
// requests per second. It is deterministic and never clamped.
func (r LoadProfileRequest) TrafficProfile() (trafficprofile.Profile, error) {
	if err := CheckLoadProfile(r.Profile); err != nil {
		return trafficprofile.Profile{}, err
	}
	if !r.Eligible() {
		return trafficprofile.Profile{}, fmt.Errorf("%w: %s is %s (%s) and has no traffic plan", ErrLoadProfileIneligible, r.Profile, r.Eligibility, r.IneligibleReason)
	}
	base := arrival.MilliRPS(r.TargetMilliRPS).RPS()
	var p trafficprofile.Profile
	switch r.Shape {
	case trafficShapeSteady:
		kind := trafficprofile.HighSafe
		switch r.Profile {
		case LoadProfileHealthyLow:
			kind = trafficprofile.Low
		case LoadProfileHealthyNormal:
			kind = trafficprofile.Normal
		}
		p = trafficprofile.Profile{Kind: kind, BaseRPS: base}
	case trafficShapeBursty:
		p = trafficprofile.Profile{
			Kind:          trafficprofile.Burst,
			BaseRPS:       base,
			PeakRPS:       arrival.MilliRPS(r.TargetPeakMilliRPS).RPS(),
			BurstDuration: time.Duration(r.BurstWindowSeconds) * time.Second,
			BurstPeriod:   time.Duration(r.BurstPeriodSeconds) * time.Second,
		}
	default:
		return trafficprofile.Profile{}, fmt.Errorf("%w: shape %q has no traffic plan", ErrUnknownLoadProfile, r.Shape)
	}
	if err := p.Validate(); err != nil {
		return trafficprofile.Profile{}, err
	}

	return p, nil
}

// milliOf is the exact MilliRPS a plan rate in requests per second names,
// or false when the rate is not a whole number of thousandths.
func milliOf(rps float64) (int64, bool) {
	m := int64(math.Round(rps * 1000))
	if m < 1 || arrival.MilliRPS(m).RPS() != rps {
		return 0, false
	}

	return m, true
}

// IsHealthyLoadProfileTraffic reports whether plan is the traffic plan of
// some eligible healthy load profile at some derivation peak: the closed,
// finite set of plans a Factory-v4 healthy episode can execute. It inverts
// the derivation: a target t = floor(P * k / 1000) has only the derivation
// peaks P in [ceil(1000 t / k), ceil(1000 (t+1) / k) - 1], so at most
// 1000/k + 1 peaks are re-derived per profile.
func IsHealthyLoadProfileTraffic(plan trafficprofile.Profile) bool {
	target, ok := milliOf(plan.BaseRPS)
	if !ok {
		return false
	}
	ceiling := int64(traffic.MaxRequestsPerSecond) * 1000
	for _, p := range HealthyLoadProfiles() {
		k := int64(loadProfileTable[p].permille)
		lo := (1000*target + k - 1) / k
		hi := (1000*(target+1)+k-1)/k - 1
		for peak := max(lo, minDerivationPeakMilliRPS); peak <= min(hi, ceiling); peak++ {
			req, err := DeriveLoadProfile(p, peak)
			if err != nil {
				continue
			}
			if t, err := req.TrafficProfile(); err == nil && t == plan {
				return true
			}
		}
	}

	return false
}

// LoadProfileCapacityReason is the machine-readable reason a requested
// healthy load profile is not admitted by the world's execution capacity.
const LoadProfileCapacityReason = "TARGET_EXCEEDS_SAFE_PEAK"

// ErrLoadProfileCapacityNotAdmitted reports a requested healthy load profile
// whose peak exceeds the world's safe execution envelope, or whose recorded
// derivation no longer matches the world's capacity. Such a profile is
// refused before its workload is driven; it is never clamped and then
// described as the requested profile.
var ErrLoadProfileCapacityNotAdmitted = errors.New(LoadProfileCapacityReason + ": healthy load profile is not admitted by the world's execution capacity")

// LoadProfileCapacity is the deterministic capacity verdict on a v4
// world's requested load, from the same request amplification model the
// generator and the runtime traffic policy use.
type LoadProfileCapacity struct {
	SafePeakMilliRPS      int64  `json:"safe_peak_milli_rps"`
	RequestedPeakMilliRPS int64  `json:"requested_peak_milli_rps"`
	LimitingCause         string `json:"limiting_cause"`
	Admitted              bool   `json:"capacity_admits_target"`
}

// AssessLoadProfileCapacity evaluates the world's requested load against
// its safe execution envelope. It is admitted only when the request is its
// own derivation from the world's current safe peak and its peak is within
// that peak.
func AssessLoadProfileCapacity(world WorldSpec) (LoadProfileCapacity, error) {
	if world.LoadProfile == nil {
		return LoadProfileCapacity{}, fmt.Errorf("%w: world carries no v4 load profile", ErrUnknownLoadProfile)
	}
	report, err := EvaluateWorldExecutionCapacity(world)
	if err != nil {
		return LoadProfileCapacity{}, err
	}
	req := *world.LoadProfile
	peak, cause, err := worldLoadPeak(world)
	if err != nil {
		return LoadProfileCapacity{}, err
	}

	return LoadProfileCapacity{
		SafePeakMilliRPS:      peak,
		RequestedPeakMilliRPS: req.TargetPeakMilliRPS,
		LimitingCause:         cause,
		Admitted: req.Eligible() && req.TargetPeakMilliRPS >= 1 && req.TargetPeakMilliRPS <= peak &&
			req.TargetPeakMilliRPS <= report.SafePeakMilliRPS && report.RawSafePeakRPS >= 1 &&
			req.SafePeakMilliRPS == peak && req.Validate() == nil,
	}, nil
}

// CheckLoadProfileCapacity fails closed with ErrLoadProfileCapacityNotAdmitted
// when the world cannot safely carry its requested profile.
func CheckLoadProfileCapacity(world WorldSpec) (LoadProfileCapacity, error) {
	c, err := AssessLoadProfileCapacity(world)
	if err != nil {
		return c, err
	}
	if r := world.LoadProfile; !r.Eligible() {
		return c, &IneligibleError{Profile: r.Profile, SafePeakMilliRPS: r.SafePeakMilliRPS, Reason: r.IneligibleReason,
			Detail: "the world records this profile as ineligible"}
	}
	if !c.Admitted {
		return c, fmt.Errorf("%w: %s requests a %s rps peak derived from safe peak %s rps; the world's safe peak is %s rps (limited by %s)",
			ErrLoadProfileCapacityNotAdmitted, world.LoadProfile.Profile,
			arrival.MilliRPS(max(c.RequestedPeakMilliRPS, 0)), arrival.MilliRPS(max(world.LoadProfile.SafePeakMilliRPS, 0)),
			arrival.MilliRPS(max(c.SafePeakMilliRPS, 0)), c.LimitingCause)
	}

	return c, nil
}

// DeriveWorldLoadProfile is the request Generate records for profile p on
// world: the same derivation, from the world's own capacity and topology.
// Profiles never change topology, so a qualification can derive every
// profile of one generated world without regenerating it.
func DeriveWorldLoadProfile(p HealthyLoadProfile, world WorldSpec) (LoadProfileRequest, error) {
	if err := CheckLoadProfile(p); err != nil {
		return LoadProfileRequest{}, err
	}

	return deriveWorldLoadProfile(p, world)
}

// WithLoadProfile is world as Generate emits it for req: the same world
// with req recorded and its traffic the request's arrival process.
func WithLoadProfile(world WorldSpec, req LoadProfileRequest) WorldSpec {
	r := req
	world.LoadProfile = &r
	world.Traffic = trafficForLoadProfile(req, world.Traffic.BaselineUtilizationTarget)

	return world
}

var (
	ladderMinimumOnce sync.Once
	ladderMinimum     int64
)

// LadderMinimumPeakMilliRPS is the lowest exact safe peak at which the whole
// healthy tier ladder -- LOW, NORMAL and HIGH -- is eligible under
// LoadTargetDerivation and LoadEvidenceRule. It is derived from the rules,
// never chosen: a bounded-depth world is shaped to carry it (layered_dag.go).
func LadderMinimumPeakMilliRPS() int64 {
	ladderMinimumOnce.Do(func() {
		for p := int64(minDerivationPeakMilliRPS); p <= int64(traffic.MaxRequestsPerSecond)*1000; p++ {
			ok := true
			for _, profile := range []HealthyLoadProfile{LoadProfileHealthyLow, LoadProfileHealthyNormal, LoadProfileHealthyHigh} {
				if _, err := DeriveLoadProfile(profile, p); err != nil {
					ok = false

					break
				}
			}
			if ok {
				ladderMinimum = p

				return
			}
		}
	})

	return ladderMinimum
}
