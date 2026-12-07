// Package controlstate is the trusted operational control-state journal for
// live fault interventions. It lets a fresh controller discover and finish
// the recovery of faults a previous controller injected.
//
// It is operational state, not episode scientific evidence: it is never
// Brain-visible and never part of the episode archive. The RunEnvelope is a
// later projection of this journal and is not modelled here.
//
// Every persisted field is plain, non-secret data. Provider targets appear
// only as opaque provider.Ref locators. Time appears only as absolute
// instants; no duration, timer or deadline-relative value is ever persisted.
package controlstate

import (
	"fmt"
	"regexp"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// RecoveryMode is how an injected fault is guaranteed to clear. It is
// declared at actuator registration and persisted with every record; it is
// never inferred from observed behaviour.
type RecoveryMode string

const (
	// TargetNativeTTL: the target itself clears the fault at a bounded TTL.
	// The controller may disappear.
	TargetNativeTTL RecoveryMode = "TARGET_NATIVE_TTL"
	// ExternalLeaseTTL: expiry of an external lease clears the fault. The
	// controller may disappear.
	ExternalLeaseTTL RecoveryMode = "EXTERNAL_LEASE_TTL"
	// ControllerReconcile: the fault persists until a controller removes it.
	// Durable recovery intent survives controller restart; a restarted
	// controller discovers the ACTIVE fault, recovers and verifies it.
	ControllerReconcile RecoveryMode = "CONTROLLER_RECONCILE"
)

// RecoveryIntent is the durable statement of who must clear the fault.
type RecoveryIntent string

const (
	IntentAwaitTargetExpiry RecoveryIntent = "AWAIT_TARGET_EXPIRY"
	IntentAwaitLeaseExpiry  RecoveryIntent = "AWAIT_LEASE_EXPIRY"
	IntentControllerRecover RecoveryIntent = "CONTROLLER_RECOVER"
)

// RecoveryFailureKind is a bounded, non-secret diagnosis retained with a
// terminal scientific recovery failure. Operational cleanup may later
// succeed or fail without erasing it.
type RecoveryFailureKind string

const (
	RecoveryFailureUnverified     RecoveryFailureKind = "RECOVERY_UNVERIFIED_AT_DEADLINE"
	RecoveryFailureOperationError RecoveryFailureKind = "RECOVERY_OPERATION_ERROR"
	RecoveryFailureTargetReplaced RecoveryFailureKind = "TARGET_REPLACED"
)

func (k RecoveryFailureKind) Valid() bool {
	return k == RecoveryFailureUnverified || k == RecoveryFailureOperationError || k == RecoveryFailureTargetReplaced
}

// recoveryIntents is the single mode -> intent table. Every mode has exactly
// one bounded recovery path.
var recoveryIntents = map[RecoveryMode]RecoveryIntent{
	TargetNativeTTL:     IntentAwaitTargetExpiry,
	ExternalLeaseTTL:    IntentAwaitLeaseExpiry,
	ControllerReconcile: IntentControllerRecover,
}

func (m RecoveryMode) Valid() bool {
	_, ok := recoveryIntents[m]

	return ok
}

// IntentFor returns the recovery intent a declared mode requires.
func IntentFor(m RecoveryMode) (RecoveryIntent, bool) {
	i, ok := recoveryIntents[m]

	return i, ok
}

// RecoveryModes lists every declared mode.
func RecoveryModes() []RecoveryMode {
	return []RecoveryMode{TargetNativeTTL, ExternalLeaseTTL, ControllerReconcile}
}

// Key isolates one fault's record. A plan never schedules a fault ID twice,
// so (episode, fault) is unique.
type Key struct {
	EpisodeID string
	FaultID   string
}

func (k Key) String() string { return k.EpisodeID + "/" + k.FaultID }

// Record is one live reconciliation record.
type Record struct {
	EpisodeID string `json:"episode_id"`
	// WorldOwnerID binds this operational record to the exact materialized
	// world/namespace that owns the mutation. Episode and fault identifiers
	// are reusable labels and are not sufficient operational authority.
	// Empty is retained only for legacy unscoped controller compatibility;
	// an episode-scoped controller refuses an empty owner.
	WorldOwnerID   string             `json:"world_owner_id,omitempty"`
	FaultID        string             `json:"fault_id"`
	IdempotencyKey string             `json:"idempotency_key"`
	State          episode.FaultState `json:"state"`

	ProviderKind provider.Kind    `json:"provider_kind"`
	ProviderRef  provider.Ref     `json:"provider_ref"`
	Params       map[string]int64 `json:"params,omitempty"`

	RecoveryMode   RecoveryMode   `json:"recovery_mode"`
	RecoveryIntent RecoveryIntent `json:"recovery_intent"`

	// Deadline is the absolute instant by which the fault must be cleared.
	Deadline time.Time `json:"deadline"`
	// RecoveryDeadline is the absolute instant by which recovery must be
	// verified; past it an unverified recovery is RECOVERY_FAILED.
	RecoveryDeadline time.Time `json:"recovery_deadline"`

	Actuation episode.ActuationStatus `json:"actuation,omitempty"`
	// TargetIdentity is the target instance the mutation was applied to,
	// for targets whose mutation lives inside one process. Evidence from a
	// different instance is evidence about a process that never held the
	// fault (DB5-010).
	TargetIdentity string `json:"target_identity,omitempty"`
	// TargetIdentityKnown is true only when the provider reported identity
	// semantics at Apply itself. An empty but known identity means the
	// mutation is durable beyond one process; false is unverifiable.
	TargetIdentityKnown bool `json:"target_identity_known,omitempty"`
	// AppliedAt is when the mutation was journaled as having landed. It
	// bounds the fault's lifetime from below: nothing the target says about
	// when the fault cleared can predate it (DB5-008).
	AppliedAt time.Time `json:"applied_at,omitempty"`
	// RemovedAt is when the fault actually stopped being in effect, which
	// is the target's own clearing instant when it keeps one, not the later
	// instant a controller got round to looking.
	RemovedAt time.Time               `json:"removed_at"`
	Recovery  episode.RecoveryOutcome `json:"recovery,omitempty"`
	// RecoveryFailure retains why the scientific lifecycle became
	// RECOVERY_FAILED. Cleanup has a separate operational result and never
	// clears this diagnosis.
	RecoveryFailure RecoveryFailureKind `json:"recovery_failure,omitempty"`
	// ReplacedByRemediation is set when the instance that held the
	// mutation was found replaced and an ODYS remediation of the target
	// accounts for it (REPLACED_BY_REMEDIATION): the removal is that
	// remediation's, and recovery is verified on the replacement instance
	// instead of failing as TARGET_REPLACED.
	ReplacedByRemediation *Remediation `json:"replaced_by_remediation,omitempty"`
	// ClearedByRemediation is set when the mutation was already gone before
	// its backstop deadline and before the controller removed it, and an
	// ODYS remediation of the target accounts for it: the clearing is
	// attributed to that action, not to experiment cleanup.
	ClearedByRemediation *Remediation `json:"cleared_by_remediation,omitempty"`

	// Version is the compare-and-swap token. The store assigns it.
	Version        uint64    `json:"version"`
	LastProgressAt time.Time `json:"last_progress_at"`
}

func (r Record) Key() Key { return Key{EpisodeID: r.EpisodeID, FaultID: r.FaultID} }

// Remediation names the one ODYS remediation a target change is attributed
// to: the executor's intervention audit pre-intervention record
// (odys.pre-intervention.v1) by its decision id, the sha256 of its exact
// bytes, and its recorded_at instant.
type Remediation struct {
	DecisionID            string    `json:"decision_id"`
	PreInterventionSHA256 string    `json:"pre_intervention_sha256"`
	At                    time.Time `json:"at"`
}

var (
	decisionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+=@-]{0,199}$`)
	sha256Pattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Validate checks that the attribution is complete and carries no
// secret-bearing value.
func (m Remediation) Validate() error {
	if !decisionIDPattern.MatchString(m.DecisionID) || provider.ContainsSecretMarker(m.DecisionID) {
		return fmt.Errorf("invalid decision_id")
	}
	if !sha256Pattern.MatchString(m.PreInterventionSHA256) {
		return fmt.Errorf("invalid pre_intervention_sha256")
	}
	if m.At.IsZero() {
		return fmt.Errorf("at must be an absolute instant")
	}

	return nil
}

var episodeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidEpisodeID reports whether id is a persistable episode identifier.
func ValidEpisodeID(id string) bool {
	return episodeIDPattern.MatchString(id) && !provider.ContainsSecretMarker(id)
}

// recoveryRecordedStates are the states that carry a recovery outcome.
var recoveryRecordedStates = map[episode.FaultState]bool{
	episode.FaultRecoveryVerified: true,
	episode.FaultRecoveryFailed:   true,
}

// removedStates are the states that require a removal instant.
var removedStates = map[episode.FaultState]bool{
	episode.FaultRemoved:          true,
	episode.FaultRecoveryVerified: true,
}

// Validate checks that a record is complete, internally consistent and
// carries no secret-bearing value.
func (r Record) Validate() error {
	bad := func(format string, args ...any) error {
		return &Error{Kind: ErrorInvalidRecord, Key: r.Key(), Detail: fmt.Sprintf(format, args...)}
	}

	if !ValidEpisodeID(r.EpisodeID) {
		return bad("invalid episode_id")
	}
	if !episode.ValidFaultID(r.FaultID) {
		return bad("invalid fault_id")
	}
	if !provider.MutationKey(r.IdempotencyKey).Valid() {
		return bad("invalid idempotency_key")
	}
	if !r.State.Valid() {
		return bad("unknown state %q", r.State)
	}
	if !r.ProviderKind.Valid() {
		return bad("invalid provider_kind")
	}
	if err := provider.ValidateRef(r.ProviderRef); err != nil {
		return bad("provider_ref: %v", err)
	}
	if err := provider.ValidateParams(r.Params); err != nil {
		return bad("params: %v", err)
	}
	intent, ok := IntentFor(r.RecoveryMode)
	if !ok {
		return bad("undeclared recovery_mode %q", r.RecoveryMode)
	}
	if r.RecoveryIntent != intent {
		return bad("recovery_intent %q does not match mode %s", r.RecoveryIntent, r.RecoveryMode)
	}
	if r.Deadline.IsZero() || r.RecoveryDeadline.IsZero() || r.LastProgressAt.IsZero() {
		return bad("deadline, recovery_deadline and last_progress_at must be absolute instants")
	}
	if r.RecoveryDeadline.Before(r.Deadline) {
		return bad("recovery_deadline precedes deadline")
	}
	if r.Actuation != "" && !r.Actuation.Valid() {
		return bad("unknown actuation %q", r.Actuation)
	}
	if r.Recovery != "" && !r.Recovery.Valid() {
		return bad("unknown recovery %q", r.Recovery)
	}
	if (r.Recovery != "") != recoveryRecordedStates[r.State] {
		return bad("recovery outcome must be recorded iff state is recovery-terminal")
	}
	if (r.RecoveryFailure != "") != (r.State == episode.FaultRecoveryFailed) {
		return bad("recovery_failure must be recorded iff state is RECOVERY_FAILED")
	}
	if r.RecoveryFailure != "" && !r.RecoveryFailure.Valid() {
		return bad("unknown recovery_failure %q", r.RecoveryFailure)
	}
	if removedStates[r.State] && r.RemovedAt.IsZero() {
		return bad("state %s requires removed_at", r.State)
	}
	if r.ReplacedByRemediation != nil && r.ClearedByRemediation != nil {
		return bad("a target change is replaced_by_remediation or cleared_by_remediation, not both")
	}
	for name, m := range map[string]*Remediation{"replaced_by_remediation": r.ReplacedByRemediation, "cleared_by_remediation": r.ClearedByRemediation} {
		if m == nil {
			continue
		}
		if err := m.Validate(); err != nil {
			return bad("%s: %v", name, err)
		}
		if !removedStates[r.State] && r.State != episode.FaultRecoveryFailed || r.RemovedAt.IsZero() {
			return bad("%s requires a removal (state %s)", name, r.State)
		}
		if r.RecoveryFailure == RecoveryFailureTargetReplaced {
			return bad("%s contradicts recovery_failure %s", name, r.RecoveryFailure)
		}
	}

	return nil
}

func cloneRecord(r Record) Record {
	if r.Params != nil {
		params := make(map[string]int64, len(r.Params))
		for k, v := range r.Params {
			params[k] = v
		}
		r.Params = params
	}
	if r.ReplacedByRemediation != nil {
		m := *r.ReplacedByRemediation
		r.ReplacedByRemediation = &m
	}
	if r.ClearedByRemediation != nil {
		m := *r.ClearedByRemediation
		r.ClearedByRemediation = &m
	}

	return r
}
