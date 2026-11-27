// Package q01c is the compound scientific admission contract arena.d9.q01c.v1
// for exactly one pre-registered compound scenario, S-DEPENDENT-COMPOUND/DC-1
// (proposals/COMPOUND/SCENARIO-DC1.md): A = F-SERVICE-LATENCY on the caller X,
// B = F-POD-CRASH on X's direct synchronous callee Y (DOWN1), A applied at
// +180 s and B at +300 s of the episode window, each with a 240 s TTL.
//
// It is DC-1 specific by construction, never a general compound framework:
// the two actuators, their order, the relation and the scenario identity are
// constants, and any other pair, order, relation or single-fault episode is
// refused. It never modifies or re-judges the single-family contract
// (package q01, arena.d9.q01.v1/v2/v3): q01 keeps refusing every multi-fault
// episode, and q01c refuses every single-fault one.
//
// Every number it judges is a value of the human pre-registered q01c
// tolerance record (Tolerances), and every value of that record is either a
// value reused from the signed single-family records (C12 Q01 v2, C13 Q01 v3)
// or derived from them by a rule written in the record's provenance before
// any compound outcome exists (Validate enforces the derivations). Outcome:
// PASS only when every gating check of every hypothesis passes; any FAIL is
// REJECT; otherwise any MISSING (or any absent check) is INCONCLUSIVE.
// Missing evidence is never PASS.
package q01c

import "time"

// Identities of contract arena.d9.q01c.v1.
const (
	Contract         = "arena.d9.q01c.v1"
	TolerancesSchema = "arena.d9.q01c-tolerances.v1"
	VerdictSchema    = "arena.d9.q01c-verdict.v1"
	// Scenario is the only scenario this contract judges.
	Scenario = "S-DEPENDENT-COMPOUND/DC-1"
	// RelationDOWN1: Y is a direct synchronous downstream callee of X.
	RelationDOWN1 = "DOWN1"
	// ActuatorA / ActuatorB are DC-1's members, in this order.
	ActuatorA = "F-SERVICE-LATENCY"
	ActuatorB = "F-POD-CRASH"
	// The harness identity of a DC-1 episode: the causal_chain shape E4 at
	// harness scenario version 6 (FactoryCompoundVersion; go lane
	// AUTHORITY-REV4.md section 2: manifest scenario_shape / catalogue_id
	// "E4", scenario_version 6).
	ScenarioShape   = "E4"
	ScenarioVersion = 6

	// SignalA / SignalB are the members' actuator affected signals
	// (fault/actuator/f2_latency.go, f1_podcrash.go AffectedSignal).
	SignalA = "delayed_ops"
	SignalB = "crashed_path_ops"
)

// Outcomes and check statuses (the q01 vocabulary).
const (
	OutcomePass         = "PASS"
	OutcomeInconclusive = "INCONCLUSIVE"
	OutcomeReject       = "REJECT"

	StatusPass    = "PASS"
	StatusFail    = "FAIL"
	StatusMissing = "MISSING"
)

// Inputs is everything q01c judges for one compound slot. The go lane builds
// it at the Q01 call site of the compound slot (productionrun d9_q01.go)
// from sealed records only: the slot's ledger, the run configuration's pin,
// the sealed proveDependent record and the sealed episode stage. See
// docs/day9/compound/q01c/INTERFACE.md for every file and field the stage
// must carry.
type Inputs struct {
	// StageDir is the compound slot's sealed episode stage: run/ (the
	// arena-gate run directory: dataset/<episode>.json, journal/<episode>/
	// <fault>.json for both faults, logs/, telemetry/, world-artifacts/),
	// prometheus-export/ (SUMMARY.json, SCRAPE-TIMESTAMPS.json, metric
	// files), and the two Gate-A verdict copies
	// gate-a-CONTROLLER-GATE-A-VERDICT.json and
	// gate-a-b-CONTROLLER-GATE-A-VERDICT.json.
	StageDir string
	// EpisodeID and Seed: the slot's SLOT_SELECTED record.
	EpisodeID string
	Seed      int64
	// CampaignID (PRODUCTION_INIT) and ClusterUID (D9-ROOT-BINDING.json).
	CampaignID string
	ClusterUID string
	// Scenario is the authority rev-4 compound block's scenario id; it must
	// be Scenario.
	Scenario string
	// A and B are the slot's sealed roots (schedule controlled_fault and
	// controlled_fault_b; their Gate-A bindings).
	A Root
	B Root
	// Dependency is the sealed proveDependent record of the slot's pair (the
	// sealed schedule's compound_proof); q01c re-derives every field from the
	// sealed world and requires equality.
	Dependency Dependency
	// GateA and GateAB are the ledgered verdicts of the two sequential Gate-A
	// stages (GATE_A_VERDICT for A, GATE_A_B_VERDICT for B) with the
	// ledgered GATE_A[_B]_STARTED binding.
	GateA  GateAVerdict
	GateAB GateAVerdict
	// QueuesDeclared: the compound world declares queues (its queue series
	// are then required), as q01.Input.QueuesDeclared.
	QueuesDeclared bool
	// TolerancesRecord is the exact bytes of the pinned q01c record and
	// TolerancesSHA256 the run configuration's pin of it. q01c hashes the
	// bytes itself and parses them itself, so a record and its pin can never
	// disagree silently.
	TolerancesRecord []byte
	TolerancesSHA256 string
	// Schedule is the compound spec's schedule (compound-spec.v1 members'
	// onsets and TTL, resolved to apply instants). Nil is the DC-1 spec
	// (DC1Schedule): every existing caller and verdict is unchanged.
	Schedule *Schedule
}

