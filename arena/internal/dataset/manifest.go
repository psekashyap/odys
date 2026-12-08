package dataset

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ManifestSchema identifies the per-episode dataset manifest encoding.
const ManifestSchema = "arena.dataset.manifest.v1"

// Manifest is the per-episode reproducibility and admission record. It is
// label-side: it names the catalogue scenario and references EvaluatorTruth,
// so it is never part of a feature artifact.
type Manifest struct {
	Schema    string `json:"schema"`
	EpisodeID string `json:"episode_id"`

	// Label side: the scenario this episode was built from.
	CatalogueID      string `json:"catalogue_id"`
	CatalogueVersion int    `json:"catalogue_version"`
	// CatalogueVariant is the parameterized family's variant (label side).
	CatalogueVariant string `json:"catalogue_variant,omitempty"`
	ScenarioShape    string `json:"scenario_shape"`
	ScenarioVersion  int    `json:"scenario_version"`
	ScenarioDigest   string `json:"scenario_digest"`
	EpisodeSeed      int64  `json:"episode_seed"`

	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`

	Provenance Provenance `json:"provenance"`

	// Feature side reference: the archived BrainView entry's digest.
	BrainViewSHA256 string `json:"brainview_sha256,omitempty"`
	// BrainView5sSHA256 (DUAL-CADENCE CANDIDATE) is the archived BRAIN_5S
	// view's digest (brain/brainview-5s.json), absent on an episode without a
	// Brain plane. It is ODYS-facing only: no Factory admission reads it.
	BrainView5sSHA256 string `json:"brainview_5s_sha256,omitempty"`
	// BrainView5sStatus (DUAL-CADENCE CANDIDATE) is the Brain plane's
	// outcome: ARCHIVED (named above) or why there is no named 5 s view
	// (brainview.Plane5sStatus). Absent when the Brain plane is disabled.
	// Brain-plane provenance only: no Factory admission reads it.
	BrainView5sStatus string `json:"brainview_5s_status,omitempty"`
	// Label side references.
	TruthSeal     string `json:"truth_seal,omitempty"`
	ArchiveSHA256 string `json:"archive_sha256,omitempty"`

	ArchiveComplete bool   `json:"archive_complete"`
	EpisodeState    string `json:"episode_state"`
	CleanupState    string `json:"cleanup_state"`

	// Phases is the adaptive-phase reproducibility record: under which
	// policy, when and why every phase ended. Label-side only; it holds
	// timestamps and machine reasons, never telemetry.
	Phases *Phases `json:"phases,omitempty"`
	// Remediation is the in-episode remediation record an older executor
	// wrote (mode, catalogue, per-fault decision and outcome). The executor
	// no longer remediates (governed remediation runs in the ODYS connector
	// executor), so it is never written; it is kept, opaque and label-side,
	// only so that manifests sealed by those executors still decode.
	Remediation json.RawMessage `json:"remediation,omitempty"`
	// PreInjectionGate is the run-level pre-injection screen gate the run
	// was admitted under and its evaluation (manifest_gate.go). Label-side
	// only; absent for every run without a gate.
	PreInjectionGate *PreInjectionGate `json:"pre_injection_gate,omitempty"`
	// Control is a healthy control's no-fault action record
	// (internal/healthycontrol Report: kind, planned offset, each action's
	// instants and evidence, COMPLETED or FAILED). Label-side only; absent
	// for every other scenario.
	Control json.RawMessage `json:"control,omitempty"`

	Decision Decision `json:"decision"`
	// Diagnostics are free-form operator notes explaining the reasons. They
	// are forensic only; the machine contract is Decision.Reasons.
	Diagnostics []string `json:"diagnostics"`
}

// Phases records the adaptive phases of one episode.
type Phases struct {
	PolicyVersion string `json:"policy_version"`
	PolicyDigest  string `json:"policy_digest"`
	// Policy is the full parameter set the digest identifies.
	Policy PhasePolicy `json:"policy"`
	// EpisodeStart is the baseline start; EpisodeEnd the observation end.
	EpisodeStart      time.Time     `json:"episode_start"`
	EpisodeEnd        time.Time     `json:"episode_end"`
	EpisodeDurationNS int64         `json:"episode_duration_ns"`
	Baseline          *PhaseRecord  `json:"baseline,omitempty"`
	Observation       *PhaseRecord  `json:"observation,omitempty"`
	Faults            []FaultPhases `json:"faults,omitempty"`
	// OnsetShiftNS is the onset shift the run drew (V2 experiment options,
	// scenario_version 8 only; the compound record carries its own): the
	// jitter actually used. Absent for every other scenario.
	OnsetShiftNS *int64 `json:"onset_shift_ns,omitempty"`
	// Compound and CompoundEdges are the C14-COMPOUND DC-1 records
	// (scenario_version 6 only).
	Compound      *CompoundRecord `json:"compound,omitempty"`
	CompoundEdges []EdgeRead      `json:"compound_edges,omitempty"`
}

// PhasePolicy is the adaptive-phase parameter set, in nanoseconds.
type PhasePolicy struct {
	BaselineConsecutive     int   `json:"baseline_consecutive"`
	BaselinePollNS          int64 `json:"baseline_poll_ns"`
	BaselineTimeoutNS       int64 `json:"baseline_timeout_ns"`
	HealthyMinObservationNS int64 `json:"healthy_min_observation_ns"`
	EffectMinEvidenceNS     int64 `json:"effect_min_evidence_ns"`
	EffectConsecutive       int   `json:"effect_consecutive"`
	EffectPollNS            int64 `json:"effect_poll_ns"`
	RecoveryMinEvidenceNS   int64 `json:"recovery_min_evidence_ns"`
	RecoveryConsecutive     int   `json:"recovery_consecutive"`
	RecoveryPollNS          int64 `json:"recovery_poll_ns"`
}

// PhaseRecord is when and why one phase ended.
type PhaseRecord struct {
	Phase       string    `json:"phase"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	DurationNS  int64     `json:"duration_ns"`
	StopReason  string    `json:"stop_reason"`
	Criterion   string    `json:"criterion,omitempty"`
	Samples     int       `json:"samples"`
	Consecutive int       `json:"consecutive"`
	// RecoveryEntryLagS is the measured removal -> REMOVED-reconcile lag of
	// a RECOVERY phase (scenario_version 8 manifests only; absent otherwise).
	RecoveryEntryLagS *float64 `json:"recovery_entry_lag_s,omitempty"`
}

