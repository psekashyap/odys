package compound

// Contract arena.d9.q01c.v2: a generic N-member (N >= 2) compound episode,
// relationship independent or causal_chain, judged from a frozen Factory V2
// experiment contract (I4 odys.factory.v2.experiment-contract.v2) and the I7
// compound spec (odys.factory.v2.compound-spec.v1) it pins. It names no
// family, actuator or pair: everything comes from the contract, the spec and
// the governing q01 v4 tolerances record the contract pins by sha.
//
// Per member, the check semantics are q01 v4's, never re-implemented here:
// the member's own criteria, windows, telemetry, identity, freeze and
// recovery checks are quiescence.Evaluate run on a member view of the sealed stage
// (memberView: the dataset manifest restricted to the member's fault, every
// other file a read-only link to the sealed stage) under a member view of the
// record (the member's actuator family only, fault_count 1). q01c adds only
// what a single-fault evaluator cannot see:
//
//   - Q01C-CONTRACT / Q01C-SPEC / Q01C-RECORD: the bindings. A contract that
//     is not FROZEN / ADMITTED, whose stamp, scientific_sha256 or pin does
//     not verify, whose spec or record is not the one it pins, or whose
//     checks are not the record's criteria (same id, member, role, metric,
//     op, value, direction, alpha_allocated, n_required, inflation, guard,
//     on_fail) is not judged (MISSING): INCONCLUSIVE, never PASS.
//   - Q01C-ID: the stage's manifest lists exactly the members' faults.
//   - Q01C-TIMING: the realised schedule is the spec's (relative onsets,
//     durations, clear rule, observation window, within timing.tolerance_s);
//     causal_chain: each member applied strictly after the previous member's
//     application and before its removal (plan.go causal order).
//   - Q01C-ATTRIBUTION:<step>: the attribution rule the contract freezes per
//     member (members.by_step[step].planning.separation, compound_spec
//     attribution_plan): TARGET_DISJOINT is accepted only with the frozen
//     planning's closure result contaminated_by = [] (the plan's closure
//     proof; an additive spec alone is not enough);
//     TEMPORAL_ALONE requires the member's judged effect window, and its
//     judged recovery window, to overlap no other member's active interval
//     [applied, cleared + removal_guard_s]. A window that is not attributable
//     makes that member's checks of the window MISSING. NOT_SEPARABLE or an
//     undeclared separation: every check of the member is MISSING.
//   - episode-level stationarity: Q01-PRE-INJECTION gates only from the
//     first-applied member (its pre-injection window precedes every onset)
//     and Q01-POST-RECOVERY only from the last-cleared member (its judged
//     recovery window follows every removal). The other members' copies are
//     judged over windows that by construction contain another member's
//     fault: they are recorded, never gating (decided here, before any
//     outcome, for every compound alike). The record's stationarity checks
//     are judged once, in the first-applied member's view.
//   - Q01C-MULTIPLICITY:<family>: the contract's family_wise allocation
//     across members. bonferroni (the default): every check is judged by q01
//     at its design_alpha = family_alpha / m, m counting the family's checks
//     of every member (re-verified here). holm_stepdown: allowed only on a
//     family whose every check is a binomial_upper p-value test; the member
//     views judge at design_alpha (so that q01 reports each p-value) and q01c
//     applies the step-down over the family's p-values of all members, a
//     missing p-value ranking with p = 1 and stopping the step-down.
//   - compound_member_attribution checks (I10 compound_only): an event check,
//     PASS when every gating effect check of its member passes, FAIL when one
//     fails, otherwise MISSING. It spends no alpha of its own (its m share
//     only makes the other checks stricter).
//   - refused, fail-closed (MISSING): every other I10 compound_only metric
//     (compound_overlap_error_ratio_excess, compound_overlap_slow_fraction_excess,
//     compound_propagation_edge_error_ratio). Their I10 aggregation is a fixed
//     Wilson 95 % CI-disjointness rule, not a test at the check's
//     design_alpha, and q01 exports no binomial test primitive q01c could
//     reuse. A causal_chain therefore judges its declared propagation edges
//     as MISSING until both exist: a causal_chain episode is at best
//     INCONCLUSIVE today, never PASS.
//   - D-STAT-5a guard precedence (LEAD decision; I4 1.10): a MEASURED
//     pre-injection guard departure (a MISSING check whose detail starts
//     GUARD_DEPARTURE) downgrades SCIENTIFIC FAILs only. Baseline-window
//     guards are judged in every member view, so q01 v4 applies its own
//     scientificCheck classification to every member's checks; q01c
//     downgrades only the scientific checks it decides itself (Holm across
//     members, compound_member_attribution). Integrity FAILs (ID, FREEZE,
//     TOL, APPLY / REMOVE, DISPOSITION, TELEMETRY, WINDOWS, and q01c's
//     bindings, TIMING, ATTRIBUTION) always stand. A pre_injection-window
//     guard is refused in a compound. An unmeasured guard is never a
//     departure.
//   - namespace scope (review MAJOR-3): a criterion whose I10 series is not
//     the member's own target / slot / queue / pod (memberScoped) is MISSING
//     whenever its window overlaps another member's fault, whatever the
//     separation: another member's effect could otherwise pass it.
//
// Outcome: any FAIL is REJECT; otherwise any MISSING is INCONCLUSIVE;
// otherwise PASS.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

// Identities of contract arena.d9.q01c.v2.
const (
	ContractGeneric      = "arena.d9.q01c.v2"
	VerdictSchemaGeneric = "arena.d9.q01c-verdict.v2"
	// ExperimentContractSchema / CompoundSpecSchema are I4 / I7.
	ExperimentContractSchema = "odys.factory.v2.experiment-contract.v2"
	CompoundSpecSchema       = "odys.factory.v2.compound-spec.v1"

	RelationshipIndependent = "independent"
	RelationshipCausalChain = "causal_chain"

	SeparationTargetDisjoint = "TARGET_DISJOINT"
	SeparationTemporalAlone  = "TEMPORAL_ALONE"

	// GuardDeparturePrefix is the detail prefix of a measured guard departure.
	GuardDeparturePrefix = "GUARD_DEPARTURE"
)

// I10 compound_only metrics.
const (
	MetricMemberAttribution = quiescence.MetricCompoundMemberAttribution
)

// unsupportedCompound are the I10 compound_only metrics this contract refuses.
var unsupportedCompound = map[string]string{
	quiescence.MetricCompoundOverlapErrorExcess: "I10 aggregation is a fixed Wilson 95 % CI-disjointness rule, not a test at the check's design_alpha",
	quiescence.MetricCompoundOverlapSlowExcess:  "I10 aggregation is a fixed Wilson 95 % CI-disjointness rule, not a test at the check's design_alpha",
	quiescence.MetricCompoundPropagationEdge:    "no exported q01 binomial test to judge the edge's OVERLAP vs baseline failed-call ratio at design_alpha",
}

// memberScoped are the I10 metrics measured on the member's own target, slot, queue or pod (I10 series target | slot |
// queue | pod; pinned against the catalogue by TestQ01CGenericMemberScopedIsI10). Every other metric (namespace, edge,
// system, ...) also sees the other members' effects: under any separation such a criterion is judged only on a window no
// other member's fault overlaps (review MAJOR-3), otherwise it is MISSING.
var memberScoped = map[string]bool{
	"binomial_fraction_consistency": true, "latency_exceedance_fraction": true, "target_http_p95_delta_s": true, "target_http_p95_ratio": true,
	"target_non2xx_exact_binomial": true, "target_non2xx_ratio_delta": true,
	"slot_datastore_p95_delta_s": true, "slot_datastore_slow_fraction": true, "slot_lock_timeout_rate": true, "slot_lock_wait_fraction": true,
	"slot_op_rate_ratio":   true,
	"baseline_queue_level": true, "kafka_offset_lag_growth": true, "kafka_position_advance": true, "queue_arrival_count": true,
	"queue_redelivered_total": true, "slot_queue_arrival_rate": true, "slot_queue_consume_rate_ratio": true, "slot_queue_depth_growth": true,
	"slot_queue_growth_rate": true, "slot_queue_handler_mean_s": true,
	"target_pod_replaced": true, "target_readiness_gap_s": true,
}

