package quiescence

// Contract v4 (arena.d9.q01.v4): Factory V2 generalized acceptance.
//
// v1-v3 hardcode three things a world-derived acceptance record must carry
// instead: the episode shape (E2, one fault), the closed metric set
// (Metrics) and an implicit statistical meaning (a point estimate against a
// human threshold). A v4 record states all three, in the terms of the frozen
// interfaces (ops/factory/v2/iface: I4 experiment-contract.v2 checks, I10
// metric-catalogue.v1):
//
//   - shape: the scenario shape the manifest must record, and the fault
//     count, which must be 1. A compound episode is judged by its own
//     evaluator (q01c), never here; I10's compound_only metrics are refused.
//   - derivation: the derivation and science-policy hashes the record was
//     compiled from (the contract's acceptance.tolerances derivation_sha256
//     and policy_sha256) and its freeze instant (the contract's freeze_at).
//     Q01-FREEZE requires the freeze strictly before the fault's journaled
//     application: no threshold may be chosen from post-injection data.
//   - content_sha256: the record's stamp (ops/factory/v2/common.stamp),
//     verified by ParseTolerances over the record's canonical bytes.
//   - metrics: the I10 catalogue (MechanismMetrics): the seven Q01 v1-v3
//     metrics, computed exactly as in v1-v3, and the thirteen single-fault
//     mechanism metrics. Names are I10's.
//   - per criterion a CheckSpec, the I4 check's statistical statement: id
//     (the contract check id), H0, H1, direction, alpha_allocated {holm_family,
//     family_alpha, m, design_alpha = family_alpha / m}, n_required {value,
//     unit} and the test:
//     threshold       the derived criterion on the point estimate (v1's
//                     comparison); n below n_required is MISSING;
//     binomial_band   |k/n - p0| <= value (F03 C4), with the exact false-fail
//                     rate alpha(n) = P(|X/n - p0| > value | p0) disclosed
//                     and required <= design_alpha (else MISSING);
//     binomial_upper  H0: p_w <= p_B + value against H1: p_w > p_B + value,
//                     with p_B the baseline proportion -- estimated, never
//                     treated as known (review M-2, lead ruling): at level a
//                     the baseline is bounded above by its one-sided
//                     Clopper-Pearson bound U_B at a/2, and the window is
//                     tested exactly against Binomial(n_w, min(1, U_B +
//                     value)) at a/2, so the size is <= a by the union bound.
//                     The check's p-value p* is the least a at which it
//                     rejects; Holm (holm_stepdown) or Bonferroni (design_alpha)
//                     compare p* with their thresholds.
//
// What is controlled: each binomial_upper check, at its level a: P(reject |
// H0 true) <= a, for any true baseline proportion (the union of the event
// "U_B below p_B", probability <= a/2, and the window test's own size a/2).
// Across a holm_family: the probability of rejecting at least one TRUE H0
// is <= family_alpha (Holm's step-down over the p*, or Bonferroni at
// family_alpha / m). For threshold checks the error rates are the
// derivation's (power at the MDE computed at design_alpha, recorded in the
// contract), not recomputed here. Nothing here is a statement that each
// valid fault episode has a family_alpha false-rejection probability, nor
// about the whole Q01 verdict.
//
// Every v4 evaluation goes through the same Evaluate(Input) Verdict as v1-v3
// and reuses every v3 check (recovery observation, anchored recovery, queue
// drain); only the shape, freeze and criteria checks differ. v4 criteria
// are judged one check per criterion, "<group>:<check id>". A v1, v2 or v3
// record never reaches this file's code.

import (
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
)

// Shape is a v4 record's episode shape.
type Shape struct {
	ScenarioShape string `json:"scenario_shape"`
	FaultCount    int    `json:"fault_count"`
}

// Derivation binds a v4 record to its frozen experiment contract.
type Derivation struct {
	DerivationSHA256 string `json:"derivation_sha256"`
	PolicySHA256     string `json:"policy_sha256"`
	FrozenAt         string `json:"frozen_at"`
}

// AlphaAllocation is the I4 check's Type I allocation.
type AlphaAllocation struct {
	HolmFamily  string  `json:"holm_family"`
	FamilyAlpha float64 `json:"family_alpha"`
	M           int     `json:"m"`
	DesignAlpha float64 `json:"design_alpha"`
	RankRule    string  `json:"rank_rule,omitempty"`
}

// NRequired is the I4 check's sample-sufficiency rule.
type NRequired struct {
	Value int64  `json:"value"`
	Unit  string `json:"unit"`
}

// CheckSpec is a v4 criterion's statistical statement (the I4 check).
type CheckSpec struct {
	ID        string          `json:"id"`
	H0        string          `json:"h0"`
	H1        string          `json:"h1"`
	Direction string          `json:"direction"`
	Test      string          `json:"test"`
	Alpha     AlphaAllocation `json:"alpha_allocated"`
	NRequired NRequired       `json:"n_required"`
	// NEffectiveInflation is the I4 check's n_effective_rule.inflation
	// (>= 1; absent = 1): the judged n must reach n_required x inflation.
	NEffectiveInflation float64 `json:"n_effective_inflation,omitempty"`
	// P0 is binomial_band's null proportion (the injected rate).
	P0 *float64 `json:"p0,omitempty"`
	// SlowThresholdS is slot_datastore_slow_fraction's threshold; it must be
	// a bucket bound of the slot's duration histogram.
	SlowThresholdS *float64 `json:"slow_threshold_s,omitempty"`
	// NonInferiority (optional) is A's non-inferiority statement of an effect
	// check: H0 is delta <= rho x nominal; Bar is the decision threshold the
	// derivation computed from them and must be the criterion value. The
	// evaluator judges the point estimate against Bar and records rho and
	// nominal; it does not re-derive Bar (A's form may change).
	NonInferiority *NonInferiority `json:"non_inferiority,omitempty"`
	// HistogramResolution is the I4 check's histogram_resolution (applies,
	// bounds_s): when it applies, the judged histogram's finite bounds must
	// be bounds_s, and a quantile check whose criterion lies within the full
	// width of the buckets holding the estimates is not judged (MISSING).
	HistogramResolution *HistogramResolution `json:"histogram_resolution,omitempty"`
	// Guard and OnFail are the I4 1.7 check's guard (absent = false) and
	// on_fail (REJECT | INCONCLUSIVE, absent = REJECT), bound to the contract.
	// A guard is a guard_checks entry (role baseline / stationarity in the
	// contract) with on_fail INCONCLUSIVE; family criteria are never guards.
	// A check with on_fail INCONCLUSIVE that does not hold is MISSING, not
	// FAIL.
	Guard  bool   `json:"guard,omitempty"`
	OnFail string `json:"on_fail,omitempty"`
	// Role is a stationarity_checks entry's contract role (baseline |
	// stationarity); absent everywhere else.
	Role string `json:"role,omitempty"`
	// ToleranceRef is the contract check's tolerance_ref; a gate_a_departure
	// guard pins its parameters there ("gate_a_departure.v1 key=value ...").
	ToleranceRef string `json:"tolerance_ref,omitempty"`
	// ErrorPPM is binomial_fraction_consistency's injected error rate (I10
	// 1.5): the expected fraction is p + (1 - p) x p0 with p = error_ppm / 1e6
	// and p0 the measured healthy baseline non-2xx fraction.
	ErrorPPM *float64 `json:"error_ppm,omitempty"`
	// ThresholdS is latency_exceedance_fraction's threshold (a bucket bound
	// of the target's http duration histogram).
	ThresholdS *float64 `json:"threshold_s,omitempty"`
}

// HistogramResolution is a check's histogram resolution statement.
type HistogramResolution struct {
	Applies bool      `json:"applies"`
	BoundsS []float64 `json:"bounds_s,omitempty"`
}

// NonInferiority is a check's non-inferiority parameters.
type NonInferiority struct {
	Rho     float64 `json:"rho"`
	Nominal float64 `json:"nominal"`
	Bar     float64 `json:"bar"`
}

// Rank rules (alpha_allocated.rank_rule): Bonferroni is a fixed per-check
// design_alpha = family_alpha / m; Holm is the step-down, offered only where
// this evaluator (and the independent one) implement it: a holm_family whose
// m checks are all p-value tests (binomial_upper). Any other rule is refused.
// The values are I4 rev 1.3's checks[].alpha_allocated.rank_rule enum.
const (
	RankRuleBonferroni = "bonferroni"
	RankRuleHolm       = "holm_stepdown"
)

// RankRuleOf is rankRule, exported for the quiescence-eval contract binding.
func RankRuleOf(text string) (string, bool) { return rankRule(text) }

// rankRule validates a rank_rule: exactly bonferroni or holm_stepdown (an
// empty rule is refused, review MINOR-1).
func rankRule(text string) (string, bool) {
	switch text {
	case RankRuleBonferroni:
		return RankRuleBonferroni, true
	case RankRuleHolm:
		return RankRuleHolm, true
	}

	return "", false
}

// on_fail values (I4 1.7).
const (
	OnFailReject       = "REJECT"
	OnFailInconclusive = "INCONCLUSIVE"
)

// v4 tests.
const (
	TestThreshold     = "threshold"
	TestBinomialBand  = "binomial_band"
	TestBinomialUpper = "binomial_upper"
	// TestBinomialTwoSided is the consistency test (I10
	// binomial_fraction_consistency): PASS when the two-sided exact p-value
	// of k given n at check.p0 exceeds design_alpha (the realised fraction is
	// consistent with p0), FAIL when it does not.
	TestBinomialTwoSided = "binomial_two_sided"
)

var (
	v4Directions = map[string]string{"increase": OpAtLeast, "decrease": OpAtMost}
	checkIDRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/#+-]{0,127}$`) // I4 / I10 NAME_RE
	shapeRE      = regexp.MustCompile(`^E[0-9]{1,2}$`)
	sha256HexRE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// nUnits are I4's n_required units.
	nUnits = map[string]bool{"requests": true, "windows": true, "observations": true, "operations": true, "messages": true, "events": true, "seconds": true}
)

// Metric kinds: what value an episode without any effect has.
const (
	KindDelta      = "delta"      // window - baseline, a slope or a rate change; no change = 0
	KindRatio      = "ratio"      // window / baseline; no change = 1
	KindEvent      = "event"      // an indicator or an event duration; no change = 0
	KindProportion = "proportion" // k / n in the window (binomial tests)
	KindLevel      = "level"      // a window level whose no-change value is the baseline's: never excludes no change alone
)

// MetricSpec is one v4 catalogue entry (I10 metric-catalogue.v1 name).
type MetricSpec struct {
	Kind string
	// Unit is the n_required unit the sample-sufficiency rule counts.
	Unit string
	// Compound: an I10 compound_only metric (judged by q01c, refused here).
	Compound bool
}

// I10 mechanism metric names beyond the Q01 v1-v3 set.
const (
	MetricTargetReadinessGapS       = "target_readiness_gap_s"
	MetricCallerVisibleErrorDelta   = "caller_visible_error_ratio_delta"
	MetricTargetP95Ratio            = "target_http_p95_ratio"
	MetricNSInternalHTTPRateRatio   = "ns_internal_http_rate_ratio"
	MetricDownstreamRetryFraction   = "downstream_retry_fraction"
	MetricTargetNon2xxExactBinomial = "target_non2xx_exact_binomial"
	MetricSlotLockWaitFraction      = "slot_lock_wait_fraction"
	MetricSlotLockTimeoutRate       = "slot_lock_timeout_rate"
	MetricSlotDatastoreSlowFraction = "slot_datastore_slow_fraction"
	MetricSlotQueueGrowthRate       = "slot_queue_growth_rate"
	MetricSlotQueueArrivalRate      = "slot_queue_arrival_rate"
	MetricSlotQueueConsumeRateRatio = "slot_queue_consume_rate_ratio"
	MetricSlotQueueHandlerMeanS     = "slot_queue_handler_mean_s"
	// I10 1.1 / 1.2 additions.
	MetricBaselineNon2xxLevel        = "baseline_non2xx_level"
	MetricBaselineQueueLevel         = "baseline_queue_level"
	MetricKafkaOffsetLagGrowth       = "kafka_offset_lag_growth"
	MetricKafkaPositionAdvance       = "kafka_position_advance"
	MetricNSHTTPP95RelDelta          = "ns_http_p95_rel_delta"
	MetricNSRequestRate              = "ns_request_rate"
	MetricQueueArrivalCount          = "queue_arrival_count"
	MetricQueueRedeliveredTotal      = "queue_redelivered_total"
	MetricBinomialFractionConsistent = "binomial_fraction_consistency"
	MetricLatencyExceedanceFraction  = "latency_exceedance_fraction"
	// I10 1.7: judged only by a guard check.
	MetricGateADeparture = "gate_a_departure"

	MetricCompoundOverlapErrorExcess = "compound_overlap_error_ratio_excess"
	MetricCompoundOverlapSlowExcess  = "compound_overlap_slow_fraction_excess"
	MetricCompoundPropagationEdge    = "compound_propagation_edge_error_ratio"
	MetricCompoundMemberAttribution  = "compound_member_attribution"
)

// LockWaitThresholdLE is slot_lock_wait_fraction's bucket bound (I10:
// intervention.LockWaitThreshold, 250 ms).
const LockWaitThresholdLE = 0.25

