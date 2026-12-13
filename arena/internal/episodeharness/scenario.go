// Package episodeharness drives the reference episodes E1-E5 through
// the landed episode pipeline and nothing else:
//
//   - admission through fault.Registry.AdmitPlan (EPISODE_PLAN gate:
//     QUALIFIED only), before any environment stage is touched;
//   - the episode state machine and one concurrent fault lifecycle per
//     scheduled fault, each mirrored from its journal record;
//   - the fault.Controller over the caller's control-state journal for
//     Prepare/Inject, recovery by declared RecoveryMode and VerifyRecovery;
//   - the EvaluatorTruth seal (before OBSERVING), BrainView projection
//     and EvaluatorOutcome;
//   - the LocalEpisodeStore for the finalized archive, and the separate
//     RunEnvelope for cleanup.
//
// Scenario inputs are strongly typed and reproducible. The package holds no
// registry registration, qualification override or gate-free actuator path
// (pinned by TestHarnessHasNoAdmissionBackdoor).
package episodeharness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/healthycontrol"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ID names one reference scenario.
type ID string

const (
	E1 ID = "E1" // healthy episode, zero faults
	E2 ID = "E2" // single fault
	E3 ID = "E3" // compound independent faults
	E4 ID = "E4" // causal-chain faults
	E5 ID = "E5" // recovery-incomplete edge
)

// Version is the version of the built-in scenario definitions. Any change to
// a constructor's plan, schedule, timing or telemetry policy must bump it.
//
// v2 added the required-observation telemetry policy. v4 admits the
// provider actuators and the explicit load traffic tier. v12 (5 to 11 are
// the overlay and compound versions below) is the fixed Factory timing's
// 17 min observation window (ObservationWindow), the same for every
// scenario.
const Version = 12

// FactoryFaultVersion is the version of a faulted Factory-v4 scenario
// (D7F4 production, decision D3): the unchanged E2 reference shape whose
// traffic is the world's own closed Factory-v4 load-profile plan, executed
// exactly as a healthy Factory-v4 episode executes it, with the fault as an
// overlay. Episode mode therefore never selects a different traffic
// mechanism the BrainView could read. It is a version of its own so that no
// existing scenario -- every E1, every catalogue scenario, every faulted v4
// scenario -- changes a byte (healthy parity).
const FactoryFaultVersion = 5

// FactoryFaultMinPreInjection is the in-window pre-injection observational
// segment every FactoryFaultVersion episode keeps before its fault: the
// identity-derived onset shift of such a scenario never moves the injection earlier
// than this into the observation window.
const FactoryFaultMinPreInjection = 180 * time.Second

// FactoryFaultMaxPreInjection is the latest in-window instant a
// FactoryFaultVersion fault is injected at: its onset is drawn in
// [FactoryFaultMinPreInjection, FactoryFaultMaxPreInjection] (the fixed
// episode timing of the live remediation loop, INTERFACES section 6).
const FactoryFaultMaxPreInjection = 240 * time.Second

// FactoryFaultTTL is the fault backstop of a FactoryFaultVersion scenario:
// the fault is removed at onset + FactoryFaultTTL unless an ODYS remediation
// cleared it first. 600 s = detection allowance (120 s) + HIGH approval TTL
// (300 s) + evaluation window (180 s), the same in every mode: whether a
// remediation runs never changes the schedule, so the arm stays blinded.
// Adaptive early removal is off for these scenarios (holdsToBackstop).
const FactoryFaultTTL = 600 * time.Second

const scenarioSchema = "arena.episodeharness.scenario.v2"

// Every built-in scenario, healthy or faulted, uses the same observation
// window and one of a closed set of traffic tiers. The window bounds and the
// realized request rate are Brain-visible, so a window or traffic shape that
// depended on the arm or the fault set would leak the arm through BrainView.
// The traffic tier is therefore an axis of its own: every tier has its own
// healthy control in the scenario catalogue, so load never predicts a fault.
//
// The window is 17 min: the latest FactoryFaultVersion onset (240 s), its
// backstop (FactoryFaultTTL, 600 s) and a recovery tail of at least 180 s
// (Timing.RecoveryObservation + MinRecoveryTailAfterFaults) after it.
var (
	ObservationWindow = 17 * time.Minute
	Traffic           = trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10}
	// LoadTraffic is the elevated deterministic tier for coupled
	// "under load" catalogue scenarios and their healthy control.
	LoadTraffic = trafficprofile.Profile{Kind: trafficprofile.HighSafe, BaseRPS: 20}
)

