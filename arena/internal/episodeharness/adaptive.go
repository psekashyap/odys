package episodeharness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
)

// Adaptive episode phases.
//
// An episode is no longer observed for one fixed wall-clock duration. It is
// BASELINE -> EFFECT -> RECOVERY (a healthy control has no EFFECT or
// RECOVERY), and every phase has a minimum evidence requirement, a
// predeclared stop criterion and a hard timeout. The controller here is
// generic lifecycle mechanics only: WHAT counts as a stable baseline, an
// observable effect or a recovery is decided by the existing scenario and
// actuator contracts (baseline admission against the scenario's telemetry
// policy, the actuator's ObserveEffect / VerifyRecovery, the fault
// controller's authoritative Reconcile). The plan's ObservationWindow is
// kept as the hard maximum of the whole observation, never its target.
//
// The policy is fixed before the run starts and recorded, with its digest,
// in the run's result and dataset manifest, so no threshold can move after
// the outcome is seen.

// PhasePolicyVersion identifies the phase-policy contract.
const PhasePolicyVersion = "arena.phase-policy.v1"

// PhasePolicy is the adaptive-phase contract of one run. Every duration is
// explicit; the zero value is replaced by DefaultPhasePolicy.
type PhasePolicy struct {
	Version string
	// BaselineConsecutive consecutive baseline admissions, BaselinePoll
	// apart, close the baseline. The first is taken once the environment's
	// warm interval (the baseline's minimum evidence) has elapsed; after
	// BaselineTimeout without closing, the baseline fails closed.
	BaselineConsecutive int
	BaselinePoll        time.Duration
	BaselineTimeout     time.Duration
	// HealthyMinObservation is the stable healthy evidence a control
	// episode (no fault) observes after its baseline before it closes.
	HealthyMinObservation time.Duration
	// EffectMinEvidence of natural workload after the fault applied, then
	// EffectConsecutive consecutive OBSERVED effect reports EffectPoll
	// apart, close the effect phase early. Its hard timeout is the fault's
	// planned TTL deadline.
	EffectMinEvidence time.Duration
	EffectConsecutive int
	EffectPoll        time.Duration
	// RecoveryMinEvidence of natural workload after removal, then
	// RecoveryConsecutive consecutive RECOVERED reports RecoveryPoll apart,
	// close the recovery phase early. Its hard timeout is the scenario's
	// Timing.RecoveryObservation after removal.
	RecoveryMinEvidence time.Duration
	RecoveryConsecutive int
	RecoveryPoll        time.Duration
}

// DefaultPhasePolicy is the versioned default contract.
var DefaultPhasePolicy = PhasePolicy{
	Version:               PhasePolicyVersion,
	BaselineConsecutive:   1,
	BaselinePoll:          15 * time.Second,
	BaselineTimeout:       5 * time.Minute,
	HealthyMinObservation: 2 * time.Minute,
	EffectMinEvidence:     time.Minute,
	EffectConsecutive:     2,
	EffectPoll:            15 * time.Second,
	RecoveryMinEvidence:   20 * time.Second,
	RecoveryConsecutive:   3,
	RecoveryPoll:          10 * time.Second,
}

// Validate refuses a policy with a missing bound.
func (p PhasePolicy) Validate() error {
	if p.Version == "" {
		return fmt.Errorf("%w: phase policy version is required", ErrRunner)
	}
	if p.BaselineConsecutive < 1 || p.EffectConsecutive < 1 || p.RecoveryConsecutive < 1 {
		return fmt.Errorf("%w: phase policy consecutive counts must be >= 1", ErrRunner)
	}
	for _, d := range []time.Duration{
		p.BaselinePoll, p.BaselineTimeout, p.HealthyMinObservation,
		p.EffectMinEvidence, p.EffectPoll, p.RecoveryMinEvidence, p.RecoveryPoll,
	} {
		if d <= 0 {
			return fmt.Errorf("%w: phase policy durations must be > 0", ErrRunner)
		}
	}

	return nil
}

