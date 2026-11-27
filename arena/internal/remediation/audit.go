package remediation

import (
	"encoding/json"
	"time"
)

// INTERVENTION AUDIT (evaluator side). Before the executor runs a handoff-
// approved action it persists, write-once and durably, the fault's evidence
// up to that instant (the untouched-fault evidence: its steps and its closed
// EFFECT phase) together with the exact action, target, authority and time.
// If that record cannot be written the action is refused. After the action
// (succeeded, failed or interrupted by STOP or cancellation) it writes the
// outcome, bound to the pre-intervention record by sha256. A record that
// exists without its outcome is an intervention whose result is unknown.
// Nothing here is readable by ODYS during the episode (rule I): the sink is
// a directory apart from the handoff and live-lane directories.

const (
	PreInterventionSchema     = "odys.pre-intervention.v1"
	InterventionOutcomeSchema = "odys.intervention-outcome.v1"
)

// PreIntervention is the record sealed before the action.
type PreIntervention struct {
	Schema     string         `json:"schema"`
	EpisodeID  string         `json:"episode_id"`
	FaultID    string         `json:"fault_id"`
	ActuatorID string         `json:"actuator_id"`
	Namespace  string         `json:"namespace"`
	Target     string         `json:"target"`
	Action     Action         `json:"action"`
	Authority  *HandoffRecord `json:"authority"`
	// FaultAppliedAt and EffectStatus restate the fault evidence's anchors.
	FaultAppliedAt time.Time `json:"fault_applied_at"`
	EffectStatus   string    `json:"effect_status"`
	// Evidence is the fault's harness record up to RecordedAt.
	Evidence   json.RawMessage `json:"evidence"`
	RecordedAt time.Time       `json:"recorded_at"`
}

// InterventionOutcome is the record written after the action returned.
type InterventionOutcome struct {
	Schema    string `json:"schema"`
	EpisodeID string `json:"episode_id"`
	FaultID   string `json:"fault_id"`
	// PreSHA256 is the sha256 of the persisted PreIntervention bytes.
	PreSHA256  string    `json:"pre_intervention_sha256"`
	Action     Action    `json:"action"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Outcome    string    `json:"outcome"`
	Record     *Record   `json:"record,omitempty"`
	// Interrupted: STOP or cancellation reached the action before it returned.
	Interrupted bool `json:"interrupted"`
}

// InterventionAudit persists both records. Before must return only once the
// record is durable (it returns the sha256 of the bytes written); any error
// refuses the action. After is called whatever the action's result.
type InterventionAudit interface {
	Before(PreIntervention) (string, error)
	After(InterventionOutcome) error
}

// ReasonHandoffAudit refuses an approved action whose pre-intervention record
// could not be persisted.
const ReasonHandoffAudit Reason = "HANDOFF_AUDIT_UNWRITABLE"
