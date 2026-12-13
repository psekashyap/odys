// Package dataset is the ML dataset-admission contract: the explicit
// TRAINABLE / NOT_TRAINABLE disposition of one episode, its machine-readable
// rejection reasons and the per-episode reproducibility manifest.
//
// An archived episode is not training data by being archived. It becomes
// TRAINABLE only when every admission condition holds; any failed condition
// makes it NOT_TRAINABLE with an explicit reason. A rejected episode is never
// deleted: its archive (when one exists), journal and envelope stay as
// forensic evidence, and the corpus selector (Corpus) simply never returns it.
//
// The manifest is LABEL-side material. It names the catalogue scenario and
// references the EvaluatorTruth, so it is never Brain-visible and is never
// written into the archive's brain entry. Features and labels join only
// through the opaque episode ID.
package dataset

import (
	"sort"
)

// Disposition is an episode's dataset admission decision.
type Disposition string

const (
	Trainable    Disposition = "TRAINABLE"
	NotTrainable Disposition = "NOT_TRAINABLE"
)

// Reason is one machine-readable rejection reason.
type Reason string

const (
	ReasonInvalidBaseline          Reason = "INVALID_BASELINE"
	ReasonWorkloadNotObserved      Reason = "WORKLOAD_NOT_OBSERVED"
	ReasonMissingRequiredTelemetry Reason = "MISSING_REQUIRED_TELEMETRY"
	ReasonStaleRequiredSignal      Reason = "STALE_REQUIRED_SIGNAL"
	ReasonRequiredSignalUnknown    Reason = "REQUIRED_SIGNAL_UNKNOWN"
	ReasonInvalidLifecycle         Reason = "INVALID_LIFECYCLE_TIMESTAMPS"
	ReasonInvalidEffectWindow      Reason = "INVALID_EFFECT_WINDOW"
	ReasonEffectNotObserved        Reason = "EFFECT_NOT_OBSERVED"
	ReasonActuationUnverifiable    Reason = "ACTUATION_UNVERIFIABLE"
	ReasonRecoveryInvalid          Reason = "RECOVERY_INVALID"
	ReasonTargetReplaced           Reason = "TARGET_REPLACED"
	// ReasonIntervened: a remediation action ran (or was attempted) inside
	// the episode; what follows it is recovery under intervention, never an
	// untouched fault experiment.
	ReasonIntervened             Reason = "INTERVENED"
	ReasonWorldOwnershipMismatch Reason = "WORLD_OWNERSHIP_MISMATCH"
	ReasonEpisodeInvalid         Reason = "EPISODE_INVALID"
	ReasonEpisodeFailed          Reason = "EPISODE_FAILED"
	ReasonArchiveIncomplete      Reason = "ARCHIVE_INCOMPLETE"
	ReasonBrainViewInvalid       Reason = "BRAINVIEW_INVALID"
	ReasonHiddenTruthLeak        Reason = "HIDDEN_TRUTH_LEAK"
	ReasonTruthMissing           Reason = "EVALUATOR_TRUTH_MISSING"
	ReasonExpectationMismatch    Reason = "EXPECTATION_MISMATCH"
	ReasonCleanupFailed          Reason = "CLEANUP_FAILED"
	// ReasonLoadNotRealized: a scenario that requires its load tier ran at
	// a lower effective rate (for example a queue world clamped to its
	// consumer safe peak under LD-003), or the world's own counters did not
	// show the tier actually served (F1-05), so it is not an under-load
	// episode.
	ReasonLoadNotRealized Reason = "LOAD_NOT_REALIZED"
	// ReasonFactoryNotQualified: a FACTORY episode (arena-gate factory-run)
	// ran an actuator admitted without Gate-A qualification. Training
	// eligibility is a separate, later decision (P5); a FACTORY episode is
	// never TRAINABLE by default.
	ReasonFactoryNotQualified Reason = "FACTORY_NOT_QUALIFIED"
)

// ExpectedPermitted is the plan's expected-effect value under which an
// effect may legitimately not appear (a path whose own context tolerates
// the injected condition). Any other value, including empty, is REQUIRED.
const ExpectedPermitted = "PERMITTED"

// RecoveryClass is the label-side recovery interpretation of a trainable
// faulted episode.
type RecoveryClass string

const (
	RecoveryNone       RecoveryClass = "NONE" // healthy: nothing to recover
	RecoveryComplete   RecoveryClass = "RECOVERED"
	RecoveryIncomplete RecoveryClass = "RECOVERY_INCOMPLETE" // explicit, legitimate class
)

// Fault outcome values the decision reads. They mirror the episode outcome
// vocabulary (episode package) as plain strings, so this package stays a
// leaf with no dependency on the episode machinery.
const (
	ActuationApplied     = "APPLIED"
	EffectObserved       = "OBSERVED"
	EffectNotObserved    = "NOT_OBSERVED"
	RecoveryRecovered    = "RECOVERED"
	RecoveryNotObserved  = "RECOVERY_NOT_OBSERVED"
	StepTargetReplaced   = "TARGET_REPLACED"
	StateArchived        = "ARCHIVED"
	StateInvalid         = "INVALID"
	ValidityValid        = "VALID"
	CleanupStateComplete = "COMPLETE"
)