// FaultPhases are one fault's applied/cleared instants and phases.
//
// ClearedAt is always the ground-truth instant the fault stopped being in
// effect on its target (for F-POD-CRASH: the controller's replacement pod
// became Ready). By default the RECOVERY phase starts exactly there. A
// self-clearing CONTROLLER_RECONCILE fault (DEF-033) can be cleared by the
// workload controller seconds after application, long before its EFFECT
// phase has collected the minimum natural evidence that establishes the
// effect. Its RECOVERY phase then starts where the established EFFECT phase
// ended (RecoveryAnchor EFFECT_END), so the two phases never overlap, and
// ClearedAt keeps the controller clearance as its own ground-truth event.
// RecoveryAnchor and RecoveryMode are set only in that case; every other
// fault's record is unchanged (both fields are omitted).
type FaultPhases struct {
	FaultID   string       `json:"fault_id"`
	AppliedAt time.Time    `json:"applied_at,omitempty"`
	ClearedAt time.Time    `json:"cleared_at,omitempty"`
	Effect    *PhaseRecord `json:"effect,omitempty"`
	Recovery  *PhaseRecord `json:"recovery,omitempty"`
	// RecoveryAnchor is where the RECOVERY phase starts when that is not
	// ClearedAt: RecoveryAnchorEffectEnd. Empty means ClearedAt.
	RecoveryAnchor string `json:"recovery_anchor,omitempty"`
	// RecoveryMode is the fault's declared recovery mode, recorded with a
	// non-default anchor so the anchor's precondition is checkable.
	RecoveryMode string `json:"recovery_mode,omitempty"`
	// RecoveryTailNS is the sealed V2 recovery_anchor tail, set exactly with
	// RecoveryAnchorAfterRestoreTail: RECOVERY starts at ClearedAt + tail.
	RecoveryTailNS int64 `json:"recovery_tail_ns,omitempty"`
	// RecoveryConfirmation (C13) is the harness's anchored confirmation
	// record; only with RecoveryAnchorEffectEnd (validateConfirmation).
	RecoveryConfirmation *RecoveryConfirmation `json:"recovery_confirmation,omitempty"`
	// DrainChecks / CompoundReads (C14-COMPOUND, scenario_version 6 only).
	DrainChecks   []DrainCheck   `json:"drain_checks,omitempty"`
	CompoundReads []CompoundRead `json:"compound_reads,omitempty"`
	// RecoveryDeferral (scenario_version 11 effect member only,
	// validateCausalChain) is RecoveryDeferralCauseNotRemoved when the
	// deferred recovery read was never taken; omitted otherwise.
	RecoveryDeferral string `json:"recovery_deferral,omitempty"`
}