// knownTraffic reports whether p is one of the closed traffic tiers.
func knownTraffic(p trafficprofile.Profile) bool { return p == Traffic || p == LoadTraffic }

// healthyLoadProfileTraffic reports whether p is one of the closed
// Factory-v4 healthy load-profile traffic plans
// (worldgen.IsHealthyLoadProfileTraffic: every eligible profile's plan at
// every derivation peak). They are healthy operating conditions only: a
// faulted plan never runs one, and nothing outside the closed set is
// admitted.
func healthyLoadProfileTraffic(p trafficprofile.Profile) bool {
	return worldgen.IsHealthyLoadProfileTraffic(p)
}

// DefaultTiming is the harness timing of every built-in scenario.
var DefaultTiming = Timing{
	RecoveryObservation: time.Minute,
	RecoveryGrace:       3 * time.Minute,
	PollInterval:        2 * time.Second,
}

// Timing is how the harness drives recovery.
type Timing struct {
	// RecoveryObservation is how long after the observed removal instant
	// VerifyRecovery is asked about. Traffic keeps flowing while the
	// observation window is open.
	RecoveryObservation time.Duration
	// RecoveryGrace is the controller's RecoveryGrace: the absolute recovery
	// deadline is each fault's deadline plus this.
	RecoveryGrace time.Duration
	// PollInterval spaces controller reconciliation while waiting for removal.
	PollInterval time.Duration
}

// Edge names an explicit recovery edge a scenario is built to exercise.
type Edge string

const (
	EdgeNone Edge = "NONE"
	// EdgeRecoveryBeyondWindow schedules the fault to end exactly at the end
	// of the observation window. Traffic runs for the observation window only,
	// so the recovery verification that follows the removal sees no exercised
	// traffic: the episode outcome RECOVERY_NOT_OBSERVED, which is the
	// recovery_not_observed finding on a VALID episode. A target that cannot
	// be verified at all is RECOVERY_UNVERIFIABLE instead and the episode is
	// INVALID; the edge does not change that rule.
	EdgeRecoveryBeyondWindow Edge = "RECOVERY_BEYOND_WINDOW"
)

// FaultChoice binds one scheduled fault to an exact actuator ID and its real
// target. It is the scenario's sanctioned target configuration.
type FaultChoice struct {
	// FaultID is the exact registry ID. Built-in scenarios accept F1-F6 only.
	FaultID string
	Target  evaluator.FaultTarget
	// Params must be exactly the actuator's declared parameter set, each
	// inside its bound.
	Params map[string]int64
}

// Scenario is one reproducible reference episode definition.
type Scenario struct {
	ID      ID
	Version int
	// Plan is the plan template. Its ID is derived from the scenario content;
	// each run replaces it with the run's episode ID, because the episode
	// takes its ID from the admitted plan.
	Plan   episode.EpisodePlan
	Faults []FaultChoice // bindings, in Plan.Faults order
	Timing Timing
	Edge   Edge
	// Telemetry is the required-observation policy the collected planes must
	// satisfy before the episode can be archived as a dataset.
	Telemetry TelemetryPolicy
	// Experiment are explicit V2 experiment-contract options
	// (experiment_options.go), only on an ExperimentVersion scenario; nil -- every
	// other scenario -- adds nothing to the canonical bytes.
	Experiment *ExperimentOptions
	// Control is the no-fault control action of a healthy-control scenario
	// (healthy_control.go), only on a FactoryHealthyVersion,
	// FactoryHarmlessDeployVersion or FactoryTrafficSurgeVersion scenario;
	// nil -- every other scenario -- adds nothing to the canonical bytes.
	Control *healthycontrol.Spec
}

// Expectation is what the evaluator should conclude for a correct run. It is
// scenario metadata only: it is never in the truth, the BrainView or the
// archive.
type Expectation struct {
	Validity episode.Validity
	// Recovery is the expected recovery outcome of every fault ("" for E1).
	Recovery episode.RecoveryOutcome
	Findings []episode.FindingKind
}