// guardWindow is a gate_a_departure.v1 tolerance_ref's window (baseline | pre_injection; "" when absent).
func guardWindow(ref string) string {
	for _, p := range strings.Split(ref, " ") {
		if v, ok := strings.CutPrefix(p, "window="); ok {
			return v
		}
	}

	return ""
}

// CompoundInputs is everything q01c judges for one generic compound slot.
type CompoundInputs struct {
	// StageDir is the compound episode's sealed stage (run/, prometheus-export/, gate-a/): one
	// dataset manifest listing every member's fault and one journal record per fault.
	StageDir   string
	EpisodeID  string
	Seed       int64
	CampaignID string
	ClusterUID string
	// GateAEnd is the ledgered Gate-A end (quiescence.Input.GateAEnd).
	GateAEnd       time.Time
	QueuesDeclared bool
	// Contract is the frozen I4 contract's bytes; ContractSHA256 pins its scientific_sha256.
	Contract       []byte
	ContractSHA256 string
	// Spec is the I7 compound spec the contract's members.compound_spec pins (by content_sha256).
	Spec []byte
	// Tolerances is the q01 v4 record the contract's acceptance.tolerances pins (sha256 of the bytes).
	Tolerances []byte
	// ScratchDir holds the member views while they are judged (never the sealed stage); "" is os.TempDir().
	ScratchDir string
}

// MemberResult is one member's q01 v4 judgement and how q01c used it.
type MemberResult struct {
	Step       string `json:"step"`
	Actuator   string `json:"actuator"`
	Separation string `json:"separation"`
	// Q01Outcome is the member view's own q01 outcome (recorded; the compound decides from Checks).
	Q01Outcome string `json:"q01_outcome"`
	// Checks are the member's gating checks after the compound rules (attribution, multiplicity, guard precedence).
	Checks []Check `json:"checks"`
	// NotGating are the member view's checks this contract records but does not gate on, with the reason.
	NotGating map[string]string `json:"not_gating,omitempty"`
}

// CompoundVerdict is the arena.d9.q01c.v2 decision.
type CompoundVerdict struct {
	Schema           string         `json:"schema"`
	Contract         string         `json:"contract"`
	Outcome          string         `json:"outcome"`
	EpisodeID        string         `json:"episode_id"`
	Relationship     string         `json:"relationship"`
	ContractSHA256   string         `json:"contract_sha256"`
	SpecSHA256       string         `json:"spec_sha256"`
	TolerancesSHA256 string         `json:"tolerances_sha256"`
	Members          []MemberResult `json:"members"`
	// Checks are the compound-level checks (bindings, identity, timing, attribution, multiplicity, compound metrics).
	Checks  []Check  `json:"checks"`
	Reasons []string `json:"reasons"`
}

// Established reports a q01c v2 PASS.
func (v CompoundVerdict) Established() bool { return v.Outcome == OutcomePass }

// ---------------------------------------------------------------- bindings

type i4Check struct {
	ID        string  `json:"id"`
	Role      string  `json:"role"`
	Member    *string `json:"member"`
	Metric    string  `json:"metric"`
	H0        string  `json:"h0"`
	H1        string  `json:"h1"`
	Direction string  `json:"direction"`
	Criterion struct {
		Op    string  `json:"op"`
		Value float64 `json:"value"`
		Unit  string  `json:"unit"`
	} `json:"criterion"`
	Alpha struct {
		HolmFamily  string  `json:"holm_family"`
		FamilyAlpha float64 `json:"family_alpha"`
		M           int     `json:"m"`
		DesignAlpha float64 `json:"design_alpha"`
		RankRule    string  `json:"rank_rule"`
	} `json:"alpha_allocated"`
	NRequired struct {
		Value   int64  `json:"value"`
		Unit    string `json:"unit"`
		Formula string `json:"formula"`
	} `json:"n_required"`
	NEffectiveRule struct {
		Method    string  `json:"method"`
		Formula   string  `json:"formula"`
		Inflation float64 `json:"inflation"`
	} `json:"n_effective_rule"`
	Guard  bool   `json:"guard"`
	OnFail string `json:"on_fail"`
	// ToleranceRef binds a guard's gate_a_departure.v1 parameters (and must equal the record's).
	ToleranceRef string `json:"tolerance_ref"`
	// The rest of the closed I4 CHECK shape: decoded (strictly), not judged here.
	Power               json.RawMessage `json:"power"`
	MdeRef              json.RawMessage `json:"mde_ref"`
	HistogramResolution json.RawMessage `json:"histogram_resolution"`
	DispositionRules    json.RawMessage `json:"disposition_rules"`
	Notes               json.RawMessage `json:"notes"`
}

func (k i4Check) member() string {
	if k.Member == nil {
		return ""
	}

	return *k.Member
}

type i4Member struct {
	Family   string `json:"family"`
	Actuator string `json:"actuator"`
	Target   struct {
		Service string  `json:"service"`
		Slot    *string `json:"slot"`
	} `json:"target"`
	FaultRequirements json.RawMessage `json:"fault_requirements"`
	DerivationInput   json.RawMessage `json:"derivation_input"`
	// Planning is I4 1.10's typed planning {actuator_params?, schedule?} plus compound.py's keys (closed here: an unknown
	// planning key is refused).
	Planning struct {
		Separation     string          `json:"separation"`
		RemovalGuardS  *float64        `json:"removal_guard_s"`
		ContaminatedBy *[]string       `json:"contaminated_by"`
		Schedule       json.RawMessage `json:"schedule"`
		ActuatorParams json.RawMessage `json:"actuator_params"`
		Signal         json.RawMessage `json:"signal"`
		JudgedWindowS  json.RawMessage `json:"judged_window_s"`
		EffectWindowS  json.RawMessage `json:"effect_window_s"`
		Measures       json.RawMessage `json:"measures"`
	} `json:"planning"`
}

// i4Top is the contract's top level, decoded leniently (I4 keeps contract_builder's open v1 sections); the sections q01c
// binds (scope, acceptance, members) are decoded strictly into i4Contract.
type i4Top struct {
	Schema           string          `json:"schema"`
	Status           string          `json:"status"`
	FreezeAt         string          `json:"freeze_at"`
	ScientificSHA256 string          `json:"scientific_sha256"`
	Scope            json.RawMessage `json:"scope"`
	Acceptance       json.RawMessage `json:"acceptance"`
	Members          json.RawMessage `json:"members"`
}

type i4Scope struct {
	Relationship      string          `json:"relationship"`
	Families          []string        `json:"families"`
	Regime            json.RawMessage `json:"regime"`
	ProfileID         json.RawMessage `json:"profile_id"`
	EnvironmentSHA256 json.RawMessage `json:"environment_sha256"`
	WorldProfile      json.RawMessage `json:"world_profile"`
}

type i4Acceptance struct {
	Tolerances struct {
		SHA256           string `json:"sha256"`
		Schema           string `json:"schema"`
		DerivationSHA256 string `json:"derivation_sha256"`
		PolicySHA256     string `json:"policy_sha256"`
		Path             string `json:"path"`
	} `json:"tolerances"`
	MetricCatalogue json.RawMessage `json:"metric_catalogue"`
	FamilyWise      struct {
		Method     string  `json:"method"`
		Alpha      float64 `json:"alpha"`
		Controlled string  `json:"controlled"`
	} `json:"family_wise"`
	Checks []i4Check `json:"checks"`
}

type i4Members struct {
	CompoundSpec *struct {
		Schema string `json:"schema"`
		SHA256 string `json:"sha256"`
		ID     string `json:"id"`
		Path   string `json:"path"`
	} `json:"compound_spec"`
	ByStep map[string]i4Member `json:"by_step"`
}

type i4Contract struct {
	Schema           string
	Status           string
	FreezeAt         string
	ScientificSHA256 string
	Scope            i4Scope
	Acceptance       i4Acceptance
	Members          i4Members
}

// strictJSON decodes raw into v, refusing unknown fields and trailing data; numbers inside any interface value stay
// json.Number (no integer -> float64 round trip).
func strictJSON(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.More() {
		return fmt.Errorf("trailing data after the JSON value")
	}

	return nil
}

// numberJSON decodes raw into v keeping every number a json.Number (lenient on fields).
func numberJSON(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()

	return d.Decode(v)
}