// ConfirmationRead mirrors episodeharness.ConfirmationRead.
type ConfirmationRead struct {
	WindowStart     time.Time        `json:"window_start"`
	WindowEnd       time.Time        `json:"window_end"`
	Outcome         string           `json:"outcome,omitempty"`
	NaturalEvidence bool             `json:"natural_evidence"`
	TargetReplaced  bool             `json:"target_replaced"`
	Observations    map[string]int64 `json:"observations,omitempty"`
	Reason          string           `json:"reason,omitempty"`
}

// RecoveryConfirmation mirrors episodeharness.RecoveryConfirmation.
type RecoveryConfirmation struct {
	ConfirmationRead
	AfterVerdictAt  time.Time         `json:"after_verdict_at"`
	TargetClearedAt time.Time         `json:"target_cleared_at,omitempty"`
	Confirmed       bool              `json:"confirmed"`
	Attribution     *ConfirmationRead `json:"attribution,omitempty"`
	// TailAffected / InflightBound: AFTER_RESTORE_TAIL only (both set
	// exactly there); a confirmed record has TailAffected <= InflightBound.
	TailAffected  *int64 `json:"tail_affected,omitempty"`
	InflightBound *int64 `json:"inflight_bound,omitempty"`
	// PreRemoval is the [AppliedAt, ClearedAt) read the rate comes from
	// (AFTER_RESTORE_TAIL only; the whole fault-active period).
	PreRemoval *ConfirmationRead `json:"pre_removal,omitempty"`
	// TailDecision mirrors episodeharness.TailDecision (AFTER_RESTORE_TAIL
	// only): a confirmed record has verdict IN_FLIGHT_ONLY.
	TailDecision *TailDecision `json:"tail_decision,omitempty"`
}

// TailDecision mirrors episodeharness.TailDecision.
type TailDecision struct {
	PreCount      int64   `json:"pre_count"`
	PreFailures   int64   `json:"pre_failures"`
	PreWindowNS   int64   `json:"pre_window_ns"`
	FailureLowerP float64 `json:"failure_lower_p"`
	TailExercised int64   `json:"tail_exercised"`
	BrokenCDF     float64 `json:"broken_cdf"`
	RateLowerPerS float64 `json:"rate_lower_per_s"`
	InflightBound int64   `json:"inflight_bound"`
	Alpha         float64 `json:"alpha"`
	MinPreCount   int64   `json:"min_pre_count"`
	Verdict       string  `json:"verdict"`
}

// Recovery anchors (DEF-033).
const (
	// RecoveryAnchorEffectEnd: the fault was cleared by its workload
	// controller during an EFFECT phase that went on to establish the
	// effect; RECOVERY starts at that phase's end.
	RecoveryAnchorEffectEnd = "EFFECT_END"
	// RecoveryAnchorAfterRestoreTail (V2 experiment options recovery_anchor
	// after_restore_tail): RECOVERY starts RecoveryTailNS after ClearedAt,
	// so calls in flight across the removal never enter the recovery read.
	RecoveryAnchorAfterRestoreTail = "AFTER_RESTORE_TAIL"
	// RecoveryAnchorAfterCauseRemoval (scenario_version CausalChainScenarioVersion
	// only, the E4 effect member): RECOVERY starts PostCauseOffsetNS after the
	// cause member's ClearedAt, so it reads post-cause traffic only
	// (validateCausalChain binds it to the cause).
	RecoveryAnchorAfterCauseRemoval = "AFTER_CAUSE_REMOVAL"
	// RecoveryModeControllerReconcile is the only recovery mode whose
	// fault may be cleared by a controller during its own effect phase.
	RecoveryModeControllerReconcile = "CONTROLLER_RECONCILE"
)