// Expectation returns the episode outcome the scenario is built to produce.
func (s Scenario) Expectation() Expectation {
	switch {
	case len(s.Plan.Faults) == 0:
		return Expectation{Validity: episode.Valid}
	case s.Edge == EdgeRecoveryBeyondWindow:
		return Expectation{Validity: episode.Valid, Recovery: episode.RecoveryNotObserved,
			Findings: []episode.FindingKind{episode.FindingRecoveryNotObserved}}
	default:
		return Expectation{Validity: episode.Valid, Recovery: episode.RecoveryRecovered}
	}
}

var (
	ErrInvalidScenario = errors.New("episodeharness: invalid scenario")
	// ErrNotProvisional rejects an actuator or provider outside the frozen
	// provisional world (for example the IMPLEMENTED_UNVERIFIED
	// actuators, which only the provider-qualification path may reach).
	ErrNotProvisional = errors.New("episodeharness: actuator is not in the provisional scenario catalog")
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidScenario, fmt.Sprintf(format, args...))
}

// provisionalCatalog is the set of actuators a built-in scenario may name:
// the six F1-F6 definitions and the three provider actuators. Naming one is
// not selecting it: selection at run time is the EPISODE_PLAN gate, which
// admits QUALIFIED only, so a provider actuator without a provider-
// qualification receipt is refused at admission before anything runs.
func provisionalCatalog() map[string]actuator.Definition {
	out := map[string]actuator.Definition{}
	for _, r := range append(actuator.Registrations(), actuator.UnverifiedRegistrations()...) {
		out[r.Definition.ID] = r.Definition
	}

	return out
}

// NewE1 is the healthy episode: zero faults, a valid healthy variant and the
// common traffic profile. It needs no actuator.
func NewE1() (Scenario, error) {
	return build(Scenario{
		ID: E1,
		Plan: episode.EpisodePlan{
			Arm:     episode.ArmHealthy,
			Variant: episode.VariantSteady,
		},
	})
}

// NewE2 is a single fault.
func NewE2(f FaultChoice) (Scenario, error) {
	return build(Scenario{
		ID:     E2,
		Plan:   faulted(episode.RelationshipNone, schedule(f, 3*time.Minute, 4*time.Minute)),
		Faults: []FaultChoice{f},
	})
}

// NewE3 is two compound independent faults on an overlapping schedule:
// a is active [2m,6m), b is active [4m,8m). The recovery tail leaves
// room to vary the whole schedule while preserving their overlap.
func NewE3(a, b FaultChoice) (Scenario, error) {
	return build(Scenario{
		ID: E3,
		Plan: faulted(episode.RelationshipIndependent,
			schedule(a, 2*time.Minute, 4*time.Minute),
			schedule(b, 4*time.Minute, 4*time.Minute)),
		Faults: []FaultChoice{a, b},
	})
}

// NewE4 is a causal chain. Schedule order is causal order (plan validation): the effect
// starts strictly after its cause and while the cause is still active:
// cause [2m,8m), effect [4m,7m).
func NewE4(cause, effect FaultChoice) (Scenario, error) {
	// The schedule constants are shared with NewE4DeferredEffectRecovery
	// (compound_e4_causal.go); their values are E4's, unchanged.
	return build(Scenario{
		ID: E4,
		Plan: faulted(episode.RelationshipCausalChain,
			schedule(cause, e4CauseOffset, e4CauseTTL),
			schedule(effect, e4EffectOffset, e4EffectTTL)),
		Faults: []FaultChoice{cause, effect},
	})
}

// NewE5 is the recovery-incomplete edge: one fault active from 6m to the
// end of the observation window (EdgeRecoveryBeyondWindow).
func NewE5(f FaultChoice) (Scenario, error) {
	return build(Scenario{
		ID:     E5,
		Plan:   faulted(episode.RelationshipNone, schedule(f, 6*time.Minute, ObservationWindow-6*time.Minute)),
		Faults: []FaultChoice{f},
		Edge:   EdgeRecoveryBeyondWindow,
	})
}

func faulted(rel episode.CompoundRelationship, faults ...episode.FaultSchedule) episode.EpisodePlan {
	return episode.EpisodePlan{Arm: episode.ArmFaulted, Relationship: rel, Faults: faults}
}

func schedule(f FaultChoice, offset, ttl time.Duration) episode.FaultSchedule {
	return episode.FaultSchedule{FaultID: f.FaultID, Offset: offset, TTL: ttl, Expected: episode.ExpectedRequired}
}

