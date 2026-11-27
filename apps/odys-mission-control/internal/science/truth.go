package science

import (
	"bytes"
	"encoding/json"
	"regexp"
	"time"
)

var (
	sha256Pattern      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	serviceNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	expEpisodePattern  = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
	arenaIDPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	faultIDPattern     = regexp.MustCompile(`^F-[A-Z0-9]+(-[A-Z0-9]+)*$`)
	idemKeyPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	providerKindPat    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	providerRefPat     = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?(/[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?){0,3}$`)
	paramNamePat       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	secretMarkers      = []string{"password", "passwd", "secret", "token", "credential", "apikey", "api-key", "api_key", "bearer"}
)

// Experiment-truth constants (factory/experimenttruth).
const (
	ExperimentTruthSchema     = "arena.factory.experiment-truth.v1"
	BrainRemediationUnderTest = "NO"
	HarnessRecoveryRole       = "EXPERIMENT_RESTORATION"
	ModeHealthy               = "HEALTHY"
	ModeControlledFault       = "CONTROLLED_FAULT"
)

// ExpTarget mirrors experimenttruth.Target.
type ExpTarget struct {
	Service      string `json:"service"`
	Slot         string `json:"slot,omitempty"`
	ProviderKind string `json:"provider_kind"`
	ProviderRef  string `json:"provider_ref"`
}

// ExpConfig mirrors experimenttruth.Config.
type ExpConfig struct {
	ActuatorID             string           `json:"actuator_id"`
	Params                 map[string]int64 `json:"params"`
	SealedParametersSHA256 string           `json:"sealed_parameters_sha256"`
	RecoveryMode           string           `json:"recovery_mode"`
	PlannedOffsetNS        int64            `json:"planned_offset_ns"`
	OnsetShiftNS           int64            `json:"onset_shift_ns"`
	ScheduledOffsetNS      int64            `json:"scheduled_offset_ns"`
	TTLNS                  int64            `json:"ttl_ns"`
}

// ExpEvent mirrors experimenttruth.Event.
type ExpEvent struct {
	Stage          string    `json:"stage"`
	At             time.Time `json:"at"`
	AtIsUpperBound bool      `json:"at_is_upper_bound,omitempty"`
}

// ExpMember mirrors experimenttruth.MemberTruth.
type ExpMember struct {
	FaultFamily                   string     `json:"fault_family"`
	FaultTarget                   ExpTarget  `json:"fault_target"`
	FaultConfig                   ExpConfig  `json:"fault_config"`
	ExpectedExperimentalCondition string     `json:"expected_experimental_condition"`
	InjectionTime                 *time.Time `json:"injection_time,omitempty"`
	InjectionConfirmed            bool       `json:"injection_confirmed"`
	FaultRemovedAt                *time.Time `json:"fault_removed_at,omitempty"`
	RecoveryStart                 *time.Time `json:"recovery_start,omitempty"`
	RecoveryComplete              *time.Time `json:"recovery_complete,omitempty"`
	RecoveryOutcome               string     `json:"recovery_outcome,omitempty"`
	FaultOutcome                  string     `json:"fault_outcome,omitempty"`
	EffectEnd                     *time.Time `json:"effect_end,omitempty"`
}

// ExperimentTruth mirrors experimenttruth.Record.
type ExperimentTruth struct {
	Schema                        string     `json:"schema"`
	CampaignID                    string     `json:"campaign_id"`
	Sequence                      int64      `json:"sequence"`
	EpisodeID                     string     `json:"episode_id"`
	EpisodeMode                   string     `json:"episode_mode"`
	FaultFamily                   string     `json:"fault_family,omitempty"`
	FaultTarget                   *ExpTarget `json:"fault_target,omitempty"`
	FaultConfig                   *ExpConfig `json:"fault_config,omitempty"`
	ExpectedExperimentalCondition string     `json:"expected_experimental_condition,omitempty"`
	InjectionTime                 *time.Time `json:"injection_time,omitempty"`
	InjectionConfirmed            bool       `json:"injection_confirmed"`
	FaultRemovedAt                *time.Time `json:"fault_removed_at,omitempty"`
	RecoveryStart                 *time.Time `json:"recovery_start,omitempty"`
	RecoveryComplete              *time.Time `json:"recovery_complete,omitempty"`
	RecoveryOutcome               string     `json:"recovery_outcome,omitempty"`
	FaultOutcome                  string     `json:"fault_outcome,omitempty"`
	Lifecycle                     []ExpEvent `json:"lifecycle"`
	WindowStart                   time.Time  `json:"observation_window_start"`
	WindowEnd                     time.Time  `json:"observation_window_end"`
	TruthSeal                     string     `json:"truth_seal"`
	ScenarioDigest                string     `json:"scenario_digest"`
	ScientificManifestSHA256      string     `json:"scientific_manifest_sha256"`
	BrainRemediationUnderTest     string     `json:"brain_remediation_under_test"`
	HarnessRecoveryRole           string     `json:"harness_recovery_role"`
	CompoundMemberB               *ExpMember `json:"compound_member_b,omitempty"`
}

func configOK(c ExpConfig) bool {
	return c.ActuatorID != "" && len(c.Params) > 0 && c.TTLNS > 0 && c.ScheduledOffsetNS == c.PlannedOffsetNS+c.OnsetShiftNS
}

// DecodeExperimentTruth mirrors experimenttruth.Decode (strict, trailing
// data refused, Validate) and requires the producer's canonical encoding.
func DecodeExperimentTruth(raw []byte) (ExperimentTruth, error) {
	var r ExperimentTruth
	if err := strict("experiment-truth", raw, &r); err != nil {
		return ExperimentTruth{}, err
	}
	bad := func(format string, args ...any) (ExperimentTruth, error) {
		return ExperimentTruth{}, refuse("experiment-truth", EInvalidRecord, format, args...)
	}
	if r.Schema != ExperimentTruthSchema {
		return ExperimentTruth{}, refuse("experiment-truth", EUnsupportedSchema, "schema %q", r.Schema)
	}
	if r.CampaignID == "" || r.Sequence < 1 || !expEpisodePattern.MatchString(r.EpisodeID) {
		return bad("identity")
	}
	if r.BrainRemediationUnderTest != BrainRemediationUnderTest || r.HarnessRecoveryRole != HarnessRecoveryRole {
		return bad("brain_remediation_under_test must be NO and harness_recovery_role EXPERIMENT_RESTORATION")
	}
	if r.WindowStart.IsZero() || !r.WindowEnd.After(r.WindowStart) || r.TruthSeal == "" || r.ScenarioDigest == "" || r.ScientificManifestSHA256 == "" {
		return bad("window, seal or digests")
	}
	if r.Lifecycle == nil {
		return bad("lifecycle must be a list")
	}
	switch r.EpisodeMode {
	case ModeHealthy:
		if r.FaultFamily != "" || r.FaultTarget != nil || r.FaultConfig != nil || r.ExpectedExperimentalCondition != "" || r.InjectionTime != nil ||
			r.InjectionConfirmed || r.RecoveryStart != nil || r.RecoveryComplete != nil || r.FaultRemovedAt != nil {
			return bad("a HEALTHY record carries fault fields")
		}
	case ModeControlledFault:
		if r.FaultFamily == "" || r.FaultTarget == nil || r.FaultConfig == nil || r.ExpectedExperimentalCondition == "" || !configOK(*r.FaultConfig) {
			return bad("a CONTROLLED_FAULT record needs family, target and a consistent config")
		}
		if r.InjectionTime != nil && (r.InjectionTime.Before(r.WindowStart) || !r.InjectionTime.Before(r.WindowEnd)) {
			return bad("injection outside the observation window")
		}
		if r.RecoveryStart != nil && (r.InjectionTime == nil || r.RecoveryStart.Before(*r.InjectionTime)) {
			return bad("recovery start before injection")
		}
		if r.RecoveryComplete != nil && (r.RecoveryStart == nil || r.RecoveryComplete.Before(*r.RecoveryStart)) {
			return bad("recovery complete before recovery start")
		}
	default:
		return bad("episode mode %q", r.EpisodeMode)
	}
	if b := r.CompoundMemberB; b != nil {
		c := b.FaultConfig
		if r.EpisodeMode != ModeControlledFault || b.FaultFamily == "" || b.FaultFamily == r.FaultFamily || b.ExpectedExperimentalCondition == "" ||
			!configOK(c) || (r.FaultConfig != nil && (c.ActuatorID == r.FaultConfig.ActuatorID || c.SealedParametersSHA256 == r.FaultConfig.SealedParametersSHA256)) {
			return bad("compound member B")
		}
		if b.InjectionTime != nil && (b.InjectionTime.Before(r.WindowStart) || !b.InjectionTime.Before(r.WindowEnd) ||
			(r.InjectionTime != nil && !b.InjectionTime.After(*r.InjectionTime))) {
			return bad("compound member B injection")
		}
	}
	for i, e := range r.Lifecycle {
		if e.Stage == "" || e.At.IsZero() || (i > 0 && e.At.Before(r.Lifecycle[i-1].At)) {
			return bad("lifecycle[%d]", i)
		}
	}
	if !bytes.Equal(goEncoderIndent(r), raw) {
		return ExperimentTruth{}, refuse("experiment-truth", ENonCanonical, "record bytes are not the producer's encoding")
	}

	return r, nil
}

// JournalRecord mirrors fault/controlstate.Record (no schema field).
type JournalRecord struct {
	EpisodeID           string           `json:"episode_id"`
	WorldOwnerID        string           `json:"world_owner_id,omitempty"`
	FaultID             string           `json:"fault_id"`
	IdempotencyKey      string           `json:"idempotency_key"`
	State               string           `json:"state"`
	ProviderKind        string           `json:"provider_kind"`
	ProviderRef         string           `json:"provider_ref"`
	Params              map[string]int64 `json:"params,omitempty"`
	RecoveryMode        string           `json:"recovery_mode"`
	RecoveryIntent      string           `json:"recovery_intent"`
	Deadline            time.Time        `json:"deadline"`
	RecoveryDeadline    time.Time        `json:"recovery_deadline"`
	Actuation           string           `json:"actuation,omitempty"`
	TargetIdentity      string           `json:"target_identity,omitempty"`
	TargetIdentityKnown bool             `json:"target_identity_known,omitempty"`
	AppliedAt           time.Time        `json:"applied_at,omitempty"`
	RemovedAt           time.Time        `json:"removed_at"`
	Recovery            string           `json:"recovery,omitempty"`
	RecoveryFailure     string           `json:"recovery_failure,omitempty"`
	Version             uint64           `json:"version"`
	LastProgressAt      time.Time        `json:"last_progress_at"`
}

var (
	faultStates     = map[string]bool{"PLANNED": true, "PREPARED": true, "ACTIVE": true, "RECOVERY_REQUESTED": true, "REMOVED": true, "RECOVERY_VERIFIED": true, "ACTUATION_FAILED": true, "RECOVERY_FAILED": true}
	recoveryIntents = map[string]string{"TARGET_NATIVE_TTL": "AWAIT_TARGET_EXPIRY", "EXTERNAL_LEASE_TTL": "AWAIT_LEASE_EXPIRY", "CONTROLLER_RECONCILE": "CONTROLLER_RECOVER"}
	actuations      = map[string]bool{"APPLIED": true, "NOT_APPLIED": true, "UNVERIFIABLE": true}
	recoveryOutcome = map[string]bool{"RECOVERED": true, "RECOVERY_NOT_OBSERVED": true, "RECOVERY_UNVERIFIABLE": true}
	recoveryFailure = map[string]bool{"RECOVERY_UNVERIFIED_AT_DEADLINE": true, "RECOVERY_OPERATION_ERROR": true, "TARGET_REPLACED": true}
)

func hasSecret(s string) bool {
	l := bytes.ToLower([]byte(s))
	for _, m := range secretMarkers {
		if bytes.Contains(l, []byte(m)) {
			return true
		}
	}

	return false
}

// DecodeJournal mirrors controlstate's strict reader (decodeStrict plus
// Validate) for the record at journal/<episodeID>/<faultID>.json, and
// requires the producer's compact encoding.
func DecodeJournal(raw []byte, episodeID, faultID string) (JournalRecord, error) {
	var r JournalRecord
	if err := strict("journal", raw, &r); err != nil {
		return JournalRecord{}, err
	}
	bad := func(format string, args ...any) (JournalRecord, error) {
		return JournalRecord{}, refuse("journal", EInvalidRecord, format, args...)
	}
	if r.Version < 1 {
		return bad("version")
	}
	if r.EpisodeID != episodeID || r.FaultID != faultID {
		return JournalRecord{}, refuse("journal", EIdentityMismatch, "record names %s/%s, path %s/%s", r.EpisodeID, r.FaultID, episodeID, faultID)
	}
	if !arenaIDPattern.MatchString(r.EpisodeID) || hasSecret(r.EpisodeID) || !faultIDPattern.MatchString(r.FaultID) ||
		!idemKeyPattern.MatchString(r.IdempotencyKey) || hasSecret(r.IdempotencyKey) || !faultStates[r.State] ||
		!providerKindPat.MatchString(r.ProviderKind) || len(r.ProviderRef) == 0 || len(r.ProviderRef) > 200 ||
		!providerRefPat.MatchString(r.ProviderRef) || hasSecret(r.ProviderRef) || len(r.Params) > 16 {
		return bad("identity fields")
	}
	for n := range r.Params {
		if !paramNamePat.MatchString(n) || hasSecret(n) {
			return bad("param %q", n)
		}
	}
	if want, ok := recoveryIntents[r.RecoveryMode]; !ok || r.RecoveryIntent != want {
		return bad("recovery mode/intent")
	}
	if r.Deadline.IsZero() || r.RecoveryDeadline.IsZero() || r.LastProgressAt.IsZero() || r.RecoveryDeadline.Before(r.Deadline) {
		return bad("deadlines")
	}
	if (r.Actuation != "" && !actuations[r.Actuation]) || (r.Recovery != "" && !recoveryOutcome[r.Recovery]) {
		return bad("actuation/recovery")
	}
	recorded := r.State == "RECOVERY_VERIFIED" || r.State == "RECOVERY_FAILED"
	if (r.Recovery != "") != recorded {
		return bad("recovery outcome present iff a recovery is recorded")
	}
	if (r.RecoveryFailure != "") != (r.State == "RECOVERY_FAILED") || (r.RecoveryFailure != "" && !recoveryFailure[r.RecoveryFailure]) {
		return bad("recovery failure")
	}
	if (r.State == "REMOVED" || r.State == "RECOVERY_VERIFIED") && r.RemovedAt.IsZero() {
		return bad("removed_at")
	}
	if again, err := json.Marshal(r); err != nil || !bytes.Equal(again, raw) {
		return JournalRecord{}, refuse("journal", ENonCanonical, "record bytes are not the producer's encoding")
	}

	return r, nil
}