// MechanismMetrics is the v4 metric catalogue: every I10 name.
var MechanismMetrics = map[string]MetricSpec{
	MetricTargetP95DeltaS:      {KindDelta, "observations", false},
	MetricTargetNon2xxDelta:    {KindDelta, "requests", false},
	MetricNSNon2xxDelta:        {KindDelta, "requests", false},
	MetricSlotOpRateRatio:      {KindRatio, "operations", false},
	MetricSlotDatastoreP95S:    {KindDelta, "observations", false},
	MetricSlotQueueDepthGrowth: {KindDelta, "observations", false},
	MetricTargetPodReplaced:    {KindEvent, "events", false},

	MetricTargetReadinessGapS:       {KindEvent, "events", false},
	MetricCallerVisibleErrorDelta:   {KindDelta, "requests", false},
	MetricTargetP95Ratio:            {KindRatio, "observations", false},
	MetricNSInternalHTTPRateRatio:   {KindRatio, "requests", false},
	MetricDownstreamRetryFraction:   {KindLevel, "requests", false},
	MetricTargetNon2xxExactBinomial: {KindProportion, "requests", false},
	MetricSlotLockWaitFraction:      {KindDelta, "observations", false},
	MetricSlotLockTimeoutRate:       {KindDelta, "operations", false},
	MetricSlotDatastoreSlowFraction: {KindDelta, "observations", false},
	MetricSlotQueueGrowthRate:       {KindDelta, "observations", false},
	MetricSlotQueueArrivalRate:      {KindLevel, "messages", false},
	MetricSlotQueueConsumeRateRatio: {KindRatio, "messages", false},
	MetricSlotQueueHandlerMeanS:     {KindDelta, "messages", false},

	MetricBaselineNon2xxLevel:        {KindLevel, "requests", false},
	MetricBaselineQueueLevel:         {KindLevel, "observations", false},
	MetricKafkaOffsetLagGrowth:       {KindDelta, "observations", false},
	MetricKafkaPositionAdvance:       {KindRatio, "messages", false},
	MetricNSHTTPP95RelDelta:          {KindDelta, "observations", false},
	MetricNSRequestRate:              {KindLevel, "requests", false},
	MetricQueueArrivalCount:          {KindLevel, "messages", false},
	MetricQueueRedeliveredTotal:      {KindDelta, "messages", false},
	MetricBinomialFractionConsistent: {KindProportion, "requests", false},
	MetricLatencyExceedanceFraction:  {KindDelta, "observations", false},
	MetricGateADeparture:             {KindLevel, "windows", false},

	MetricCompoundOverlapErrorExcess: {KindDelta, "requests", true},
	MetricCompoundOverlapSlowExcess:  {KindDelta, "observations", true},
	MetricCompoundPropagationEdge:    {KindDelta, "requests", true},
	MetricCompoundMemberAttribution:  {KindEvent, "events", true},
}

// v4ExportMetrics are the extra export files a v4 record may judge.
var v4ExportMetrics = []string{"downstream_attempts_total", "downstream_calls_total", metricConsumeCount, "queue_consume_duration_seconds_sum",
	"queue_kafka_partition_offset", "queue_redelivered_total"}

func (e *evaluation) scenarioShape() string {
	if e.tol.Contract == ContractV4 && e.tol.Shape != nil {
		return e.tol.Shape.ScenarioShape
	}

	return "E2"
}

func (e *evaluation) exportMetrics() []string {
	if e.tol.Contract != ContractV4 {
		return exportMetrics
	}

	return append(append([]string{}, exportMetrics...), v4ExportMetrics...)
}

// freezeV4 is Q01-FREEZE (v4 only): the record was frozen strictly before
// the fault's journaled application.
func (e *evaluation) freezeV4(applied time.Time) {
	if e.tol.Contract != ContractV4 || e.tol.Derivation == nil {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, e.tol.Derivation.FrozenAt)
	switch {
	case err != nil:
		e.add("Q01-FREEZE", StatusFail, "derivation.frozen_at: "+err.Error(), nil)
	case applied.IsZero():
		e.add("Q01-FREEZE", StatusMissing, "the journal records no application instant", nil)
	case !at.Before(applied):
		e.add("Q01-FREEZE", StatusFail, fmt.Sprintf("the record was frozen at %s, not before the fault's application %s (a threshold chosen after injection)",
			at.UTC().Format(time.RFC3339Nano), applied.UTC().Format(time.RFC3339Nano)), map[string]float64{"freeze_before_application_s": unix(applied) - unix(at)})
	default:
		e.add("Q01-FREEZE", StatusPass, "", map[string]float64{"freeze_before_application_s": unix(applied) - unix(at)})
	}
}

// RecoveryAnchorAfterRestoreTail is the V2 executor's recovery anchor
// (dataset manifest phases.faults[].recovery_anchor): RECOVERY starts at
// cleared_at + recovery_tail_ns.
const RecoveryAnchorAfterRestoreTail = "AFTER_RESTORE_TAIL"

// RecoveryAnchorV4 is a v4 record's frozen recovery anchor: the manifest's
// anchor and tail must be exactly these (Q01-RECOVERY-ANCHOR).
type RecoveryAnchorV4 struct {
	Mode  string `json:"mode"`
	TailS int    `json:"tail_s"`
	// MaxInflightS (I5 1.6, optional here until then) bounds the longest
	// call in flight across the removal; tail_s <= max_inflight_s.
	MaxInflightS *float64 `json:"max_inflight_s,omitempty"`
	// MaxInflightProvenance (I5 1.6): MEASURED | DECLARED | ESTIMATE, the
	// weakest provenance of max_inflight_s's inputs; set exactly with it.
	MaxInflightProvenance string `json:"max_inflight_provenance,omitempty"`
}

var maxInflightProvenances = map[string]bool{"MEASURED": true, "DECLARED": true, "ESTIMATE": true}

// tailConfirmation is the manifest fault's recovery_confirmation as the
// AFTER_RESTORE_TAIL rule reads it (gen-b N-1: tail_affected, inflight_bound).
type tailConfirmation struct {
	present, confirmed bool
	affected, bound    *int64
	// pre_removal and attribution reads and tail_decision (gen-b delta-3
	// N-5, delta-4 N5-a): the decision is recomputed from the two raw reads
	// here, never trusted.
	hasPre, hasAttr, hasTD bool
	preStart, preEnd       float64
	attrStart, attrEnd     float64
	preWindow              time.Duration
	pre, attr              tailRead
	td                     tailDecision
}

// tailRead is one confirmation read's exercised_ops, its affected-call count
// (every count observation other than exercised_ops and the boolean
// signals, gen-b tailAffected) and its read-failure reason.
type tailRead struct {
	exercised, affected int64
	reason              string
}

// confirmationSignals are the confirmation-read observations that are not
// affected-call counts (gen-b confirmationSignals).
var confirmationSignals = map[string]bool{"exercised_ops": true, "mutation_present": true, "target_reachable": true, "mutation_applied": true}

func newTailRead(obs map[string]int64, reason string) tailRead {
	r := tailRead{exercised: obs["exercised_ops"], reason: reason}
	for k, v := range obs {
		if !confirmationSignals[k] {
			r.affected += v
		}
	}

	return r
}

// tailDecision mirrors the recorded tail_decision (gen-b TailDecision).
type tailDecision struct {
	PreCount      int64   `json:"pre_count"`
	PreFailures   int64   `json:"pre_failures"`
	PreWindowNS   int64   `json:"pre_window_ns"`
	FailureLowerP float64 `json:"failure_lower_p"`
	TailExercised int64   `json:"tail_exercised"`
	BrokenCDF     float64 `json:"broken_cdf"`
	RateLowerPerS float64 `json:"rate_lower_per_s"`
	InflightBound int64   `json:"inflight_bound"`
	Alpha         float64 `json:"alpha"`
	MinPreCount   int64   `json:"min_pre_count"`
	Verdict       string  `json:"verdict"`
}

// The tail-label rule's mechanism constants (gen-b TailAlpha,
// TailMinPreCount, zOneSided) and verdicts.
const (
	TailAlpha        = 0.05
	TailMinPreCount  = 20
	TailInFlightOnly = "IN_FLIGHT_ONLY"
	TailNotSeparable = "NOT_SEPARABLE"
	TailPreCountLow  = "PRE_COUNT_LOW"
	TailAboveBound   = "ABOVE_IN_FLIGHT_BOUND"
	TailReadFailed   = "READ_FAILED"
	zTailOneSided    = 1.6448536269514722
)

// tailVerdict independently recomputes the AFTER_RESTORE_TAIL decision, the
// rate-free rule of gen-b TailVerdictFor (delta-4 N5-a): READ_FAILED on an
// impossible input; the in-flight bound ceil(rateLo x maxInflight), rateLo
// the closed-form Poisson lower bound of nPre over the pre-removal window;
// PRE_COUNT_LOW below 20 pre-removal calls; pLo the one-sided Wilson lower
// bound of fPre / nPre (0, or no tail calls: NOT_SEPARABLE); "broken
// through the tail" rejected only when P(Binomial(nTail, pLo) <= k) <= 0.05;
// then k above the bound is ABOVE_IN_FLIGHT_BOUND, else IN_FLIGHT_ONLY.
func tailVerdict(nPre, fPre int64, preWindow, tail, maxInflight time.Duration, nTail, k int64) tailDecision {
	d := tailDecision{PreCount: nPre, PreFailures: fPre, PreWindowNS: int64(preWindow), TailExercised: nTail, Alpha: TailAlpha,
		MinPreCount: TailMinPreCount, BrokenCDF: 1}
	if preWindow <= 0 || tail <= 0 || maxInflight <= 0 || fPre < 0 || fPre > nPre || k < 0 || k > nTail {
		d.Verdict = TailReadFailed

		return d
	}
	d.RateLowerPerS = poissonLower(nPre) / preWindow.Seconds()
	d.InflightBound = int64(math.Ceil(d.RateLowerPerS * maxInflight.Seconds()))
	if nPre < TailMinPreCount {
		d.Verdict = TailPreCountLow

		return d
	}
	d.FailureLowerP = wilsonLower(fPre, nPre)
	if d.FailureLowerP <= 0 || nTail == 0 {
		d.Verdict = TailNotSeparable

		return d
	}
	d.BrokenCDF = tailBinomialCDF(k, nTail, d.FailureLowerP)
	switch {
	case d.BrokenCDF > TailAlpha:
		d.Verdict = TailNotSeparable
	case k > d.InflightBound:
		d.Verdict = TailAboveBound
	default:
		d.Verdict = TailInFlightOnly
	}

	return d
}

// wilsonLower is the one-sided (1 - TailAlpha) Wilson score lower bound of
// x / n.
func wilsonLower(x, n int64) float64 {
	if n <= 0 || x <= 0 {
		return 0
	}
	p, nn, z := float64(x)/float64(n), float64(n), zTailOneSided
	lo := (p + z*z/(2*nn) - z*math.Sqrt(p*(1-p)/nn+z*z/(4*nn*nn))) / (1 + z*z/nn)

	return math.Max(0, lo)
}

// tailBinomialCDF is P(X <= k) for X ~ Binomial(n, p), summed in log space.
func tailBinomialCDF(k, n int64, p float64) float64 {
	switch {
	case k < 0:
		return 0
	case k >= n || p <= 0:
		return 1
	case p >= 1:
		return 0
	}
	lgN, _ := math.Lgamma(float64(n) + 1)
	c := 0.0
	for i := int64(0); i <= k; i++ {
		lgI, _ := math.Lgamma(float64(i) + 1)
		lgR, _ := math.Lgamma(float64(n-i) + 1)
		c += math.Exp(lgN - lgI - lgR + float64(i)*math.Log(p) + float64(n-i)*math.Log1p(-p))
	}

	return math.Min(1, c)
}

// poissonLower is the one-sided (1 - TailAlpha) lower confidence bound of a
// Poisson mean from n events, chi2_alpha(2n) / 2 in the Wilson-Hilferty
// closed form (gen-b delta-4 N5-b).
func poissonLower(n int64) float64 {
	if n <= 0 {
		return 0
	}
	nu := 2 * float64(n)
	q := 1 - 2/(9*nu) - zTailOneSided*math.Sqrt(2/(9*nu))

	return math.Max(0, nu*q*q*q/2)
}

// tailFloatEq compares a recorded float of the tail decision with its
// recomputation (relative 1e-9: the recorder and the checkers may differ in
// the last bits of lgamma / exp).
func tailFloatEq(a, b float64) bool {
	return math.Abs(a-b) <= 1e-9*math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
}