// WithTraffic returns the scenario under another traffic tier. The tier is
// part of the scenario's content, so its plan ID and digest change with it.
func (s Scenario) WithTraffic(p trafficprofile.Profile) (Scenario, error) {
	if !knownTraffic(p) {
		return Scenario{}, invalid("traffic %+v is not a common tier", p)
	}
	s.Plan.Traffic = p
	// A healthy plan names the operating condition its traffic realizes
	// (plan validation): steady at the normal tier, high load at the load tier.
	if s.Plan.Arm == episode.ArmHealthy {
		s.Plan.Variant = episode.VariantSteady
		if p == LoadTraffic {
			s.Plan.Variant = episode.VariantHigh
		}
	}

	return build(s)
}

// WithHealthyLoadTraffic returns a healthy scenario under one of the
// Factory-v4 healthy load-profile traffic plans: the plan the episode's
// world executes exactly, steady or burst-shaped. The healthy variant names
// the operating condition the plan realizes. A faulted scenario is refused.
func (s Scenario) WithHealthyLoadTraffic(p trafficprofile.Profile) (Scenario, error) {
	if s.Plan.Arm != episode.ArmHealthy || len(s.Faults) != 0 || len(s.Plan.Faults) != 0 {
		return Scenario{}, invalid("a healthy load-profile traffic plan is for a healthy scenario only")
	}
	if !healthyLoadProfileTraffic(p) {
		return Scenario{}, invalid("traffic %+v is not a Factory-v4 healthy load-profile plan", p)
	}
	s.Plan.Traffic = p
	switch p.Kind {
	case trafficprofile.HighSafe:
		s.Plan.Variant = episode.VariantHigh
	case trafficprofile.Burst:
		s.Plan.Variant = episode.VariantBursty
	default:
		s.Plan.Variant = episode.VariantSteady
	}

	return build(s)
}

// WithFactoryLoadTraffic returns a single-fault E2 scenario under one of the
// closed Factory-v4 load-profile traffic plans (the plan its world's own
// load profile derives), as a FactoryFaultVersion scenario. The fault
// offset, timing, telemetry policy and binding are unchanged; the traffic
// plan -- the same plan a healthy Factory-v4 episode of that world would
// execute --, the version and the fault's active window (the FactoryFaultTTL
// backstop) change.
//
// The same override applies to the two-fault independent E3 shape (as a
// FactoryIndependentCompoundVersion scenario, compound_e3_traffic.go),
// bounded to the guard's front-door ceiling, and to the versioned compounds:
// the E3 F01-member compound (version 10, as FactoryIndependentF01MemberVersion)
// and the E4 causal chain (version 11, as FactoryCausalChainVersion),
// compound_load_traffic.go. Any other shape is refused.
func (s Scenario) WithFactoryLoadTraffic(p trafficprofile.Profile) (Scenario, error) {
	if s.ID == E3 && s.Version == Version && s.isIndependentCompoundShape() {
		return s.withIndependentCompoundLoadTraffic(p)
	}
	if s.ID == E3 && s.Version == IndependentF01MemberVersion {
		return s.withCompoundLoadTraffic(p, FactoryIndependentF01MemberVersion)
	}
	if s.ID == E4 && s.Version == CausalChainVersion {
		return s.withCompoundLoadTraffic(p, FactoryCausalChainVersion)
	}
	if s.ID != E2 || s.Plan.Arm != episode.ArmFaulted || len(s.Plan.Faults) != 1 || s.Edge != EdgeNone {
		return Scenario{}, invalid("a Factory-v4 fault overlay is a single-fault E2 scenario only")
	}
	if !healthyLoadProfileTraffic(p) {
		return Scenario{}, invalid("traffic %+v is not a Factory-v4 load-profile plan", p)
	}
	s.Plan.Traffic = p
	s.Version = FactoryFaultVersion
	// The fault runs to its backstop unless a remediation clears it first.
	s.Plan.Faults = append([]episode.FaultSchedule(nil), s.Plan.Faults...)
	s.Plan.Faults[0].TTL = FactoryFaultTTL

	return build(s)
}