// Digest is the canonical identity of the policy.
func (p PhasePolicy) Digest() string {
	canonical, _ := json.Marshal(struct {
		Version               string `json:"version"`
		BaselineConsecutive   int    `json:"baseline_consecutive"`
		BaselinePollNS        int64  `json:"baseline_poll_ns"`
		BaselineTimeoutNS     int64  `json:"baseline_timeout_ns"`
		HealthyMinObservation int64  `json:"healthy_min_observation_ns"`
		EffectMinEvidenceNS   int64  `json:"effect_min_evidence_ns"`
		EffectConsecutive     int    `json:"effect_consecutive"`
		EffectPollNS          int64  `json:"effect_poll_ns"`
		RecoveryMinEvidenceNS int64  `json:"recovery_min_evidence_ns"`
		RecoveryConsecutive   int    `json:"recovery_consecutive"`
		RecoveryPollNS        int64  `json:"recovery_poll_ns"`
	}{
		p.Version, p.BaselineConsecutive, int64(p.BaselinePoll), int64(p.BaselineTimeout),
		int64(p.HealthyMinObservation), int64(p.EffectMinEvidence), p.EffectConsecutive,
		int64(p.EffectPoll), int64(p.RecoveryMinEvidence), p.RecoveryConsecutive, int64(p.RecoveryPoll),
	})
	sum := sha256.Sum256(canonical)

	return hex.EncodeToString(sum[:])
}

// PhaseStopReason is why a phase ended. It is machine-readable and
// label-side only: it never reaches a BrainView.
type PhaseStopReason string

const (
	// StopMinimumEvidenceAndStable: the minimum evidence was collected and
	// the stability criterion held for the required consecutive checks.
	StopMinimumEvidenceAndStable PhaseStopReason = "MINIMUM_EVIDENCE_AND_STABLE"
	// StopEffectEstablished: the actuator's own effect criterion held.
	StopEffectEstablished PhaseStopReason = "EFFECT_ESTABLISHED"
	// StopRecoveryEstablished: the actuator's own recovery criterion held
	// for the required consecutive checks before authoritative
	// verification.
	StopRecoveryEstablished PhaseStopReason = "RECOVERY_ESTABLISHED"
	// StopFaultPhasesComplete: every fault lifecycle reached its terminal
	// state, closing the observation.
	StopFaultPhasesComplete PhaseStopReason = "FAULT_PHASES_COMPLETE"
	// StopTargetCleared: the target reported the fault cleared itself.
	StopTargetCleared PhaseStopReason = "TARGET_CLEARED"
	// StopTargetReplaced: evidence came from another target instance.
	StopTargetReplaced PhaseStopReason = "TARGET_REPLACED"
	// StopPhaseTimeout: the hard timeout was reached first.
	StopPhaseTimeout PhaseStopReason = "PHASE_TIMEOUT"
	// StopEvidenceIncomplete: the phase could not obtain valid evidence
	// before its hard timeout (it fails closed).
	StopEvidenceIncomplete PhaseStopReason = "EVIDENCE_INCOMPLETE"
	// StopCancelled: the run's context ended.
	StopCancelled PhaseStopReason = "CANCELLED"
)

// Phase names.
const (
	PhaseBaseline    = "BASELINE"
	PhaseEffect      = "EFFECT"
	PhaseRecovery    = "RECOVERY"
	PhaseObservation = "OBSERVATION"
)

// PhaseRecord is when and why one phase ended.
type PhaseRecord struct {
	Phase      string          `json:"phase"`
	Start      time.Time       `json:"start"`
	End        time.Time       `json:"end"`
	DurationNS int64           `json:"duration_ns"`
	StopReason PhaseStopReason `json:"stop_reason"`
	// Criterion is the predicate's final outcome (an effect status, a
	// recovery outcome, ADMITTED / NOT_ADMITTED for a baseline).
	Criterion string `json:"criterion,omitempty"`
	// Samples is how many times the criterion was evaluated; Consecutive
	// is the success streak at the stop.
	Samples     int `json:"samples"`
	Consecutive int `json:"consecutive"`
	// RecoveryEntryLagS (RECOVERY only) is the measured lag from the
	// fault's journaled removal instant to the driver's REMOVED reconcile
	// that opened this phase: the live discovery lag (F TestF101).
	RecoveryEntryLagS float64 `json:"recovery_entry_lag_s,omitempty"`
}

func (p *PhaseRecord) close(end time.Time, reason PhaseStopReason) {
	// The manifest serializes timestamps without Go's monotonic component.
	// Measure the same UTC interval that readers can reconstruct, even when
	// the host wall clock was slewed during a live phase.
	p.Start = p.Start.UTC()
	p.End = end.UTC()
	p.DurationNS = int64(p.End.Sub(p.Start))
	p.StopReason = reason
}

