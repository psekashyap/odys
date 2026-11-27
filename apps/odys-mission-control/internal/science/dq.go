package science

import (
	"reflect"
	"sort"
)

// External DQ v4 and training eligibility v4 schemas
// (tools/day9/dq4/stage_evidence_dq_v4.py, c4_training_eligibility_v4.py).
const (
	DQV4Schema          = "day8-eng.c3.stage-evidence-dq.v4"
	EligibilityV4Schema = "day8-c4.training-eligibility.v4"
)

var (
	dqStatuses   = map[string]bool{"PASS": true, "FAIL": true, "WARN": true, "NOT_APPLICABLE": true}
	dqCategories = map[string]bool{"integrity": true, "evidence": true, "identity": true, "safety": true, "scientific": true}
)

// dqReport is the subset of dq.json arena's externaldq reads (lax decode,
// one object, as in externaldq/verdict.go).
type dqReport struct {
	Schema               string                   `json:"schema"`
	ToolSHA256           *string                  `json:"tool_sha256"`
	Kind                 string                   `json:"kind"`
	Arm                  string                   `json:"arm"`
	SealOK               *bool                    `json:"seal_ok"`
	Identities           map[string]any           `json:"identities"`
	TechnicalOutcome     string                   `json:"technical_outcome"`
	ArenaGateDisposition *string                  `json:"arena_gate_disposition"`
	EvidenceComplete     *bool                    `json:"evidence_complete"`
	TelemetryIntegrity   *string                  `json:"telemetry_integrity"`
	Trainability         *string                  `json:"trainability"`
	TrainabilityRule     string                   `json:"trainability_rule"`
	Halt                 []string                 `json:"halt"`
	ExitCode             *int                     `json:"exit_code"`
	Requirements         map[string]DQRequirement `json:"requirements"`
	ToolError            *string                  `json:"tool_error"`
}

// DQRequirement is one recorded requirement verdict.
type DQRequirement struct {
	ID       string   `json:"id,omitempty"`
	Status   string   `json:"status"`
	Category string   `json:"category"`
	Reasons  []string `json:"reasons"`
}

type eligibilityRecord struct {
	Schema              string         `json:"schema"`
	Authoritative       *bool          `json:"authoritative"`
	Kind                string         `json:"kind"`
	ArmKind             *string        `json:"arm_kind"`
	StageSealSHA256     *string        `json:"stage_seal_sha256"`
	TrainingEligibility string         `json:"training_eligibility"`
	Reasons             []string       `json:"reasons"`
	Halt                []string       `json:"halt"`
	Outcomes            map[string]any `json:"outcomes"`
	Validator           *struct {
		SHA256       string `json:"sha256"`
		Exit         *int   `json:"exit"`
		OutputSHA256 string `json:"output_sha256"`
	} `json:"validator"`
	Identities map[string]any `json:"identities"`
}

// DQ is a verified external DQ v4 report bound to its eligibility record.
// Host paths (stage_dir, validator argv) are never carried.
type DQ struct {
	Schema              string          `json:"schema"`
	ToolSHA256          string          `json:"tool_sha256"`
	Kind                string          `json:"kind"`
	Arm                 string          `json:"arm"`
	SealOK              bool            `json:"seal_ok"`
	TechnicalOutcome    string          `json:"technical_outcome"`
	GateDisposition     string          `json:"arena_gate_disposition,omitempty"`
	EvidenceComplete    bool            `json:"evidence_complete"`
	TelemetryIntegrity  string          `json:"telemetry_integrity"`
	Trainability        string          `json:"trainability"`
	TrainabilityRule    string          `json:"trainability_rule"`
	Halt                []string        `json:"halt"`
	ExitCode            int             `json:"exit_code"`
	Requirements        []DQRequirement `json:"requirements"`
	StatusCounts        map[string]int  `json:"status_counts"`
	TrainingEligibility string          `json:"training_eligibility"`
	EligibilityReasons  []string        `json:"eligibility_reasons"`
	StageSealSHA256     string          `json:"stage_seal_sha256,omitempty"`
	DQSHA256            string          `json:"dq_sha256"`
	EligibilitySHA256   string          `json:"eligibility_sha256"`
	// Identity holds the identity strings used for cross-record binding.
	Identity map[string]string `json:"-"`
}