// Root is one sealed fault root of the compound slot.
type Root struct {
	ActuatorID    string `json:"actuator_id"`
	TargetService string `json:"target_service"`
	// TargetSlot is empty for both DC-1 members (service-level targets).
	TargetSlot string `json:"target_slot"`
	// Params are the sealed actuator parameters (A: latency_ms; B:
	// pod_count, which must be 1).
	Params map[string]float64 `json:"params"`
}

// Edge is one caller-side call slot: service Service's local call (or
// route) slot Slot, as labelled by downstream_calls_total{service, call_slot}.
type Edge struct {
	Service string `json:"service"`
	Slot    string `json:"slot"`
}

// Dependency is the sealed proveDependent record: the schedule's compound
// slot compound_proof (go lane AUTHORITY-REV4.md section 5), decoded as is.
// q01c re-derives every field from the stage's sealed world and requires
// equality.
type Dependency struct {
	// Rule must be DependencyRule.
	Rule string `json:"rule"`
	// CallerX is A's target, CalleeY B's target.
	CallerX string `json:"caller_x"`
	CalleeY string `json:"callee_y"`
	// EdgeSlots are X's synchronous call slots whose target is Y (the X->Y
	// edge), sorted.
	EdgeSlots []string `json:"edge_slots"`
	// XCallers / YCallers are every (service, call slot) of the world whose
	// call target is X / Y, sorted by service then slot.
	XCallers []Edge `json:"x_callers"`
	YCallers []Edge `json:"y_callers"`
	// EntryServices are the world's entry services (world.json
	// entry_services), sorted.
	EntryServices []string `json:"entry_services"`
	// PairsEvaluated is recorded, never judged.
	PairsEvaluated int `json:"pairs_evaluated"`
	// RecordSHA256 is the sha256 of the sealed schedule that carries the
	// proof (recorded in the verdict, never judged).
	RecordSHA256 string `json:"-"`
}

// DependencyRule is the go lane's pair rule name (AUTHORITY-REV4.md 4;
// dc1.TopologyRule). V2 is V1 plus the required clause of contract delta
// (d): some endpoint of X makes a required synchronous call on an X->Y
// edge slot. q01c's own TOPOLOGY re-derivation already required it; the
// rename (C14 integration) only makes the sealed proof's rule name the one
// the go lane's ProveDependent proves, so that a valid proof is not refused.
const DependencyRule = "DOWN1_REQUIRED_SYNC_CALLEE_NO_QUEUE_CONSUMER_ACYCLIC_V2"

// GateAVerdict is one ledgered Gate-A stage verdict of the compound slot.
type GateAVerdict struct {
	// State is the ledgered verdict state (QUALIFIED to admit).
	State string `json:"state"`
	// At is the ledger instant of the verdict (after the Gate-A world's
	// teardown): the authoritative stage end.
	At            time.Time `json:"at"`
	ReceiptSHA256 string    `json:"receipt_sha256"`
	SealSHA256    string    `json:"seal_sha256"`
	// ActuatorID and TargetService are the stage's ledgered binding.
	ActuatorID    string `json:"actuator_id"`
	TargetService string `json:"target_service"`
}

// Check is one judged property.
type Check struct {
	ID     string             `json:"id"`
	Status string             `json:"status"`
	Detail string             `json:"detail,omitempty"`
	Values map[string]float64 `json:"values,omitempty"`
}

// Verdict is the q01c decision with every check and the status of every
// pre-registered hypothesis.
type Verdict struct {
	Schema    string   `json:"schema"`
	Contract  string   `json:"contract"`
	Outcome   string   `json:"outcome"`
	Scenario  string   `json:"scenario"`
	EpisodeID string   `json:"episode_id"`
	Actuators []string `json:"actuators"`
	// TolerancesSHA256 is the sha256 q01c computed over Inputs.TolerancesRecord.
	TolerancesSHA256 string `json:"tolerances_sha256"`
	// DependencySHA256 is Inputs.Dependency.RecordSHA256 (the sealed
	// schedule's sha256).
	DependencySHA256 string `json:"dependency_sha256"`
	// Hypotheses maps every hypothesis id (Hypotheses) to PASS, FAIL or
	// MISSING: the worst status of its checks, MISSING when one is absent.
	Hypotheses map[string]string `json:"hypotheses"`
	Checks     []Check           `json:"checks"`
	Reasons    []string          `json:"reasons"`
}

// Established reports a q01c PASS.
func (v Verdict) Established() bool { return v.Outcome == OutcomePass }