// FaultPhases are one fault's adaptive phases. ClearedAt is the ground-truth
// instant the fault stopped being in effect on its target; RecoveryAnchor
// and RecoveryMode are set only when RECOVERY does not start there
// (RecoveryAnchorEffectEnd, DEF-033).
type FaultPhases struct {
	FaultID        string             `json:"fault_id"`
	AppliedAt      time.Time          `json:"applied_at,omitempty"`
	ClearedAt      time.Time          `json:"cleared_at,omitempty"`
	Effect         *PhaseRecord       `json:"effect,omitempty"`
	Recovery       *PhaseRecord       `json:"recovery,omitempty"`
	RecoveryAnchor string             `json:"recovery_anchor,omitempty"`
	RecoveryMode   fault.RecoveryMode `json:"recovery_mode,omitempty"`
	// RecoveryTailNS is the V2 recovery_anchor tail (AFTER_RESTORE_TAIL
	// only): RECOVERY starts at ClearedAt + the tail.
	RecoveryTailNS int64 `json:"recovery_tail_ns,omitempty"`
	// RecoveryConfirmation (C13) is the anchored confirmation record, set
	// only with RecoveryAnchorEffectEnd and only when the controller
	// journaled RECOVERY_NOT_OBSERVED (the reads are taken only then).
	RecoveryConfirmation *RecoveryConfirmation `json:"recovery_confirmation,omitempty"`
	// DrainChecks and CompoundReads (C14-COMPOUND, FactoryCompoundVersion
	// only; omitted otherwise): every drain-term evaluation of this
	// member's recovery (O2) and its sealed per-window reads.
	DrainChecks   []DrainCheckRecord `json:"drain_checks,omitempty"`
	CompoundReads []CompoundRead     `json:"compound_reads,omitempty"`
	// RecoveryDeferral (CausalChainVersion effect member only; omitted
	// otherwise) is CriterionCauseNotRemoved when the deferred recovery read
	// was never taken: the cause was not removed, or its removal not dated,
	// by the bound. The scientific outcome (Recovery.Criterion) stays
	// fail-closed; this field keeps the reason (review E4V9 MINOR-2).
	RecoveryDeferral string `json:"recovery_deferral,omitempty"`
}

// ConfirmationRead is one recorded VerifyRecovery read of the actuator over
// [WindowStart, WindowEnd): its outcome, whether its evidence is natural
// evidence of exactly that window, whether it came from another instance
// than the journal's target, and every observation it carried (for
// F-POD-CRASH mutation_present, exercised_ops, crashed_path_ops). Reason
// names why no verdict was read (empty when one was).
type ConfirmationRead struct {
	WindowStart     time.Time        `json:"window_start"`
	WindowEnd       time.Time        `json:"window_end"`
	Outcome         string           `json:"outcome,omitempty"`
	NaturalEvidence bool             `json:"natural_evidence"`
	TargetReplaced  bool             `json:"target_replaced"`
	Observations    map[string]int64 `json:"observations,omitempty"`
	Reason          string           `json:"reason,omitempty"`
}

// RecoveryConfirmation is the record of confirmAnchoredRecovery (DEF-033),
// the evidence the scientific RECOVERED of an anchored recovery rests on
// (Q01 v3 anchored_recovery, C11-C14):
//
//   - the confirmation read itself over [recovery start, now), taken after
//     the controller's RECOVERY_NOT_OBSERVED verdict journaled at
//     AfterVerdictAt; Confirmed is exactly the boolean scientificRecovery
//     uses (unchanged decision);
//   - TargetClearedAt, the target's own account of when the mutation
//     stopped being in effect (for F-POD-CRASH the replacement pod's Ready
//     transition), from that read's evidence;
//   - Attribution, one more read over [journal removal, recovery start):
//     the part of the controller's window inside the EFFECT phase, which
//     shows what the controller's verdict rests on. It decides nothing.
//
// Operator/evaluator material: never in the BrainView.
type RecoveryConfirmation struct {
	ConfirmationRead
	AfterVerdictAt  time.Time         `json:"after_verdict_at"`
	TargetClearedAt time.Time         `json:"target_cleared_at,omitempty"`
	Confirmed       bool              `json:"confirmed"`
	Attribution     *ConfirmationRead `json:"attribution,omitempty"`
	// TailAffected / InflightBound (AFTER_RESTORE_TAIL only, delta review
	// N-1): the affected count the attribution read saw inside the tail, and
	// the most in-flight calls can explain, ceil(tail request rate x the
	// world's maximum in-flight duration). Confirmed requires TailAffected
	// <= InflightBound; otherwise the label stays RECOVERY_NOT_OBSERVED.
	TailAffected  *int64 `json:"tail_affected,omitempty"`
	InflightBound *int64 `json:"inflight_bound,omitempty"`
	// PreRemoval (AFTER_RESTORE_TAIL only) is the read over the whole
	// fault-active period [applied, removal) whose exercised calls give the
	// pre-removal rate (delta-3 N-5).
	PreRemoval *ConfirmationRead `json:"pre_removal,omitempty"`
	// TailDecision is the recorded tail-label rule (TailVerdictFor).
	TailDecision *TailDecision `json:"tail_decision,omitempty"`
}