func decodeContract(raw []byte) (i4Contract, error) {
	var top i4Top
	var c i4Contract
	if err := json.Unmarshal(raw, &top); err != nil {
		return c, err
	}
	c.Schema, c.Status, c.FreezeAt, c.ScientificSHA256 = top.Schema, top.Status, top.FreezeAt, top.ScientificSHA256
	for _, x := range []struct {
		name string
		raw  json.RawMessage
		v    any
	}{{"scope", top.Scope, &c.Scope}, {"acceptance", top.Acceptance, &c.Acceptance}, {"members", top.Members, &c.Members}} {
		if len(x.raw) == 0 {
			return c, fmt.Errorf("%s is missing", x.name)
		}
		if err := strictJSON(x.raw, x.v); err != nil {
			return c, fmt.Errorf("%s: %w", x.name, err)
		}
	}

	return c, nil
}

type i7Member struct {
	StepID string `json:"step_id"`
	Family string `json:"family"`
	Target struct {
		Service string  `json:"service"`
		Slot    *string `json:"slot"`
	} `json:"target"`
	Schedule struct {
		AtS   *float64 `json:"at_s"`
		After *struct {
			Step   string  `json:"step"`
			Edge   string  `json:"edge"`
			DelayS float64 `json:"delay_s"`
		} `json:"after"`
		DurationS float64 `json:"duration_s"`
		Clear     string  `json:"clear"`
	} `json:"schedule"`
	EffectWindowS     *float64        `json:"effect_window_s"`
	Signal            string          `json:"signal"`
	FaultRequirements json.RawMessage `json:"fault_requirements"`
	MinGrowth         json.RawMessage `json:"min_growth"`
	SlowThresholdS    json.RawMessage `json:"slow_threshold_s"`
	Match             json.RawMessage `json:"match"`
}

type i7Spec struct {
	Schema       string          `json:"schema"`
	SpecID       string          `json:"spec_id"`
	WorldProfile json.RawMessage `json:"world_profile"`
	Remediation  json.RawMessage `json:"remediation"`
	DeclaredAt   string          `json:"declared_at"`
	DeclaredBy   string          `json:"declared_by"`
	Notes        json.RawMessage `json:"notes"`
	Relationship string          `json:"relationship"`
	Members      []i7Member      `json:"members"`
	Edges        []struct {
		FromStep string `json:"from_step"`
		ToStep   string `json:"to_step"`
		Service  string `json:"service"`
		CallSlot string `json:"call_slot"`
		Metric   string `json:"metric"`
	} `json:"propagation_edges"`
	SharedBudget struct {
		Composition     string `json:"composition"`
		DisjointTargets bool   `json:"disjoint_targets"`
		Basis           string `json:"basis"`
	} `json:"shared_budget"`
	AttributionPlan struct {
		Method             string            `json:"method"`
		MemberMetrics      map[string]string `json:"member_metrics"`
		InteractionMetrics []string          `json:"interaction_metrics"`
		Rule               string            `json:"rule"`
	} `json:"attribution_plan"`
	Timing struct {
		ToleranceS float64 `json:"tolerance_s"`
	} `json:"timing"`
	ObservationWindowS *float64 `json:"observation_window_s"`
	ContentSHA256      string   `json:"content_sha256"`
}

// i4ScientificSHA256 is contract.scientific_sha256 (I4): the canonical sha256 without the post-freeze keys,
// lifecycle.admission and acceptance.tolerances.path.
func i4ScientificSHA256(raw []byte) (string, error) {
	var top map[string]any
	if err := numberJSON(raw, &top); err != nil {
		return "", err
	}
	for _, k := range []string{"status", "effective", "executor", "injection_at", "content_sha256", "scientific_sha256"} {
		delete(top, k)
	}
	if lc, ok := top["lifecycle"].(map[string]any); ok {
		delete(lc, "admission")
	}
	if ac, ok := top["acceptance"].(map[string]any); ok {
		if tl, ok := ac["tolerances"].(map[string]any); ok {
			delete(tl, "path")
		}
	}
	view, err := json.Marshal(top)
	if err != nil {
		return "", err
	}

	return quiescence.CanonicalSHA256(view)
}

func onFail(v string) string {
	if v == "" {
		return quiescence.OnFailReject
	}

	return v
}

func inflationOf(v float64) float64 {
	if v == 0 {
		return 1
	}

	return v
}

// gmember is one bound member.
type gmember struct {
	step, actuator, service, slot, separation string
	removalGuard                              float64
	// uncontaminated: the frozen planning states contaminated_by = [] (no other member target in its downstream closure)
	uncontaminated     bool
	relStart, duration float64
	clear              string
	effectWindowS      *float64
	fam                quiescence.FamilyThresholds
	// realised instants (unix seconds) and windows
	applied, cleared float64
	recA, recB       float64
	X, RJ            [2]float64
}

type gbinding struct {
	c       i4Contract
	s       i7Spec
	tol     quiescence.Tolerances
	members []*gmember // schedule order
	byStep  map[string]*gmember
	checks  map[string]i4Check
	sci     string
	tolSHA  string
	// tests is each record criterion's q01 test, by check id
	tests map[string]string
}

func shaOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// bind verifies the contract, the spec and the record against each other. Every problem is a reason not to judge.
func bind(in CompoundInputs) (*gbinding, []string, []string, []string) {
	var cw, sw, rw []string
	b := &gbinding{byStep: map[string]*gmember{}, checks: map[string]i4Check{}, tests: map[string]string{}}
	var err error
	if b.c, err = decodeContract(in.Contract); err != nil {
		return nil, []string{"contract (strict): " + err.Error()}, nil, nil
	}
	c := &b.c
	switch {
	case c.Schema != ExperimentContractSchema:
		cw = append(cw, fmt.Sprintf("schema %q, want %s", c.Schema, ExperimentContractSchema))
	case c.Status != "FROZEN" && c.Status != "ADMITTED":
		cw = append(cw, fmt.Sprintf("status %q: only a FROZEN or ADMITTED contract governs an evaluation", c.Status))
	}
	if err := quiescence.VerifyStamp(in.Contract, "content_sha256"); err != nil {
		cw = append(cw, err.Error())
	}
	if sci, err := i4ScientificSHA256(in.Contract); err != nil || sci != c.ScientificSHA256 {
		cw = append(cw, fmt.Sprintf("scientific_sha256 %s is not the sha256 of the scientific view (%v)", c.ScientificSHA256, err))
	} else if sci != in.ContractSHA256 {
		cw = append(cw, fmt.Sprintf("scientific_sha256 %s, pinned %s", sci, in.ContractSHA256))
	} else {
		b.sci = sci
	}
	rel := c.Scope.Relationship
	if rel != RelationshipIndependent && rel != RelationshipCausalChain {
		cw = append(cw, fmt.Sprintf("scope.relationship %q: this contract judges independent or causal_chain compounds", rel))
	}
	if c.Members.CompoundSpec == nil || len(c.Members.ByStep) < 2 {
		cw = append(cw, "members: a compound contract names its I7 compound_spec and >= 2 member steps")
	}
	var fams []string
	for _, m := range c.Members.ByStep {
		fams = append(fams, m.Family)
	}
	sf := append([]string(nil), c.Scope.Families...)
	sort.Strings(fams)
	sort.Strings(sf)
	if strings.Join(fams, ",") != strings.Join(sf, ",") {
		cw = append(cw, fmt.Sprintf("scope.families %v are not the member families %v", sf, fams))
	}
	fw := c.Acceptance.FamilyWise
	if fw.Method != "bonferroni" && fw.Method != "holm" {
		cw = append(cw, fmt.Sprintf("acceptance.family_wise.method %q, want bonferroni or holm", fw.Method))
	}
	size := map[string]int{}
	for _, k := range c.Acceptance.Checks {
		if _, dup := b.checks[k.ID]; dup {
			cw = append(cw, "acceptance.checks: id "+k.ID+" twice")
		}
		b.checks[k.ID] = k
		size[k.Alpha.HolmFamily]++
		if _, ok := c.Members.ByStep[k.member()]; !ok {
			cw = append(cw, fmt.Sprintf("check %s: member %q is not a member step (a compound check names its member)", k.ID, k.member()))
		}
		r, ok := quiescence.RankRuleOf(k.Alpha.RankRule)
		switch {
		case !ok:
			cw = append(cw, fmt.Sprintf("check %s: rank_rule %q", k.ID, k.Alpha.RankRule))
		case fw.Method == "bonferroni" && r != quiescence.RankRuleBonferroni:
			cw = append(cw, fmt.Sprintf("check %s: family_wise bonferroni allows only the bonferroni rank rule", k.ID))
		}
		if k.Alpha.FamilyAlpha != fw.Alpha || k.Alpha.M < 1 || math.Abs(k.Alpha.DesignAlpha-k.Alpha.FamilyAlpha/float64(k.Alpha.M)) > 1e-12 {
			cw = append(cw, fmt.Sprintf("check %s: alpha_allocated is not family_wise.alpha / m", k.ID))
		}
	}
	for _, k := range c.Acceptance.Checks {
		if k.Alpha.M != size[k.Alpha.HolmFamily] {
			cw = append(cw, fmt.Sprintf("check %s: m %d, but holm_family %s has %d checks across the members", k.ID, k.Alpha.M, k.Alpha.HolmFamily, size[k.Alpha.HolmFamily]))
		}
	}

	// Q01C-SPEC
	if err := strictJSON(in.Spec, &b.s); err != nil {
		return b, cw, []string{"spec (strict): " + err.Error()}, nil
	}
	s := &b.s
	if s.Schema != CompoundSpecSchema {
		sw = append(sw, fmt.Sprintf("schema %q, want %s", s.Schema, CompoundSpecSchema))
	}
	if err := quiescence.VerifyStamp(in.Spec, "content_sha256"); err != nil {
		sw = append(sw, err.Error())
	}
	if c.Members.CompoundSpec != nil && (c.Members.CompoundSpec.SHA256 != s.ContentSHA256 || c.Members.CompoundSpec.Schema != CompoundSpecSchema) {
		sw = append(sw, fmt.Sprintf("the contract pins compound_spec %v, the spec is %s", *c.Members.CompoundSpec, s.ContentSHA256))
	}
	if s.Relationship != rel {
		sw = append(sw, fmt.Sprintf("relationship %q, the contract's scope is %q", s.Relationship, rel))
	}
	byID := map[string]i7Member{}
	for _, m := range s.Members {
		byID[m.StepID] = m
	}
	if len(byID) != len(s.Members) || len(byID) != len(c.Members.ByStep) {
		sw = append(sw, fmt.Sprintf("spec steps %d, contract member steps %d (unique, equal sets)", len(byID), len(c.Members.ByStep)))
	}
	start := map[string]float64{}
	var resolve func(id string, depth int) (float64, bool)
	resolve = func(id string, depth int) (float64, bool) {
		if v, ok := start[id]; ok {
			return v, true
		}
		m, ok := byID[id]
		if !ok || depth > len(byID) {
			return 0, false
		}
		var v float64
		switch sc := m.Schedule; {
		case sc.AtS != nil && sc.After == nil:
			v = *sc.AtS
		case sc.AtS == nil && sc.After != nil:
			ref, ok := resolve(sc.After.Step, depth+1)
			if !ok {
				return 0, false
			}
			if sc.After.Edge == "end" {
				ref += byID[sc.After.Step].Schedule.DurationS
			}
			v = ref + sc.After.DelayS
		default:
			return 0, false
		}
		start[id] = v

		return v, true
	}
	acts := map[string]string{}
	for _, m := range s.Members {
		cm, ok := c.Members.ByStep[m.StepID]
		v, okS := resolve(m.StepID, 0)
		switch {
		case !ok:
			sw = append(sw, fmt.Sprintf("member %s is not a contract member step", m.StepID))

			continue
		case !okS:
			sw = append(sw, fmt.Sprintf("member %s: unresolvable schedule", m.StepID))

			continue
		case cm.Family != m.Family || cm.Target.Service != m.Target.Service || slotOf(cm.Target.Slot) != slotOf(m.Target.Slot):
			sw = append(sw, fmt.Sprintf("member %s: family / target differ between the spec and the contract", m.StepID))
		case cm.Actuator == "" || acts[cm.Actuator] != "":
			sw = append(sw, fmt.Sprintf("member %s: actuator %q missing or already member %s's (one lifecycle per fault id)", m.StepID, cm.Actuator, acts[cm.Actuator]))
		}
		acts[cm.Actuator] = m.StepID
		g := &gmember{step: m.StepID, actuator: cm.Actuator, service: m.Target.Service, slot: slotOf(m.Target.Slot), separation: cm.Planning.Separation,
			relStart: v, duration: m.Schedule.DurationS, clear: m.Schedule.Clear, effectWindowS: m.EffectWindowS}
		if cm.Planning.RemovalGuardS != nil {
			g.removalGuard = *cm.Planning.RemovalGuardS
		}
		g.uncontaminated = cm.Planning.ContaminatedBy != nil && len(*cm.Planning.ContaminatedBy) == 0
		b.byStep[m.StepID] = g
		b.members = append(b.members, g)
	}
	if len(b.members) > 0 {
		t0 := math.Inf(1)
		for _, g := range b.members {
			t0 = math.Min(t0, g.relStart)
		}
		for _, g := range b.members {
			g.relStart -= t0
		}
	}
	sort.SliceStable(b.members, func(i, j int) bool {
		if b.members[i].relStart != b.members[j].relStart {
			return b.members[i].relStart < b.members[j].relStart
		}
		return b.members[i].step < b.members[j].step
	})
	if rel == RelationshipCausalChain {
		if len(s.Edges) == 0 {
			sw = append(sw, "a causal_chain declares at least one propagation edge")
		}
		for i := 1; i < len(b.members); i++ {
			p, q := b.members[i-1], b.members[i]
			if !(p.relStart < q.relStart && q.relStart < p.relStart+p.duration) {
				sw = append(sw, fmt.Sprintf("causal_chain: %s must start strictly after %s starts and before it ends (plan.go)", q.step, p.step))
			}
		}
	} else if len(s.Edges) > 0 {
		sw = append(sw, "independent: propagation edges claim a cascade")
	}
	for step, metric := range s.AttributionPlan.MemberMetrics {
		if b.byStep[step] == nil {
			sw = append(sw, fmt.Sprintf("attribution_plan.member_metrics.%s is not a member", step))
		}
		_ = metric
	}

	// Q01C-RECORD
	b.tolSHA = shaOf(in.Tolerances)
	t := c.Acceptance.Tolerances
	if b.tolSHA != t.SHA256 {
		rw = append(rw, fmt.Sprintf("record sha256 %s, the contract pins %s", b.tolSHA, t.SHA256))
	}
	if err := quiescence.VerifyStamp(in.Tolerances, "content_sha256"); err != nil {
		rw = append(rw, err.Error())
	}
	if err := strictJSON(in.Tolerances, &b.tol); err != nil {
		return b, cw, sw, append(rw, "record (strict): "+err.Error())
	}
	tol := &b.tol
	switch {
	case tol.Contract != quiescence.ContractV4 || tol.Schema != quiescence.TolerancesSchemaV4 || t.Schema != tol.Schema:
		rw = append(rw, fmt.Sprintf("record %s / %s: a compound is governed by a %s record (contract names %s)", tol.Contract, tol.Schema, quiescence.ContractV4, t.Schema))
	case tol.Derivation == nil || tol.Derivation.DerivationSHA256 != t.DerivationSHA256 || tol.Derivation.PolicySHA256 != t.PolicySHA256:
		rw = append(rw, "the record's derivation block does not carry the contract's derivation_sha256 and policy_sha256")
	case tol.Shape == nil || tol.Shape.FaultCount != len(b.members):
		rw = append(rw, fmt.Sprintf("shape: a compound record states fault_count = N = %d", len(b.members)))
	}
	if tol.Derivation != nil {
		fa, err1 := time.Parse(time.RFC3339Nano, tol.Derivation.FrozenAt)
		fc, err2 := time.Parse(time.RFC3339Nano, c.FreezeAt)
		if err1 != nil || err2 != nil || !fa.Equal(fc) {
			rw = append(rw, fmt.Sprintf("derivation.frozen_at %q is not the contract's freeze_at %q", tol.Derivation.FrozenAt, c.FreezeAt))
		}
	}
	if len(tol.Families) != len(b.members) {
		rw = append(rw, fmt.Sprintf("families: %d, want exactly the %d member actuators", len(tol.Families), len(b.members)))
	}
	inRecord := map[string]bool{}
	for _, g := range b.members {
		fam, ok := tol.Families[g.actuator]
		if !ok {
			rw = append(rw, fmt.Sprintf("families: no entry for member %s's actuator %s", g.step, g.actuator))

			continue
		}
		g.fam = fam
		for gi, group := range [][]quiescence.Criterion{fam.Effect, fam.Recovery} {
			role := []string{"effect", "recovery"}[gi]
			for _, cr := range group {
				if cr.Check == nil {
					rw = append(rw, fmt.Sprintf("families.%s: a criterion without its check", g.actuator))

					continue
				}
				k := cr.Check
				ck, ok := b.checks[k.ID]
				inRecord[k.ID] = true
				b.tests[k.ID] = k.Test
				switch {
				case !ok:
					rw = append(rw, fmt.Sprintf("families.%s check %s is not a contract check", g.actuator, k.ID))
				case ck.member() != g.step || ck.Role != role:
					rw = append(rw, fmt.Sprintf("check %s: the record judges it as member %s's %s criterion, the contract names member %s role %s", k.ID, g.step, role, ck.member(), ck.Role))
				case ck.Metric != cr.Metric || ck.H0 != k.H0 || ck.H1 != k.H1 || ck.Direction != k.Direction || ck.Criterion.Op != cr.Op ||
					ck.Criterion.Value != cr.Value || ck.Alpha.HolmFamily != k.Alpha.HolmFamily || ck.Alpha.FamilyAlpha != k.Alpha.FamilyAlpha ||
					ck.Alpha.M != k.Alpha.M || ck.Alpha.DesignAlpha != k.Alpha.DesignAlpha || ck.NRequired.Value != k.NRequired.Value ||
					ck.NRequired.Unit != k.NRequired.Unit || inflationOf(ck.NEffectiveRule.Inflation) != inflationOf(k.NEffectiveInflation) ||
					ck.Guard != k.Guard || onFail(ck.OnFail) != onFail(k.OnFail) || !sameRankRule(ck.Alpha.RankRule, k.Alpha.RankRule):
					rw = append(rw, fmt.Sprintf("check %s states other metric, H0/H1, direction, criterion, alpha_allocated, n_required, inflation, guard or on_fail than the contract check", k.ID))
				}
			}
		}
	}
	for _, gc := range tol.GuardChecks {
		if gc.Check == nil {
			continue
		}
		ck, ok := b.checks[gc.Check.ID]
		inRecord[gc.Check.ID] = true
		switch {
		case !ok || !ck.Guard || ck.Role != "baseline" || ck.Metric != gc.Metric:
			rw = append(rw, fmt.Sprintf("guard_checks %s is not a contract baseline guard check", gc.Check.ID))
		case ck.ToleranceRef != gc.Check.ToleranceRef || ck.Criterion.Op != gc.Op || ck.Criterion.Value != gc.Value:
			rw = append(rw, fmt.Sprintf("guard_checks %s: tolerance_ref / criterion differ from the contract check's", gc.Check.ID))
		case guardWindow(gc.Check.ToleranceRef) != "baseline":
			// only an episode-baseline guard is in every member view (memberTolerances); a pre_injection-window guard would
			// need q01's scientificCheck across member views (not exported)
			rw = append(rw, fmt.Sprintf("guard_checks %s: window %q; a compound judges only window=baseline guards (fail-closed)", gc.Check.ID, guardWindow(gc.Check.ToleranceRef)))
		}
	}
	for _, sc := range tol.StationarityChecks {
		if sc.Check == nil {
			continue
		}
		ck, ok := b.checks[sc.Check.ID]
		inRecord[sc.Check.ID] = true
		if !ok || ck.Guard || ck.Role != sc.Check.Role || ck.Metric != sc.Metric || ck.Criterion.Op != sc.Op || ck.Criterion.Value != sc.Value ||
			ck.Alpha.DesignAlpha != sc.Check.Alpha.DesignAlpha || ck.NRequired.Value != sc.Check.NRequired.Value {
			rw = append(rw, fmt.Sprintf("stationarity_checks %s is not the contract's %s check", sc.Check.ID, sc.Check.Role))
		}
	}
	for id, ck := range b.checks {
		_, compound := unsupportedCompound[ck.Metric]
		switch {
		case compound || ck.Metric == MetricMemberAttribution:
		case (ck.Role == "effect" || ck.Role == "recovery") && !inRecord[id]:
			rw = append(rw, fmt.Sprintf("contract check %s (member %s, role %s) is not a criterion of the record", id, ck.member(), ck.Role))
		case ck.Guard && !inRecord[id]:
			rw = append(rw, fmt.Sprintf("contract guard check %s is not a guard check of the record", id))
		case (ck.Role == "baseline" || ck.Role == "stationarity") && !inRecord[id]:
			rw = append(rw, fmt.Sprintf("contract check %s (role %s) is not a stationarity check of the record", id, ck.Role))
		}
	}
	sort.Strings(cw)
	sort.Strings(sw)
	sort.Strings(rw)

	return b, cw, sw, rw
}