// recoveryAnchorV4 is Q01-RECOVERY-ANCHOR (v4 only): the episode's recovery
// anchor is the one the record froze, and an AFTER_RESTORE_TAIL recovery
// starts exactly at the removal plus the tail (within the clock skew). A
// record without an anchor admits only the v1-v3 anchors (removal, or
// EFFECT_END under the v3 exception).
func (e *evaluation) recoveryAnchorV4(anchor string, tailNS int64, conf tailConfirmation, applied, cleared float64, R window) {
	if e.tol.Contract != ContractV4 {
		return
	}
	want := e.tol.RecoveryAnchor
	vals := map[string]float64{"recovery_start_after_removal_s": R.a - cleared}
	switch {
	case want == nil && anchor == RecoveryAnchorAfterRestoreTail:
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, "the episode used AFTER_RESTORE_TAIL, which the record did not freeze", vals)
	case want == nil && anchor != "" && anchor != "EFFECT_END":
		// Fail closed on any anchor newer than the v1-v3 ones (the E4 v11
		// AFTER_CAUSE_REMOVAL among them): the record froze none.
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, fmt.Sprintf("the episode used recovery anchor %q, which the record did not freeze (a record without an anchor admits only the removal or EFFECT_END)%s",
			anchor, PostCauseAnchorNote(anchor)), vals)
	case want == nil:
		e.add("Q01-RECOVERY-ANCHOR", StatusPass, "", vals)
	case anchor != want.Mode:
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, fmt.Sprintf("the episode's recovery anchor %q is not the frozen %s", anchor, want.Mode), vals)
	case tailNS != int64(want.TailS)*int64(time.Second):
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, fmt.Sprintf("recovery_tail_ns %d is not the frozen tail_s %d", tailNS, want.TailS), vals)
	case math.Abs(R.a-(cleared+float64(want.TailS))) > e.tol.Timing.MaxClockSkewSeconds:
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, fmt.Sprintf("RECOVERY starts %.3f s after the removal, not at the frozen tail %d s", R.a-cleared, want.TailS), vals)
	case conf.present && (conf.affected == nil || conf.bound == nil || !conf.hasPre || !conf.hasAttr || !conf.hasTD):
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, "an AFTER_RESTORE_TAIL recovery_confirmation without tail_affected, inflight_bound, pre_removal, attribution and tail_decision", vals)
	case conf.present && (conf.preStart != applied || conf.preEnd != cleared):
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, "pre_removal is not the fault-active period [applied, clearance)", vals)
	case conf.present && (conf.attrStart != cleared || conf.attrEnd != R.a):
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, "the attribution read is not the tail [clearance, recovery start)", vals)
	case conf.present && want.MaxInflightS == nil:
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, "max_inflight_s is not frozen: the in-flight bound cannot be recomputed", vals)
	case conf.present:
		// gen-b delta-4 N5-a, recomputed independently from the two raw
		// reads (review delta-2 D-3).
		k := *conf.affected
		maxInflight := time.Duration(*want.MaxInflightS * float64(time.Second))
		got := tailVerdict(conf.pre.exercised, conf.pre.affected, conf.preWindow, time.Duration((R.a-cleared)*float64(time.Second)), maxInflight,
			conf.attr.exercised, conf.attr.affected)
		if conf.pre.reason != "" || conf.attr.reason != "" {
			got.Verdict = TailReadFailed
		}
		rec := conf.td
		vals["max_inflight_s"], vals["pre_count"], vals["pre_failures"], vals["tail_exercised"] = *want.MaxInflightS, float64(got.PreCount), float64(got.PreFailures), float64(got.TailExercised)
		vals["inflight_bound"], vals["tail_affected"], vals["broken_cdf"], vals["failure_lower_p"] = float64(got.InflightBound), float64(k), got.BrokenCDF, got.FailureLowerP
		vals["rate_lower_per_s"] = got.RateLowerPerS
		switch {
		case rec.Alpha != TailAlpha || rec.MinPreCount != TailMinPreCount:
			e.add("Q01-RECOVERY-ANCHOR", StatusFail, fmt.Sprintf("the tail decision's alpha %g / min_pre_count %d are not the rule's %g / %d", rec.Alpha, rec.MinPreCount, TailAlpha, TailMinPreCount), vals)
		case k != conf.attr.affected:
			e.add("Q01-RECOVERY-ANCHOR", StatusFail, fmt.Sprintf("tail_affected %d is not the attribution read's affected-call count %d", k, conf.attr.affected), vals)
		case rec.PreCount != got.PreCount || rec.PreFailures != got.PreFailures || rec.PreWindowNS != got.PreWindowNS || rec.TailExercised != got.TailExercised:
			e.add("Q01-RECOVERY-ANCHOR", StatusFail, fmt.Sprintf("the tail decision's inputs (pre %d/%d over %d ns, tail %d) are not the reads' (pre %d/%d over %d ns, tail %d)",
				rec.PreFailures, rec.PreCount, rec.PreWindowNS, rec.TailExercised, got.PreFailures, got.PreCount, got.PreWindowNS, got.TailExercised), vals)
		case *conf.bound != got.InflightBound || rec.InflightBound != got.InflightBound || rec.Verdict != got.Verdict ||
			!tailFloatEq(rec.RateLowerPerS, got.RateLowerPerS) || !tailFloatEq(rec.FailureLowerP, got.FailureLowerP) || !tailFloatEq(rec.BrokenCDF, got.BrokenCDF):
			e.add("Q01-RECOVERY-ANCHOR", StatusFail, fmt.Sprintf("the recorded tail decision does not match its recomputation (bound %d / %d / %d, verdict %s / %s, rate_lo %g / %g, p_lo %g / %g, broken_cdf %g / %g)",
				*conf.bound, rec.InflightBound, got.InflightBound, rec.Verdict, got.Verdict, rec.RateLowerPerS, got.RateLowerPerS, rec.FailureLowerP, got.FailureLowerP, rec.BrokenCDF, got.BrokenCDF), vals)
		case conf.confirmed && got.Verdict != TailInFlightOnly:
			e.add("Q01-RECOVERY-ANCHOR", StatusFail, fmt.Sprintf("a confirmed recovery without an IN_FLIGHT_ONLY tail decision (%s): only IN_FLIGHT_ONLY may exclude the tail", got.Verdict), vals)
		default:
			vals["tail_s"] = float64(want.TailS)
			e.add("Q01-RECOVERY-ANCHOR", StatusPass, "", vals)
		}
	default:
		// Fail-closed (review delta-4 MINOR-2): an AFTER_RESTORE_TAIL episode
		// without its recovery_confirmation has no tail decision, so the tail
		// it excludes from RECOVERY is unjustified.
		vals["tail_s"] = float64(want.TailS)
		if want.MaxInflightS != nil {
			vals["max_inflight_s"] = *want.MaxInflightS
		}
		e.add("Q01-RECOVERY-ANCHOR", StatusFail, "an AFTER_RESTORE_TAIL episode without its recovery_confirmation (no tail decision): the excluded tail is unjustified", vals)
	}
}

// excludesNoChangeV4 is ExcludesNoChange over the v4 catalogue.
func excludesNoChangeV4(c Criterion) bool {
	switch MechanismMetrics[c.Metric].Kind {
	case KindRatio:
		return (c.Op == OpAtLeast && c.Value > 1) || (c.Op == OpAtMost && c.Value < 1)
	case KindEvent:
		return c.Op == OpAtLeast && c.Value > 0
	case KindProportion:
		if c.Check != nil && c.Check.Test == TestBinomialBand && c.Check.P0 != nil {
			return *c.Check.P0-c.Value > 0
		}
		if c.Check != nil && c.Check.Test == TestBinomialUpper {
			return c.Op == OpAtLeast && c.Value >= 0 // H1: above the measured baseline
		}

		return c.Op == OpAtLeast && c.Value > 0
	case KindDelta:
		return (c.Op == OpAtLeast && c.Value > 0) || (c.Op == OpAtMost && c.Value < 0)
	}

	return false
}

// validateV4 refuses an incomplete or inconsistent v4 record.
func (t Tolerances) validateV4() []string {
	var why []string
	bad := func(f string, a ...any) { why = append(why, fmt.Sprintf(f, a...)) }
	switch s := t.Shape; {
	case s == nil:
		bad("shape is required by %s", ContractV4)
	case !shapeRE.MatchString(s.ScenarioShape):
		bad("shape.scenario_shape %q is not a scenario shape", s.ScenarioShape)
	case s.FaultCount != 1:
		bad("shape.fault_count %d: this evaluator judges one fault (a compound episode is judged by q01c)", s.FaultCount)
	}
	if d := t.Derivation; d == nil {
		bad("derivation is required by %s", ContractV4)
	} else {
		if !sha256HexRE.MatchString(d.DerivationSHA256) || !sha256HexRE.MatchString(d.PolicySHA256) {
			bad("derivation.derivation_sha256 and policy_sha256 must be lowercase sha256 hex")
		}
		if at, err := time.Parse(time.RFC3339Nano, d.FrozenAt); err != nil || at.IsZero() {
			bad("derivation.frozen_at %q is not an RFC 3339 instant", d.FrozenAt)
		}
	}
	if a := t.RecoveryAnchor; a != nil && (a.Mode != RecoveryAnchorAfterRestoreTail || a.TailS < 1 || a.TailS > 300) {
		bad("recovery_anchor: mode %s with tail_s in [1, 300] (the executor's bound)", RecoveryAnchorAfterRestoreTail)
	} else if a != nil && (a.MaxInflightS != nil) != (a.MaxInflightProvenance != "") {
		bad("recovery_anchor.max_inflight_s and max_inflight_provenance go together (I5 1.6)")
	} else if a != nil && a.MaxInflightS != nil && (!(*a.MaxInflightS > 0 && *a.MaxInflightS <= 300) || float64(a.TailS) > *a.MaxInflightS) {
		bad("recovery_anchor.max_inflight_s must be in (0, 300] and >= tail_s")
	} else if a != nil && a.MaxInflightS != nil && !maxInflightProvenances[a.MaxInflightProvenance] {
		bad("recovery_anchor.max_inflight_provenance %q, want MEASURED, DECLARED or ESTIMATE", a.MaxInflightProvenance)
	}
	if !sha256HexRE.MatchString(t.ContentSHA256) {
		bad("content_sha256: a %s record is stamped (common.stamp)", ContractV4)
	}
	type fam struct {
		alpha float64
		m     int
		tests []string
		rules []string
	}
	families := map[string]*fam{}
	seen := map[string]bool{}
	ids := make([]string, 0, len(t.Families))
	for id := range t.Families {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		f := t.Families[id]
		for gi, group := range [][]Criterion{f.Effect, f.Recovery} {
			for i, c := range group {
				where := fmt.Sprintf("families.%s.%s[%d]", id, []string{"effect", "recovery"}[gi], i)
				spec, known := MechanismMetrics[c.Metric]
				if known && spec.Compound {
					bad("%s: %s is an I10 compound_only metric (judged by q01c, never by single-fault Q01)", where, c.Metric)
				}
				k := c.Check
				if k == nil {
					bad("%s: check is required by %s (the contract check: id, H0/H1, direction, alpha_allocated, n_required, test)", where, ContractV4)

					continue
				}
				if !checkIDRE.MatchString(k.ID) {
					bad("%s: check.id %q", where, k.ID)
				} else if seen[k.ID] {
					bad("%s: check.id %s twice", where, k.ID)
				}
				seen[k.ID] = true
				if strings.TrimSpace(k.H0) == "" || strings.TrimSpace(k.H1) == "" {
					bad("%s: check.h0 and check.h1 must be stated", where)
				}
				if op, ok := v4Directions[k.Direction]; !ok {
					bad("%s: check.direction %q, want increase or decrease", where, k.Direction)
				} else if op != c.Op && k.Test != TestBinomialBand && k.Test != TestBinomialTwoSided {
					bad("%s: check.direction %s contradicts op %s", where, k.Direction, c.Op)
				}
				a := k.Alpha
				switch {
				case !checkIDRE.MatchString(a.HolmFamily):
					bad("%s: check.alpha_allocated.holm_family %q", where, a.HolmFamily)
				case !(a.FamilyAlpha > 0 && a.FamilyAlpha <= 0.5) || a.M < 1:
					bad("%s: check.alpha_allocated: family_alpha in (0, 0.5] and m >= 1 required", where)
				case math.Abs(a.DesignAlpha-a.FamilyAlpha/float64(a.M)) > 1e-12*a.FamilyAlpha:
					bad("%s: check.alpha_allocated.design_alpha %v is not family_alpha / m = %v", where, a.DesignAlpha, a.FamilyAlpha/float64(a.M))
				default:
					if _, ok := rankRule(a.RankRule); !ok {
						bad("%s: check.alpha_allocated.rank_rule %q: only %s or %s (step-down) is implemented", where, a.RankRule, RankRuleBonferroni, RankRuleHolm)
					}
					fa := families[a.HolmFamily]
					if fa == nil {
						fa = &fam{alpha: a.FamilyAlpha, m: a.M}
						families[a.HolmFamily] = fa
					} else if fa.alpha != a.FamilyAlpha || fa.m != a.M {
						bad("%s: holm_family %s states family_alpha %v / m %d, another check of it %v / %d", where, a.HolmFamily, a.FamilyAlpha, a.M, fa.alpha, fa.m)
					}
					fa.tests = append(fa.tests, k.Test)
					r, _ := rankRule(a.RankRule)
					fa.rules = append(fa.rules, r)
				}
				if hr := k.HistogramResolution; hr != nil && hr.Applies {
					ok := len(hr.BoundsS) > 0
					for i, b := range hr.BoundsS {
						ok = ok && b > 0 && !math.IsInf(b, 0) && (i == 0 || b > hr.BoundsS[i-1])
					}
					if !ok {
						bad("%s: check.histogram_resolution.bounds_s must be increasing finite bounds > 0", where)
					}
					if !histogramMetrics[c.Metric] {
						bad("%s: check.histogram_resolution applies, but %s is not a histogram metric", where, c.Metric)
					}
				}
				if k.Guard {
					// I4 1.7: effect and recovery checks may not be guards (a
					// record-only guard is also refused by the -contract binding).
					bad("%s: check.guard: an effect / recovery criterion may not be a guard (guards are guard_checks)", where)
				}
				if k.OnFail != "" && k.OnFail != OnFailReject && k.OnFail != OnFailInconclusive {
					bad("%s: check.on_fail %q, want REJECT or INCONCLUSIVE", where, k.OnFail)
				} else if k.OnFail == OnFailInconclusive {
					bad("%s: on_fail INCONCLUSIVE is allowed only on a guard check (I4 1.8)", where)
				}
				if k.Role != "" {
					bad("%s: check.role belongs to stationarity_checks entries only", where)
				}
				if c.Metric == MetricGateADeparture {
					bad("%s: %s is judged only by a guard check (guard_checks)", where, c.Metric)
				}
				if ni := k.NonInferiority; ni != nil {
					if !(ni.Rho > 0 && ni.Rho <= 1) || math.IsNaN(ni.Nominal) || math.IsInf(ni.Nominal, 0) {
						bad("%s: check.non_inferiority needs 0 < rho <= 1 and a finite nominal", where)
					}
					if math.Abs(ni.Bar-c.Value) > 1e-12*math.Max(1, math.Abs(ni.Bar)) {
						bad("%s: check.non_inferiority.bar %v is not the criterion value %v", where, ni.Bar, c.Value)
					}
					if k.Test != TestThreshold {
						bad("%s: check.non_inferiority applies to a %s check", where, TestThreshold)
					}
				}
				if k.NEffectiveInflation != 0 && !(k.NEffectiveInflation >= 1) {
					bad("%s: check.n_effective_inflation must be >= 1", where)
				}
				if k.NRequired.Value < 1 || !nUnits[k.NRequired.Unit] {
					bad("%s: check.n_required needs value >= 1 and an I4 unit", where)
				} else if known && k.NRequired.Unit != spec.Unit {
					bad("%s: check.n_required.unit %s, %s counts %s", where, k.NRequired.Unit, c.Metric, spec.Unit)
				}
				if (k.ErrorPPM != nil) != (c.Metric == MetricBinomialFractionConsistent && k.Test == TestBinomialTwoSided) {
					bad("%s: check.error_ppm is %s's %s field only", where, MetricBinomialFractionConsistent, TestBinomialTwoSided)
				}
				if k.Test != TestBinomialBand && k.Test != TestBinomialTwoSided && k.P0 != nil {
					bad("%s: check.p0 is a %s / %s field", where, TestBinomialBand, TestBinomialTwoSided)
				}
				if (c.Metric == MetricLatencyExceedanceFraction) != (k.ThresholdS != nil) {
					bad("%s: check.threshold_s is required by, and only by, %s", where, MetricLatencyExceedanceFraction)
				} else if k.ThresholdS != nil && !(*k.ThresholdS > 0) {
					bad("%s: check.threshold_s must be > 0", where)
				}
				if (c.Metric == MetricSlotDatastoreSlowFraction) != (k.SlowThresholdS != nil) {
					bad("%s: check.slow_threshold_s is required by, and only by, %s", where, MetricSlotDatastoreSlowFraction)
				} else if k.SlowThresholdS != nil && !(*k.SlowThresholdS > 0) {
					bad("%s: check.slow_threshold_s must be > 0", where)
				}
				switch k.Test {
				case TestThreshold:
				case TestBinomialBand:
					if known && spec.Kind != KindProportion {
						bad("%s: %s needs a proportion metric, %s is %s", where, k.Test, c.Metric, spec.Kind)
					}
					if c.Op != OpAtMost || !(c.Value > 0 && c.Value < 1) {
						bad("%s: %s is |k/n - p0| <= tolerance (op <=, 0 < tolerance < 1)", where, k.Test)
					}
					// p0 = 0 is a recovery band around no error at all.
					if k.P0 == nil || !(*k.P0 >= 0 && *k.P0 < 1) {
						bad("%s: %s needs check.p0 in [0, 1)", where, k.Test)
					}
				case TestBinomialTwoSided:
					if known && spec.Kind != KindProportion {
						bad("%s: %s needs a proportion metric, %s is %s", where, k.Test, c.Metric, spec.Kind)
					}
					if c.Metric == MetricBinomialFractionConsistent {
						// I10 1.5: the expected fraction comes from error_ppm and the measured baseline.
						if k.ErrorPPM == nil || !(*k.ErrorPPM >= 0 && *k.ErrorPPM < 1e6) || k.P0 != nil {
							bad("%s: %s on %s needs check.error_ppm in [0, 1e6) and no check.p0 (expected = p + (1 - p) x baseline)", where, k.Test, c.Metric)
						}
					} else if k.P0 == nil || !(*k.P0 >= 0 && *k.P0 < 1) {
						bad("%s: %s needs check.p0 in [0, 1)", where, k.Test)
					}
				case TestBinomialUpper:
					if known && spec.Kind != KindProportion {
						bad("%s: %s needs a proportion metric, %s is %s", where, k.Test, c.Metric, spec.Kind)
					}
					if c.Op != OpAtLeast || !(c.Value >= 0 && c.Value < 1) {
						bad("%s: %s tests H0: p <= p_baseline + value (op >=, 0 <= value < 1)", where, k.Test)
					}
				default:
					bad("%s: check.test %q, want %s, %s, %s or %s", where, k.Test, TestThreshold, TestBinomialBand, TestBinomialUpper, TestBinomialTwoSided)
				}
				if (c.Metric == MetricTargetPodReplaced || c.Metric == MetricTargetReadinessGapS) && k.NRequired.Value != 1 {
					bad("%s: %s counts the replacement event; n_required.value must be 1", where, c.Metric)
				}
			}
		}
	}
	for i, c := range t.StationarityChecks {
		where := fmt.Sprintf("stationarity_checks[%d]", i)
		k := c.Check
		spec := MechanismMetrics[c.Metric]
		switch {
		case k == nil:
			bad("%s: check is required", where)
		case k.Guard || k.OnFail == OnFailInconclusive:
			bad("%s: a stationarity check is not a guard (guards are guard_checks)", where)
		case k.Test != TestThreshold:
			bad("%s: only %s stationarity checks are defined", where, TestThreshold)
		case k.Role == "baseline" && c.Metric != MetricBaselineNon2xxLevel && c.Metric != MetricBaselineQueueLevel:
			bad("%s: a baseline check judges %s or %s, not %s", where, MetricBaselineNon2xxLevel, MetricBaselineQueueLevel, c.Metric)
		case k.Role == "stationarity" && spec.Kind != KindDelta && spec.Kind != KindRatio:
			bad("%s: a stationarity check judges a delta or ratio metric (P against B), not %s", where, c.Metric)
		case k.Role != "baseline" && k.Role != "stationarity":
			bad("%s: check.role %q, want baseline or stationarity", where, k.Role)
		case !checkIDRE.MatchString(k.ID) || seen[k.ID]:
			bad("%s: check.id %q is invalid or not unique", where, k.ID)
		default:
			seen[k.ID] = true
			if _, ok := rankRule(k.Alpha.RankRule); !ok || !(k.Alpha.FamilyAlpha > 0 && k.Alpha.FamilyAlpha <= 0.5) || k.Alpha.M < 1 ||
				math.Abs(k.Alpha.DesignAlpha-k.Alpha.FamilyAlpha/float64(k.Alpha.M)) > 1e-12*k.Alpha.FamilyAlpha {
				bad("%s: check.alpha_allocated is incomplete or inconsistent", where)
			}
			if k.NRequired.Value < 1 || !nUnits[k.NRequired.Unit] || k.NRequired.Unit != spec.Unit {
				bad("%s: check.n_required needs value >= 1 and %s's unit", where, c.Metric)
			}
			if _, ok := v4Directions[k.Direction]; !ok {
				bad("%s: check.direction %q", where, k.Direction)
			}
		}
	}
	for i, c := range t.GuardChecks {
		where := fmt.Sprintf("guard_checks[%d]", i)
		k := c.Check
		switch {
		case k == nil:
			bad("%s: check is required", where)
		case !k.Guard || k.OnFail != OnFailInconclusive:
			bad("%s: a guard check has guard true and on_fail INCONCLUSIVE (I4 1.7)", where)
		case c.Metric != MetricGateADeparture:
			bad("%s: %s: only %s guard checks are defined", where, c.Metric, MetricGateADeparture)
		case func() bool {
			g, err := parseGateDeparture(k.ToleranceRef)
			// criterion.value is z_crit rounded to 10 significant digits.
			return err != nil || math.Abs(c.Value-g.zcrit) > 5e-10*math.Max(1, math.Abs(g.zcrit)) || c.Op != OpAtMost
		}():
			bad("%s: a gate_a_departure guard pins gate_a_departure.v1 in tolerance_ref, with criterion <= z_crit (10 significant digits)", where)
		case !checkIDRE.MatchString(k.ID) || seen[k.ID]:
			bad("%s: check.id %q is invalid or not unique", where, k.ID)
		default:
			seen[k.ID] = true
			if _, ok := rankRule(k.Alpha.RankRule); !ok || !(k.Alpha.FamilyAlpha > 0 && k.Alpha.FamilyAlpha <= 0.5) || k.Alpha.M < 1 ||
				math.Abs(k.Alpha.DesignAlpha-k.Alpha.FamilyAlpha/float64(k.Alpha.M)) > 1e-12*k.Alpha.FamilyAlpha {
				bad("%s: check.alpha_allocated is incomplete or inconsistent", where)
			}
			if k.NRequired.Value < 1 || !nUnits[k.NRequired.Unit] {
				bad("%s: check.n_required needs value >= 1 and an I4 unit", where)
			}
		}
	}
	for name, f := range families {
		if len(f.tests) > f.m {
			bad("holm_family %s: %d checks in the record, m = %d", name, len(f.tests), f.m)
		}
		holm := false
		for i, r := range f.rules {
			if r != f.rules[0] {
				bad("holm_family %s: its checks state different rank rules", name)
			}
			holm = holm || (r == RankRuleHolm && i >= 0)
		}
		if holm {
			ok := len(f.tests) == f.m
			for _, t := range f.tests {
				ok = ok && t == TestBinomialUpper
			}
			if !ok {
				bad("holm_family %s: rank_rule holm needs all m = %d checks of the family to be %s checks in this record (Holm step-down needs every p-value); state %s instead",
					name, f.m, TestBinomialUpper, RankRuleBonferroni)
			}
		}
	}

	return why
}