// validateConfirmation (C13) binds a recorded anchored confirmation to its
// fault's phases: only with the EFFECT_END or AFTER_RESTORE_TAIL anchor and an established
// RECOVERY phase; the confirmation read starts exactly at that phase's start
// and was taken after its verdict instant; it is internally consistent and
// agrees with the recorded scientific recovery (RECOVERED exactly when
// confirmed); and a confirmed record carries its attribution read, of
// exactly [ClearedAt, recovery start) (the controller's window inside the
// EFFECT phase; ClearedAt is the journal removal).
func (f FaultPhases) validateConfirmation(c *RecoveryConfirmation) error {
	if (f.RecoveryAnchor != RecoveryAnchorEffectEnd && f.RecoveryAnchor != RecoveryAnchorAfterRestoreTail && f.RecoveryAnchor != RecoveryAnchorAfterCauseRemoval) ||
		f.Recovery == nil || f.Recovery.StopReason != "RECOVERY_ESTABLISHED" {
		if f.RecoveryAnchor == RecoveryAnchorAfterRestoreTail {
			return fmt.Errorf("%s recovery confirmation recorded without an established AFTER_RESTORE_TAIL-anchored recovery", f.FaultID)
		}

		return fmt.Errorf("%s recovery confirmation recorded without an established EFFECT_END-anchored recovery", f.FaultID)
	}
	if !c.WindowStart.Equal(f.Recovery.Start) || c.WindowEnd.Before(c.WindowStart) || c.AfterVerdictAt.IsZero() || c.WindowEnd.Before(c.AfterVerdictAt) {
		return fmt.Errorf("%s recovery confirmation window [%s, %s) after %s is not bound to its recovery phase", f.FaultID, c.WindowStart, c.WindowEnd, c.AfterVerdictAt)
	}
	if c.Confirmed && (c.Outcome != "RECOVERED" || !c.NaturalEvidence || c.TargetReplaced || c.Reason != "") {
		return fmt.Errorf("%s recovery confirmation is inconsistent", f.FaultID)
	}
	if (f.Recovery.Criterion == "RECOVERED") != c.Confirmed {
		return fmt.Errorf("%s scientific recovery %s disagrees with its confirmation (confirmed %t)", f.FaultID, f.Recovery.Criterion, c.Confirmed)
	}
	tail := f.RecoveryAnchor == RecoveryAnchorAfterRestoreTail
	if tail != (c.TailAffected != nil) || tail != (c.InflightBound != nil) || tail != (c.PreRemoval != nil) || tail != (c.TailDecision != nil) {
		return fmt.Errorf("%s recovery confirmation tail bound is recorded exactly with the %s anchor", f.FaultID, RecoveryAnchorAfterRestoreTail)
	}
	if tail && c.Confirmed && (*c.TailAffected < 0 || *c.TailAffected > *c.InflightBound) {
		return fmt.Errorf("%s confirmed recovery with %d affected calls in the tail, above the in-flight bound %d", f.FaultID, *c.TailAffected, *c.InflightBound)
	}
	if tail {
		if p := c.PreRemoval; !p.WindowEnd.Equal(f.ClearedAt) || !p.WindowStart.Equal(f.AppliedAt) {
			return fmt.Errorf("%s pre-removal read [%s, %s) is not the fault-active period [applied, clearance)", f.FaultID, p.WindowStart, p.WindowEnd)
		}
		d := c.TailDecision
		if d.InflightBound != *c.InflightBound {
			return fmt.Errorf("%s tail decision in-flight bound %d != recorded %d", f.FaultID, d.InflightBound, *c.InflightBound)
		}
		if c.Confirmed && (d.Verdict != "IN_FLIGHT_ONLY" || d.PreCount < d.MinPreCount || d.BrokenCDF > d.Alpha || d.TailExercised < *c.TailAffected) {
			return fmt.Errorf("%s confirmed recovery without an IN_FLIGHT_ONLY tail decision (%s, pre %d, broken cdf %g)", f.FaultID, d.Verdict, d.PreCount, d.BrokenCDF)
		}
	}
	if a := c.Attribution; a != nil {
		if !a.WindowEnd.Equal(f.Recovery.Start) || !a.WindowStart.Equal(f.ClearedAt) {
			return fmt.Errorf("%s recovery attribution window [%s, %s) is not [clearance %s, recovery start %s)", f.FaultID, a.WindowStart, a.WindowEnd, f.ClearedAt, f.Recovery.Start)
		}
	} else if c.Confirmed {
		return fmt.Errorf("%s confirmed recovery without its attribution read", f.FaultID)
	}

	return nil
}