func slotOf(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

func sameRankRule(a, b string) bool {
	ra, oka := quiescence.RankRuleOf(a)
	rb, okb := quiescence.RankRuleOf(b)

	return oka && okb && ra == rb
}

// ---------------------------------------------------------------- member views

type gmanifest struct {
	ScenarioShape string `json:"scenario_shape"`
	Phases        struct {
		Faults []struct {
			FaultID   string    `json:"fault_id"`
			AppliedAt time.Time `json:"applied_at"`
			ClearedAt time.Time `json:"cleared_at"`
			Recovery  struct {
				Start time.Time `json:"start"`
				End   time.Time `json:"end"`
			} `json:"recovery"`
		} `json:"faults"`
	} `json:"phases"`
}

// memberView builds dir with the sealed stage's entries linked read-only, except run/dataset/<episode>.json,
// which is the sealed manifest with phases.faults restricted to the member's fault. Nothing is written into the
// sealed stage.
func memberView(stage, scratch, episode, actuator string) (string, error) {
	dir, err := os.MkdirTemp(scratch, "q01c-member-")
	if err != nil {
		return "", err
	}
	link := func(from, to string) error {
		abs, err := filepath.Abs(from)
		if err != nil {
			return err
		}

		return os.Symlink(abs, to)
	}
	ents, err := os.ReadDir(stage)
	if err != nil {
		return dir, err
	}
	for _, e := range ents {
		if e.Name() != "run" {
			if err := link(filepath.Join(stage, e.Name()), filepath.Join(dir, e.Name())); err != nil {
				return dir, err
			}

			continue
		}
		runEnts, err := os.ReadDir(filepath.Join(stage, "run"))
		if err != nil {
			return dir, err
		}
		if err := os.MkdirAll(filepath.Join(dir, "run", "dataset"), 0o700); err != nil {
			return dir, err
		}
		for _, r := range runEnts {
			if r.Name() != "dataset" {
				if err := link(filepath.Join(stage, "run", r.Name()), filepath.Join(dir, "run", r.Name())); err != nil {
					return dir, err
				}
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(stage, "run", "dataset", episode+".json"))
	if err != nil {
		return dir, err
	}
	var m map[string]any
	if err := numberJSON(raw, &m); err != nil {
		return dir, err
	}
	if ph, ok := m["phases"].(map[string]any); ok {
		fs, _ := ph["faults"].([]any)
		var keep []any
		for _, f := range fs {
			if fm, ok := f.(map[string]any); ok && fm["fault_id"] == actuator {
				keep = append(keep, fm)
			}
		}
		ph["faults"] = keep
	}
	out, err := json.Marshal(m)
	if err != nil {
		return dir, err
	}

	return dir, os.WriteFile(filepath.Join(dir, "run", "dataset", episode+".json"), out, 0o400)
}

// memberTolerances is the record restricted to one member: its actuator's family, fault_count 1, and Holm families judged
// at design_alpha (q01c applies the step-down). Guard checks on the episode baseline are in EVERY member view: they judge
// the same window B in each, and q01 v4 applies its own D-STAT-5a precedence (scientificCheck) to that view's checks, so q01c
// never re-classifies q01's checks. A pre_injection-window guard is judged on the first-applied member only (its P precedes
// every onset), and the other members' views carry none (q01c refuses it: Q01C-GUARD). The record's stationarity checks
// (P against B, or B) are judged once, in the first-applied member's view.
func (b *gbinding) memberTolerances(g *gmember, first bool) quiescence.Tolerances {
	t := b.tol
	sh := *t.Shape
	sh.FaultCount = 1
	t.Shape = &sh
	fam := g.fam
	fam.Effect = bonferroniView(fam.Effect)
	fam.Recovery = bonferroniView(fam.Recovery)
	t.Families = map[string]quiescence.FamilyThresholds{g.actuator: fam}
	var gs []quiescence.Criterion
	for _, c := range t.GuardChecks {
		if first || (c.Check != nil && guardWindow(c.Check.ToleranceRef) == "baseline") {
			gs = append(gs, c)
		}
	}
	t.GuardChecks = gs
	if !first {
		t.StationarityChecks = nil
	}

	return t
}

func bonferroniView(cs []quiescence.Criterion) []quiescence.Criterion {
	out := make([]quiescence.Criterion, len(cs))
	for i, c := range cs {
		if c.Check != nil && c.Check.Alpha.RankRule == quiescence.RankRuleHolm {
			k := *c.Check
			k.Alpha.RankRule = quiescence.RankRuleBonferroni
			c.Check = &k
		}
		out[i] = c
	}

	return out
}

// ---------------------------------------------------------------- evaluation

type gstate struct {
	v      CompoundVerdict
	b      *gbinding
	in     CompoundInputs
	member map[string]*MemberResult
}

func (e *gstate) add(id, status, detail string, vals map[string]float64) {
	e.v.Checks = append(e.v.Checks, Check{ID: id, Status: status, Detail: detail, Values: vals})
}

// EvaluateCompound judges one generic compound episode. It never panics on malformed evidence: every problem is a check.
func EvaluateCompound(in CompoundInputs) CompoundVerdict {
	e := &gstate{in: in, member: map[string]*MemberResult{}, v: CompoundVerdict{Schema: VerdictSchemaGeneric, Contract: ContractGeneric,
		EpisodeID: in.EpisodeID, TolerancesSHA256: shaOf(in.Tolerances), Members: []MemberResult{}}}
	e.run()

	return e.finish()
}

func (e *gstate) run() {
	b, cw, sw, rw := bind(e.in)
	e.b = b
	for _, x := range []struct {
		id  string
		why []string
	}{{"Q01C-CONTRACT", cw}, {"Q01C-SPEC", sw}, {"Q01C-RECORD", rw}} {
		if len(x.why) > 0 {
			e.add(x.id, StatusMissing, "not judged: "+strings.Join(x.why, "; "), nil)
		} else {
			e.add(x.id, StatusPass, "", nil)
		}
	}
	if len(cw)+len(sw)+len(rw) > 0 {
		return
	}
	e.v.Relationship, e.v.ContractSHA256, e.v.SpecSHA256 = b.c.Scope.Relationship, b.sci, b.s.ContentSHA256

	// Q01C-ID and the realised instants.
	var m gmanifest
	if err := readJSON(filepath.Join(e.in.StageDir, "run", "dataset", e.in.EpisodeID+".json"), &m); err != nil {
		e.add("Q01C-ID", StatusMissing, "dataset manifest: "+err.Error(), nil)

		return
	}
	seen := map[string]int{}
	for _, f := range m.Phases.Faults {
		seen[f.FaultID]++
		for _, g := range b.members {
			if g.actuator == f.FaultID {
				g.applied, g.cleared = unix(f.AppliedAt), unix(f.ClearedAt)
				g.recA, g.recB = unix(f.Recovery.Start), unix(f.Recovery.End)
			}
		}
	}
	var idw []string
	if len(m.Phases.Faults) != len(b.members) {
		idw = append(idw, fmt.Sprintf("manifest faults %d, the compound has %d members", len(m.Phases.Faults), len(b.members)))
	}
	for _, g := range b.members {
		if seen[g.actuator] != 1 {
			idw = append(idw, fmt.Sprintf("member %s's fault %s appears %d times", g.step, g.actuator, seen[g.actuator]))
		}
	}
	if b.tol.Shape != nil && m.ScenarioShape != b.tol.Shape.ScenarioShape {
		idw = append(idw, fmt.Sprintf("scenario shape %q is not the record's %s", m.ScenarioShape, b.tol.Shape.ScenarioShape))
	}
	if len(idw) > 0 {
		e.add("Q01C-ID", StatusFail, strings.Join(idw, "; "), nil)

		return
	}
	e.add("Q01C-ID", StatusPass, "", nil)
	e.timing()
	for _, g := range b.members {
		e.windowsOf(g)
	}

	// Members: q01 v4 on each member view.
	first, last := b.members[0], b.members[0]
	for _, g := range b.members {
		if g.applied < first.applied {
			first = g
		}
		if g.cleared > last.cleared {
			last = g
		}
	}
	scratch := e.in.ScratchDir
	if scratch == "" {
		scratch = os.TempDir()
	}
	for _, g := range b.members {
		mr := &MemberResult{Step: g.step, Actuator: g.actuator, Separation: g.separation, NotGating: map[string]string{}}
		e.member[g.step] = mr
		dir, err := memberView(e.in.StageDir, scratch, e.in.EpisodeID, g.actuator)
		if err != nil {
			mr.Q01Outcome = OutcomeInconclusive
			mr.Checks = []Check{{ID: "Q01C-MEMBER-VIEW", Status: StatusMissing, Detail: err.Error()}}
			if dir != "" {
				_ = os.RemoveAll(dir)
			}

			continue
		}
		qv := quiescence.Evaluate(quiescence.Input{StageDir: dir, EpisodeID: e.in.EpisodeID, Seed: e.in.Seed, ActuatorID: g.actuator, TargetService: g.service,
			TargetSlot: g.slot, QueuesDeclared: e.in.QueuesDeclared, CampaignID: e.in.CampaignID, ClusterUID: e.in.ClusterUID, GateAEnd: e.in.GateAEnd,
			Tolerances: b.memberTolerances(g, g == first), TolerancesSHA256: b.tolSHA})
		_ = os.RemoveAll(dir)
		mr.Q01Outcome = qv.Outcome
		for _, c := range qv.Checks {
			switch {
			case c.ID == "Q01-PRE-INJECTION" && g != first:
				mr.NotGating[c.ID] = fmt.Sprintf("%s: judged once, on the first-applied member %s (this window contains an earlier member's fault)", c.Status, first.step)
			case c.ID == "Q01-POST-RECOVERY" && g != last:
				mr.NotGating[c.ID] = fmt.Sprintf("%s: judged once, on the last-cleared member %s (this window may contain a later member's fault)", c.Status, last.step)
			default:
				mr.Checks = append(mr.Checks, Check{ID: c.ID, Status: c.Status, Detail: c.Detail, Values: c.Values})
			}
		}
	}
	e.attribution()
	e.multiplicity()
	e.compoundMetrics()
	e.guardPrecedence()
}

// timing is Q01C-TIMING: the realised schedule is the spec's.
func (e *gstate) timing() {
	b := e.b
	tol := b.s.Timing.ToleranceS
	root := b.members[0]
	var bad []string
	vals := map[string]float64{"tolerance_s": tol}
	for _, g := range b.members {
		if g.applied == 0 || g.cleared <= g.applied {
			bad = append(bad, fmt.Sprintf("%s: applied %.3f / cleared %.3f", g.step, g.applied, g.cleared))

			continue
		}
		rel := g.applied - root.applied
		vals[g.step+"_onset_s"] = rel
		if math.Abs(rel-g.relStart) > tol {
			bad = append(bad, fmt.Sprintf("%s applied %.3f s after the first onset, the spec says %.3f s", g.step, rel, g.relStart))
		}
		d := g.cleared - g.applied
		vals[g.step+"_active_s"] = d
		switch g.clear {
		case "exact":
			if math.Abs(d-g.duration) > tol {
				bad = append(bad, fmt.Sprintf("%s active %.3f s, clear exact at %.3f s", g.step, d, g.duration))
			}
		default:
			if d > g.duration+tol {
				bad = append(bad, fmt.Sprintf("%s active %.3f s, clear by_end %.3f s", g.step, d, g.duration))
			}
		}
		if w := b.s.ObservationWindowS; w != nil && g.cleared-root.applied > *w+tol {
			bad = append(bad, fmt.Sprintf("%s ends %.3f s after the first onset, beyond the observation window %.3f s", g.step, g.cleared-root.applied, *w))
		}
	}
	if b.c.Scope.Relationship == RelationshipCausalChain {
		for i := 1; i < len(b.members); i++ {
			p, q := b.members[i-1], b.members[i]
			if !(p.applied < q.applied && q.applied < p.cleared) {
				bad = append(bad, fmt.Sprintf("causal_chain: %s applied at %.3f, not strictly inside its cause %s's [%.3f, %.3f)", q.step, q.applied, p.step, p.applied, p.cleared))
			}
		}
	}
	if len(bad) > 0 {
		e.add("Q01C-TIMING", StatusFail, strings.Join(bad, "; "), vals)

		return
	}
	e.add("Q01C-TIMING", StatusPass, "", vals)
}

// windowsOf computes the member's judged effect window X (the record's anchors) and judged recovery window RJ.
func (e *gstate) windowsOf(g *gmember) {
	anchor := func(a string) float64 {
		if a == quiescence.AnchorCleared {
			return g.cleared
		}

		return g.applied
	}
	w := g.fam.EffectWindow
	g.X = [2]float64{anchor(w.From) + w.StartOffsetSeconds, anchor(w.To) + w.EndOffsetSeconds}
	off := 0.0
	if ro := e.b.tol.RecoveryObservation; ro != nil {
		off = ro.StartOffsetSeconds
	}
	g.RJ = [2]float64{math.Max(g.recA, g.cleared+off), g.recB}
}

// attribution is Q01C-ATTRIBUTION:<step>.
func (e *gstate) attribution() {
	b := e.b
	for _, g := range b.members {
		mr := e.member[g.step]
		id := "Q01C-ATTRIBUTION:" + g.step
		vals := map[string]float64{"effect_start": g.X[0], "effect_end": g.X[1], "recovery_start": g.RJ[0], "recovery_end": g.RJ[1], "removal_guard_s": g.removalGuard}
		overlap := func(w [2]float64) []string {
			var who []string
			for _, o := range b.members {
				// o's active interval plus g's declared removal guard band after o's removal
				if o != g && w[0] < o.cleared+g.removalGuard && o.applied < w[1] {
					who = append(who, o.step)
				}
			}

			return who
		}
		var effMiss, recMiss string
		metric := b.s.AttributionPlan.MemberMetrics[g.step]
		hasMetric := false
		for _, c := range g.fam.Effect {
			hasMetric = hasMetric || c.Metric == metric
		}
		switch {
		case !hasMetric:
			effMiss = fmt.Sprintf("the spec attributes %s by %q, which is none of its effect criteria", g.step, metric)
			recMiss = effMiss
		case g.effectWindowS != nil && g.X[1]-g.applied > *g.effectWindowS+b.s.Timing.ToleranceS:
			effMiss = fmt.Sprintf("judged effect window ends %.3f s after the application, the spec's member effect_window_s is %.3f s", g.X[1]-g.applied, *g.effectWindowS)
		}
		switch {
		case effMiss != "" && recMiss != "":
		case g.separation == SeparationTargetDisjoint:
			// the frozen closure proof is required, additive spec or not (review MINOR): contaminated_by = []
			if !g.uncontaminated {
				effMiss = "TARGET_DISJOINT needs the frozen planning's closure result contaminated_by = [] (no other member target in its downstream closure)"
				recMiss = effMiss
			}
		case g.separation == SeparationTemporalAlone:
			if who := overlap(g.X); len(who) > 0 && effMiss == "" {
				effMiss = fmt.Sprintf("TEMPORAL_ALONE: the judged effect window [%.1f, %.1f] overlaps member(s) %v", g.X[0], g.X[1], who)
			}
			if who := overlap(g.RJ); len(who) > 0 {
				recMiss = fmt.Sprintf("TEMPORAL_ALONE: the judged recovery window [%.1f, %.1f] overlaps member(s) %v", g.RJ[0], g.RJ[1], who)
			}
		default:
			effMiss = fmt.Sprintf("separation %q: the contract does not freeze an attributable separation for %s (TARGET_DISJOINT | TEMPORAL_ALONE)", g.separation, g.step)
			recMiss = effMiss
		}
		scoped := 0
		for i := range mr.Checks {
			c := &mr.Checks[i]
			why := ""
			var w [2]float64
			switch {
			case strings.HasPrefix(c.ID, "Q01-EFFECT:"):
				why, w = effMiss, g.X
			case strings.HasPrefix(c.ID, "Q01-FAMILY-RECOVERY:"):
				why, w = recMiss, g.RJ
			default:
				continue
			}
			id := strings.TrimPrefix(strings.TrimPrefix(c.ID, "Q01-EFFECT:"), "Q01-FAMILY-RECOVERY:")
			if k, ok := b.checks[id]; why == "" && ok && !memberScoped[k.Metric] {
				if who := overlap(w); len(who) > 0 {
					why = fmt.Sprintf("NAMESPACE_SCOPE: %s is not measured on %s's own target, and its window [%.1f, %.1f] overlaps member(s) %v", k.Metric, g.step, w[0], w[1], who)
					scoped++
				}
			}
			if why != "" && c.Status != StatusMissing {
				c.Detail = fmt.Sprintf("ATTRIBUTION (%s was %s): %s", c.ID, c.Status, why)
				c.Status = StatusMissing
			}
		}
		vals["namespace_scope_missing"] = float64(scoped)
		switch {
		case effMiss == "" && recMiss == "" && scoped == 0:
			e.add(id, StatusPass, g.separation, vals)
		case effMiss == "" && recMiss == "":
			e.add(id, StatusMissing, fmt.Sprintf("%d criterion(s) not measured on the member's own target overlap another member (NAMESPACE_SCOPE)", scoped), vals)
		default:
			e.add(id, StatusMissing, strings.Trim(strings.Join([]string{effMiss, recMiss}, "; "), "; "), vals)
		}
	}
}

type famCheck struct {
	step string
	idx  int
	k    i4Check
	p    float64
	miss bool
}

// multiplicity is Q01C-MULTIPLICITY:<holm_family>.
func (e *gstate) multiplicity() {
	b := e.b
	byFam := map[string][]famCheck{}
	for _, g := range b.members {
		mr := e.member[g.step]
		for i, c := range mr.Checks {
			id := strings.TrimPrefix(strings.TrimPrefix(c.ID, "Q01-EFFECT:"), "Q01-FAMILY-RECOVERY:")
			if id == c.ID {
				continue
			}
			k, ok := b.checks[id]
			if !ok {
				continue
			}
			p, has := c.Values["p_value"]
			byFam[k.Alpha.HolmFamily] = append(byFam[k.Alpha.HolmFamily], famCheck{step: g.step, idx: i, k: k, p: p, miss: c.Status == StatusMissing || !has})
		}
	}
	fams := make([]string, 0, len(byFam))
	for f := range byFam {
		fams = append(fams, f)
	}
	sort.Strings(fams)
	for _, f := range fams {
		fc := byFam[f]
		k0 := fc[0].k
		vals := map[string]float64{"m": float64(k0.Alpha.M), "family_alpha": k0.Alpha.FamilyAlpha, "design_alpha": k0.Alpha.DesignAlpha, "judged": float64(len(fc))}
		steps := map[string]bool{}
		for _, x := range fc {
			steps[x.step] = true
		}
		vals["members"] = float64(len(steps))
		rule, _ := quiescence.RankRuleOf(k0.Alpha.RankRule)
		if rule != quiescence.RankRuleHolm {
			e.add("Q01C-MULTIPLICITY:"+f, StatusPass, fmt.Sprintf("bonferroni: each check judged by q01 at design_alpha = %g / %d across %d member(s)", k0.Alpha.FamilyAlpha, k0.Alpha.M, len(steps)), vals)

			continue
		}
		ok := true
		for id, k := range b.checks {
			if k.Alpha.HolmFamily == f && b.tests[id] != quiescence.TestBinomialUpper {
				ok = false
			}
		}
		if !ok {
			e.add("Q01C-MULTIPLICITY:"+f, StatusMissing, "holm_stepdown needs every check of the family (all members) to be a binomial_upper p-value test", vals)
			for _, x := range fc {
				c := &e.member[x.step].Checks[x.idx]
				if c.Status != StatusMissing {
					c.Status, c.Detail = StatusMissing, "MULTIPLICITY: holm family "+f+" is not all p-value tests"
				}
			}

			continue
		}
		sort.SliceStable(fc, func(i, j int) bool {
			pi, pj := fc[i].p, fc[j].p
			if fc[i].miss {
				pi = 1
			}
			if fc[j].miss {
				pj = 1
			}
			return pi < pj
		})
		stopped := false
		for rank, x := range fc {
			c := &e.member[x.step].Checks[x.idx]
			thr := k0.Alpha.FamilyAlpha / float64(k0.Alpha.M-rank)
			if c.Values == nil {
				c.Values = map[string]float64{}
			}
			c.Values["holm_threshold"], c.Values["holm_rank"], c.Values["rule_holm"] = thr, float64(rank+1), 1
			c.Values[ValueQ01CScientific] = 1 // decided here: a scientific (criterion) check of q01c's own
			switch {
			case x.miss:
				stopped = true
			case !stopped && x.p <= thr:
				c.Status, c.Detail = StatusPass, ""
			default:
				stopped = true
				detail := fmt.Sprintf("%s: exact one-sided p = %.5f, Holm step %d of %d threshold %.5f across the members (family %s alpha %g): H0 (%s) not rejected",
					x.k.Metric, x.p, rank+1, k0.Alpha.M, thr, f, k0.Alpha.FamilyAlpha, x.k.H0)
				if onFail(x.k.OnFail) == quiescence.OnFailInconclusive {
					c.Status, c.Detail = StatusMissing, "ON_FAIL_INCONCLUSIVE: "+detail
				} else {
					c.Status, c.Detail = StatusFail, detail
				}
			}
		}
		e.add("Q01C-MULTIPLICITY:"+f, StatusPass, fmt.Sprintf("holm_stepdown over %d p-value(s) of %d member(s), m = %d", len(fc), len(steps), k0.Alpha.M), vals)
	}
}

// compoundMetrics judges the contract's I10 compound_only checks and the spec's propagation edges.
func (e *gstate) compoundMetrics() {
	b := e.b
	ids := make([]string, 0, len(b.checks))
	for id := range b.checks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	edgeChecked := map[string]bool{}
	for _, id := range ids {
		k := b.checks[id]
		if why, ok := unsupportedCompound[k.Metric]; ok {
			if k.Metric == quiescence.MetricCompoundPropagationEdge {
				edgeChecked[k.member()] = true
			}
			e.add("Q01C-COMPOUND:"+id, StatusMissing, fmt.Sprintf("%s is refused by %s (fail-closed): %s", k.Metric, ContractGeneric, why), nil)

			continue
		}
		if k.Metric != MetricMemberAttribution {
			continue
		}
		mr := e.member[k.member()]
		status, n, bad := StatusPass, 0, []string{}
		for _, c := range mr.Checks {
			if !strings.HasPrefix(c.ID, "Q01-EFFECT:") {
				continue
			}
			n++
			switch {
			case c.Status == StatusFail:
				status = StatusFail
				bad = append(bad, c.ID+" FAIL")
			case c.Status == StatusMissing && status != StatusFail:
				status = StatusMissing
				bad = append(bad, c.ID+" MISSING")
			}
		}
		if n == 0 {
			status, bad = StatusMissing, []string{"no effect check of member " + k.member()}
		}
		e.add("Q01C-COMPOUND:"+id, status, strings.Join(bad, "; "), map[string]float64{"effect_checks": float64(n), ValueQ01CScientific: 1})
	}
	if b.c.Scope.Relationship == RelationshipCausalChain {
		for _, ed := range b.s.Edges {
			id := fmt.Sprintf("Q01C-PROPAGATION:%s->%s", ed.FromStep, ed.ToStep)
			if edgeChecked[ed.ToStep] || edgeChecked[ed.FromStep] {
				e.add(id, StatusMissing, fmt.Sprintf("edge %s/%s: its contract check is refused (see Q01C-COMPOUND); the causal claim is not judged", ed.Service, ed.CallSlot), nil)
			} else {
				e.add(id, StatusMissing, fmt.Sprintf("edge %s/%s: the spec declares it, the contract carries no %s check: the causal claim is not judged", ed.Service, ed.CallSlot, quiescence.MetricCompoundPropagationEdge), nil)
			}
		}
	}
}

// guardPrecedence is D-STAT-5a (LEAD decision; I4 1.10) at the compound level. A MEASURED pre-injection guard departure (a
// MISSING check whose detail starts GUARD_DEPARTURE) downgrades SCIENTIFIC FAILs only. q01 v4 already applied D-STAT-5a,
// with its own scientificCheck, inside every member view that carries the guard (the baseline guards are in every view,
// memberTolerances), so q01c never re-classifies a q01 check: it downgrades only the scientific checks q01c itself decided
// (ValueQ01CScientific: the cross-member Holm decisions and the compound_member_attribution checks). Integrity and
// precondition FAILs -- q01's ID, FREEZE, TOL, APPLY / REMOVE, DISPOSITION, TELEMETRY, WINDOWS, ... and q01c's CONTRACT, SPEC,
// RECORD, ID, TIMING, ATTRIBUTION, MULTIPLICITY -- always stand. An unmeasured guard is never a departure.
func (e *gstate) guardPrecedence() {
	departed := false
	for _, mr := range e.member {
		for _, c := range mr.Checks {
			departed = departed || (c.Status == StatusMissing && strings.HasPrefix(c.Detail, GuardDeparturePrefix))
		}
	}
	if !departed {
		return
	}
	n := 0
	down := func(cs []Check) {
		for i := range cs {
			if cs[i].Status == StatusFail && cs[i].Values[ValueQ01CScientific] == 1 {
				cs[i].Status, cs[i].Detail = StatusMissing, GuardDeparturePrefix+" (D-STAT-5a, a q01c scientific check): "+cs[i].Detail
				n++
			}
		}
	}
	for _, mr := range e.member {
		down(mr.Checks)
	}
	down(e.v.Checks)
	e.add("Q01C-GUARD-PRECEDENCE", StatusMissing, fmt.Sprintf("%s: a measured pre-injection guard departure; %d q01c scientific FAIL(s) downgraded, integrity FAILs stand (D-STAT-5a)",
		GuardDeparturePrefix, n), map[string]float64{"downgraded": float64(n)})
}

// ValueQ01CScientific marks (Values[...] = 1) a scientific check q01c itself decided.
const ValueQ01CScientific = "q01c_scientific"

// GuardPrecedence applies the compound-level D-STAT-5a rule to a verdict (exported for the independent evaluator's
// cross-check and for tests): it is the rule EvaluateCompound applies after the member views.
func GuardPrecedence(v CompoundVerdict) CompoundVerdict {
	e := &gstate{v: v, member: map[string]*MemberResult{}}
	e.v.Checks = append([]Check(nil), v.Checks...)
	e.v.Members = make([]MemberResult, len(v.Members))
	for i, mr := range v.Members {
		mr.Checks = append([]Check(nil), mr.Checks...)
		e.v.Members[i] = mr
	}
	for i := range e.v.Members {
		e.member[e.v.Members[i].Step] = &e.v.Members[i]
	}
	e.guardPrecedence()

	return e.finish()
}

func (e *gstate) finish() CompoundVerdict {
	v := e.v
	if e.b != nil && len(e.member) > 0 && len(v.Members) == 0 {
		for _, g := range e.b.members {
			if mr := e.member[g.step]; mr != nil {
				v.Members = append(v.Members, *mr)
			}
		}
	}
	fail, miss := false, false
	v.Reasons = []string{}
	note := func(prefix string, c Check) {
		switch c.Status {
		case StatusFail:
			fail = true
		case StatusMissing:
			miss = true
		case StatusPass:
			return
		default:
			miss = true
		}
		v.Reasons = append(v.Reasons, fmt.Sprintf("%s%s %s: %s", prefix, c.ID, c.Status, c.Detail))
	}
	for _, c := range v.Checks {
		note("", c)
	}
	for _, mr := range v.Members {
		if len(mr.Checks) == 0 {
			miss = true
			v.Reasons = append(v.Reasons, mr.Step+": no member check")
		}
		for _, c := range mr.Checks {
			note(mr.Step+" ", c)
		}
	}
	if len(v.Checks) == 0 {
		miss = true
	}
	switch {
	case fail:
		v.Outcome = OutcomeReject
	case miss:
		v.Outcome = OutcomeInconclusive
	default:
		v.Outcome = OutcomePass
	}

	return v
}