// checkFactoryFault pins what a FactoryFaultVersion scenario is.
func (s Scenario) checkFactoryFault() error {
	p := s.Plan
	switch {
	case s.ID != E2 || p.Arm != episode.ArmFaulted || len(p.Faults) != 1 || s.Edge != EdgeNone:
		return invalid("version %d is a single-fault E2 scenario", FactoryFaultVersion)
	case !healthyLoadProfileTraffic(p.Traffic) || knownTraffic(p.Traffic):
		return invalid("version %d traffic must be a Factory-v4 load-profile plan", FactoryFaultVersion)
	case p.Faults[0].TTL != FactoryFaultTTL || p.Faults[0].Offset < FactoryFaultMinPreInjection || p.Faults[0].Offset > FactoryFaultMaxPreInjection:
		return invalid("version %d fault must be active %s, injected %s to %s into the window", FactoryFaultVersion, FactoryFaultTTL,
			FactoryFaultMinPreInjection, FactoryFaultMaxPreInjection)
	}

	return nil
}

// WithTelemetry returns the scenario under another required-observation
// policy. The policy is part of the scenario's content, so its plan ID and
// digest change with it. Built-in constructors always use GateBTelemetry.
func (s Scenario) WithTelemetry(p TelemetryPolicy) (Scenario, error) {
	s.Telemetry = p.clone()

	return build(s)
}

// ownVersion: v is a scenario version of its own, which build keeps as given
// (every other value becomes the built-in Version).
func ownVersion(v int) bool {
	switch v {
	case FactoryFaultVersion, FactoryCompoundVersion, FactoryIndependentCompoundVersion, ExperimentVersion,
		IndependentF01MemberVersion, CausalChainVersion, FactoryIndependentF01MemberVersion, FactoryCausalChainVersion,
		FactoryHealthyVersion, FactoryHarmlessDeployVersion, FactoryTrafficSurgeVersion:
		return true
	}

	return false
}

func build(s Scenario) (Scenario, error) {
	if s.Telemetry.Required == nil && s.Telemetry.EdgeTolerance == 0 && s.Telemetry.SnapshotMaxAge == 0 {
		s.Telemetry = GateBTelemetry()
	}
	s.Telemetry = s.Telemetry.clone()
	if !ownVersion(s.Version) {
		s.Version = Version
	}
	if s.Plan.Traffic == (trafficprofile.Profile{}) {
		s.Plan.Traffic = Traffic
	}
	s.Plan.ObservationWindow = ObservationWindow
	s.Timing = DefaultTiming
	if s.Version == FactoryCompoundVersion || s.isCausalChain() {
		// The DC-1 compound (NewDC1Factory) and the E4 v11 causal chain
		// (NewE4DeferredEffectRecovery, and its v14 load-profile overlay)
		// only; every other scenario keeps DefaultTiming, so no existing
		// plan ID or digest changes.
		s.Timing = CompoundTiming
	}
	if s.Edge == "" {
		s.Edge = EdgeNone
	}
	s.Faults = cloneChoices(s.Faults)
	s.Plan.Faults = append([]episode.FaultSchedule(nil), s.Plan.Faults...)
	s.Experiment = s.Experiment.clone()
	if s.Control != nil {
		c := *s.Control
		s.Control = &c
	}
	if s.Version == ExperimentVersion {
		// V2 experiment options are the source of the window, schedule and
		// timing (experiment_options.go).
		s.applyExperiment()
	}
	id, err := s.planID()
	if err != nil {
		return Scenario{}, err
	}
	s.Plan.ID = id
	if err := s.Validate(); err != nil {
		return Scenario{}, err
	}

	return s, nil
}

func cloneChoices(in []FaultChoice) []FaultChoice {
	out := make([]FaultChoice, 0, len(in))
	for _, f := range in {
		p := make(map[string]int64, len(f.Params))
		for k, v := range f.Params {
			p[k] = v
		}
		f.Params = p
		out = append(out, f)
	}

	return out
}