// Reasons a confirmation read produced no verdict.
const (
	ConfirmationInvalidWindow = "INVALID_WINDOW"
	ConfirmationVerifyError   = "VERIFY_ERROR"
)

// RecoveryAnchorEffectEnd marks a RECOVERY phase that starts where the
// fault's established EFFECT phase ended rather than at its clearance: a
// self-clearing CONTROLLER_RECONCILE fault (F-POD-CRASH) whose workload
// controller replaced the target seconds after application, while the
// EFFECT phase still had to collect its minimum natural evidence (DEF-033).
// The clearance instant stays the fault's ground-truth ClearedAt; nothing
// about the reconcile itself is delayed, suppressed or re-dated.
const RecoveryAnchorEffectEnd = "EFFECT_END"

// PhaseReport is the run's reproducibility record of its adaptive phases.
// It is operator/evaluator material: never archived into the BrainView.
type PhaseReport struct {
	PolicyVersion string        `json:"policy_version"`
	PolicyDigest  string        `json:"policy_digest"`
	Baseline      *PhaseRecord  `json:"baseline,omitempty"`
	Observation   *PhaseRecord  `json:"observation,omitempty"`
	Faults        []FaultPhases `json:"faults,omitempty"`
	// Compound and CompoundEdges are the C14 DC-1 records
	// (FactoryCompoundVersion only).
	Compound      *CompoundRecord `json:"compound,omitempty"`
	CompoundEdges []EdgeRead      `json:"compound_edges,omitempty"`
}

// criterion is one evaluation of a phase's stop predicate at now. met
// reports the criterion held; stop ends the wait early without it having
// held (for example evidence from a replaced target).
type criterion func(ctx context.Context, now time.Time) (met bool, stop bool, err error)

// awaitCriterion is the generic phase wait. It evaluates the criterion
// first once minimum evidence has elapsed after start, then every poll,
// and returns as soon as the criterion has held for consecutive
// evaluations, a stop is requested, the hard deadline has been evaluated,
// or the context ends. It never sleeps past the deadline, runs no
// goroutine and returns promptly on cancellation.
func awaitCriterion(
	ctx context.Context,
	clock Clock,
	rec *PhaseRecord,
	minEvidence, poll time.Duration,
	consecutive int,
	deadline time.Time,
	check criterion,
	success PhaseStopReason,
) (bool, error) {
	first := rec.Start.Add(minEvidence)
	if first.After(deadline) {
		first = deadline
	}
	if err := clock.SleepUntil(ctx, first); err != nil {
		rec.close(clock.Now(), StopCancelled)

		return false, err
	}
	for {
		now := clock.Now()
		met, stop, err := check(ctx, now)
		rec.Samples++
		if err != nil {
			rec.close(now, StopEvidenceIncomplete)

			return false, err
		}
		if met {
			rec.Consecutive++
		} else {
			rec.Consecutive = 0
		}
		if rec.Consecutive >= consecutive && !now.Before(rec.Start.Add(minEvidence)) {
			rec.close(now, success)

			return true, nil
		}
		if stop {
			return false, nil
		}
		if !now.Before(deadline) {
			rec.close(now, StopPhaseTimeout)

			return false, nil
		}
		next := now.Add(poll)
		if next.After(deadline) {
			next = deadline
		}
		if err := clock.SleepUntil(ctx, next); err != nil {
			rec.close(clock.Now(), StopCancelled)

			return false, err
		}
	}
}

// naturalEvidence reports whether a report's evidence describes exactly the
// natural-workload window the harness asked about. A report whose evidence
// is of another kind or another window (a qualification probe, a Drive of
// the actuator's own traffic, a stale read) cannot close a phase.
func naturalEvidence(ev fault.Evidence, kind fault.EvidenceKind, w fault.ObservationWindow) bool {
	return ev.Kind == kind && ev.Window.Start.Equal(w.Start) && ev.Window.End.Equal(w.End)
}

// ErrBaselineNotAdmitted is what an environment wraps when a baseline check
// ran and the baseline is not (yet) usable. The adaptive baseline retries
// it until its hard timeout; any other error ends the run at once.
var ErrBaselineNotAdmitted = errors.New("baseline admission")

// ErrBaselineTimeout reports a baseline that never closed.
var ErrBaselineTimeout = fmt.Errorf("%w: baseline did not become stable before its hard timeout", ErrRunner)