// VerifyDQ parses dq.json and eligibility.json and checks the bindings
// arena's externaldq enforces between them (validator output digest and
// exit, identities, recorded outcomes). The verdicts are carried as
// recorded; ODYS never recomputes trainability or eligibility.
func VerifyDQ(dqRaw, eligRaw []byte) (DQ, error) {
	var d dqReport
	if err := loose("dq", dqRaw, &d); err != nil {
		return DQ{}, err
	}
	if d.Schema != DQV4Schema {
		return DQ{}, refuse("dq", EUnsupportedSchema, "schema %q", d.Schema)
	}
	bad := func(format string, args ...any) (DQ, error) {
		return DQ{}, refuse("dq", EInvalidRecord, format, args...)
	}
	if d.ToolError != nil {
		return bad("the DQ tool recorded an error; no verdict to show")
	}
	if d.ToolSHA256 == nil || d.SealOK == nil || d.EvidenceComplete == nil || d.TelemetryIntegrity == nil || d.Trainability == nil ||
		d.ExitCode == nil || d.Requirements == nil || d.Halt == nil {
		return bad("missing required field")
	}
	if !map[string]bool{"episode": true, "healthy": true, "fault": true}[d.Kind] {
		return bad("kind %q", d.Kind)
	}
	if !map[string]bool{"TRAINABLE": true, "NOT_TRAINABLE": true, "NOT_APPLICABLE": true}[*d.Trainability] {
		return bad("trainability %q", *d.Trainability)
	}
	out := DQ{Schema: d.Schema, ToolSHA256: *d.ToolSHA256, Kind: d.Kind, Arm: d.Arm, SealOK: *d.SealOK, TechnicalOutcome: d.TechnicalOutcome,
		EvidenceComplete: *d.EvidenceComplete, TelemetryIntegrity: *d.TelemetryIntegrity, Trainability: *d.Trainability,
		TrainabilityRule: d.TrainabilityRule, Halt: d.Halt, ExitCode: *d.ExitCode, StatusCounts: map[string]int{},
		DQSHA256: SHA256Hex(dqRaw), EligibilitySHA256: SHA256Hex(eligRaw), Identity: map[string]string{}}
	if d.ArenaGateDisposition != nil {
		out.GateDisposition = *d.ArenaGateDisposition
	}
	for id, r := range d.Requirements {
		if !dqStatuses[r.Status] || !dqCategories[r.Category] || r.Reasons == nil {
			return bad("requirement %s", id)
		}
		r.ID = id
		out.Requirements = append(out.Requirements, r)
		out.StatusCounts[r.Status]++
	}
	sort.Slice(out.Requirements, func(i, j int) bool { return out.Requirements[i].ID < out.Requirements[j].ID })
	for k, v := range d.Identities {
		if s, ok := v.(string); ok {
			out.Identity[k] = s
		}
	}

	var e eligibilityRecord
	if err := loose("eligibility", eligRaw, &e); err != nil {
		return DQ{}, err
	}
	if e.Schema != EligibilityV4Schema {
		return DQ{}, refuse("eligibility", EUnsupportedSchema, "schema %q", e.Schema)
	}
	ebad := func(format string, args ...any) (DQ, error) {
		return DQ{}, refuse("eligibility", EInvalidRecord, format, args...)
	}
	if e.Authoritative == nil || !*e.Authoritative || e.Kind != "episode" || e.Validator == nil || e.Validator.Exit == nil || e.Reasons == nil {
		return ebad("not an authoritative episode eligibility record")
	}
	if e.Validator.OutputSHA256 != out.DQSHA256 {
		return DQ{}, refuse("eligibility", EDigestMismatch, "validator output_sha256 is not this dq.json")
	}
	if *e.Validator.Exit != out.ExitCode || e.Validator.SHA256 != out.ToolSHA256 {
		return ebad("validator exit/sha differ from the DQ report")
	}
	if !reflect.DeepEqual(e.Identities, d.Identities) {
		return DQ{}, refuse("eligibility", EIdentityMismatch, "identities differ from the DQ report")
	}
	want := map[string]any{"technical_outcome": d.TechnicalOutcome, "telemetry_integrity": *d.TelemetryIntegrity,
		"evidence_complete": *d.EvidenceComplete, "validator_trainability": *d.Trainability}
	for k, v := range want {
		if !reflect.DeepEqual(e.Outcomes[k], v) {
			return ebad("outcomes.%s differs from the DQ report", k)
		}
	}
	switch e.TrainingEligibility {
	case "ELIGIBLE":
		if out.ExitCode != 0 || out.Trainability != "TRAINABLE" || !out.SealOK || !out.EvidenceComplete || out.TelemetryIntegrity != "OK" ||
			len(out.Halt) != 0 || out.StatusCounts["FAIL"] != 0 || len(e.Reasons) != 0 {
			return ebad("ELIGIBLE contradicts the DQ report it binds")
		}
	case "INELIGIBLE", "NOT_APPLICABLE":
	default:
		return ebad("training_eligibility %q", e.TrainingEligibility)
	}
	out.TrainingEligibility, out.EligibilityReasons = e.TrainingEligibility, e.Reasons
	if e.StageSealSHA256 != nil {
		out.StageSealSHA256 = *e.StageSealSHA256
	}

	return out, nil
}