// Validate checks the whole scenario: the unchanged episode plan validation,
// the scenario shape of its ID, the provisional catalog, and that the plan
// ID is the one its content derives.
func (s Scenario) Validate() error {
	// RetiredCausalChainVersion (the unreleased E4 v9 candidate) is not in
	// this list: it is refused like every other unknown version.
	if s.Version != Version && !ownVersion(s.Version) {
		return invalid("version %d, want %d (or %d for a Factory-v4 fault overlay, %d for the C14 DC-1 compound, %d for an E3 load-profile override, %d for V2 experiment options, %d for the E3 F01-member compound, %d for the deferred-recovery E4 causal chain, %d / %d for their load-profile overlays, %d / %d / %d for the healthy controls)",
			s.Version, Version, FactoryFaultVersion, FactoryCompoundVersion, FactoryIndependentCompoundVersion, ExperimentVersion, IndependentF01MemberVersion, CausalChainVersion,
			FactoryIndependentF01MemberVersion, FactoryCausalChainVersion, FactoryHealthyVersion, FactoryHarmlessDeployVersion, FactoryTrafficSurgeVersion)
	}
	if (s.Version == ExperimentVersion) != (s.Experiment != nil) {
		return invalid("experiment options exist exactly on a version %d scenario", ExperimentVersion)
	}
	if IsHealthyControlVersion(s.Version) != (s.Control != nil) {
		return invalid("a control action exists exactly on a healthy-control scenario (versions %d, %d, %d)",
			FactoryHealthyVersion, FactoryHarmlessDeployVersion, FactoryTrafficSurgeVersion)
	}
	if s.Control != nil {
		if err := s.checkHealthyControl(); err != nil {
			return err
		}
	}
	if err := s.Plan.Validate(); err != nil {
		return fmt.Errorf("%w: plan: %v", ErrInvalidScenario, err)
	}
	if s.Version == FactoryFaultVersion {
		if err := s.checkFactoryFault(); err != nil {
			return err
		}
	}
	if s.Version == FactoryIndependentCompoundVersion {
		if err := s.checkFactoryIndependentCompound(); err != nil {
			return err
		}
	}
	if s.Version == ExperimentVersion {
		if err := s.checkExperiment(); err != nil {
			return err
		}
	}
	if s.isIndependentF01Member() {
		if err := s.checkIndependentF01Member(); err != nil {
			return err
		}
	}
	if s.isCausalChain() {
		if err := s.checkCausalChain(); err != nil {
			return err
		}
	}
	if s.Version == FactoryCompoundVersion {
		if err := s.checkFactoryCompound(); err != nil {
			return err
		}
	} else if s.Timing == CompoundTiming && s.Version != ExperimentVersion && !s.isCausalChain() {
		return invalid("the compound timing is for version %d (or %d, %d) only", FactoryCompoundVersion, CausalChainVersion, FactoryCausalChainVersion)
	}
	healthyLoad := s.Plan.Arm == episode.ArmHealthy && len(s.Plan.Faults) == 0 && healthyLoadProfileTraffic(s.Plan.Traffic)
	factoryFault := (s.Version == FactoryFaultVersion || s.Version == FactoryCompoundVersion || s.Version == FactoryIndependentCompoundVersion ||
		s.Version == ExperimentVersion || s.Version == FactoryIndependentF01MemberVersion || s.Version == FactoryCausalChainVersion) &&
		healthyLoadProfileTraffic(s.Plan.Traffic)
	// An ExperimentVersion window is its options' (checkExperiment); every
	// other scenario keeps the common one.
	if (s.Plan.ObservationWindow != ObservationWindow && s.Version != ExperimentVersion) || (!knownTraffic(s.Plan.Traffic) && !healthyLoad && !factoryFault) {
		return invalid("observation window must be the common one and traffic one of the common tiers")
	}
	if err := s.Telemetry.validate(s.Plan.ObservationWindow); err != nil {
		return err
	}
	if s.Timing.RecoveryObservation <= 0 || s.Timing.PollInterval <= 0 ||
		s.Timing.RecoveryGrace <= s.Timing.RecoveryObservation+s.Timing.PollInterval {
		return invalid("timing needs positive observation and poll, and grace beyond both")
	}
	if len(s.Faults) != len(s.Plan.Faults) {
		return invalid("%d binding(s) for %d scheduled fault(s)", len(s.Faults), len(s.Plan.Faults))
	}
	catalog := provisionalCatalog()
	for i, f := range s.Faults {
		if f.FaultID != s.Plan.Faults[i].FaultID {
			return invalid("binding %d names %q, schedule names %q", i, f.FaultID, s.Plan.Faults[i].FaultID)
		}
		if err := checkChoice(catalog, f); err != nil {
			return err
		}
	}
	if err := s.checkShape(); err != nil {
		return err
	}
	want, err := s.planID()
	if err != nil {
		return err
	}
	if s.Plan.ID != want {
		return invalid("plan id %q is not derived from the scenario content (want %q)", s.Plan.ID, want)
	}

	return nil
}