// v4State carries the binomial_upper checks until every criterion is measured.
type v4State struct {
	upper []upperPending
}

type upperPending struct {
	// idx is the check's place in the verdict (a placeholder, in criteria
	// order, filled by finishV4).
	idx     int
	checkID string
	c       Criterion
	vals    map[string]float64
	p       float64
	missing string
}

// criteriaV4 judges a v4 criteria group: one check per criterion
// ("<group>:<check id>"), each with its value, n and test values.
func (e *evaluation) criteriaV4(id string, x *export, B, w, after, gw window, cs []Criterion) {
	for _, c := range cs {
		k := c.Check
		cid := id + ":" + k.ID
		// failed is a check that does not hold: FAIL, or for a guard check
		// MISSING (INCONCLUSIVE, never REJECT).
		failed := func(detail string, vals map[string]float64) {
			st, d := failStatus(k, detail)
			e.add(cid, st, d, vals)
		}
		m := e.metricV4(x, c, B, w, after, gw)
		infl := k.NEffectiveInflation
		if infl == 0 {
			infl = 1
		}
		need := float64(k.NRequired.Value) * infl
		vals := map[string]float64{"design_alpha": k.Alpha.DesignAlpha, "n_required": float64(k.NRequired.Value), "n_needed": need}
		if ni := k.NonInferiority; ni != nil {
			vals["rho"], vals["nominal"] = ni.Rho, ni.Nominal
		}
		for key, val := range m.extra {
			vals[key] = val
		}
		// Order (shared with the independent evaluator, so details and value
		// keys match): measurement, histogram bounds, bucket widths, sample
		// sufficiency, then the test.
		miss := m.why
		if miss == "" {
			vals["value"], vals["n"] = m.v, m.n
			if hr := k.HistogramResolution; hr != nil && hr.Applies {
				miss = resolutionMiss(c, m, hr, vals)
			}
			if miss == "" && m.n < need {
				miss = fmt.Sprintf("n = %.0f %s < n_required %d x inflation %g (sample-sufficiency rule)", m.n, k.NRequired.Unit, k.NRequired.Value, infl)
			}
		} else {
			miss = c.Metric + ": " + miss
		}
		switch k.Test {
		case TestThreshold:
			switch {
			case miss != "":
				e.add(cid, StatusMissing, miss, vals)
			case (c.Op == OpAtLeast && m.v >= c.Value) || (c.Op == OpAtMost && m.v <= c.Value):
				e.add(cid, StatusPass, "", vals)
			default:
				failed(fmt.Sprintf("%s = %.4f, criterion %s %g (H1 not shown; H0: %s)", c.Metric, m.v, c.Op, c.Value, k.H0), vals)
			}
		case TestBinomialBand:
			p0 := *k.P0
			vals["p0"], vals["tolerance"] = p0, c.Value
			if miss != "" {
				e.add(cid, StatusMissing, miss, vals)

				continue
			}
			// Feasibility on the smaller effective n (review D-1).
			ke, ne := effFloor(m.k, infl), effFloor(m.n, infl)
			vals["k"], vals["k_eff"], vals["n_eff"] = m.k, float64(ke), float64(ne)
			an := bandAlpha(ne, p0, c.Value)
			vals["alpha_n"] = an
			switch {
			case an > k.Alpha.DesignAlpha:
				e.add(cid, StatusMissing, fmt.Sprintf("the exact false-fail rate alpha(n_eff = %d) = %.5f exceeds design_alpha %g", ne, an, k.Alpha.DesignAlpha), vals)
			case math.Abs(m.v-p0) <= c.Value:
				e.add(cid, StatusPass, "", vals)
			default:
				failed(fmt.Sprintf("%s = %.4f (k %.0f / n %.0f), |k/n - %g| > %g (alpha(n) = %.5f)", c.Metric, m.v, m.k, m.n, p0, c.Value, an), vals)
			}
		case TestBinomialTwoSided:
			if miss != "" {
				e.add(cid, StatusMissing, miss, vals)

				continue
			}
			var p0 float64
			if k.ErrorPPM != nil {
				pi := *k.ErrorPPM / 1e6
				p0 = pi + (1-pi)*m.base
				vals["p_injected"], vals["p_baseline"] = pi, m.base
			} else {
				p0 = *k.P0
			}
			vals["p0"] = p0
			// The larger p over k rounded down and up, n rounded up (review D-1).
			ne := effCeil(m.n, infl)
			kf, kc := effFloor(m.k, infl), effCeil(m.k, infl)
			if kf > ne {
				kf = ne
			}
			if kc > ne {
				kc = ne
			}
			p := math.Max(binomialTwoSided(kf, ne, p0), binomialTwoSided(kc, ne, p0))
			vals["k"], vals["k_eff_floor"], vals["k_eff_ceil"], vals["n_eff"], vals["p_value"] = m.k, float64(kf), float64(kc), float64(ne), p
			if p > k.Alpha.DesignAlpha {
				e.add(cid, StatusPass, "", vals)
			} else {
				failed(fmt.Sprintf("%s = %.4f (k %.0f / n %.0f): two-sided exact p = %.5f <= design_alpha %g: the realised fraction is not consistent with p0 %g",
					c.Metric, m.v, m.k, m.n, p, k.Alpha.DesignAlpha, p0), vals)
			}
		case TestBinomialUpper:
			p := 1.0
			if miss == "" {
				// I10 1.7 BINOMIAL_EFFECTIVE_COUNTS (D-STAT-1): dispersion-deflated
				// effective counts, baseline and window alike.
				kB, nB, kw, nw := upperEff(m.kb, m.nb, m.k, m.n, infl)
				u := cpUpper(kB, nB, k.Alpha.DesignAlpha/2)
				vals["k"], vals["k_baseline"], vals["n_baseline"], vals["p_baseline"] = m.k, m.kb, m.nb, m.base
				vals["k_eff"], vals["n_eff"], vals["k_baseline_eff"], vals["n_baseline_eff"] = float64(kw), float64(nw), float64(kB), float64(nB)
				vals["u_baseline"], vals["p_null"] = u, math.Min(1, u+c.Value)
				p = upperPValue(kB, nB, kw, nw, c.Value)
				vals["p_value"] = p
			}
			e.checks = append(e.checks, Check{ID: cid})
			e.v4.upper = append(e.v4.upper, upperPending{idx: len(e.checks) - 1, checkID: cid, c: c, vals: vals, p: p, missing: miss})
		}
	}
}

