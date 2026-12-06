package compound

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

// StatusPreregistered is the only accepted record status (as q01).
const StatusPreregistered = quiescence.StatusPreregistered

// Tolerances is the human pre-registered q01c record
// (arena.d9.q01c-tolerances.v1). Its blocks reuse the q01 types, so every
// reused value has the signed records' own schema and meaning. Validate
// refuses any value that is not exactly the signed single-family value it
// reuses, and any derived value that does not follow its pre-registered
// derivation: the record cannot be tuned, looser or tighter.
type Tolerances struct {
	Schema            string `json:"schema"`
	Contract          string `json:"contract"`
	Status            string `json:"status"`
	PreregisteredBy   string `json:"preregistered_by"`
	PreregisteredAt   string `json:"preregistered_at"`
	CampaignID        string `json:"campaign_id"`
	ClusterUID        string `json:"cluster_uid"`
	BaselineReference string `json:"baseline_reference"`
	Scenario          string `json:"scenario"`

	// Reused unchanged from the signed C13 Q01 v3 record (identical in the
	// signed C12 v2 record).
	Telemetry           quiescence.TelemetryTolerances `json:"telemetry"`
	Timing              quiescence.TimingTolerances    `json:"timing"`
	Baseline            quiescence.BaselineTolerances  `json:"baseline"`
	PreInjection        quiescence.Stationarity        `json:"pre_injection"`
	PostRecovery        quiescence.Stationarity        `json:"post_recovery"`
	RecoveryObservation quiescence.RecoveryObservation `json:"recovery_observation"`
	// AnchoredMember is v3's anchored_recovery, applied to member B.
	AnchoredMember quiescence.AnchoredRecovery `json:"anchored_member"`
	// MemberA / MemberB are v3's families.F-SERVICE-LATENCY /
	// families.F-POD-CRASH, with the actuator named.
	MemberA Member `json:"member_a"`
	MemberB Member `json:"member_b"`

	// Compound holds the values that are not a single-family block; each is
	// derived (Validate enforces the derivation).
	Compound CompoundTolerances `json:"compound"`

	// Sources pins the records the values come from; Provenance gives every
	// value's source, rule and classification.
	Sources    []Source              `json:"sources"`
	Provenance map[string]Provenance `json:"provenance"`
}

// Member is one compound member's family block.
type Member struct {
	Actuator     string                 `json:"actuator"`
	EffectWindow quiescence.Window      `json:"effect_window"`
	Effect       []quiescence.Criterion `json:"effect"`
	Recovery     []quiescence.Criterion `json:"recovery"`
}

// CompoundTolerances are the derived compound values.
type CompoundTolerances struct {
	Schedule Schedule `json:"schedule"`
	// RecoveryGraceSeconds is the v6 CompoundTiming.RecoveryGrace (design
	// Q2 / operator decision a92d4c40): journal recovery_deadline - deadline.
	RecoveryGraceSeconds float64 `json:"recovery_grace_seconds"`
	// CallerLatencyP95DeltaS is H-A's caller-side threshold: member A's own
	// effect threshold, applied to X's callers' call slots to X.
	CallerLatencyP95DeltaS float64 `json:"caller_latency_p95_delta_s"`
	// Propagation is H-P's excess rule; UserFacing H-UF's.
	Propagation Excess     `json:"propagation"`
	UserFacing  UserFacing `json:"user_facing"`
}

// Schedule is DC-1's pre-registered application schedule, seconds after the
// episode window start (SCENARIO-DC1 timing table; AUTHORITY-REV4 a_apply_s,
// b_apply_s, ttl_s). q01c uses it only as lower bounds on the sealed
// instants (the schedule was not compressed).
type Schedule struct {
	AApplySeconds float64 `json:"a_apply_seconds"`
	BApplySeconds float64 `json:"b_apply_seconds"`
	TTLSeconds    float64 `json:"ttl_seconds"`
}

// Excess is the zero-reference excess rule of an error count: over the
// judged window at least MinCount failures and a failure ratio above the
// reference's by more than MinRatioExcess, with a reference of exactly zero
// failures on the same series (otherwise the excess is not attributable:
// MISSING).
type Excess struct {
	MinCount       int     `json:"min_count"`
	MinRatioExcess float64 `json:"min_ratio_excess"`
}