func checkChoice(catalog map[string]actuator.Definition, f FaultChoice) error {
	def, ok := catalog[f.FaultID]
	if !ok {
		return fmt.Errorf("%w: %q", ErrNotProvisional, f.FaultID)
	}
	if f.Target.ProviderKind != def.Requirements.Provider {
		return invalid("fault %s: target provider %q, actuator declares %q", f.FaultID, f.Target.ProviderKind, def.Requirements.Provider)
	}
	if err := provider.ValidateRef(f.Target.ProviderRef); err != nil {
		return invalid("fault %s: %v", f.FaultID, err)
	}
	if f.Target.Service == "" {
		return invalid("fault %s: target service required", f.FaultID)
	}
	if err := provider.ValidateParams(f.Params); err != nil {
		return invalid("fault %s: %v", f.FaultID, err)
	}
	if len(f.Params) != len(def.Requirements.Params) {
		return invalid("fault %s: %d param(s), actuator declares %d", f.FaultID, len(f.Params), len(def.Requirements.Params))
	}
	for name, bound := range def.Requirements.Params {
		v, ok := f.Params[name]
		if !ok || v < bound.Min || v > bound.Max {
			return invalid("fault %s: param %q missing or outside [%d,%d]", f.FaultID, name, bound.Min, bound.Max)
		}
	}

	return nil
}

// checkShape pins what each scenario ID means.
func (s Scenario) checkShape() error {
	p := s.Plan
	n := len(p.Faults)
	// An E3 independent compound may declare EVERY effect PERMITTED: its
	// effects are then observed, never asserted (a path whose own context
	// tolerates the injected condition). A mix, or any other shape, must
	// expect REQUIRED.
	allPermitted := s.ID == E3 && n > 0
	for _, f := range p.Faults {
		allPermitted = allPermitted && f.Expected == episode.ExpectedPermitted
	}
	for _, f := range p.Faults {
		if f.Expected != episode.ExpectedRequired && !allPermitted {
			return invalid("%s: fault %s must expect REQUIRED", s.ID, f.FaultID)
		}
	}
	switch s.ID {
	case E1:
		if p.Arm != episode.ArmHealthy || n != 0 || s.Edge != EdgeNone {
			return invalid("E1 is healthy with zero faults")
		}
	case E2:
		if n != 1 || s.Edge != EdgeNone {
			return invalid("E2 has exactly one fault")
		}
	case E3:
		if n < 2 || p.Relationship != episode.RelationshipIndependent || s.Edge != EdgeNone || !anyOverlap(p.Faults) {
			return invalid("E3 needs >= 2 overlapping independent faults")
		}
	case E4:
		if n < 2 || p.Relationship != episode.RelationshipCausalChain || s.Edge != EdgeNone {
			return invalid("E4 needs >= 2 causal_chain faults")
		}
	case E5:
		if n != 1 || s.Edge != EdgeRecoveryBeyondWindow || p.Faults[0].Offset+p.Faults[0].TTL != p.ObservationWindow {
			return invalid("E5 is one fault ending exactly at the observation window end")
		}

		return nil
	default:
		return invalid("unknown scenario %q", s.ID)
	}
	// E1-E4: every removal leaves a full recovery observation inside the
	// traffic window, so recovery can be observed.
	for _, f := range p.Faults {
		if f.Offset+f.TTL+s.Timing.RecoveryObservation > p.ObservationWindow {
			return invalid("%s: fault %s leaves no recovery observation inside the window", s.ID, f.FaultID)
		}
	}

	return nil
}

func anyOverlap(fs []episode.FaultSchedule) bool {
	for i := range fs {
		for j := i + 1; j < len(fs); j++ {
			a, b := fs[i], fs[j]
			if a.Offset < b.Offset+b.TTL && b.Offset < a.Offset+a.TTL {
				return true
			}
		}
	}

	return false
}

type canonicalScenario struct {
	Schema              string                 `json:"schema"`
	ID                  string                 `json:"id"`
	Version             int                    `json:"version"`
	PlanID              string                 `json:"plan_id"`
	Arm                 string                 `json:"arm"`
	Variant             string                 `json:"variant"`
	Traffic             trafficprofile.Profile `json:"traffic"`
	ObservationWindowNS int64                  `json:"observation_window_ns"`
	Relationship        string                 `json:"relationship"`
	Faults              []canonicalFault       `json:"faults"`
	Timing              canonicalTiming        `json:"timing"`
	Edge                string                 `json:"edge"`
	Telemetry           canonicalTelemetry     `json:"telemetry"`
	// Experiment is omitted outside an ExperimentVersion scenario.
	Experiment *ExperimentOptions `json:"experiment,omitempty"`
	// Control is omitted outside a healthy-control scenario.
	Control *canonicalControl `json:"control,omitempty"`
}