// finishV4 decides the binomial_upper checks (v4 only): by Holm's
// step-down within a holm_family whose every check (m of them) is a
// binomial_upper check, otherwise each at its design_alpha. A Holm member
// whose p-value is missing is MISSING, ranks with p = 1, and stops the
// step-down (conservative).
func (e *evaluation) finishV4() {
	if e.tol.Contract != ContractV4 || len(e.v4.upper) == 0 {
		return
	}
	byFam := map[string][]int{}
	for i, u := range e.v4.upper {
		byFam[u.c.Check.Alpha.HolmFamily] = append(byFam[u.c.Check.Alpha.HolmFamily], i)
	}
	fams := make([]string, 0, len(byFam))
	for f := range byFam {
		fams = append(fams, f)
	}
	sort.Strings(fams)
	for _, f := range fams {
		idx := byFam[f]
		a := e.v4.upper[idx[0]].c.Check.Alpha
		// The record states the rule (validated: Holm only where every
		// check of the family is a p-value test here).
		rule, _ := rankRule(a.RankRule)
		holm := rule == RankRuleHolm
		if !holm {
			for _, i := range idx {
				u := e.v4.upper[i]
				u.vals["rule_holm"] = 0
				switch {
				case u.missing != "":
					e.setAt(u.idx, StatusMissing, u.missing, u.vals)
				case u.p <= u.c.Check.Alpha.DesignAlpha:
					e.setAt(u.idx, StatusPass, "", u.vals)
				default:
					e.setAtFail(u, fmt.Sprintf("%s: exact one-sided p = %.5f > design_alpha %g (Bonferroni; holm_family %s): H0 (%s) not rejected",
						u.c.Metric, u.p, u.c.Check.Alpha.DesignAlpha, f, u.c.Check.H0), u.vals)
				}
			}

			continue
		}
		sort.SliceStable(idx, func(i, j int) bool { return e.v4.upper[idx[i]].p < e.v4.upper[idx[j]].p })
		stopped := false
		for rank, i := range idx {
			u := e.v4.upper[i]
			thr := a.FamilyAlpha / float64(a.M-rank)
			u.vals["rule_holm"], u.vals["holm_threshold"], u.vals["holm_m"] = 1, thr, float64(a.M)
			switch {
			case u.missing != "":
				stopped = true
				e.setAt(u.idx, StatusMissing, u.missing, u.vals)
			case !stopped && u.p <= thr:
				e.setAt(u.idx, StatusPass, "", u.vals)
			default:
				stopped = true
				e.setAtFail(u, fmt.Sprintf("%s: exact one-sided p = %.5f, Holm step %d of %d threshold %.5f (family %s alpha %g): H0 (%s) not rejected",
					u.c.Metric, u.p, rank+1, a.M, thr, f, a.FamilyAlpha, u.c.Check.H0), u.vals)
			}
		}
	}
}

// setAtFail fills a binomial_upper placeholder that does not hold: FAIL, or
// MISSING for a guard check.
func (e *evaluation) setAtFail(u upperPending, detail string, values map[string]float64) {
	st, d := failStatus(u.c.Check, detail)
	e.setAt(u.idx, st, d, values)
}

// failStatus is what a check that does not hold records: FAIL, or for a
// guard (on_fail INCONCLUSIVE, the only check that may have it, I4 1.8)
// MISSING with GUARD_DEPARTURE (INCONCLUSIVE, never REJECT).
func failStatus(k *CheckSpec, detail string) (string, string) {
	if k.Guard && k.OnFail == OnFailInconclusive {
		return StatusMissing, "GUARD_DEPARTURE: " + detail
	}

	return StatusFail, detail
}

// stationarityV4 judges the record's non-guard baseline / stationarity
// checks (stationarity_checks, bound to the contract's role baseline /
// stationarity checks), "Q01-STATIONARITY:<id>", in record order, after the
// family criteria and before the guards: a baseline check over the episode
// baseline B, a stationarity check over the pre-injection window P against B.
func (e *evaluation) stationarityV4(x *export, B, P window) {
	if e.tol.Contract != ContractV4 {
		return
	}
	for _, c := range e.tol.StationarityChecks {
		w := P
		if c.Check.Role == "baseline" {
			w = B
		}
		e.criteriaV4("Q01-STATIONARITY", x, B, w, w, w, []Criterion{c})
	}
}

// guardPrecedenceV4 is the guard precedence rule D-STAT-5 (lead, after
// statistical re-review #4 r6r5; replaces L-1, under which disposition
// false-REJECT was uncontrolled): when a pre-injection guard measurably
// departs (a MISSING check whose detail starts GUARD_DEPARTURE), Gate-A did
// not represent the episode, so EVERY FAIL becomes MISSING with detail
// GUARD_DEPARTURE and the disposition is INCONCLUSIVE. An unmeasured guard
// (MISSING for another reason) is never a departure.
//
// D-STAT-5a (lead): only SCIENTIFIC checks are downgraded (scientificCheck:
// effect, recovery, post-recovery, baseline, stationarity, pre-injection).
// Integrity and precondition checks -- freeze, identity, apply / remove,
// disposition, windows, Gate-A gap, telemetry, capture, recovery window,
// recovery anchor, queue drain, a guard's own INVALID -- are never
// downgraded: their FAIL stands.
func (e *evaluation) guardPrecedenceV4() {
	if e.tol.Contract != ContractV4 {
		return
	}
	departed := false
	for _, c := range e.checks {
		departed = departed || (c.Status == StatusMissing && strings.HasPrefix(c.Detail, "GUARD_DEPARTURE"))
	}
	if !departed {
		return
	}
	e.fail = false
	for i := range e.checks {
		c := &e.checks[i]
		if c.Status == StatusFail && scientificCheck(c.ID) {
			c.Status, c.Detail, e.miss = StatusMissing, "GUARD_DEPARTURE: "+c.Detail, true
		}
		if c.Status == StatusFail {
			e.fail = true
		}
	}
}

// gateADepartureEnabled gates the gate_a_departure.v1 judgement (A's spec
// V2-SC-1-r6-GATE-A-DEPARTURE-SPEC.v1, e1284f1a) until the statistical
// re-review confirms it: while false every guard check stays MISSING
// (fail-closed). Production never changes it; tests enable it through
// SetGateADepartureEnabled.
var gateADepartureEnabled = false

// SetGateADepartureEnabled switches the gate (tests and the post-review
// enablement only) and returns a function restoring the previous value.
func SetGateADepartureEnabled(on bool) (restore func()) {
	prev := gateADepartureEnabled
	gateADepartureEnabled = on

	return func() { gateADepartureEnabled = prev }
}

