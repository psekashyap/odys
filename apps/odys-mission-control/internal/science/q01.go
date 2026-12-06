package science

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Q01 contract and verdict schema identifiers (factory/quiescence/tolerances.go,
// factory/compound/compound.go).
const (
	Q01ContractV1 = "arena.d9.q01.v1"
	Q01ContractV2 = "arena.d9.q01.v2"
	Q01ContractV3 = "arena.d9.q01.v3"
	Q01CContract  = "arena.d9.q01c.v1"

	Q01VerdictV1  = "arena.d9.q01-verdict.v1"
	Q01VerdictV2  = "arena.d9.q01-verdict.v2"
	Q01VerdictV3  = "arena.d9.q01-verdict.v3"
	Q01CVerdictV1 = "arena.d9.q01c-verdict.v1"

	Q01Pass         = "PASS"
	Q01Inconclusive = "INCONCLUSIVE"
	Q01Reject       = "REJECT"

	StatusPass          = "PASS"
	StatusFail          = "FAIL"
	StatusMissing       = "MISSING"
	StatusNotApplicable = "NOT_APPLICABLE"

	// AnchoredRecoveryPassDetail and QueueDrainPassDetail are the exact v3
	// exception details (factory/q01/bounded_exceptions.go).
	AnchoredRecoveryPassDetail = "ANCHORED_RECOVERY_EXCEPTION (contract v3, DEF-033): journal RECOVERY_NOT_OBSERVED over [removed, verdict), " +
		"explained by affected calls inside the established EFFECT phase only; harness RECOVERY phase anchored at EFFECT_END established RECOVERED, " +
		"its recorded confirmation over [recovery start, after the verdict) clean, the crashed pod terminated and its single replacement Ready, " +
		"never restarted, up and serving successful (2xx) traffic in the judged recovery window"
	QueueDrainPassDetail = "QUEUE_DRAIN (contract v3): the queue depth over the harness recovery window exceeded its bound only before " +
		"removal + queue_drain.drain_seconds, drained monotonically above the bound (Q01-QUEUE-DRAIN), and is within the bound over QJ"
)

// q01Order is the Q01 emission order (factory/q01/evaluate.go); a verdict
// may stop early, so its checks are an ordered subset.
var q01Order = []string{"Q01-TOL", "Q01-ID", "Q01-CAPTURE", "Q01-APPLY", "Q01-REMOVE", "Q01-RECOVERY", "Q01-DISPOSITION",
	"Q01-WINDOWS", "Q01-GATE-A-GAP", "Q01-TELEMETRY", "Q01-BASELINE", "Q01-PRE-INJECTION", "Q01-RECOVERY-WINDOW",
	"Q01-QUEUE-DRAIN", "Q01-POST-RECOVERY", "Q01-EFFECT", "Q01-FAMILY-RECOVERY"}

// q01Statuses is the status set each check can produce, per check id.
var q01Statuses = map[string]string{
	"Q01-TOL": "PFM", "Q01-ID": "PFM", "Q01-CAPTURE": "PM", "Q01-APPLY": "PF", "Q01-REMOVE": "PF", "Q01-RECOVERY": "PF",
	"Q01-DISPOSITION": "PF", "Q01-WINDOWS": "PFM", "Q01-GATE-A-GAP": "PFM", "Q01-TELEMETRY": "PFM", "Q01-BASELINE": "PFM",
	"Q01-PRE-INJECTION": "PFM", "Q01-RECOVERY-WINDOW": "PM", "Q01-QUEUE-DRAIN": "PFMN", "Q01-POST-RECOVERY": "PFM",
	"Q01-EFFECT": "PFM", "Q01-FAMILY-RECOVERY": "PFM",
}

var statusLetter = map[string]string{StatusPass: "P", StatusFail: "F", StatusMissing: "M", StatusNotApplicable: "N"}

// q01cHypotheses maps each q01c hypothesis to its gating checks
// (factory/compound/hypotheses.go).
var q01cHypotheses = []struct {
	ID     string
	Checks []string
}{
	{"H-VALID", []string{"Q01C-TOL", "Q01C-ID", "Q01C-TOPOLOGY", "Q01C-NOCASCADE", "Q01C-GATE-A", "Q01C-GATE-A-GAP", "Q01C-DISPOSITION",
		"Q01C-CAPTURE", "Q01C-WINDOWS", "Q01C-TELEMETRY", "Q01C-BASELINE", "Q01C-PRE-INJECTION"}},
	{"H-ACT", []string{"Q01C-APPLY-A", "Q01C-APPLY-B", "Q01C-REMOVE-A", "Q01C-REMOVE-B", "Q01C-READS"}},
	{"H-OVL", []string{"Q01C-OVERLAP"}},
	{"H-A", []string{"Q01C-EFFECT-A"}},
	{"H-B", []string{"Q01C-EFFECT-B"}},
	{"H-DIST", []string{"Q01C-DISTINCT"}},
	{"H-P", []string{"Q01C-PROPAGATION"}},
	{"H-UF", []string{"Q01C-USER-FACING"}},
	{"H-R", []string{"Q01C-RECOVERY-A", "Q01C-RECOVERY-B", "Q01C-DRAIN", "Q01C-RECOVERY-WINDOW", "Q01C-POST-RECOVERY",
		"Q01C-FAMILY-RECOVERY-A", "Q01C-FAMILY-RECOVERY-B", "Q01C-POST-READS"}},
}

// Q01Check is one judged property as recorded.
type Q01Check struct {
	ID     string             `json:"id"`
	Status string             `json:"status"`
	Detail string             `json:"detail,omitempty"`
	Values map[string]float64 `json:"values,omitempty"`
}

// q01Verdict mirrors q01.Verdict.
type q01Verdict struct {
	Schema           string     `json:"schema"`
	Contract         string     `json:"contract"`
	Outcome          string     `json:"outcome"`
	EpisodeID        string     `json:"episode_id"`
	ActuatorID       string     `json:"actuator_id"`
	TolerancesSHA256 string     `json:"tolerances_sha256"`
	Checks           []Q01Check `json:"checks"`
	Reasons          []string   `json:"reasons"`
}

// q01cVerdict mirrors q01c.Verdict.
type q01cVerdict struct {
	Schema           string            `json:"schema"`
	Contract         string            `json:"contract"`
	Outcome          string            `json:"outcome"`
	Scenario         string            `json:"scenario"`
	EpisodeID        string            `json:"episode_id"`
	Actuators        []string          `json:"actuators"`
	TolerancesSHA256 string            `json:"tolerances_sha256"`
	DependencySHA256 string            `json:"dependency_sha256"`
	Hypotheses       map[string]string `json:"hypotheses"`
	Checks           []Q01Check        `json:"checks"`
	Reasons          []string          `json:"reasons"`
}

// Q01 is a verified verdict as recorded. Nothing in it is recomputed: the
// outcome, checks and reasons are the producer's own, and the record is
// refused (E_Q01_INCONSISTENT) when they contradict each other.
type Q01 struct {
	Schema           string     `json:"schema"`
	Contract         string     `json:"contract"`
	Outcome          string     `json:"outcome"`
	EpisodeID        string     `json:"episode_id"`
	ActuatorID       string     `json:"actuator_id,omitempty"`
	TolerancesSHA256 string     `json:"tolerances_sha256"`
	Checks           []Q01Check `json:"checks"`
	Reasons          []string   `json:"reasons"`
	// Fallback is true for a recorded "not evaluated" / "not serialisable"
	// verdict (checks: []).
	Fallback bool `json:"fallback"`
	// Exceptions names the v3 exceptions the recorded checks used.
	Exceptions []string `json:"exceptions"`
	// Compound is set for a q01c verdict.
	Compound *Q01Compound `json:"compound,omitempty"`
	SHA256   string       `json:"verdict_sha256"`
}

// Q01Compound holds the q01c-only fields (absent in the unlinked fallback).
type Q01Compound struct {
	Scenario         string            `json:"scenario"`
	Actuators        []string          `json:"actuators,omitempty"`
	DependencySHA256 string            `json:"dependency_sha256,omitempty"`
	Hypotheses       map[string]string `json:"hypotheses,omitempty"`
}

// DecodeQ01 parses a Q01-VERDICT.json (Q01 v1/v2/v3 or q01c v1) and
// checks it against its own contract version.
func DecodeQ01(raw []byte) (Q01, error) {
	var head struct {
		Schema   string `json:"schema"`
		Contract string `json:"contract"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return Q01{}, refuse("q01", EInvalidRecord, "%v", err)
	}
	if head.Contract == Q01CContract {
		return decodeQ01C(raw)
	}
	want := map[string]string{Q01ContractV1: Q01VerdictV1, Q01ContractV2: Q01VerdictV2, Q01ContractV3: Q01VerdictV3}[head.Contract]
	if want == "" || head.Schema != want {
		return Q01{}, refuse("q01", EUnsupportedSchema, "contract %q / schema %q", head.Contract, head.Schema)
	}
	var v q01Verdict
	if err := strict("q01", raw, &v); err != nil {
		return Q01{}, err
	}
	if v.Checks == nil || v.Reasons == nil {
		return Q01{}, refuse("q01", EInvalidRecord, "checks and reasons must be lists")
	}
	if !bytes.Equal(goIndent(v), raw) {
		return Q01{}, refuse("q01", ENonCanonical, "verdict bytes are not the producer's encoding")
	}
	q := Q01{Schema: v.Schema, Contract: v.Contract, Outcome: v.Outcome, EpisodeID: v.EpisodeID, ActuatorID: v.ActuatorID,
		TolerancesSHA256: v.TolerancesSHA256, Checks: v.Checks, Reasons: v.Reasons, Exceptions: []string{}, SHA256: SHA256Hex(raw)}
	if err := q.checkQ01(); err != nil {
		return Q01{}, err
	}

	return q, nil
}

func inconsistent(format string, args ...any) error {
	return refuse("q01", EQ01Inconsistent, format, args...)
}

func (q *Q01) checkQ01() error {
	if !map[string]bool{Q01Pass: true, Q01Inconclusive: true, Q01Reject: true}[q.Outcome] {
		return inconsistent("outcome %q", q.Outcome)
	}
	if !sha256Pattern.MatchString(q.TolerancesSHA256) {
		return refuse("q01", EInvalidRecord, "tolerances_sha256")
	}
	if len(q.Checks) == 0 {
		// recorded fallback: never judged, never PASS
		q.Fallback = true
		if q.Outcome != Q01Inconclusive || len(q.Reasons) != 1 ||
			!(strings.HasPrefix(q.Reasons[0], "Q01 not evaluated: ") || strings.HasPrefix(q.Reasons[0], "Q01 verdict not serialisable: ")) {
			return inconsistent("a verdict without checks must be the INCONCLUSIVE fallback with its one reason")
		}

		return nil
	}
	if q.ActuatorID == "" {
		return inconsistent("an evaluated verdict names its actuator")
	}
	version := q.Contract
	rank := map[string]int{}
	for i, id := range q01Order {
		rank[id] = i
	}
	seen := map[string]bool{}
	last := -1
	fail, miss := false, false
	var reasons []string
	for i, c := range q.Checks {
		r, known := rank[c.ID]
		if !known {
			return inconsistent("unknown check %q", c.ID)
		}
		if c.ID == "Q01-RECOVERY-WINDOW" && version == Q01ContractV1 || c.ID == "Q01-QUEUE-DRAIN" && version != Q01ContractV3 {
			return inconsistent("check %s does not exist in %s", c.ID, version)
		}
		if seen[c.ID] {
			return inconsistent("check %s recorded twice", c.ID)
		}
		seen[c.ID] = true
		if c.ID == "Q01-QUEUE-DRAIN" {
			// emitted immediately before the check that triggered it
			if i+1 >= len(q.Checks) || (q.Checks[i+1].ID != "Q01-POST-RECOVERY" && q.Checks[i+1].ID != "Q01-FAMILY-RECOVERY") {
				return inconsistent("Q01-QUEUE-DRAIN is not followed by the check that triggered it")
			}
		} else {
			if r < last {
				return inconsistent("check %s out of emission order", c.ID)
			}
			last = r
		}
		letter, ok := statusLetter[c.Status]
		if !ok || !strings.Contains(q01Statuses[c.ID], letter) {
			return inconsistent("check %s cannot have status %q", c.ID, c.Status)
		}
		if c.Status == StatusNotApplicable && version != Q01ContractV3 {
			return inconsistent("NOT_APPLICABLE does not exist in %s", version)
		}
		switch c.Status {
		case StatusFail:
			fail = true
		case StatusMissing:
			miss = true
		}
		if c.Status != StatusPass {
			reasons = append(reasons, fmt.Sprintf("%s %s: %s", c.ID, c.Status, c.Detail))
		}
		if c.Status == StatusPass && version == Q01ContractV3 {
			switch {
			case c.ID == "Q01-RECOVERY" && c.Detail == AnchoredRecoveryPassDetail:
				q.Exceptions = append(q.Exceptions, "ANCHORED_RECOVERY_EXCEPTION")
			case c.ID == "Q01-POST-RECOVERY" && c.Detail == QueueDrainPassDetail:
				q.Exceptions = append(q.Exceptions, "QUEUE_DRAIN")
			}
		}
	}
	want := Q01Pass
	switch {
	case fail:
		want = Q01Reject
	case miss:
		want = Q01Inconclusive
	}
	if q.Outcome != want {
		return inconsistent("recorded outcome %s contradicts its checks (%s)", q.Outcome, want)
	}
	if reasons == nil {
		reasons = []string{}
	}
	if strings.Join(reasons, "\x00") != strings.Join(q.Reasons, "\x00") {
		return inconsistent("recorded reasons do not list exactly the non-PASS checks")
	}

	return nil
}

func decodeQ01C(raw []byte) (Q01, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return Q01{}, refuse("q01c", EInvalidRecord, "%v", err)
	}
	_, hasHyp := probe["hypotheses"]
	if !hasHyp {
		return decodeQ01CUnlinked(raw)
	}
	var v q01cVerdict
	if err := strict("q01c", raw, &v); err != nil {
		return Q01{}, err
	}
	if v.Schema != Q01CVerdictV1 {
		return Q01{}, refuse("q01c", EUnsupportedSchema, "schema %q", v.Schema)
	}
	if !bytes.Equal(goIndent(v), raw) {
		return Q01{}, refuse("q01c", ENonCanonical, "verdict bytes are not the producer's encoding")
	}
	q := Q01{Schema: v.Schema, Contract: v.Contract, Outcome: v.Outcome, EpisodeID: v.EpisodeID, TolerancesSHA256: v.TolerancesSHA256,
		Checks: v.Checks, Reasons: v.Reasons, Exceptions: []string{}, SHA256: SHA256Hex(raw),
		Compound: &Q01Compound{Scenario: v.Scenario, Actuators: v.Actuators, DependencySHA256: v.DependencySHA256, Hypotheses: v.Hypotheses}}
	if v.Checks == nil || v.Reasons == nil || len(v.Actuators) != 2 {
		return Q01{}, refuse("q01c", EInvalidRecord, "checks, reasons and two actuators are required")
	}
	// worst status per id; hypotheses and outcome must follow from them
	rankOf := func(s string) int {
		switch s {
		case StatusPass:
			return 0
		case StatusFail:
			return 2
		}

		return 1
	}
	worst := map[string]string{}
	known := map[string]bool{"Q01C-INTERNAL": true}
	for _, h := range q01cHypotheses {
		for _, c := range h.Checks {
			known[c] = true
		}
	}
	anyFail, anyNonPass := false, false
	for _, c := range v.Checks {
		if !known[c.ID] {
			return Q01{}, inconsistent("unknown q01c check %q", c.ID)
		}
		if c.Status != StatusPass && c.Status != StatusFail && c.Status != StatusMissing {
			return Q01{}, inconsistent("q01c check %s cannot have status %q", c.ID, c.Status)
		}
		if w, ok := worst[c.ID]; !ok || rankOf(c.Status) > rankOf(w) {
			worst[c.ID] = c.Status
		}
		anyFail = anyFail || c.Status == StatusFail
		anyNonPass = anyNonPass || c.Status != StatusPass
		if c.Status != StatusPass && !contains(v.Reasons, fmt.Sprintf("%s %s: %s", c.ID, c.Status, c.Detail)) {
			return Q01{}, inconsistent("non-PASS check %s has no recorded reason", c.ID)
		}
	}
	absent := false
	for _, h := range q01cHypotheses {
		want := StatusPass
		for _, c := range h.Checks {
			s, ok := worst[c]
			switch {
			case !ok:
				absent = true
				if want != StatusFail {
					want = StatusMissing
				}
			case s == StatusFail:
				want = StatusFail
			case s != StatusPass && want != StatusFail:
				want = StatusMissing
			}
		}
		if v.Hypotheses[h.ID] != want {
			return Q01{}, inconsistent("hypothesis %s recorded %q, its checks give %s", h.ID, v.Hypotheses[h.ID], want)
		}
	}
	if len(v.Hypotheses) != len(q01cHypotheses) {
		return Q01{}, inconsistent("hypotheses are not exactly the pre-registered set")
	}
	want := Q01Pass
	switch {
	case anyFail:
		want = Q01Reject
	case anyNonPass || absent:
		want = Q01Inconclusive
	}
	if v.Outcome != want {
		return Q01{}, inconsistent("recorded q01c outcome %s contradicts its checks (%s)", v.Outcome, want)
	}

	return q, nil
}

// decodeQ01CUnlinked accepts the q01c "not evaluated" fallback, which is a
// map marshalled with sorted keys and without the compound fields.
func decodeQ01CUnlinked(raw []byte) (Q01, error) {
	if err := keys("q01c", raw, []string{"checks", "contract", "episode_id", "outcome", "reasons", "scenario", "schema", "tolerances_sha256"}, nil); err != nil {
		return Q01{}, err
	}
	var v struct {
		Checks           []Q01Check `json:"checks"`
		Contract         string     `json:"contract"`
		EpisodeID        string     `json:"episode_id"`
		Outcome          string     `json:"outcome"`
		Reasons          []string   `json:"reasons"`
		Scenario         string     `json:"scenario"`
		Schema           string     `json:"schema"`
		TolerancesSHA256 string     `json:"tolerances_sha256"`
	}
	if err := strict("q01c", raw, &v); err != nil {
		return Q01{}, err
	}
	if v.Schema != Q01CVerdictV1 {
		return Q01{}, refuse("q01c", EUnsupportedSchema, "schema %q", v.Schema)
	}
	if !bytes.Equal(goIndent(v), raw) {
		return Q01{}, refuse("q01c", ENonCanonical, "fallback bytes are not the producer's encoding")
	}
	if len(v.Checks) != 0 || v.Outcome != Q01Inconclusive || len(v.Reasons) != 1 ||
		!(strings.HasPrefix(v.Reasons[0], "q01c not evaluated: ") || strings.HasPrefix(v.Reasons[0], "q01c verdict not serialisable: ")) {
		return Q01{}, inconsistent("a q01c verdict without hypotheses must be the INCONCLUSIVE fallback")
	}

	return Q01{Schema: v.Schema, Contract: v.Contract, Outcome: v.Outcome, EpisodeID: v.EpisodeID, TolerancesSHA256: v.TolerancesSHA256,
		Checks: []Q01Check{}, Reasons: v.Reasons, Fallback: true, Exceptions: []string{}, SHA256: SHA256Hex(raw),
		Compound: &Q01Compound{Scenario: v.Scenario}}, nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}

	return false
}

// NotPass lists (id, status) of every non-PASS check in recorded order, as
// CASE-RESULT's q01.not_pass records it.
func (q Q01) NotPass() [][2]string {
	out := [][2]string{}
	for _, c := range q.Checks {
		if c.Status != StatusPass {
			out = append(out, [2]string{c.ID, c.Status})
		}
	}

	return out
}

// CheckIDs returns the sorted distinct check ids (display helper).
func (q Q01) CheckIDs() []string {
	set := map[string]bool{}
	for _, c := range q.Checks {
		set[c.ID] = true
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)

	return out
}