// validateRecoveryStart is the effect/recovery boundary rule of one fault.
// With the default anchor RECOVERY starts at ClearedAt and EFFECT must have
// ended by then. With the EFFECT_END anchor (a self-clearing
// CONTROLLER_RECONCILE fault) the effect must be scientifically established
// on at least the policy's minimum evidence, the controller clearance must
// fall inside that effect phase, and RECOVERY must start exactly at its end.
func (f FaultPhases) validateRecoveryStart(policy PhasePolicy) error {
	if c := f.RecoveryConfirmation; c != nil {
		if err := f.validateConfirmation(c); err != nil {
			return err
		}
	}
	if (f.RecoveryAnchor == RecoveryAnchorAfterRestoreTail) != (f.RecoveryTailNS != 0) {
		return fmt.Errorf("%s recovery tail is recorded exactly with the %s anchor", f.FaultID, RecoveryAnchorAfterRestoreTail)
	}
	switch f.RecoveryAnchor {
	case RecoveryAnchorAfterRestoreTail:
		switch {
		case f.RecoveryTailNS < 0:
			return fmt.Errorf("%s negative recovery tail", f.FaultID)
		case f.Recovery != nil && (f.ClearedAt.IsZero() || !f.Recovery.Start.Equal(f.ClearedAt.Add(time.Duration(f.RecoveryTailNS)))):
			return fmt.Errorf("%s recovery does not start at clearance + its tail", f.FaultID)
		case f.Effect != nil && f.Recovery != nil && f.Effect.End.After(f.Recovery.Start):
			return fmt.Errorf("%s effect overlaps recovery", f.FaultID)
		}

		return nil
	case RecoveryAnchorAfterCauseRemoval:
		// The cause binding is checked with the whole manifest
		// (validateCausalChain); here the fault-local boundary.
		switch {
		case f.RecoveryMode != RecoveryModeControllerReconcile:
			return fmt.Errorf("%s recovery anchored after the cause removal is only for a self-clearing %s fault, not %q", f.FaultID, RecoveryModeControllerReconcile, f.RecoveryMode)
		case f.Recovery == nil:
			return fmt.Errorf("%s recovery anchored after the cause removal without a recovery phase", f.FaultID)
		case f.ClearedAt.IsZero() || !f.Recovery.Start.After(f.ClearedAt):
			return fmt.Errorf("%s recovery does not start after its clearance", f.FaultID)
		case f.Effect != nil && f.Recovery != nil && f.Effect.End.After(f.Recovery.Start):
			return fmt.Errorf("%s effect overlaps recovery", f.FaultID)
		}

		return nil
	case "":
		if f.RecoveryMode != "" {
			return fmt.Errorf("%s recovery mode recorded without a recovery anchor", f.FaultID)
		}
		if f.Recovery != nil && (f.ClearedAt.IsZero() || !f.Recovery.Start.Equal(f.ClearedAt)) {
			return fmt.Errorf("%s recovery does not start at clearance", f.FaultID)
		}
		if f.Effect != nil && f.Recovery != nil && f.Effect.End.After(f.Recovery.Start) {
			return fmt.Errorf("%s effect overlaps recovery", f.FaultID)
		}

		return nil
	case RecoveryAnchorEffectEnd:
	default:
		return fmt.Errorf("%s recovery anchor %q is unknown", f.FaultID, f.RecoveryAnchor)
	}
	if f.RecoveryMode != RecoveryModeControllerReconcile {
		return fmt.Errorf("%s recovery anchored at the effect end is only for a self-clearing %s fault, not %q",
			f.FaultID, RecoveryModeControllerReconcile, f.RecoveryMode)
	}
	if f.Effect == nil || f.Effect.StopReason != "EFFECT_ESTABLISHED" {
		return fmt.Errorf("%s recovery anchored at the effect end without an established effect", f.FaultID)
	}
	if f.Effect.DurationNS < policy.EffectMinEvidenceNS {
		return fmt.Errorf("%s effect established on less than the minimum evidence", f.FaultID)
	}
	if f.ClearedAt.IsZero() || !f.ClearedAt.After(f.AppliedAt) || f.ClearedAt.After(f.Effect.End) {
		return fmt.Errorf("%s was not cleared by its controller during its effect phase", f.FaultID)
	}
	if f.Recovery != nil && !f.Recovery.Start.Equal(f.Effect.End) {
		return fmt.Errorf("%s recovery does not start at the end of its effect phase", f.FaultID)
	}

	return nil
}