type canonicalTelemetry struct {
	Required         []string `json:"required"`
	EdgeToleranceNS  int64    `json:"edge_tolerance_ns"`
	SnapshotMaxAgeNS int64    `json:"snapshot_max_age_ns"`
}

type canonicalFault struct {
	FaultID      string           `json:"fault_id"`
	OffsetNS     int64            `json:"offset_ns"`
	TTLNS        int64            `json:"ttl_ns"`
	Expected     string           `json:"expected"`
	Service      string           `json:"service"`
	Slot         string           `json:"slot"`
	ProviderKind string           `json:"provider_kind"`
	ProviderRef  string           `json:"provider_ref"`
	Params       []canonicalParam `json:"params"`
}

type canonicalParam struct {
	Name  string `json:"name"`
	Value int64  `json:"value"`
}

type canonicalTiming struct {
	RecoveryObservationNS int64 `json:"recovery_observation_ns"`
	RecoveryGraceNS       int64 `json:"recovery_grace_ns"`
	PollIntervalNS        int64 `json:"poll_interval_ns"`
}

// Canonical is the deterministic encoding of the scenario: fixed field
// order, no maps, durations in nanoseconds, faults in schedule order (which
// is causal order for causal_chain), params by name.
func (s Scenario) Canonical() ([]byte, error) {
	return s.canonical(s.Plan.ID)
}

func (s Scenario) canonical(planID string) ([]byte, error) {
	if len(s.Faults) != len(s.Plan.Faults) {
		return nil, invalid("%d binding(s) for %d scheduled fault(s)", len(s.Faults), len(s.Plan.Faults))
	}
	c := canonicalScenario{
		Schema:              scenarioSchema,
		ID:                  string(s.ID),
		Version:             s.Version,
		PlanID:              planID,
		Arm:                 string(s.Plan.Arm),
		Variant:             string(s.Plan.Variant),
		Traffic:             s.Plan.Traffic,
		ObservationWindowNS: int64(s.Plan.ObservationWindow),
		Relationship:        string(s.Plan.Relationship),
		Faults:              []canonicalFault{},
		Timing: canonicalTiming{
			RecoveryObservationNS: int64(s.Timing.RecoveryObservation),
			RecoveryGraceNS:       int64(s.Timing.RecoveryGrace),
			PollIntervalNS:        int64(s.Timing.PollInterval),
		},
		Edge:       string(s.Edge),
		Experiment: s.canonicalExperiment(),
		Control:    s.canonicalControl(),
		Telemetry: canonicalTelemetry{
			Required:         []string{},
			EdgeToleranceNS:  int64(s.Telemetry.EdgeTolerance),
			SnapshotMaxAgeNS: int64(s.Telemetry.SnapshotMaxAge),
		},
	}
	for _, p := range s.Telemetry.Required {
		c.Telemetry.Required = append(c.Telemetry.Required, string(p))
	}
	for i, f := range s.Plan.Faults {
		b := s.Faults[i]
		params := make([]canonicalParam, 0, len(b.Params))
		for k, v := range b.Params {
			params = append(params, canonicalParam{Name: k, Value: v})
		}
		sort.Slice(params, func(i, j int) bool { return params[i].Name < params[j].Name })
		c.Faults = append(c.Faults, canonicalFault{
			FaultID:      f.FaultID,
			OffsetNS:     int64(f.Offset),
			TTLNS:        int64(f.TTL),
			Expected:     string(f.Expected),
			Service:      b.Target.Service,
			Slot:         b.Target.Slot,
			ProviderKind: string(b.Target.ProviderKind),
			ProviderRef:  string(b.Target.ProviderRef),
			Params:       params,
		})
	}

	return json.Marshal(c)
}

// Digest identifies the scenario content (everything except the derived
// plan ID) as "sha256:<hex>".
func (s Scenario) Digest() (string, error) {
	b, err := s.canonical("")
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)

	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// planID is "<scenario>-v<version>-<first 16 hex of the digest>". It names
// the plan template only; a run's episode ID is opaque and replaces it.
func (s Scenario) planID() (string, error) {
	d, err := s.Digest()
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("scenario-%s-v%d-%s", s.ID, s.Version, d[len("sha256:"):len("sha256:")+16]), nil
}