// scientificCheck reports a scientific Q01 check (D-STAT-5a): the family
// criteria and stationarity checks, the recovery agreement, and the
// stationarity / baseline sections. The same id set is the independent
// evaluator's.
func scientificCheck(id string) bool {
	for _, p := range []string{"Q01-EFFECT:", "Q01-FAMILY-RECOVERY:", "Q01-STATIONARITY:"} {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	switch id {
	case "Q01-RECOVERY", "Q01-POST-RECOVERY", "Q01-BASELINE", "Q01-PRE-INJECTION":
		return true
	}

	return false
}

// guardsV4 judges the record's guard checks (I4 1.7), "Q01-GUARD:<id>", in
// record order, over the windows the record judges (baseline: B,
// pre_injection: P). Until the gate opens every guard is MISSING.
func (e *evaluation) guardsV4(x *export, B, P window) {
	if e.tol.Contract != ContractV4 {
		return
	}
	for _, c := range e.tol.GuardChecks {
		k := c.Check
		infl := k.NEffectiveInflation
		if infl == 0 {
			infl = 1
		}
		cid := "Q01-GUARD:" + k.ID
		vals := map[string]float64{"design_alpha": k.Alpha.DesignAlpha, "n_required": float64(k.NRequired.Value), "n_needed": float64(k.NRequired.Value) * infl}
		if !gateADepartureEnabled {
			e.add(cid, StatusMissing, c.Metric+": two_sample_departure is not specified yet (fail-closed)", vals)

			continue
		}
		e.gateADeparture(cid, c, x, B, P, vals)
	}
}

// gateDepartureParams are a gate_a_departure.v1 tolerance_ref's keys.
type gateDepartureParams struct {
	statistic, series, window               string
	lengthS, stepS, q, reference, se, zcrit float64
	k                                       int
}

// parseGateDeparture reads "gate_a_departure.v1 key=value ..." (single spaces).
func parseGateDeparture(ref string) (gateDepartureParams, error) {
	var g gateDepartureParams
	parts := strings.Split(ref, " ")
	if len(parts) < 2 || parts[0] != "gate_a_departure.v1" {
		return g, fmt.Errorf("tolerance_ref %q is not a gate_a_departure.v1 line", ref)
	}
	kv := map[string]string{}
	for _, p := range parts[1:] {
		key, val, ok := strings.Cut(p, "=")
		if !ok || key == "" {
			return g, fmt.Errorf("tolerance_ref: %q is not key=value", p)
		}
		kv[key] = val
	}
	num := func(key string) (float64, error) {
		v, err := strconv.ParseFloat(kv[key], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("tolerance_ref: %s=%q", key, kv[key])
		}

		return v, nil
	}
	var err error
	for key, dst := range map[string]*float64{"length_s": &g.lengthS, "step_s": &g.stepS, "q": &g.q, "reference": &g.reference, "se": &g.se, "z_crit": &g.zcrit} {
		if *dst, err = num(key); err != nil {
			return g, err
		}
	}
	kw, err := num("base_windows")
	if err != nil || kw != math.Trunc(kw) || kw < 1 {
		return g, fmt.Errorf("tolerance_ref: base_windows=%q", kv["base_windows"])
	}
	g.k, g.statistic, g.series, g.window = int(kw), kv["statistic"], kv["series"], kv["window"]
	switch {
	case g.statistic != "ratio" && g.statistic != "p95" && g.statistic != "lograte":
		return g, fmt.Errorf("tolerance_ref: statistic %q", g.statistic)
	case g.series != "namespace":
		return g, fmt.Errorf("tolerance_ref: series %q", g.series)
	case g.window != "baseline" && g.window != "pre_injection":
		return g, fmt.Errorf("tolerance_ref: window %q", g.window)
	case !(g.stepS > 0) || !(g.se > 0) || !(g.lengthS > 0) || !(g.q > 0 && g.q < 1):
		return g, fmt.Errorf("tolerance_ref: step_s, se, length_s must be > 0 and q in (0, 1)")
	case int(math.Round(g.lengthS/g.stepS)) != g.k:
		return g, fmt.Errorf("tolerance_ref: base_windows %d is not round(length_s / step_s)", g.k)
	}

	return g, nil
}

// gateADeparture is the gate_a_departure spec v2 (0540f279; tolerance tag
// gate_a_departure.v1) section 4 on the judged window W:
// S(W) over its k base windows, D = (S - reference) / se, PASS iff |D| <=
// criterion.value, otherwise a guard departure (MISSING, INCONCLUSIVE). A
// missing base window or an undefined statistic is MISSING (not a
// departure); a window whose length is not length_s is a contract /
// measurement disagreement (FAIL, never a guard result).
func (e *evaluation) gateADeparture(cid string, c Criterion, x *export, B, P window, vals map[string]float64) {
	g, err := parseGateDeparture(c.Check.ToleranceRef)
	if err != nil {
		e.add(cid, StatusFail, "INVALID: "+err.Error(), vals)

		return
	}
	W := B
	if g.window == "pre_injection" {
		W = P
	}
	vals["reference"], vals["se"], vals["criterion"] = g.reference, g.se, c.Value
	if math.Abs(W.dur()-g.lengthS) > 1e-6 || math.Abs(W.dur()-float64(g.k)*g.stepS) > 1e-6 {
		e.add(cid, StatusFail, fmt.Sprintf("INVALID: the judged %s window is %.3f s, the contract pins length_s %g (k %d x step %g)", g.window, W.dur(), g.lengthS, g.k, g.stepS), vals)

		return
	}
	reqs := x.sel("http_requests_total", selector{})
	// Every base-window edge must be a scrape instant of the namespace
	// series; the base windows are cut at those instants (spec v2 5.8 (a)).
	have := map[float64]float64{}
	for _, t := range instants(reqs, W) {
		have[math.Round(t*1e3)/1e3] = t
	}
	edges := make([]float64, g.k+1)
	for i := range edges {
		t := W.a + float64(i)*g.stepS
		at, ok := have[math.Round(t*1e3)/1e3]
		if !ok {
			e.add(cid, StatusMissing, fmt.Sprintf("gate_a_departure: base window edge %.3f of the judged %s window has no scrape (n_below)", t, g.window), vals)

			return
		}
		edges[i] = at
	}
	bw := make([]window, g.k)
	for i := range bw {
		bw[i] = window{edges[i], edges[i+1]}
	}
	var S float64
	switch g.statistic {
	case "ratio", "lograte":
		if _, w1 := x.count(reqs, W); w1 != "" {
			e.add(cid, StatusMissing, "gate_a_departure: "+w1, vals)

			return
		}
		total := gateWindowSum(reqs, bw)
		if g.statistic == "lograte" {
			S = math.Log((total + 0.5) / float64(g.k))

			break
		}
		if !(total > 0) {
			e.add(cid, StatusMissing, "gate_a_departure: no request in the judged window", vals)

			return
		}
		var bad []series
		for _, s := range reqs {
			if !strings.HasPrefix(s.labels["status"], "2") {
				bad = append(bad, s)
			}
		}
		nb := 0.0
		if len(bad) > 0 {
			if _, w2 := x.count(bad, W); w2 != "" && w2 != "no series" {
				e.add(cid, StatusMissing, "gate_a_departure: "+w2, vals)

				return
			}
			nb = gateWindowSum(bad, bw)
		}
		S = nb / total
	case "p95":
		v, why := gateQuantile(x, g.q, bw)
		if why != "" {
			e.add(cid, StatusMissing, "gate_a_departure: "+why, vals)

			return
		}
		S = v
	}
	D := (S - g.reference) / g.se
	vals["value"], vals["d"] = S, D
	if math.Abs(D) <= c.Value {
		e.add(cid, StatusPass, "", vals)

		return
	}
	e.add(cid, StatusMissing, fmt.Sprintf("GUARD_DEPARTURE: |D| = %.4f > %g (S %.6g, reference %.6g, se %.6g)", math.Abs(D), c.Value, S, g.reference, g.se), vals)
}

// count is the summed counter increase of ss over w ("" or the reason).
func (x *export) count(ss []series, w window) (float64, string) {
	c, ok, why := sumIncrease(ss, w)
	if !ok {
		return 0, why
	}

	return c, ""
}

// gateWindowSum is a counter's namespace count over the judged window in the
// pinned order of spec v2 5.8 (a) / (f): each base window's count x_i (the
// series' increases over that base window), then the prefix sum P[i+1] =
// P[i] + x_i over the base windows in time order, left to right, plain IEEE
// double (no compensated summation). Resets and absent series are judged on
// the whole window by the caller.
func gateWindowSum(ss []series, bw []window) float64 {
	P := 0.0
	for _, w := range bw {
		x := 0.0
		for _, s := range ss {
			if inc, present, _ := increase(s, w); present {
				x += inc
			}
		}
		P += x
	}

	return P
}

// gateQuantile is the spec's quantile of the namespace duration histogram
// over the judged window (spec v2 section 4 and 5.8 (a)): one cumulative
// bucket map per base window (the series' increases over it); within each
// map a bound missing from it carries that map's running maximum; the k maps
// are summed bound by bound as prefix sums over the base windows in time
// order. Then rank = q x total, the first bound j with c_j >= rank, linear
// inside it from b_{j-1} (b_0 = c_0 = 0); +Inf or no observation is
// undefined.
func gateQuantile(x *export, q float64, bw []window) (float64, string) {
	maps := make([]map[float64]float64, len(bw))
	bounds := map[float64]bool{}
	for i := range maps {
		maps[i] = map[float64]float64{}
	}
	for _, s := range x.sel("http_request_duration_seconds_bucket", selector{}) {
		le := math.Inf(1)
		if s.labels["le"] != "+Inf" {
			v, err := strconv.ParseFloat(s.labels["le"], 64)
			if err != nil {
				return 0, "bucket bound " + s.labels["le"]
			}
			le = v
		}
		for i, w := range bw {
			inc, present, reset := increase(s, w)
			if reset {
				return 0, "counter reset"
			}
			if present {
				maps[i][le] += inc
				bounds[le] = true
			}
		}
	}
	les := make([]float64, 0, len(bounds))
	for le := range bounds {
		les = append(les, le)
	}
	sort.Float64s(les)
	cum := make([]float64, len(les))
	for _, m := range maps {
		run := 0.0
		for j, le := range les {
			v, ok := m[le]
			if !ok {
				v = run
			}
			run = math.Max(run, v)
			cum[j] += v
		}
	}
	if len(les) == 0 || !math.IsInf(les[len(les)-1], 1) || !(cum[len(cum)-1] > 0) {
		return 0, "no observation in the judged window"
	}
	rank := q * cum[len(cum)-1]
	bPrev, cPrev := 0.0, 0.0
	for i, le := range les {
		if cum[i] >= rank {
			if math.IsInf(le, 1) {
				return 0, "the quantile lies in the +Inf bucket"
			}
			frac := 0.0
			if cum[i] != cPrev {
				frac = (rank - cPrev) / (cum[i] - cPrev)
			}

			return bPrev + (le-bPrev)*frac, ""
		}
		bPrev, cPrev = le, cum[i]
	}

	return 0, "inconsistent buckets"
}

// setAt fills the placeholder check at idx (criteria order is kept).
func (e *evaluation) setAt(idx int, status, detail string, values map[string]float64) {
	c := &e.checks[idx]
	c.Status, c.Detail, c.Values = status, detail, values
	switch status {
	case StatusFail:
		e.fail = true
	case StatusMissing:
		e.miss = true
	}
}

func (t Tolerances) allCriteria() []Criterion {
	var out []Criterion
	for _, f := range t.Families {
		out = append(append(out, f.Effect...), f.Recovery...)
	}

	return out
}

// measured is one v4 metric measurement: value v, sufficiency count n, and
// for a proportion its count k and the baseline proportion base.
type measured struct {
	v, n, k, base float64
	// kb, nb are a proportion's baseline counts (binomial_upper's bound).
	kb, nb float64
	// les are the judged histogram's finite bounds; for a quantile metric,
	// qb / qw are the baseline / window quantiles and wb / ws the full widths
	// of the buckets holding them (histogram resolution, review M-1).
	les            []float64
	quantile       bool
	qb, qw, wb, ws float64
	why            string
	// extra are recorded check values (diagnostic; never decide).
	extra map[string]float64
}

func fail(why string) measured { return measured{why: why} }

// metricV4 is one v4 catalogue metric of window w against the baseline B.
func (e *evaluation) metricV4(x *export, c Criterion, B, w, after, gw window) measured {
	name := c.Metric
	t := selector{"service": e.in.TargetService}
	slot := selector{"service": e.in.TargetService, "datastore_slot": e.in.TargetSlot}
	queue := selector{"service": e.in.TargetService, "queue_slot": e.in.TargetSlot}
	tel := e.tol.Telemetry
	with := func(sel selector, k, v string) selector {
		out := selector{k: v}
		for a, b := range sel {
			out[a] = b
		}

		return out
	}
	count := func(ss []series, win window) (float64, string) {
		c, ok, why := sumIncrease(ss, win)
		if !ok {
			return 0, why
		}

		return c, ""
	}
	both := func(ss []series) (float64, string) {
		nb, w1 := count(ss, B)
		nw, w2 := count(ss, w)
		if w1 != "" || w2 != "" {
			return 0, strings.TrimSpace(w1 + " " + w2)
		}

		return math.Min(nb, nw), ""
	}
	cover := func(ss []series, what string, wins ...window) string {
		if len(ss) == 0 {
			return what + ": no series"
		}
		for _, win := range wins {
			if ok, why := coverage(ss, win, tel.MinSamples, tel.MaxGapSeconds); !ok {
				return what + ": " + why
			}
		}

		return ""
	}
	// proportion is the share of the series whose label key is not good.
	proportion := func(ss []series, key string, good func(string) bool, win window) (p, n, k float64, why string) {
		all, why := count(ss, win)
		if why != "" {
			return 0, 0, 0, why
		}
		if !(all > 0) {
			return 0, 0, 0, "no event in the window"
		}
		var badS []series
		for _, s := range ss {
			if !good(s.labels[key]) {
				badS = append(badS, s)
			}
		}
		if len(badS) > 0 {
			if v, ok, why := sumIncrease(badS, win); ok {
				k = v
			} else if why != "no series" {
				return 0, 0, 0, why
			}
		}

		return k / all, all, k, ""
	}
	is2xx := func(s string) bool { return strings.HasPrefix(s, "2") }
	isOK := func(s string) bool { return s == "ok" }
	needSlot := func() string {
		if e.in.TargetSlot == "" {
			return "the target has no slot"
		}

		return ""
	}

	switch name {
	case MetricTargetP95DeltaS, MetricTargetNon2xxDelta, MetricNSNon2xxDelta, MetricSlotOpRateRatio, MetricSlotDatastoreP95S:
		v, why := e.metric(x, name, B, w, after, gw)
		if why != "" {
			return fail(why)
		}
		var n float64
		switch name {
		case MetricTargetP95DeltaS:
			n, why = both(x.sel("http_request_duration_seconds_bucket", with(t, "le", "+Inf")))
			if why == "" {
				return withResolution(x, measured{v: v, n: n}, "http_request_duration_seconds_bucket", t, B, w)
			}
		case MetricTargetNon2xxDelta:
			n, why = both(x.sel("http_requests_total", t))
		case MetricNSNon2xxDelta:
			n, why = both(x.sel("http_requests_total", selector{}))
		case MetricSlotOpRateRatio:
			n, why = both(x.sel("datastore_ops_total", slot))
		case MetricSlotDatastoreP95S:
			n, why = both(x.sel("datastore_duration_seconds_bucket", with(slot, "le", "+Inf")))
			if why == "" {
				return withResolution(x, measured{v: v, n: n}, "datastore_duration_seconds_bucket", slot, B, w)
			}
		}

		return measured{v: v, n: n, why: why}
	case MetricSlotQueueDepthGrowth:
		v, why := e.metric(x, name, B, w, after, gw)
		if why != "" {
			return fail(why)
		}

		return measured{v: v, n: float64(len(instants(x.sel("queue_depth", queue), gw)))}
	case MetricTargetPodReplaced:
		v, why := e.metric(x, name, B, w, after, gw)
		// C-F01: the observed sampling of the replacement (the coverage
		// probability itself is the derivation's, from the scrape cadence).
		later := 0.0
		before := x.podsReporting(e.in.TargetService, B)
		for _, s := range x.podsOf(e.in.TargetService) {
			if !before[s.labels["pod"]] {
				later += float64(len(instants([]series{s}, after)))
			}
		}

		return measured{v: v, n: 1, why: why, extra: map[string]float64{"replacement_samples": later, "scrape_step_s": x.step}}
	case MetricTargetReadinessGapS:
		return e.readinessGap(x, B, after)
	case MetricTargetP95Ratio:
		if why := cover(x.sel("http_request_duration_seconds_bucket", t), "http_request_duration_seconds_bucket", B, w); why != "" {
			return fail(why)
		}
		b, why := x.quantile(0.95, "http_request_duration_seconds_bucket", t, B)
		if why != "" {
			return fail("baseline: " + why)
		}
		if !(b > 0) {
			return fail("baseline: p95 is 0")
		}
		v, why := x.quantile(0.95, "http_request_duration_seconds_bucket", t, w)
		if why != "" {
			return fail(why)
		}
		n, why := both(x.sel("http_request_duration_seconds_bucket", with(t, "le", "+Inf")))

		return withResolution(x, measured{v: v / b, n: n, why: why}, "http_request_duration_seconds_bucket", t, B, w)
	case MetricTargetNon2xxExactBinomial, MetricBinomialFractionConsistent:
		// C-F03: counted only between the scrape instants inside the window
		// (a scrape interval straddling a window edge is excluded), so every
		// counted request completed inside it. No endpoint is filtered: no
		// I10 query filters endpoints (I10 1.6 ENDPOINT_FILTER_NOTE; the
		// provisional NON_BUSINESS filter was dropped, review MINOR-5).
		ss := x.sel("http_requests_total", t)
		if why := cover(ss, "http_requests_total", B, w); why != "" {
			return fail(why)
		}
		inner := func(win window) (p, n, k float64, why string) {
			for _, s := range ss {
				inc, ok, reset := innerIncrease(s, win)
				if reset {
					return 0, 0, 0, fmt.Sprintf("counter reset in %v", s.labels)
				}
				if !ok {
					continue
				}
				n += inc
				if !is2xx(s.labels["status"]) {
					k += inc
				}
			}
			if !(n > 0) {
				return 0, 0, 0, "no request between the window's scrape instants"
			}

			return k / n, n, k, ""
		}
		pb, nb, kb, why := inner(B)
		if why != "" {
			return fail("baseline: " + why)
		}
		p, n, k, why := inner(w)
		if why != "" {
			return fail(why)
		}

		return measured{v: p, n: n, k: k, base: pb, kb: kb, nb: nb}
	case MetricCallerVisibleErrorDelta, MetricDownstreamRetryFraction:
		edges, why := e.edgesInto(e.in.TargetService)
		if why != "" {
			return fail(why)
		}
		metric := "downstream_calls_total"
		if name == MetricDownstreamRetryFraction {
			metric = "downstream_attempts_total"
		}
		var ss []series
		for _, ed := range edges {
			ss = append(ss, x.sel(metric, selector{"service": ed[0], "call_slot": ed[1]})...)
		}
		if name == MetricCallerVisibleErrorDelta {
			// C-F01: count-based, on the scrape intervals inside each window
			// (anchored at the journal-checked application / removal).
			if why := cover(ss, metric+" on the edges into the target", B, w); why != "" {
				return fail(why)
			}
			ratio := func(win window) (float64, float64, string) {
				var n, k float64
				for _, s := range ss {
					inc, ok, reset := innerIncrease(s, win)
					if reset {
						return 0, 0, fmt.Sprintf("counter reset in %v", s.labels)
					}
					if ok {
						n += inc
						if !isOK(s.labels["outcome"]) {
							k += inc
						}
					}
				}
				if !(n > 0) {
					return 0, 0, "no edge call between the window's scrape instants"
				}

				return k / n, n, ""
			}
			rb, nb, why := ratio(B)
			if why != "" {
				return fail("baseline: " + why)
			}
			rw, nw, why := ratio(w)
			if why != "" {
				return fail(why)
			}

			return measured{v: rw - rb, n: math.Min(nb, nw), extra: map[string]float64{"edges": float64(len(edges))}}
		}
		if why := cover(ss, metric+" on the edges into the target", w); why != "" {
			return fail(why)
		}
		// Retry attempts are attempt="retry" (telemetry Metrics.Attempt:
		// "first" | "retry").
		p, n, _, why := proportion(ss, "attempt", func(s string) bool { return s != "retry" }, w)
		if why != "" {
			return fail(why)
		}

		return measured{v: p, n: n}
	case MetricNSInternalHTTPRateRatio:
		front, why := e.frontDoor()
		if why != "" {
			return fail(why)
		}
		var ss []series
		for _, s := range x.sel("http_requests_total", selector{}) {
			if s.labels["service"] != front {
				ss = append(ss, s)
			}
		}
		if why := cover(ss, "internal http_requests_total", B, w); why != "" {
			return fail(why)
		}
		cb, w1 := count(ss, B)
		cw, w2 := count(ss, w)
		if w1 != "" || w2 != "" {
			return fail(strings.TrimSpace(w1 + " " + w2))
		}
		if !(cb > 0) {
			return fail("baseline: no internal request")
		}

		return measured{v: (cw / w.dur()) / (cb / B.dur()), n: math.Min(cb, cw)}
	case MetricSlotLockWaitFraction, MetricSlotDatastoreSlowFraction:
		if why := needSlot(); why != "" {
			return fail(why)
		}
		hist := x.sel("datastore_duration_seconds_bucket", slot)
		if why := cover(hist, "datastore_duration_seconds_bucket", B, w); why != "" {
			return fail(why)
		}
		thr := 0.0
		if name == MetricSlotDatastoreSlowFraction {
			thr = *c.Check.SlowThresholdS
		} else {
			// I10 1.5: the first planned bound >= 0.25 s (LockWaitThresholdLE);
			// none in [0.25, 1.0) s is not measurable (TELEMETRY).
			b, ok := lockWaitBound(hist)
			if !ok {
				return fail("TELEMETRY: no histogram bound of the slot lies in [0.25, 1.0) s (slot_lock_wait_fraction is not measurable)")
			}
			thr = b
		}
		frac := func(win window) (float64, float64, string) {
			var at, inf []series
			for _, s := range hist {
				le := s.labels["le"]
				if le == "+Inf" {
					inf = append(inf, s)
				} else if v, err := strconv.ParseFloat(le, 64); err == nil && v == thr {
					at = append(at, s)
				}
			}
			if len(at) == 0 {
				return 0, 0, fmt.Sprintf("%g s is not a bucket bound of the slot's duration histogram (histogram resolution)", thr)
			}
			all, w1 := count(inf, win)
			below, w2 := count(at, win)
			if w1 != "" || w2 != "" {
				return 0, 0, strings.TrimSpace(w1 + " " + w2)
			}
			if !(all > 0) {
				return 0, 0, "no operation in the window"
			}

			return (all - below) / all, all, ""
		}
		fb, nb, why := frac(B)
		if why != "" {
			return fail("baseline: " + why)
		}
		fw, nw, why := frac(w)
		if why != "" {
			return fail(why)
		}

		return measured{v: fw - fb, n: math.Min(nb, nw), les: finiteBounds(hist)}
	case MetricSlotLockTimeoutRate:
		if why := needSlot(); why != "" {
			return fail(why)
		}
		ops := x.sel("datastore_ops_total", slot)
		if why := cover(ops, "datastore_ops_total", B, w); why != "" {
			return fail(why)
		}
		n, why := both(ops)
		if why != "" {
			return fail(why)
		}
		// 55P03 at lock_timeout_ms maps to outcome="timeout"
		// (datastore/executor.go); a slot with no timeout series has none.
		to := x.sel("datastore_ops_total", with(slot, "outcome", "timeout"))
		rate := func(win window) float64 {
			if c, ok, _ := sumIncrease(to, win); ok {
				return c / win.dur()
			}

			return 0
		}

		return measured{v: rate(w) - rate(B), n: n}
	case MetricSlotQueueGrowthRate, MetricSlotQueueArrivalRate:
		if why := needSlot(); why != "" {
			return fail(why)
		}
		depth := x.sel("queue_depth", queue)
		if why := cover(depth, "queue_depth", w); why != "" {
			return fail(why)
		}
		slope, pts := lsSlope(depth, w)
		if pts < 2 {
			return fail("queue_depth: fewer than 2 sample instants in the window")
		}
		if name == MetricSlotQueueGrowthRate {
			return measured{v: slope, n: float64(pts)}
		}
		cons := x.sel(metricConsumeCount, queue)
		if why := cover(cons, metricConsumeCount, w); why != "" {
			return fail(why)
		}
		cw, why := count(cons, w)
		if why != "" {
			return fail(metricConsumeCount + ": " + why)
		}

		return measured{v: slope + cw/w.dur(), n: cw}
	case MetricSlotQueueConsumeRateRatio, MetricSlotQueueHandlerMeanS:
		if why := needSlot(); why != "" {
			return fail(why)
		}
		cons := x.sel(metricConsumeCount, queue)
		if why := cover(cons, metricConsumeCount, B, w); why != "" {
			return fail(why)
		}
		cb, w1 := count(cons, B)
		cw, w2 := count(cons, w)
		if w1 != "" || w2 != "" {
			return fail(strings.TrimSpace(w1 + " " + w2))
		}
		if !(cb > 0) || !(cw > 0) && name == MetricSlotQueueHandlerMeanS {
			return fail("no consumed message in the baseline or the window")
		}
		if name == MetricSlotQueueConsumeRateRatio {
			return measured{v: (cw / w.dur()) / (cb / B.dur()), n: math.Min(cb, cw)}
		}
		sums := x.sel("queue_consume_duration_seconds_sum", queue)
		sb, w1 := count(sums, B)
		sw, w2 := count(sums, w)
		if w1 != "" || w2 != "" {
			return fail(strings.TrimSpace(w1 + " " + w2))
		}

		return measured{v: sw/cw - sb/cb, n: math.Min(cb, cw)}
	case MetricBaselineNon2xxLevel:
		ss := x.sel("http_requests_total", selector{})
		if why := cover(ss, "http_requests_total", B); why != "" {
			return fail(why)
		}
		p, n, _, why := proportion(ss, "status", is2xx, B)
		if why != "" {
			return fail("baseline: " + why)
		}

		return measured{v: p, n: n}
	case MetricBaselineQueueLevel:
		if why := needSlot(); why != "" {
			return fail(why)
		}
		depth := x.sel("queue_depth", queue)
		if why := cover(depth, "queue_depth", B); why != "" {
			return fail(why)
		}
		v, _ := x.gaugeMax("queue_depth", queue, B)

		return measured{v: v, n: float64(len(instants(depth, B)))}
	case MetricNSHTTPP95RelDelta:
		hist := x.sel("http_request_duration_seconds_bucket", selector{})
		if why := cover(hist, "http_request_duration_seconds_bucket", B, w); why != "" {
			return fail(why)
		}
		b, why := x.quantile(0.95, "http_request_duration_seconds_bucket", selector{}, B)
		if why != "" {
			return fail("baseline: " + why)
		}
		if !(b > 0) {
			return fail("baseline: p95 is 0")
		}
		v, why := x.quantile(0.95, "http_request_duration_seconds_bucket", selector{}, w)
		if why != "" {
			return fail(why)
		}
		n, why := both(x.sel("http_request_duration_seconds_bucket", selector{"le": "+Inf"}))

		return withResolution(x, measured{v: (v - b) / b, n: n, why: why}, "http_request_duration_seconds_bucket", selector{}, B, w)
	case MetricNSRequestRate:
		ss := x.sel("http_requests_total", selector{})
		if why := cover(ss, "http_requests_total", w); why != "" {
			return fail(why)
		}
		n, why := count(ss, w)
		if why != "" {
			return fail(why)
		}

		return measured{v: n / w.dur(), n: n}
	case MetricQueueArrivalCount:
		if why := needSlot(); why != "" {
			return fail(why)
		}
		depth, cons := x.sel("queue_depth", queue), x.sel(metricConsumeCount, queue)
		if why := cover(depth, "queue_depth", w); why != "" {
			return fail(why)
		}
		if why := cover(cons, metricConsumeCount, w); why != "" {
			return fail(why)
		}
		ts := instants(depth, w)
		at := func(t float64) float64 {
			v := 0.0
			for _, s := range depth {
				for i, st := range s.t {
					if st == t {
						v += s.v[i]
					}
				}
			}

			return v
		}
		cw, why := count(cons, w)
		if why != "" {
			return fail(metricConsumeCount + ": " + why)
		}
		arr := at(ts[len(ts)-1]) - at(ts[0]) + cw

		return measured{v: arr, n: arr}
	case MetricQueueRedeliveredTotal:
		if why := needSlot(); why != "" {
			return fail(why)
		}
		ss := x.sel("queue_redelivered_total", queue)
		if why := cover(ss, "queue_redelivered_total", B, w); why != "" {
			return fail(why)
		}
		cb, w1 := count(ss, B)
		cw, w2 := count(ss, w)
		if w1 != "" || w2 != "" {
			return fail(strings.TrimSpace(w1 + " " + w2))
		}
		// n is the consumed messages of the window (the deliveries the
		// redeliveries are counted among).
		cons, _ := count(x.sel(metricConsumeCount, queue), w)

		return measured{v: cw - cb, n: cons}
	case MetricKafkaOffsetLagGrowth, MetricKafkaPositionAdvance:
		if why := needSlot(); why != "" {
			return fail(why)
		}
		off := x.sel("queue_kafka_partition_offset", queue)
		if why := cover(off, "queue_kafka_partition_offset", B, w); why != "" {
			return fail(why)
		}
		// sumAt is the per-instant sum over partitions of the offset kind.
		sumAt := func(kind string, win window) map[float64]float64 {
			out := map[float64]float64{}
			for _, s := range off {
				if s.labels["offset"] != kind {
					continue
				}
				for i, t := range s.t {
					if t >= win.a && t <= win.b {
						out[t] += s.v[i]
					}
				}
			}

			return out
		}
		if name == MetricKafkaOffsetLagGrowth {
			maxLag := func(win window) (float64, float64, string) {
				// I10 1.4 FIX: lag = log_end - position (the consumer's
				// read position, not its committed offset).
				end, com := sumAt("log_end", win), sumAt("position", win)
				m, n := math.Inf(-1), 0.0
				for t, e := range end {
					if c, ok := com[t]; ok {
						m, n = math.Max(m, e-c), n+1
					}
				}
				if n == 0 {
					return 0, 0, "no instant with both log_end and position offsets"
				}

				return m, n, ""
			}
			lb, _, why := maxLag(B)
			if why != "" {
				return fail("baseline: " + why)
			}
			lw, nw, why := maxLag(w)
			if why != "" {
				return fail(why)
			}

			return measured{v: lw - lb, n: nw}
		}
		var pos []series
		for _, s := range off {
			if s.labels["offset"] == "position" {
				pos = append(pos, s)
			}
		}
		ab, w1 := count(pos, B)
		aw, w2 := count(pos, w)
		if w1 != "" || w2 != "" {
			return fail(strings.TrimSpace(w1 + " " + w2))
		}
		if !(ab > 0) {
			return fail("baseline: the consumer position did not advance")
		}

		return measured{v: aw / ab, n: math.Min(ab, aw)}
	case MetricLatencyExceedanceFraction:
		thr := *c.Check.ThresholdS
		hist := x.sel("http_request_duration_seconds_bucket", t)
		if why := cover(hist, "http_request_duration_seconds_bucket", B, w); why != "" {
			return fail(why)
		}
		frac := func(win window) (float64, float64, string) {
			var at, inf []series
			for _, s := range hist {
				le := s.labels["le"]
				if le == "+Inf" {
					inf = append(inf, s)
				} else if v, err := strconv.ParseFloat(le, 64); err == nil && v == thr {
					at = append(at, s)
				}
			}
			if len(at) == 0 {
				return 0, 0, fmt.Sprintf("%g s is not a bucket bound of the target's duration histogram (histogram resolution)", thr)
			}
			all, w1 := count(inf, win)
			below, w2 := count(at, win)
			if w1 != "" || w2 != "" {
				return 0, 0, strings.TrimSpace(w1 + " " + w2)
			}
			if !(all > 0) {
				return 0, 0, "no request in the window"
			}

			return (all - below) / all, all, ""
		}
		fb, nb, why := frac(B)
		if why != "" {
			return fail("baseline: " + why)
		}
		fw, nw, why := frac(w)
		if why != "" {
			return fail(why)
		}

		return measured{v: fw - fb, n: math.Min(nb, nw), les: finiteBounds(hist)}
	}

	return fail("unknown metric")
}

// innerIncrease is a counter's increase between its first and last samples
// inside w (both inside): requests completed in a scrape interval that
// straddles an edge of w are not counted. ok is false with fewer than two
// samples inside w; reset reports a decrease between them.
func innerIncrease(s series, w window) (inc float64, ok, reset bool) {
	first, last := -1, -1
	for i, t := range s.t {
		if t < w.a || t > w.b {
			continue
		}
		if first < 0 {
			first = i
		} else if s.v[i] < s.v[last] {
			reset = true
		}
		last = i
	}
	if first < 0 || last == first {
		return 0, false, reset
	}

	return s.v[last] - s.v[first], true, reset
}

// LockWaitBoundMaxS bounds slot_lock_wait_fraction's threshold (I10 1.5).
const LockWaitBoundMaxS = 1.0

// lockWaitBound is metrics.lock_wait_bound_s over the series' finite le
// bounds: the first bound >= 0.25 s, if it is below 1.0 s.
func lockWaitBound(hist []series) (float64, bool) {
	best, ok := math.Inf(1), false
	for _, s := range hist {
		v, err := strconv.ParseFloat(s.labels["le"], 64)
		if err != nil || math.IsInf(v, 0) || v < LockWaitThresholdLE {
			continue
		}
		if v < best {
			best, ok = v, true
		}
	}

	return best, ok && best < LockWaitBoundMaxS
}

// instants are the distinct sample instants of ss inside w.
func instants(ss []series, w window) []float64 {
	set := map[float64]bool{}
	for _, s := range ss {
		for _, t := range s.t {
			if t >= w.a && t <= w.b {
				set[t] = true
			}
		}
	}
	out := make([]float64, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Float64s(out)

	return out
}

// lsSlope is the least-squares slope (per second) of the per-instant sum of
// ss over the real sample instants in w, with the number of instants.
func lsSlope(ss []series, w window) (float64, int) {
	sum := map[float64]float64{}
	for _, s := range ss {
		for i, t := range s.t {
			if t >= w.a && t <= w.b {
				sum[t] += s.v[i]
			}
		}
	}
	n := float64(len(sum))
	if n < 2 {
		return 0, len(sum)
	}
	var mt, mv float64
	for t, v := range sum {
		mt, mv = mt+t, mv+v
	}
	mt, mv = mt/n, mv/n
	var sxy, sxx float64
	for t, v := range sum {
		sxy += (t - mt) * (v - mv)
		sxx += (t - mt) * (t - mt)
	}
	if sxx == 0 {
		return 0, len(sum)
	}

	return sxy / sxx, len(sum)
}

// readinessGap is target_readiness_gap_s: from the last instant a baseline
// pod of the target that never reports after reported up == 1, to the first
// instant a pod that is not a baseline pod reported up == 1, on the up
// scrape instants (resolution: the scrape step; the streaming pod-event log
// is not part of the export). n is the number of replacement events found.
func (e *evaluation) readinessGap(x *export, B, after window) measured {
	pods := x.podsOf(e.in.TargetService)
	if len(pods) == 0 {
		return fail("up: no series of the target's pods")
	}
	before, later := x.podsReporting(e.in.TargetService, B), x.podsReporting(e.in.TargetService, after)
	lastUp, firstUp := math.Inf(-1), math.Inf(1)
	replaced, replacement := false, false
	for _, s := range pods {
		p := s.labels["pod"]
		switch {
		case before[p] && !later[p]:
			replaced = true
			for i, t := range s.t {
				if t <= after.b && s.v[i] >= 1 {
					lastUp = math.Max(lastUp, t)
				}
			}
		case !before[p]:
			for i, t := range s.t {
				if t >= B.a && t <= after.b && s.v[i] >= 1 {
					replacement = true
					firstUp = math.Min(firstUp, t)
				}
			}
		}
	}
	if !replaced || !replacement {
		return measured{v: 0, n: 0}
	}
	if firstUp < lastUp {
		return fail("the replacement was Ready before the replaced pod's last Ready report (overlap: no gap is measurable)")
	}
	// C-F01: the scrape instants inside the gap (resolution of the gap) and
	// the export step.
	inGap := 0
	for _, at := range instants(pods, window{lastUp, firstUp}) {
		if at > lastUp && at < firstUp {
			inGap++
		}
	}

	return measured{v: firstUp - lastUp, n: 1, extra: map[string]float64{"gap_scrapes": float64(inGap), "scrape_step_s": x.step}}
}

// worldConfigs are the sealed materialized world's service configs.
func (e *evaluation) worldConfigs() ([]config.Config, string) {
	matches, _ := filepath.Glob(filepath.Join(e.in.StageDir, "run", "world-artifacts", "worlds", "*.json"))
	if len(matches) != 1 {
		return nil, fmt.Sprintf("%d sealed materialized worlds (need exactly one)", len(matches))
	}
	var w struct {
		EpisodeID  string            `json:"EpisodeID"`
		WorldFiles map[string][]byte `json:"WorldFiles"`
	}
	if err := readJSON(matches[0], &w); err != nil {
		return nil, "sealed materialized world: " + err.Error()
	}
	if w.EpisodeID != e.in.EpisodeID {
		return nil, fmt.Sprintf("the sealed materialized world is of episode %q", w.EpisodeID)
	}
	names := make([]string, 0, len(w.WorldFiles))
	for k := range w.WorldFiles {
		if strings.HasPrefix(k, "configs/") && strings.HasSuffix(k, ".yaml") {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	var out []config.Config
	for _, k := range names {
		cfg, err := config.Load(strings.NewReader(string(w.WorldFiles[k])))
		if err != nil {
			return nil, fmt.Sprintf("sealed world %s: %v", k, err)
		}
		out = append(out, cfg)
	}
	if len(out) == 0 {
		return nil, "the sealed world has no service config"
	}

	return out, ""
}

// edgesInto are the (caller service, call slot) edges whose every call goes
// to target: call slots naming it, and routing slots all of whose targets
// are it (a route shared with another service would mix its calls in).
func (e *evaluation) edgesInto(target string) ([][2]string, string) {
	cfgs, why := e.worldConfigs()
	if why != "" {
		return nil, why
	}
	var out [][2]string
	for _, cfg := range cfgs {
		gt := config.AssignSlots(cfg).GroundTruth()
		for slot, to := range gt.Calls {
			if to == target {
				out = append(out, [2]string{cfg.Service.Name, slot})
			}
		}
		for slot, tos := range gt.Routes {
			only := len(tos) > 0
			for _, to := range tos {
				only = only && to == target
			}
			if only {
				out = append(out, [2]string{cfg.Service.Name, slot})
			}
		}
	}
	if len(out) == 0 {
		return nil, "no call edge goes only to the target in the sealed world (a shared route cannot attribute its calls)"
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0]+out[i][1] < out[j][0]+out[j][1] })

	return out, ""
}

// frontDoor is the sealed world's one front-door service.
func (e *evaluation) frontDoor() (string, string) {
	cfgs, why := e.worldConfigs()
	if why != "" {
		return "", why
	}
	var fd []string
	for _, cfg := range cfgs {
		if cfg.Service.Role == "front_door" {
			fd = append(fd, cfg.Service.Name)
		}
	}
	if len(fd) != 1 {
		return "", fmt.Sprintf("%d front_door services in the sealed world (need exactly one)", len(fd))
	}

	return fd[0], ""
}

// bandAlpha is the exact probability, under X ~ Binomial(n, p0), that
// |X/n - p0| > tol: the band test's false-fail rate at n.
func bandAlpha(n int64, p0, tol float64) float64 {
	if n <= 0 {
		return 1
	}
	out := 0.0
	for x := int64(0); x <= n; x++ {
		if math.Abs(float64(x)/float64(n)-p0) > tol+1e-12 {
			out += binomPMF(x, n, p0)
		}
	}

	return math.Min(1, out)
}

// binomialUpperTail is P(X >= k) under X ~ Binomial(n, p).
func binomialUpperTail(k, n int64, p float64) float64 {
	if k <= 0 {
		return 1
	}
	if k > n {
		return 0
	}
	out := 0.0
	for x := k; x <= n; x++ {
		out += binomPMF(x, n, p)
	}

	return math.Min(1, out)
}

// histogramMetrics are the v4 metrics judged on a duration histogram.
var histogramMetrics = map[string]bool{
	MetricTargetP95DeltaS: true, MetricSlotDatastoreP95S: true, MetricTargetP95Ratio: true, MetricNSHTTPP95RelDelta: true,
	MetricLatencyExceedanceFraction: true, MetricSlotLockWaitFraction: true, MetricSlotDatastoreSlowFraction: true,
}

// resolutionMiss is the histogram resolution rule (review M-1): the
// observed finite bounds must be the contract's bounds_s; a quantile check
// whose criterion lies within the full widths of the buckets holding the
// estimates is MISSING (never PASS). It returns the reason, or "".
func resolutionMiss(c Criterion, m measured, hr *HistogramResolution, vals map[string]float64) string {
	if !sameBounds(m.les, hr.BoundsS) {
		return fmt.Sprintf("HISTOGRAM_RESOLUTION: the judged histogram's bounds %v are not the contract's bounds_s %v", m.les, hr.BoundsS)
	}
	if !m.quantile {
		return ""
	}
	vals["bucket_width_baseline_s"], vals["bucket_width_window_s"] = m.wb, m.ws
	var gap, width float64
	switch c.Metric {
	case MetricTargetP95Ratio:
		gap, width = math.Abs(m.qw-c.Value*m.qb), m.ws+c.Value*m.wb
	case MetricNSHTTPP95RelDelta:
		gap, width = math.Abs(m.qw-(1+c.Value)*m.qb), m.ws+(1+c.Value)*m.wb
	default: // the p95 deltas
		gap, width = math.Abs(m.v-c.Value), m.wb+m.ws
	}
	if gap < width {
		return fmt.Sprintf("HISTOGRAM_RESOLUTION: the criterion %g lies within the full bucket width %.4f s of the estimate (distance %.4f s): not judged", c.Value, width, gap)
	}

	return ""
}

func sameBounds(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(a[i]-b[i]) > 1e-9 {
			return false
		}
	}

	return true
}

// finiteBounds are the sorted distinct finite le bounds of ss.
func finiteBounds(ss []series) []float64 {
	set := map[float64]bool{}
	for _, s := range ss {
		if v, err := strconv.ParseFloat(s.labels["le"], 64); err == nil && !math.IsInf(v, 0) {
			set[v] = true
		}
	}
	out := make([]float64, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Float64s(out)

	return out
}

// quantileBucket is export.quantile (same estimate) with the bounds of the
// bucket holding it.
func quantileBucket(x *export, q float64, metric string, sel selector, w window) (v, lo, hi float64, why string) {
	v, why = x.quantile(q, metric, sel, w)
	if why != "" {
		return 0, 0, 0, why
	}
	bounds := finiteBounds(x.sel(metric, sel))
	lo = 0
	for _, b := range bounds {
		if v <= b {
			return v, lo, b, ""
		}
		lo = b
	}

	return 0, 0, 0, metric + ": the quantile lies above the last finite bound"
}

// withResolution adds the histogram facts of a quantile metric to m.
func withResolution(x *export, m measured, metric string, sel selector, B, w window) measured {
	if m.why != "" {
		return m
	}
	m.les = finiteBounds(x.sel(metric, sel))
	qb, lb, hb, w1 := quantileBucket(x, 0.95, metric, sel, B)
	qw, lw, hw, w2 := quantileBucket(x, 0.95, metric, sel, w)
	if w1 != "" || w2 != "" {
		m.why = strings.TrimSpace(w1 + " " + w2)

		return m
	}
	m.quantile, m.qb, m.qw, m.wb, m.ws = true, qb, qw, hb-lb, hw-lw

	return m
}

// effFloor / effCeil are the dispersion-deflated effective counts (I10
// BINOMIAL_EFFECTIVE_COUNTS) rounded down / up, with a 1e-9 allowance so an
// exact multiple is exact (33 / 1.1 is 30, not 29: review D-2). Which one a
// test uses is the conservative direction for that count (review D-1).
func effFloor(x, infl float64) int64 {
	if !(infl >= 1) {
		infl = 1
	}

	return int64(math.Floor(x/infl + 1e-9))
}

func effCeil(x, infl float64) int64 {
	if !(infl >= 1) {
		infl = 1
	}

	return int64(math.Ceil(x/infl - 1e-9))
}

// upperEff are binomial_upper's effective counts, each rounded the way that
// makes rejecting H0 harder (review D-1): k_w down, n_w up, k_B up, n_B down;
// k capped at n.
func upperEff(kB, nB, kw, nw, infl float64) (int64, int64, int64, int64) {
	nBe, nwe := effFloor(nB, infl), effCeil(nw, infl)
	kBe, kwe := effCeil(kB, infl), effFloor(kw, infl)
	if kBe > nBe {
		kBe = nBe
	}
	if kwe > nwe {
		kwe = nwe
	}

	return kBe, nBe, kwe, nwe
}

// binomCDF is P(X <= k) under X ~ Binomial(n, p).
func binomCDF(k, n int64, p float64) float64 {
	if k < 0 {
		return 0
	}
	if k >= n {
		return 1
	}
	out := 0.0
	for x := int64(0); x <= k; x++ {
		out += binomPMF(x, n, p)
	}

	return math.Min(1, out)
}

// cpUpper is the one-sided Clopper-Pearson upper bound at level gamma of a
// proportion with k events in n trials: the largest p with P(X <= k | n, p)
// >= gamma, by bisection on [k/n, 1] (100 steps; the upper end is
// returned). It is 1 when k = n or n = 0. (Review M-2 rule; the Python
// evaluator computes it identically.)
func cpUpper(k, n int64, gamma float64) float64 {
	if n <= 0 || k >= n {
		return 1
	}
	lo, hi := float64(k)/float64(n), 1.0
	for i := 0; i < 100; i++ {
		mid := (lo + hi) / 2
		if binomCDF(k, n, mid) >= gamma {
			lo = mid
		} else {
			hi = mid
		}
	}

	return hi
}

// upperRejects is binomial_upper's test at level a: the window's kw of nw
// against Binomial(nw, min(1, U_B(a/2) + d)) at a/2.
func upperRejects(kB, nB, kw, nw int64, d, a float64) bool {
	null := cpUpper(kB, nB, a/2) + d
	if null >= 1 {
		return false
	}

	return binomialUpperTail(kw, nw, null) <= a/2
}

// upperPValue is the least level at which upperRejects holds (bisection on
// [0, 1], 100 steps, the upper end returned; 1 when it does not reject at 1).
// Rejection is monotone in a: a larger a lowers U_B(a/2) and raises a/2.
func upperPValue(kB, nB, kw, nw int64, d float64) float64 {
	if !upperRejects(kB, nB, kw, nw, d, 1) {
		return 1
	}
	lo, hi := 0.0, 1.0
	for i := 0; i < 100; i++ {
		mid := (lo + hi) / 2
		if upperRejects(kB, nB, kw, nw, d, mid) {
			hi = mid
		} else {
			lo = mid
		}
	}

	return hi
}

// binomialTwoSided is the two-sided exact p-value of k in n at p (the sum
// of the probabilities of every outcome no more likely than k).
func binomialTwoSided(k, n int64, p float64) float64 {
	if n <= 0 {
		return 1
	}
	pk := binomPMF(k, n, p)
	out := 0.0
	for x := int64(0); x <= n; x++ {
		if q := binomPMF(x, n, p); q <= pk*(1+1e-7) {
			out += q
		}
	}

	return math.Min(1, out)
}

func binomPMF(x, n int64, p float64) float64 {
	if p <= 0 {
		if x == 0 {
			return 1
		}

		return 0
	}
	if p >= 1 {
		if x == n {
			return 1
		}

		return 0
	}
	lg := func(v int64) float64 { r, _ := math.Lgamma(float64(v) + 1); return r }

	return math.Exp(lg(n) - lg(x) - lg(n-x) + float64(x)*math.Log(p) + float64(n-x)*math.Log1p(-p))
}