// digest uses the runner's canonical phase-policy field order. Keep the
// policy identity verifiable when a manifest is read without an archive.
func (p PhasePolicy) digest(version string) string {
	canonical, _ := json.Marshal(struct {
		Version string `json:"version"`
		PhasePolicy
	}{version, p})
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func (r *PhaseRecord) validate(name, phase string, first, last time.Time, requiredConsecutive int) error {
	if r == nil {
		return nil
	}
	if r.Phase != phase || r.Start.IsZero() || r.End.Before(r.Start) ||
		r.DurationNS != int64(r.End.Sub(r.Start)) || r.Start.Before(first) || r.End.After(last) ||
		r.Samples < 0 || r.Consecutive < 0 || r.Consecutive > r.Samples {
		return fmt.Errorf("%s phase record is inconsistent", name)
	}
	valid := false
	switch phase {
	case "BASELINE":
		valid = r.StopReason == "MINIMUM_EVIDENCE_AND_STABLE" || r.StopReason == "PHASE_TIMEOUT" || r.StopReason == "EVIDENCE_INCOMPLETE" || r.StopReason == "CANCELLED"
	case "OBSERVATION":
		valid = r.StopReason == "MINIMUM_EVIDENCE_AND_STABLE" || r.StopReason == "FAULT_PHASES_COMPLETE" || r.StopReason == "PHASE_TIMEOUT" || r.StopReason == "EVIDENCE_INCOMPLETE" || r.StopReason == "CANCELLED"
	case "EFFECT":
		valid = r.StopReason == "EFFECT_ESTABLISHED" || r.StopReason == "TARGET_CLEARED" || r.StopReason == "TARGET_REPLACED" || r.StopReason == "PHASE_TIMEOUT" || r.StopReason == "EVIDENCE_INCOMPLETE" || r.StopReason == "CANCELLED"
	case "RECOVERY":
		valid = r.StopReason == "RECOVERY_ESTABLISHED" || r.StopReason == "PHASE_TIMEOUT" || r.StopReason == "EVIDENCE_INCOMPLETE" || r.StopReason == "CANCELLED"
	}
	if !valid {
		return fmt.Errorf("%s phase stop reason is invalid", name)
	}
	if r.StopReason == "MINIMUM_EVIDENCE_AND_STABLE" && phase == "BASELINE" &&
		(r.Criterion != "ADMITTED" || r.Consecutive < requiredConsecutive) {
		return fmt.Errorf("%s stable baseline criterion is inconsistent", name)
	}
	if phase == "OBSERVATION" && (r.StopReason == "MINIMUM_EVIDENCE_AND_STABLE" || r.StopReason == "FAULT_PHASES_COMPLETE" || r.StopReason == "PHASE_TIMEOUT") && r.Criterion != r.StopReason {
		return fmt.Errorf("%s observation criterion is inconsistent", name)
	}
	if phase == "EFFECT" && r.StopReason == "EFFECT_ESTABLISHED" &&
		(r.Criterion != "OBSERVED" || r.Consecutive < requiredConsecutive) {
		return fmt.Errorf("%s established effect is inconsistent", name)
	}
	if phase == "RECOVERY" && ((r.StopReason == "RECOVERY_ESTABLISHED" &&
		(r.Criterion != "RECOVERED" || r.Consecutive < requiredConsecutive)) ||
		(r.StopReason != "RECOVERY_ESTABLISHED" && r.Criterion == "RECOVERED")) {
		return fmt.Errorf("%s scientific recovery is inconsistent", name)
	}

	return nil
}

func (p *Phases) validate() error {
	if p.PolicyVersion == "" || p.PolicyDigest == "" {
		return errors.New("phases without a policy identity")
	}
	if p.Policy.digest(p.PolicyVersion) != p.PolicyDigest {
		return errors.New("phase-policy digest is inconsistent")
	}
	if p.EpisodeStart.IsZero() || p.EpisodeEnd.Before(p.EpisodeStart) || p.EpisodeDurationNS != int64(p.EpisodeEnd.Sub(p.EpisodeStart)) {
		return errors.New("phases episode interval is inconsistent")
	}
	if err := p.Baseline.validate("baseline", "BASELINE", p.EpisodeStart, p.EpisodeEnd, p.Policy.BaselineConsecutive); err != nil {
		return err
	}
	if p.Baseline != nil && !p.Baseline.Start.Equal(p.EpisodeStart) {
		return errors.New("baseline does not start the scientific episode")
	}
	if err := p.Observation.validate("observation", "OBSERVATION", p.EpisodeStart, p.EpisodeEnd, 0); err != nil {
		return err
	}
	if p.Observation != nil && p.Baseline != nil && p.Observation.Start.Before(p.Baseline.End) {
		return errors.New("observation overlaps baseline")
	}
	for _, f := range p.Faults {
		if f.FaultID == "" {
			return errors.New("fault phase without fault id")
		}
		effectStart := p.EpisodeStart
		if p.Observation != nil {
			effectStart = p.Observation.Start
		}
		if err := f.Effect.validate(f.FaultID+" effect", "EFFECT", effectStart, p.EpisodeEnd, p.Policy.EffectConsecutive); err != nil {
			return err
		}
		// Recovery may legitimately continue beyond the fixed observation
		// window (the recovery-beyond-window edge). Its own timestamps and
		// lifecycle ordering still have to agree.
		recoveryEnd := p.EpisodeEnd
		if f.Recovery != nil && f.Recovery.End.After(recoveryEnd) {
			recoveryEnd = f.Recovery.End
		}
		if err := f.Recovery.validate(f.FaultID+" recovery", "RECOVERY", effectStart, recoveryEnd, p.Policy.RecoveryConsecutive); err != nil {
			return err
		}
		if f.Effect != nil && (f.AppliedAt.IsZero() || !f.Effect.Start.Equal(f.AppliedAt)) {
			return fmt.Errorf("%s effect does not start at application", f.FaultID)
		}
		if err := f.validateRecoveryStart(p.Policy); err != nil {
			return err
		}
	}

	return nil
}

// Provenance is the build/runtime identity an episode was produced by.
type Provenance struct {
	SourceRevision     string `json:"source_revision"`
	SourceModified     bool   `json:"source_modified"`
	GateSHA256         string `json:"gate_sha256"`
	GoVersion          string `json:"go_version"`
	RuntimeImage       string `json:"runtime_image"`
	RuntimeImageDigest string `json:"runtime_image_digest"`
	WorldSeed          int64  `json:"world_seed"`
	WorldProfile       string `json:"world_profile"`
	GeneratorSHA       string `json:"generator_sha"`
	ClusterUID         string `json:"cluster_uid"`
	ConfigSHA256       string `json:"config_sha256"`
}

var (
	ErrInvalidManifest = errors.New("dataset: invalid manifest")
	// ErrUnverifiedBundle reports a TRAINABLE manifest whose referenced
	// evidence bundle does not resolve or does not match it (F1-06).
	ErrUnverifiedBundle = errors.New("dataset: referenced evidence bundle is not verified")
	episodeIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// Validate checks the manifest's internal consistency. In particular a
// TRAINABLE manifest must carry no reason and every reference a training
// pipeline needs, and a NOT_TRAINABLE one must say why.
func (m Manifest) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidManifest, fmt.Sprintf(format, args...))
	}
	if m.Schema != ManifestSchema {
		return bad("schema %q", m.Schema)
	}
	if !episodeIDPattern.MatchString(m.EpisodeID) {
		return bad("episode id")
	}
	switch m.Decision.Disposition {
	case Trainable:
		if len(m.Decision.Reasons) != 0 {
			return bad("TRAINABLE with rejection reasons")
		}
		if !m.ArchiveComplete || m.BrainViewSHA256 == "" || m.TruthSeal == "" || m.ArchiveSHA256 == "" {
			return bad("TRAINABLE without a complete archive, BrainView and truth reference")
		}
		if m.Decision.RecoveryClass == "" {
			return bad("TRAINABLE without a recovery class")
		}
		if m.Phases == nil || m.Phases.Baseline == nil || m.Phases.Observation == nil {
			return bad("TRAINABLE without its adaptive-phase record")
		}
	case NotTrainable:
		if len(m.Decision.Reasons) == 0 {
			return bad("NOT_TRAINABLE without a reason")
		}
	default:
		return bad("disposition %q", m.Decision.Disposition)
	}
	if m.Phases != nil {
		if err := m.Phases.validate(); err != nil {
			return bad("%v", err)
		}
	}
	if err := m.validateCompound(); err != nil {
		return bad("%v", err)
	}
	if err := m.validateCausalChain(); err != nil {
		return bad("%v", err)
	}
	if err := m.validatePreInjectionGate(); err != nil {
		return bad("%v", err)
	}

	return nil
}

