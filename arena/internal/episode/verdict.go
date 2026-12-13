package episode

type Validity string

const (
	Valid   Validity = "VALID"
	Invalid Validity = "INVALID"
)

// FindingKind is a scientific finding. Findings never invalidate an episode.
type FindingKind string

const (
	FindingIsolatedFault       FindingKind = "isolated_fault"
	FindingRecoveryNotObserved FindingKind = "recovery_not_observed"
)

// ReasonCode explains why an episode is INVALID.
type ReasonCode string

const (
	ReasonMissingFaultID            ReasonCode = "missing_fault_id"
	ReasonDuplicateFaultID          ReasonCode = "duplicate_fault_id"
	ReasonUnknownExpectedEffect     ReasonCode = "unknown_expected_effect"
	ReasonUnknownActuationStatus    ReasonCode = "unknown_actuation_status"
	ReasonUnknownEffectStatus       ReasonCode = "unknown_effect_status"
	ReasonUnknownRecoveryOutcome    ReasonCode = "unknown_recovery_outcome"
	ReasonActuationNotApplied       ReasonCode = "actuation_not_applied"
	ReasonActuationUnverifiable     ReasonCode = "actuation_unverifiable"
	ReasonContradictoryOutcome      ReasonCode = "contradictory_outcome"
	ReasonEffectNotRecorded         ReasonCode = "effect_not_recorded"
	ReasonRequiredEffectNotObserved ReasonCode = "required_effect_not_observed"
	ReasonEffectUnverifiable        ReasonCode = "effect_unverifiable"
	ReasonRecoveryNotRecorded       ReasonCode = "recovery_not_recorded"
	ReasonRecoveryUnverifiable      ReasonCode = "recovery_unverifiable"
)

type Finding struct {
	FaultID string
	Kind    FindingKind
}

type InvalidReason struct {
	FaultID string
	Code    ReasonCode
}

type Verdict struct {
	Validity Validity
	Findings []Finding
	Reasons  []InvalidReason
}

func (v Verdict) clone() Verdict {
	out := Verdict{
		Validity: v.Validity,
	}

	if v.Findings != nil {
		out.Findings = append([]Finding(nil), v.Findings...)
	}

	if v.Reasons != nil {
		out.Reasons = append([]InvalidReason(nil), v.Reasons...)
	}

	return out
}

// Per-value verdict rules, declared as data. An empty rule means the value
// contributes nothing. Values absent from a map are handled by the
// unknown/not-recorded rules in evaluateFault.
var (
	actuationReasons = map[ActuationStatus]ReasonCode{
		ActuationNotApplied:   ReasonActuationNotApplied,
		ActuationUnverifiable: ReasonActuationUnverifiable,
	}

	// Applies only when actuation is APPLIED.
	outcomeRules = map[EffectStatus]map[ExpectedEffect]outcomeRule{
		EffectObserved: {
			ExpectedRequired:  {},
			ExpectedPermitted: {},
		},
		EffectNotObserved: {
			ExpectedRequired:  {reason: ReasonRequiredEffectNotObserved},
			ExpectedPermitted: {finding: FindingIsolatedFault},
		},
		EffectUnverifiable: {
			ExpectedRequired:  {reason: ReasonEffectUnverifiable},
			ExpectedPermitted: {reason: ReasonEffectUnverifiable},
		},
	}

	// Applies only when actuation is APPLIED.
	recoveryRules = map[RecoveryOutcome]outcomeRule{
		RecoveryRecovered:    {},
		RecoveryNotObserved:  {finding: FindingRecoveryNotObserved},
		RecoveryUnverifiable: {reason: ReasonRecoveryUnverifiable},
	}

	// Combinations that cannot legitimately occur regardless of expectation:
	// an effect cannot be attributed to an intervention that was not applied.
	contradictoryEffects = map[ActuationStatus]map[EffectStatus]bool{
		ActuationNotApplied: {
			EffectObserved: true,
		},
	}
)

type outcomeRule struct {
	reason  ReasonCode
	finding FindingKind
}

// DeriveVerdict is a pure function over outcome values. It never reads
// state, never mutates its input and returns the same verdict for the same
// input. An empty outcome set (a healthy episode) is VALID.
//
// Rules:
//   - actuation NOT_APPLIED or UNVERIFIABLE        -> INVALID
//   - APPLIED + NOT_OBSERVED + REQUIRED            -> INVALID
//   - APPLIED + NOT_OBSERVED + PERMITTED           -> VALID, isolated_fault
//   - APPLIED + effect UNVERIFIABLE                -> INVALID
//   - APPLIED + RECOVERY_NOT_OBSERVED              -> VALID, recovery_not_observed
//   - APPLIED + RECOVERY_UNVERIFIABLE              -> INVALID
//   - APPLIED with effect or recovery not recorded -> INVALID
//   - NOT_APPLIED + OBSERVED                       -> INVALID, contradictory
//   - any unknown enum value or bad fault ID       -> INVALID
func DeriveVerdict(
	outcomes []FaultOutcome,
) Verdict {
	verdict := Verdict{
		Validity: Valid,
	}

	seen := make(map[string]bool, len(outcomes))

	for _, outcome := range outcomes {
		if outcome.FaultID == "" {
			verdict.Reasons = append(
				verdict.Reasons,
				InvalidReason{Code: ReasonMissingFaultID},
			)
		} else if seen[outcome.FaultID] {
			verdict.Reasons = append(
				verdict.Reasons,
				InvalidReason{FaultID: outcome.FaultID, Code: ReasonDuplicateFaultID},
			)
		}

		seen[outcome.FaultID] = true

		evaluateFault(
			outcome,
			&verdict,
		)
	}

	if len(verdict.Reasons) > 0 {
		verdict.Validity = Invalid
	}

	return verdict
}

func evaluateFault(
	o FaultOutcome,
	v *Verdict,
) {
	reason := func(code ReasonCode) {
		v.Reasons = append(v.Reasons, InvalidReason{FaultID: o.FaultID, Code: code})
	}

	finding := func(kind FindingKind) {
		v.Findings = append(v.Findings, Finding{FaultID: o.FaultID, Kind: kind})
	}

	if !o.Expected.Valid() {
		reason(ReasonUnknownExpectedEffect)
	}

	if !o.Actuation.Valid() {
		reason(ReasonUnknownActuationStatus)
	}

	// Recorded-but-unknown values are always rejected. Not-recorded values
	// are only rejected where evidence is required (APPLIED below).
	if o.Effect != "" && !o.Effect.Valid() {
		reason(ReasonUnknownEffectStatus)
	}

	if o.Recovery != "" && !o.Recovery.Valid() {
		reason(ReasonUnknownRecoveryOutcome)
	}

	if code, ok := actuationReasons[o.Actuation]; ok {
		reason(code)
	}

	if contradictoryEffects[o.Actuation][o.Effect] {
		reason(ReasonContradictoryOutcome)
	}

	if o.Actuation != ActuationApplied {
		return
	}

	if o.Effect == "" {
		reason(ReasonEffectNotRecorded)
	} else if rule, ok := outcomeRules[o.Effect][o.Expected]; ok {
		applyRule(rule, reason, finding)
	}

	if o.Recovery == "" {
		reason(ReasonRecoveryNotRecorded)
	} else if rule, ok := recoveryRules[o.Recovery]; ok {
		applyRule(rule, reason, finding)
	}
}

func applyRule(
	rule outcomeRule,
	reason func(ReasonCode),
	finding func(FindingKind),
) {
	if rule.reason != "" {
		reason(rule.reason)
	}

	if rule.finding != "" {
		finding(rule.finding)
	}
}