// FaultFacts is what the decision needs to know about one fault.
type FaultFacts struct {
	Actuation string
	Effect    string
	Recovery  string
	// Expected is the plan's expected effect for this fault; empty is
	// treated as REQUIRED (fail closed).
	Expected       string
	TargetReplaced bool
	// Intervened: the executor ran (or attempted) a remediation action.
	Intervened bool
	// Unix-nanosecond lifecycle instants; 0 means never reached.
	AppliedAt int64
	RemovedAt int64
}

// SignalFacts is what the archived BrainView shows for one required signal.
type SignalFacts struct {
	Name string
	// Present: the signal's in-scope samples cover the evidence window, with
	// no gap longer than the policy's bound (F1-04); a histogram family is
	// present only when each of its projected components is (F1-09). A few
	// isolated samples in a long window are not the signal.
	Present bool
	// Known: the signal's own known-state companion (for example
	// queue_depth_known) reports the value known, at the same instant, for
	// at least MinKnownFraction of its samples, and the known samples cover
	// the window too. A value reported while its companion says unknown is
	// not a measurement, so a signal that is mostly unknown must never be
	// read as a healthy zero. A signal with no companion family is Known
	// when Present.
	Known bool
}

// Evidence is every fact the decision reads. It is assembled by the caller
// from the run result, the re-opened archive and the cleanup record; the
// decision itself is pure.
type Evidence struct {
	Healthy bool // the plan arm: label-side knowledge only
	// FactoryEpisode: the run came from arena-gate factory-run (no Gate-A
	// receipt); it adds ReasonFactoryNotQualified.
	FactoryEpisode bool

	EpisodeState string
	Validity     string
	RunFailed    bool

	BaselineFailed  bool
	TelemetryFailed bool
	// BaselineObservedRPS / EffectiveRPS are what the world's own entry
	// counters showed and what the generator was configured to drive.
	BaselineObservedRPS float64
	EffectiveRPS        int
	// EffectiveMilliRPS is the configured base rate exactly, in
	// thousandths of a request per second. A fractional (Factory-v4
	// load-profile) episode configures only this; when set it is the
	// effective rate, and when unset the effective rate is EffectiveRPS.
	EffectiveMilliRPS int64
	// RequiredLoadRPS, when set, is the load tier the scenario claims: the
	// configured effective rate must reach it AND the measured rate must
	// realize it within the load-realization policy (F1-05).
	RequiredLoadRPS int

	ObservationStart int64
	ObservationEnd   int64

	Faults []FaultFacts

	ForeignJournalRecords int

	ArchiveFinalized bool
	ArchiveReadable  bool
	BrainViewValid   bool
	// RequiredPlanesComplete is false when any required plane in the archived
	// BrainView is not COMPLETE.
	RequiredPlanesComplete bool
	TruthPresent           bool
	LeakedTokens           []string
	ExpectationErrors      []string

	RequiredSignals []SignalFacts

	CleanupState string
}

// MinObservedFraction mirrors the baseline admission floor: a world whose
// own counters show less than this fraction of its effective rate did not
// carry its workload.
const MinObservedFraction = 0.5

// LoadRealizationPolicy versions the under-load claim (F1-05). The generic
// workload floor above only says the world was not idle; a scenario that
// claims its load tier must show, on the world's own entry counters across
// the baseline window, at least MinRealizedLoadFraction of the declared
// tier. The tolerance covers the measurement, not the load: the counter
// increase over a 2-minute baseline read at a 15 s metric step can miss at
// most about one step of arrivals (>= 0.875 of the true rate). A configured
// or effective rate is never proof of realized load.
const (
	LoadRealizationPolicy   = "arena.load-realization.v1"
	MinRealizedLoadFraction = 0.8
)

// LoadRealized reports whether the declared load tier was realized: the
// generator was configured for it and the world measurably served it.
func LoadRealized(requiredRPS, effectiveRPS int, observedRPS float64) bool {
	return loadRealizedMilli(requiredRPS, int64(effectiveRPS)*1000, observedRPS)
}

func loadRealizedMilli(requiredRPS int, effectiveMilliRPS int64, observedRPS float64) bool {
	return effectiveMilliRPS >= int64(requiredRPS)*1000 && observedRPS >= MinRealizedLoadFraction*float64(requiredRPS)
}

// effectiveMilli is the evidence's configured base rate, exactly.
func (e Evidence) effectiveMilli() int64 {
	if e.EffectiveMilliRPS != 0 {
		return e.EffectiveMilliRPS
	}

	return int64(e.EffectiveRPS) * 1000
}

// Decision is the admission outcome.
type Decision struct {
	Disposition   Disposition   `json:"disposition"`
	Reasons       []Reason      `json:"reasons"`
	RecoveryClass RecoveryClass `json:"recovery_class,omitempty"`
}

