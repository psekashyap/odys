package evaluator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
)

// OutcomeSchemaVersion identifies the canonical EvaluatorOutcome encoding.
const OutcomeSchemaVersion = "arena.evaluator.outcome.v1"

var ErrInvalidOutcome = errors.New("evaluator: invalid outcome")

// FaultResult is what the episode recorded for one fault: the episode outcome
// values plus the actual instants the fault was applied and removed (zero
// when not recorded). These are results, not truth, and never enter the
// truth seal.
type FaultResult struct {
	FaultID   string
	Actuation episode.ActuationStatus
	Effect    episode.EffectStatus
	Recovery  episode.RecoveryOutcome
	AppliedAt time.Time
	RemovedAt time.Time
}

// EvaluatorOutcome is the evaluator-only result of an episode. It references
// the sealed truth by seal only and carries the episode verdict derived from the
// recorded results with the expected effects taken from the truth. It is not
// Brain input and not part of BrainView, observation telemetry or any later
// decision input.
type EvaluatorOutcome struct {
	TruthSeal TruthSeal
	Faults    []FaultResult
	Verdict   episode.Verdict
	// Remediation (V2) is the run's FACTORY_AUTO_REMEDIATION record as
	// JSON (evaluator-side only, never the BrainView); empty when the run
	// had no mode configured, and the encoding is then unchanged. It is not
	// part of the verdict.
	Remediation json.RawMessage
}

// DeriveOutcome binds recorded fault results to a sealed truth. The result
// set must be exactly the truth's fault set; the verdict is the unchanged
// episode.DeriveVerdict over those results, so it cannot be supplied by a caller.
func DeriveOutcome(sealed SealedTruth, results []FaultResult) (EvaluatorOutcome, error) {
	if sealed.seal.IsZero() {
		return EvaluatorOutcome{}, fmt.Errorf("%w: truth is not sealed", ErrInvalidOutcome)
	}
	byID := make(map[string]FaultResult, len(results))
	for _, r := range results {
		if _, dup := byID[r.FaultID]; dup {
			return EvaluatorOutcome{}, fmt.Errorf("%w: duplicate result for %s", ErrInvalidOutcome, r.FaultID)
		}
		byID[r.FaultID] = r
	}
	truth := sealed.truth
	if len(byID) != len(truth.Faults) {
		return EvaluatorOutcome{}, fmt.Errorf("%w: %d result(s) for %d sealed fault(s)", ErrInvalidOutcome, len(byID), len(truth.Faults))
	}

	out := EvaluatorOutcome{TruthSeal: sealed.seal, Faults: []FaultResult{}}
	outcomes := make([]episode.FaultOutcome, 0, len(truth.Faults))
	for _, f := range truth.Faults {
		r, ok := byID[f.FaultID]
		if !ok {
			return EvaluatorOutcome{}, fmt.Errorf("%w: no result for sealed fault %s", ErrInvalidOutcome, f.FaultID)
		}
		r.AppliedAt, r.RemovedAt = r.AppliedAt.UTC(), r.RemovedAt.UTC()
		out.Faults = append(out.Faults, r)
		outcomes = append(outcomes, episode.FaultOutcome{
			FaultID:   f.FaultID,
			Expected:  f.Expected,
			Actuation: r.Actuation,
			Effect:    r.Effect,
			Recovery:  r.Recovery,
		})
	}
	out.Verdict = episode.DeriveVerdict(outcomes)

	return out, nil
}

type canonicalOutcome struct {
	SchemaVersion string             `json:"schema_version"`
	TruthSeal     string             `json:"truth_seal"`
	Faults        []canonicalResult  `json:"faults"`
	Validity      string             `json:"validity"`
	Findings      []canonicalFinding `json:"findings"`
	Reasons       []canonicalReason  `json:"reasons"`
	Remediation   json.RawMessage    `json:"remediation,omitempty"`
}

type canonicalResult struct {
	FaultID   string `json:"fault_id"`
	Actuation string `json:"actuation"`
	Effect    string `json:"effect"`
	Recovery  string `json:"recovery"`
	AppliedAt string `json:"applied_at"`
	RemovedAt string `json:"removed_at"`
}

type canonicalFinding struct {
	FaultID string `json:"fault_id"`
	Kind    string `json:"kind"`
}

type canonicalReason struct {
	FaultID string `json:"fault_id"`
	Code    string `json:"code"`
}

// MarshalOutcome is the deterministic evaluator-outcome encoding the episode store may
// persist. It is independent of the truth seal: changing an outcome never
// changes the truth's canonical bytes or seal.
func MarshalOutcome(o EvaluatorOutcome) ([]byte, error) {
	if o.TruthSeal.IsZero() {
		return nil, fmt.Errorf("%w: missing truth seal", ErrInvalidOutcome)
	}
	c := canonicalOutcome{
		SchemaVersion: OutcomeSchemaVersion,
		TruthSeal:     o.TruthSeal.String(),
		Faults:        []canonicalResult{},
		Validity:      string(o.Verdict.Validity),
		Findings:      []canonicalFinding{},
		Reasons:       []canonicalReason{},
	}
	for _, r := range o.Faults {
		c.Faults = append(c.Faults, canonicalResult{
			FaultID:   r.FaultID,
			Actuation: string(r.Actuation),
			Effect:    string(r.Effect),
			Recovery:  string(r.Recovery),
			AppliedAt: instant(r.AppliedAt),
			RemovedAt: instant(r.RemovedAt),
		})
	}
	for _, f := range o.Verdict.Findings {
		c.Findings = append(c.Findings, canonicalFinding{FaultID: f.FaultID, Kind: string(f.Kind)})
	}
	for _, r := range o.Verdict.Reasons {
		c.Reasons = append(c.Reasons, canonicalReason{FaultID: r.FaultID, Code: string(r.Code)})
	}
	if len(o.Remediation) > 0 {
		if !json.Valid(o.Remediation) {
			return nil, fmt.Errorf("%w: remediation record is not JSON", ErrInvalidOutcome)
		}
		c.Remediation = o.Remediation
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(c); err != nil {
		return nil, err
	}

	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// instant renders a recorded instant; "" means not recorded, never the zero
// time.
func instant(t time.Time) string {
	if t.IsZero() {
		return ""
	}

	return t.UTC().Format(time.RFC3339Nano)
}