// UserFacing is H-UF's rule at the front door: the latency arm OR the error
// arm.
type UserFacing struct {
	P95DeltaS float64 `json:"p95_delta_s"`
	Errors    Excess  `json:"errors"`
}

// Source is one pinned source record.
type Source struct {
	Role   string `json:"role"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Provenance is one value's source and classification.
type Provenance struct {
	// Kind is REUSED (the signed value, unchanged), DERIVED (computed from
	// reused values by Rule), FIRST_PRINCIPLES (a pre-registered rule with
	// no free number, stated in Rule) or SCOPE (an identity value of DC-1).
	Kind string `json:"kind"`
	// Class is OBSERVATION-LOGIC, EFFECT-STANDARD or IDENTITY.
	Class  string `json:"class"`
	Source string `json:"source"`
	Rule   string `json:"rule,omitempty"`
	// Review is true for every value or clause that is not a direct reuse:
	// the independent contract review must rule on it.
	Review bool `json:"flag_for_review"`
}

// Provenance kinds and classes.
const (
	KindReused          = "REUSED"
	KindDerived         = "DERIVED"
	KindFirstPrinciples = "FIRST_PRINCIPLES"
	KindScope           = "SCOPE"

	ClassObservation = "OBSERVATION-LOGIC"
	ClassEffect      = "EFFECT-STANDARD"
	ClassIdentity    = "IDENTITY"
)

// Pinned sources: the signed single-family records and the pre-registered
// compound documents every value derives from.
var PinnedSources = map[string]string{
	"Q01_V3_RECORD":         "14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5", // approved/C13/Q01-V3-TOLERANCES.json
	"Q01_V2_RECORD":         "ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b", // approved/C12/Q01-V2-TOLERANCES.json
	"SCENARIO":              "a720b41eae981fb13ea7ed5802490f3c681225f4fb2bcd6d112963be9469675e", // proposals/COMPOUND/SCENARIO-DC1.md
	"DESIGN":                "ad9fb93e41672b7301e2c9ae874c86c465d1e98d9b29efe7e80bad06625f19d1", // proposals/COMPOUND/design/REPORT.md
	"OPERATOR_DECISION":     "a92d4c40bdda308b22d6ba85b52e6b714ab944232705f286ca2c1d6cb2045db1", // go-inputs/OPERATOR-DECISION-COMPOUND-1.verbatim.json
	"OPERATOR_DELEGATION":   "75814c72d41f97032a91c0eefc8bb20d313b157739ed7c43274546481f866106", // go-inputs/OPERATOR-MESSAGE-C14-DELEGATED-LIVE.verbatim.md
	"SEALED_NOISE_EVIDENCE": "e0d62ea9a76970d849c48b8837faf2f4f724ae28e42d7088b60197e79a24f0b2", // arena/internal/factory/compound/testdata/NOISE-SEALED-E2.json (private; read by readTemplate)
}

// SignedV3 are the values of the signed C13 Q01 v3 record (sha256
// PinnedSources["Q01_V3_RECORD"]) that q01c reuses. A test re-reads the
// signed record and requires these to equal it.
var SignedV3 = struct {
	Telemetry           quiescence.TelemetryTolerances
	Timing              quiescence.TimingTolerances
	Baseline            quiescence.BaselineTolerances
	PreInjection        quiescence.Stationarity
	PostRecovery        quiescence.Stationarity
	RecoveryObservation quiescence.RecoveryObservation
	Anchored            quiescence.AnchoredRecovery
	Families            map[string]quiescence.FamilyThresholds
	BaselineReference   string
}{
	Telemetry: quiescence.TelemetryTolerances{MinSamples: 4, MaxGapSeconds: 15},
	Timing: quiescence.TimingTolerances{MinBaselineSeconds: 120, MinPreInjectionSeconds: 60, PreInjectionSeconds: 180, MinEffectSeconds: 20,
		MinRecoverySeconds: 20, MaxClockSkewSeconds: 1, MinGateAGapSeconds: 120},
	Baseline:            quiescence.BaselineTolerances{MaxNon2xxRatio: 0.05, MaxQueueDepth: 5, RequireTargetsUp: true, MinRequestsPerSec: 0.5},
	PreInjection:        quiescence.Stationarity{Non2xxAbsDelta: 0.005, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5, RequireTargetsUp: true},
	PostRecovery:        quiescence.Stationarity{Non2xxAbsDelta: 0.01, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5, RequireTargetsUp: true},
	RecoveryObservation: quiescence.RecoveryObservation{StartOffsetSeconds: 20},
	Anchored:            quiescence.AnchoredRecovery{Actuators: []string{ActuatorB}, MaxEffectAfterRemovalSeconds: 90, ConfirmationEvidence: quiescence.ConfirmationRecorded},
	Families: map[string]quiescence.FamilyThresholds{
		ActuatorA: {EffectWindow: quiescence.Window{From: quiescence.AnchorApplied, StartOffsetSeconds: 15, To: quiescence.AnchorCleared, EndOffsetSeconds: 0},
			Effect:   []quiescence.Criterion{{Metric: quiescence.MetricTargetP95DeltaS, Op: quiescence.OpAtLeast, Value: 0.24}},
			Recovery: []quiescence.Criterion{{Metric: quiescence.MetricTargetP95DeltaS, Op: quiescence.OpAtMost, Value: 0.1}}},
		ActuatorB: {EffectWindow: quiescence.Window{From: quiescence.AnchorApplied, StartOffsetSeconds: 0, To: quiescence.AnchorApplied, EndOffsetSeconds: 60},
			Effect:   []quiescence.Criterion{{Metric: quiescence.MetricTargetPodReplaced, Op: quiescence.OpAtLeast, Value: 1}},
			Recovery: []quiescence.Criterion{{Metric: quiescence.MetricTargetNon2xxDelta, Op: quiescence.OpAtMost, Value: 0.05}}},
	},
	BaselineReference: quiescence.BaselineReferenceEpisodeInternalV1,
}

// DC1Schedule is the pre-registered DC-1 schedule (SCENARIO-DC1: A [3,7)
// min, B [5,9) min, TTL 240 s each). It is the default compound spec
// schedule: an Inputs without a Schedule, and ParseTolerances, judge
// against it, so every DC-1 record and verdict is unchanged.
var DC1Schedule = Schedule{AApplySeconds: 180, BApplySeconds: 300, TTLSeconds: 240}

// ValidateSpec checks a compound spec schedule (V2 D2: the schedule comes
// from the compound spec, not the pinned DC-1 constant) against the
// structural causal_chain rule of arena/internal/episode/plan.go - B starts
// strictly after A and while A is still active, both TTLs positive - and
// against the record's reused timing: A is applied no earlier than the
// minimum baseline plus the minimum pre-injection segment (DC-1: 120 + 60
// = 180 s), and A is active at least the minimum effect window before B
// (its A-only read).
func (s Schedule) ValidateSpec(tm quiescence.TimingTolerances) error {
	var why []string
	finite := func(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }
	switch {
	case !finite(s.AApplySeconds) || !finite(s.BApplySeconds) || !finite(s.TTLSeconds) || s.TTLSeconds <= 0:
		why = append(why, fmt.Sprintf("a_apply %v / b_apply %v / ttl %v must be finite with ttl > 0", s.AApplySeconds, s.BApplySeconds, s.TTLSeconds))
	case s.BApplySeconds <= s.AApplySeconds:
		why = append(why, fmt.Sprintf("causal_chain: B at %v s does not start after its cause A at %v s", s.BApplySeconds, s.AApplySeconds))
	case s.BApplySeconds >= s.AApplySeconds+s.TTLSeconds:
		why = append(why, fmt.Sprintf("causal_chain: B at %v s starts after A has ended (%v s)", s.BApplySeconds, s.AApplySeconds+s.TTLSeconds))
	}
	if min := tm.MinBaselineSeconds + tm.MinPreInjectionSeconds; s.AApplySeconds < min {
		why = append(why, fmt.Sprintf("A at %v s leaves less than the minimum baseline + pre-injection %v s", s.AApplySeconds, min))
	}
	if s.BApplySeconds-s.AApplySeconds < tm.MinEffectSeconds {
		why = append(why, fmt.Sprintf("A-only %v s is shorter than the minimum effect window %v s", s.BApplySeconds-s.AApplySeconds, tm.MinEffectSeconds))
	}
	if len(why) > 0 {
		return fmt.Errorf("compound spec schedule %+v: %s", s, strings.Join(why, "; "))
	}

	return nil
}

// CompoundRecoveryGraceSeconds is the accepted Q2 default (O2, compound
// grace 5 min).
const CompoundRecoveryGraceSeconds = 300

// ProvenanceKeys are the record keys that must each carry a provenance
// entry (and no other key may).
var ProvenanceKeys = []string{
	"scenario", "baseline_reference", "telemetry", "timing", "baseline", "pre_injection", "post_recovery", "recovery_observation",
	"anchored_member", "member_a", "member_b",
	"compound.schedule", "compound.recovery_grace_seconds", "compound.caller_latency_p95_delta_s",
	"compound.propagation.min_count", "compound.propagation.min_ratio_excess",
	"compound.user_facing.p95_delta_s", "compound.user_facing.errors.min_count", "compound.user_facing.errors.min_ratio_excess",
}

var shaRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ParseTolerances decodes (unknown fields refused) and validates a record
// against the DC-1 spec schedule.
func ParseTolerances(raw []byte) (Tolerances, error) { return ParseTolerancesFor(raw, DC1Schedule) }

// ParseTolerancesFor decodes and validates a record whose compound schedule
// must be exactly the compound spec's schedule (itself ValidateSpec-valid).
func ParseTolerancesFor(raw []byte, spec Schedule) (Tolerances, error) {
	var t Tolerances
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return t, fmt.Errorf("q01c tolerances: %w", err)
	}
	if dec.More() {
		return t, fmt.Errorf("q01c tolerances: trailing data")
	}

	return t, t.ValidateFor(spec)
}

// Validate refuses an unsigned, unbound, tuned or incomplete record (DC-1
// spec schedule).
func (t Tolerances) Validate() error { return t.ValidateFor(DC1Schedule) }

// ValidateFor is Validate against the compound spec's schedule.
func (t Tolerances) ValidateFor(spec Schedule) error {
	var why []string
	bad := func(f string, a ...any) { why = append(why, fmt.Sprintf(f, a...)) }
	if t.Schema != TolerancesSchema || t.Contract != Contract {
		bad("schema %q / contract %q, want %s / %s", t.Schema, t.Contract, TolerancesSchema, Contract)
	}
	if t.Status != StatusPreregistered {
		bad("status %q: only a %s record (signed by a named human) is accepted", t.Status, StatusPreregistered)
	}
	if strings.TrimSpace(t.PreregisteredBy) == "" || strings.TrimSpace(t.PreregisteredBy) != t.PreregisteredBy || strings.Contains(strings.ToUpper(t.PreregisteredBy), "HUMAN") {
		bad("preregistered_by %q is not a named human", t.PreregisteredBy)
	}
	if at, err := time.Parse(time.RFC3339, t.PreregisteredAt); err != nil || at.IsZero() {
		bad("preregistered_at %q is not an RFC 3339 instant", t.PreregisteredAt)
	}
	if t.CampaignID == "" || t.ClusterUID == "" {
		bad("campaign_id and cluster_uid must bind the record to one campaign")
	}
	if t.Scenario != Scenario {
		bad("scenario %q: this contract judges only %s", t.Scenario, Scenario)
	}
	s := SignedV3
	eq := func(name string, got, want any) {
		if !reflect.DeepEqual(got, want) {
			bad("%s %+v is not the signed Q01 v3 value %+v (reused values are never changed, looser or tighter)", name, got, want)
		}
	}
	eq("baseline_reference", t.BaselineReference, s.BaselineReference)
	eq("telemetry", t.Telemetry, s.Telemetry)
	eq("timing", t.Timing, s.Timing)
	eq("baseline", t.Baseline, s.Baseline)
	eq("pre_injection", t.PreInjection, s.PreInjection)
	eq("post_recovery", t.PostRecovery, s.PostRecovery)
	eq("recovery_observation", t.RecoveryObservation, s.RecoveryObservation)
	eq("anchored_member", t.AnchoredMember, s.Anchored)
	for _, m := range []struct {
		name string
		got  Member
		id   string
	}{{"member_a", t.MemberA, ActuatorA}, {"member_b", t.MemberB, ActuatorB}} {
		if m.got.Actuator != m.id {
			bad("%s.actuator %q, want %s", m.name, m.got.Actuator, m.id)
			continue
		}
		f := s.Families[m.id]
		eq(m.name+".effect_window", m.got.EffectWindow, f.EffectWindow)
		eq(m.name+".effect", m.got.Effect, f.Effect)
		eq(m.name+".recovery", m.got.Recovery, f.Recovery)
	}
	c := t.Compound
	derive := func(name string, got, want float64, rule string) {
		if got != want || math.IsNaN(got) {
			bad("compound.%s %v is not its derivation %v (%s)", name, got, want, rule)
		}
	}
	if spec == DC1Schedule {
		if c.Schedule != DC1Schedule {
			bad("compound.schedule %+v is not the pre-registered DC-1 schedule %+v", c.Schedule, DC1Schedule)
		}
	} else if err := spec.ValidateSpec(t.Timing); err != nil {
		bad("%v", err)
	} else if c.Schedule != spec {
		bad("compound.schedule %+v is not the compound spec schedule %+v", c.Schedule, spec)
	}
	derive("recovery_grace_seconds", c.RecoveryGraceSeconds, CompoundRecoveryGraceSeconds, "the accepted Q2 default, compound grace 5 min")
	aEffect := math.NaN()
	if len(s.Families[ActuatorA].Effect) == 1 {
		aEffect = s.Families[ActuatorA].Effect[0].Value
	}
	derive("caller_latency_p95_delta_s", c.CallerLatencyP95DeltaS, aEffect, "member A's signed effect threshold target_http_p95_delta_s >= 0.24")
	derive("user_facing.p95_delta_s", c.UserFacing.P95DeltaS, aEffect, "member A's signed effect threshold target_http_p95_delta_s >= 0.24")
	for name, e := range map[string]Excess{"propagation": c.Propagation, "user_facing.errors": c.UserFacing.Errors} {
		if e.MinCount != 1 {
			bad("compound.%s.min_count %d is not 1 (the zero-reference rule: one failure on a series with none in the reference)", name, e.MinCount)
		}
		derive(name+".min_ratio_excess", e.MinRatioExcess, s.PreInjection.Non2xxAbsDelta, "pre_injection.non2xx_abs_delta, the signed largest non-2xx change still stationary")
	}
	roles := map[string]bool{}
	for _, src := range t.Sources {
		want, known := PinnedSources[src.Role]
		switch {
		case !known:
			bad("sources: unknown role %q", src.Role)
		case roles[src.Role]:
			bad("sources: role %q twice", src.Role)
		case !shaRE.MatchString(src.SHA256) || src.SHA256 != want:
			bad("sources: %s sha256 %q, pinned %q", src.Role, src.SHA256, want)
		case src.Path == "":
			bad("sources: %s has no path", src.Role)
		}
		roles[src.Role] = true
	}
	for role := range PinnedSources {
		if !roles[role] {
			bad("sources: %s missing", role)
		}
	}
	keys := map[string]bool{}
	for _, k := range ProvenanceKeys {
		keys[k] = true
		p, ok := t.Provenance[k]
		if !ok {
			bad("provenance: %s missing", k)
			continue
		}
		switch p.Kind {
		case KindReused, KindDerived, KindFirstPrinciples, KindScope:
		default:
			bad("provenance.%s.kind %q", k, p.Kind)
		}
		switch p.Class {
		case ClassObservation, ClassEffect, ClassIdentity:
		default:
			bad("provenance.%s.class %q", k, p.Class)
		}
		if p.Source == "" {
			bad("provenance.%s has no source", k)
		}
		if p.Kind != KindReused && !p.Review {
			bad("provenance.%s is %s but not flagged for the independent review", k, p.Kind)
		}
		if p.Kind != KindReused && p.Rule == "" {
			bad("provenance.%s is %s without its rule", k, p.Kind)
		}
	}
	extra := []string{}
	for k := range t.Provenance {
		if !keys[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		bad("provenance: unknown keys %v", extra)
	}
	if len(why) > 0 {
		return fmt.Errorf("q01c tolerances refused: %s", strings.Join(why, "; "))
	}

	return nil
}

// q01Stationarity is q01's stationarity block.
type q01Stationarity = quiescence.Stationarity