// Decide applies every admission condition. It never short-circuits: every
// failed condition contributes its reason, so a rejection is fully explained.
func Decide(e Evidence) Decision {
	reasons := map[Reason]bool{}
	add := func(r Reason) { reasons[r] = true }

	switch {
	case e.BaselineFailed:
		add(ReasonInvalidBaseline)
	case e.TelemetryFailed:
		add(ReasonMissingRequiredTelemetry)
	}
	if e.EpisodeState == StateInvalid || (e.Validity != "" && e.Validity != ValidityValid) {
		add(ReasonEpisodeInvalid)
	}
	if e.RunFailed || (e.EpisodeState != StateArchived && e.EpisodeState != StateInvalid) {
		add(ReasonEpisodeFailed)
	}
	// The generic workload floor, on the exact configured rate: a generator
	// with no rate, or a world whose counters show less than
	// MinObservedFraction of what it was driven at, carried no workload.
	if effective := e.effectiveMilli(); !e.BaselineFailed && (effective < 1 || e.BaselineObservedRPS < MinObservedFraction*float64(effective)/1000) {
		add(ReasonWorkloadNotObserved)
	}
	if e.ObservationStart <= 0 || e.ObservationEnd <= e.ObservationStart {
		// A failed run may terminate before scientific observation begins.
		// Both zero timestamps mean observation never began; they are not a
		// fabricated or malformed scientific window.
		observationNeverBegan := e.RunFailed &&
			e.ObservationStart == 0 &&
			e.ObservationEnd == 0
		if !observationNeverBegan {
			add(ReasonInvalidLifecycle)
		}
	}
	if e.RequiredLoadRPS > 0 && !loadRealizedMilli(e.RequiredLoadRPS, e.effectiveMilli(), e.BaselineObservedRPS) {
		add(ReasonLoadNotRealized)
	}

	recovery := RecoveryNone
	if e.Healthy {
		if len(e.Faults) != 0 {
			add(ReasonExpectationMismatch)
		}
	} else {
		if len(e.Faults) == 0 {
			add(ReasonExpectationMismatch)
		}
		recovery = RecoveryComplete
		observed := 0
		for _, f := range e.Faults {
			if f.TargetReplaced {
				add(ReasonTargetReplaced)
			}
			if f.Intervened {
				add(ReasonIntervened)
			}
			if f.Actuation != ActuationApplied {
				add(ReasonActuationUnverifiable)
			}
			switch f.Effect {
			case EffectObserved:
				observed++
			case EffectNotObserved:
				// Only a PERMITTED effect may be absent, and a faulted
				// episode still needs at least one demonstrated effect.
				if f.Expected != ExpectedPermitted {
					add(ReasonEffectNotObserved)
				}
			default:
				add(ReasonActuationUnverifiable)
			}
			switch f.Recovery {
			case RecoveryRecovered:
			case RecoveryNotObserved:
				recovery = RecoveryIncomplete
			default:
				add(ReasonRecoveryInvalid)
			}
			if f.AppliedAt <= 0 || (f.RemovedAt != 0 && f.RemovedAt < f.AppliedAt) {
				add(ReasonInvalidLifecycle)
			}
			if f.AppliedAt < e.ObservationStart || f.AppliedAt >= e.ObservationEnd {
				add(ReasonInvalidEffectWindow)
			}
		}
		if len(e.Faults) > 0 && observed == 0 {
			add(ReasonEffectNotObserved)
		}
	}
	if e.ForeignJournalRecords > 0 {
		add(ReasonWorldOwnershipMismatch)
	}
	if !e.ArchiveFinalized || !e.ArchiveReadable {
		add(ReasonArchiveIncomplete)
	}
	if e.ArchiveReadable {
		if !e.BrainViewValid {
			add(ReasonBrainViewInvalid)
		}
		if !e.RequiredPlanesComplete {
			add(ReasonStaleRequiredSignal)
		}
		if !e.TruthPresent {
			add(ReasonTruthMissing)
		}
		if len(e.LeakedTokens) > 0 {
			add(ReasonHiddenTruthLeak)
		}
		if len(e.ExpectationErrors) > 0 {
			add(ReasonExpectationMismatch)
		}
		for _, s := range e.RequiredSignals {
			switch {
			case !s.Present:
				add(ReasonMissingRequiredTelemetry)
			case !s.Known:
				add(ReasonRequiredSignalUnknown)
			}
		}
	}
	if e.CleanupState != CleanupStateComplete {
		add(ReasonCleanupFailed)
	}
	if e.FactoryEpisode {
		add(ReasonFactoryNotQualified)
	}

	d := Decision{Disposition: Trainable, Reasons: []Reason{}}
	for r := range reasons {
		d.Reasons = append(d.Reasons, r)
	}
	sort.Slice(d.Reasons, func(i, j int) bool { return d.Reasons[i] < d.Reasons[j] })
	if len(d.Reasons) > 0 {
		d.Disposition = NotTrainable

		return d
	}
	d.RecoveryClass = recovery

	return d
}
