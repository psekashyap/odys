package episode

// Outcome enumerations. The zero value ("") of every enumeration means
// "not recorded". It is never a legal recorded value, and verdict
// derivation treats it as absent evidence rather than as a default.

type ActuationStatus string

const (
	ActuationApplied      ActuationStatus = "APPLIED"
	ActuationNotApplied   ActuationStatus = "NOT_APPLIED"
	ActuationUnverifiable ActuationStatus = "UNVERIFIABLE"
)

type EffectStatus string

const (
	EffectObserved     EffectStatus = "OBSERVED"
	EffectNotObserved  EffectStatus = "NOT_OBSERVED"
	EffectUnverifiable EffectStatus = "UNVERIFIABLE"
)

type ExpectedEffect string

const (
	ExpectedRequired  ExpectedEffect = "REQUIRED"
	ExpectedPermitted ExpectedEffect = "PERMITTED"
)

type RecoveryOutcome string

const (
	RecoveryRecovered    RecoveryOutcome = "RECOVERED"
	RecoveryNotObserved  RecoveryOutcome = "RECOVERY_NOT_OBSERVED"
	RecoveryUnverifiable RecoveryOutcome = "RECOVERY_UNVERIFIABLE"
)

type CleanupOutcome string

const (
	CleanupClean  CleanupOutcome = "CLEAN"
	CleanupFailed CleanupOutcome = "FAILED_CLEANUP"
)

var (
	knownActuationStatuses = map[ActuationStatus]bool{
		ActuationApplied:      true,
		ActuationNotApplied:   true,
		ActuationUnverifiable: true,
	}

	knownEffectStatuses = map[EffectStatus]bool{
		EffectObserved:     true,
		EffectNotObserved:  true,
		EffectUnverifiable: true,
	}

	knownExpectedEffects = map[ExpectedEffect]bool{
		ExpectedRequired:  true,
		ExpectedPermitted: true,
	}

	knownRecoveryOutcomes = map[RecoveryOutcome]bool{
		RecoveryRecovered:    true,
		RecoveryNotObserved:  true,
		RecoveryUnverifiable: true,
	}

	knownCleanupOutcomes = map[CleanupOutcome]bool{
		CleanupClean:  true,
		CleanupFailed: true,
	}
)

func (s ActuationStatus) Valid() bool { return knownActuationStatuses[s] }

func (s EffectStatus) Valid() bool { return knownEffectStatuses[s] }

func (e ExpectedEffect) Valid() bool { return knownExpectedEffects[e] }

func (o RecoveryOutcome) Valid() bool { return knownRecoveryOutcomes[o] }

func (o CleanupOutcome) Valid() bool { return knownCleanupOutcomes[o] }

// FaultOutcome is the complete set of outcome values the verdict is derived
// from for one fault. Cleanup is deliberately absent: cleanup happens after
// the episode is sealed and can never influence episode validity.
type FaultOutcome struct {
	FaultID   string
	Expected  ExpectedEffect
	Actuation ActuationStatus
	Effect    EffectStatus
	Recovery  RecoveryOutcome
}