func encode(m Manifest) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// Write persists the manifest as <dir>/<episode-id>.json, write-once: an
// existing different manifest for the same episode is refused, so an
// admission decision can never be silently rewritten.
func Write(dir string, m Manifest) (string, error) {
	if m.Diagnostics == nil {
		m.Diagnostics = []string{}
	}
	if m.Decision.Reasons == nil {
		m.Decision.Reasons = []Reason{}
	}
	if err := m.Validate(); err != nil {
		return "", err
	}
	data, err := encode(m)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, m.EpisodeID+".json")
	if existing, err := os.ReadFile(path); err == nil {
		if bytes.Equal(existing, data) {
			return path, nil
		}

		return path, fmt.Errorf("%w: a different manifest already exists for %s", ErrInvalidManifest, m.EpisodeID)
	}
	tmp, err := os.CreateTemp(dir, "."+m.EpisodeID+".*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()

		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()

		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	// Link, not rename: link fails if the target appeared meanwhile, which
	// keeps the manifest write-once.
	if err := os.Link(tmp.Name(), path); err != nil {
		return "", err
	}

	return path, nil
}

// Read strictly decodes and validates one manifest file.
func Read(path string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	if want := m.EpisodeID + ".json"; filepath.Base(path) != want {
		return Manifest{}, fmt.Errorf("%w: file %s holds episode %s", ErrInvalidManifest, filepath.Base(path), m.EpisodeID)
	}

	return m, m.Validate()
}

// CorpusEntry is one manifest as the corpus selector saw it.
type CorpusEntry struct {
	File     string
	Manifest Manifest
	Err      error
}

// BundleVerifier resolves the evidence bundle a TRAINABLE manifest names
// (archive, BrainView, truth, phase policy) and verifies every identity the
// manifest promises against it, through the existing archive readers. It
// returns nil only when all of them resolve and match.
type BundleVerifier func(Manifest) error

// Corpus reads every manifest in dir. Trainable holds exactly the episodes
// whose manifest validated, says TRAINABLE, and whose referenced evidence
// bundle verify accepted (F1-06): a manifest naming a missing, stale,
// forged or another episode's archive, BrainView, truth or phase policy is
// excluded, however well-formed it is. Everything else (a rejected episode,
// an unreadable, foreign or inconsistent manifest) is in Excluded too. A nil
// verify admits nothing. There is no other way to obtain the training set.
func Corpus(dir string, verify BundleVerifier) (trainable, excluded []CorpusEntry, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			excluded = append(excluded, CorpusEntry{File: name, Err: fmt.Errorf("%w: unexpected entry", ErrInvalidManifest)})

			continue
		}
		m, rerr := Read(filepath.Join(dir, name))
		if rerr == nil && m.Decision.Disposition == Trainable {
			switch {
			case verify == nil:
				rerr = fmt.Errorf("%w: no verifier", ErrUnverifiedBundle)
			default:
				if verr := verify(m); verr != nil {
					rerr = fmt.Errorf("%w: %v", ErrUnverifiedBundle, verr)
				}
			}
		}
		ce := CorpusEntry{File: name, Manifest: m, Err: rerr}
		if rerr == nil && m.Decision.Disposition == Trainable {
			trainable = append(trainable, ce)
		} else {
			excluded = append(excluded, ce)
		}
	}
	sort.Slice(trainable, func(i, j int) bool { return trainable[i].File < trainable[j].File })
	sort.Slice(excluded, func(i, j int) bool { return excluded[i].File < excluded[j].File })

	return trainable, excluded, nil
}
