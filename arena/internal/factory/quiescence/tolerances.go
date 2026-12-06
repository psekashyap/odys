// Package q01 is the Day 9 scientific admission contract for gated fault
// episodes (Q01, rule GATE_A_QUIESCENCE_NOT_ESTABLISHED; C10). It judges one
// sealed E2 episode stage against a human pre-registered tolerance record and
// returns PASS only when every check is proven from the sealed evidence:
// episode and fault identity, the fault's application and removal, window
// consistency, harness recovery, telemetry completeness, a quiet baseline, a
// stationary pre-injection segment, a family-specific effect above the
// pre-registered threshold, post-recovery quiescence and the separation from
// the slot's Gate-A world. Anything missing is INCONCLUSIVE, anything
// measured outside its tolerance or contradictory is REJECT; neither ever
// admits the episode (the controller closes it REVIEW, never INCLUDE).
//
// Q01 is one gate among all the others. A PASS never upgrades an episode the
// existing gates (DQ, external DQ v4 and eligibility, cleanup, custody) did
// not already classify INCLUDE.
//
// Baseline reference. STOP-CLEANUP-SPEC section 4 level 2 compares the
// episode's harness baseline with the Gate-A world's pre-injection baseline.
// The scientific Gate-A drivers record no pre-injection baseline (qualify
// starts when the probe is ready, while load still ramps), so contract v1
// is episode-internal (BaselineReferenceEpisodeInternalV1): the pre-injection
// segment and the post-recovery window are compared with the episode's own
// harness baseline, and the Gate-A world's departure is bounded by a
// pre-registered minimum gap. The tolerance record must name this reference
// explicitly; the human decides whether it is acceptable.
//
// Contract v2 (C12) changes one measurement and nothing else: the recovery
// checks (Q01-POST-RECOVERY, Q01-FAMILY-RECOVERY) judge their counter and
// histogram statistics over the window from a pre-registered offset after
// the fault's removal to the harness recovery end (gauges stay on the whole
// harness recovery window), and only when Q01-RECOVERY-WINDOW proves from
// the episode's own duration histograms and real scrape instants that no
// request in flight at the removal is counted in it; otherwise they are not
// judged (INCONCLUSIVE). Every threshold,
// tolerance and other check is v1's, and a v1 record is evaluated exactly
// as before (a v1 verdict is never re-judged under v2).
//
// Contract v3 (C13; arena.d9.q01.v3) changes no threshold, tolerance or
// limit. It is a disclosed semantic relaxation of the recovery standard's
// definition (not a threshold change), made only where v2 is structurally
// unable to observe a genuine recovery: v2 with at most two bounded
// exceptions, each reached only where the v2 rule FAILs, so that no v2 PASS
// can become a v3 FAIL or MISSING (same tolerance values: identical checks
// apart from the contract and schema strings). A record carrying
// anchored_recovery must also carry each anchored actuator's mandatory
// target-level recovery criterion (AnchoredRecoveryCriteria):
//
//  1. AnchoredRecovery (DEF-033, F01 F-POD-CRASH). The controller verifies
//     a self-clearing pod crash over [removed, verdict), a window that by
//     construction starts inside the harness's established EFFECT phase, so
//     its operational verdict is RECOVERY_NOT_OBSERVED whenever a caller
//     failed behind the Ready replacement; the harness judges recovery from
//     the effect end. Q01-RECOVERY accepts that disagreement only when it is
//     explained and the recovery is proven from recorded evidence: the
//     harness's recorded confirmation and attribution reads (the
//     disagreement lies wholly inside the EFFECT phase), the controller
//     record, the actual pod termination and replacement and the
//     replacement's readiness transition (streaming log capture, scrape
//     instants, up), and the replacement serving traffic in the judged
//     recovery window with successful (2xx) responses (Prometheus), and the
//     target's own non-2xx ratio over RJ within the mandatory family
//     recovery criterion. A pod restarting is never sufficient on its own.
//  2. QueueDrain (queue gauges: F07/F08 consumer slowdown, F09-type
//     cascades). When a queue-depth gauge judged over the harness recovery
//     window R fails its v2 bound (Q01-POST-RECOVERY's queue clause, or a
//     family recovery ceiling on slot_queue_depth_growth), the bound is
//     judged instead over QJ = [removal + drain_seconds, R end], and only
//     when Q01-QUEUE-DRAIN proves from the real scrape instants that no
//     queue rose while above the limit after the removal (a monotone drain),
//     that every series above the limit has a pre-removal
//     reference, that the drain interval and QJ are covered, that the drain
//     was by consumption (require_consumption must be true) with at most the
//     consumer's concurrency dead-lettered from the reference to the R end,
//     and that every consumer of the sealed world dead-letters (on_error.dlq)
//     rather than drops. A family recovery ceiling is re-judged only on a
//     monotone drain against that ceiling as well. The up gauge, every
//     counter and histogram statistic, every threshold and the limit
//     max(factor x bQ, bQ + add) are v2's.
//
// v1 and v2 records are evaluated exactly as before (byte-identical
// verdicts), and no v1 or v2 verdict is ever re-judged under v3.
package quiescence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Contract and schema identities.
const (
	ContractV1                         = "arena.d9.q01.v1"
	TolerancesSchemaV1                 = "arena.d9.q01-tolerances.v1"
	VerdictSchemaV1                    = "arena.d9.q01-verdict.v1"
	StatusPreregistered                = "PREREGISTERED"
	BaselineReferenceEpisodeInternalV1 = "EPISODE_INTERNAL_V1"
	// Contract v2 (C12) is v1 with the recovery observation rule
	// (RecoveryObservation): the recovery checks judge the window that
	// starts a pre-registered offset after the fault's removal, and only
	// once the evidence shows that no request in flight at the removal can
	// be counted in it (Q01-RECOVERY-WINDOW). Every other check, threshold
	// and tolerance is v1's. A v1 record and its verdicts are unchanged.
	ContractV2         = "arena.d9.q01.v2"
	TolerancesSchemaV2 = "arena.d9.q01-tolerances.v2"
	VerdictSchemaV2    = "arena.d9.q01-verdict.v2"
	// Contract v3 (C13, proposed; a semantic relaxation of the recovery
	// definition, no threshold change) is v2 with the anchored-recovery
	// exception (AnchoredRecovery) and the queue drain rule (QueueDrain),
	// each optional in the record, at least one present. Every other check,
	// threshold and tolerance is v2's. A v1 or v2 record and its verdicts
	// are unchanged.
	ContractV3         = "arena.d9.q01.v3"
	TolerancesSchemaV3 = "arena.d9.q01-tolerances.v3"
	VerdictSchemaV3    = "arena.d9.q01-verdict.v3"
	// Contract v4 (Factory V2, generalized acceptance; generalized.go) is
	// v3's evaluation (recovery observation required; anchored_recovery and
	// queue_drain optional, neither required) with the record carrying what
	// v1-v3 hardcode: the episode shape (Shape), the mechanism metric set
	// (MechanismMetrics, the I10 metric catalogue), and per criterion its
	// statistical check (CheckSpec: H0/H1, effect direction, Type I
	// allocation, sample-sufficiency rule, test). A v1, v2 or v3 record and
	// its verdicts are unchanged.
	ContractV4         = "arena.d9.q01.v4"
	TolerancesSchemaV4 = "arena.d9.q01-tolerances.v4"
	VerdictSchemaV4    = "arena.d9.q01-verdict.v4"
)

// KnownContract reports whether c is a Q01 contract this code evaluates.
// It stays the V1 production set (v1-v3): a v4 record is Factory V2 only
// and is accepted by ParseTolerances / Evaluate, never by a production path.
func KnownContract(c string) bool { return c == ContractV1 || c == ContractV2 || c == ContractV3 }

// judgesRecoveryObservation reports whether contract c carries v2's
// recovery observation rule (RJ, Q01-RECOVERY-WINDOW): v2, v3 and v4.
func judgesRecoveryObservation(c string) bool {
	return c == ContractV2 || c == ContractV3 || c == ContractV4
}

// carriesV3Rules reports whether contract c may carry v3's anchored
// recovery and queue drain members: v3 and v4.
func carriesV3Rules(c string) bool { return c == ContractV3 || c == ContractV4 }

// VerdictSchemaOf is the verdict schema of contract c (v1 for anything
// else, as before v2 existed).
func VerdictSchemaOf(c string) string {
	switch c {
	case ContractV2:
		return VerdictSchemaV2
	case ContractV3:
		return VerdictSchemaV3
	case ContractV4:
		return VerdictSchemaV4
	}

	return VerdictSchemaV1
}

// ConfirmationRecorded is the only confirmation evidence contract v3
// accepts: the manifest's fault phases carry the harness's
// recovery_confirmation record (C13 harness), and Q01 judges that record.
// The draft's INFERRED_FROM_PINNED_HARNESS variant (a deduction from the
// harness code at pinned revisions, no recorded evidence) is refused.
const ConfirmationRecorded = "RECORDED"

// AnchoredActuators are the actuators whose evidence shape the anchored
// recovery exception knows: the self-clearing CONTROLLER_RECONCILE pod crash,
// whose actuator reports its affected calls as this observation signal
// (actuator.ActuatorPodCrash, AffectedSignal). An anchored_recovery record
// naming any other actuator is refused.
var AnchoredActuators = map[string]string{"F-POD-CRASH": "crashed_path_ops"}

// AnchoredRecoveryCriteria are the family recovery criteria a record must
// carry for every actuator it lists in anchored_recovery (C13 review
// MAJOR-1): the anchored exception rests on caller-side harness reads, and
// the namespace-wide Q01-POST-RECOVERY dilutes a single-replica target
// (lr-case-p29: 7.4 % of the namespace's requests), so the target's own
// successful service over RJ must be judged from Prometheus independently of
// the harness. The record's criterion must have this metric and comparator
// and a value in [0, Value] (a tighter value is the human's; a looser one is
// refused). Value is not new: it is the target_non2xx_ratio_delta <= 0.05
// recovery criterion already pre-registered for F-ERROR-RATE (v1, v2) and
// F-BAD-DEPLOY (v2) in the signed records.
var AnchoredRecoveryCriteria = map[string]Criterion{"F-POD-CRASH": {Metric: MetricTargetNon2xxDelta, Op: OpAtMost, Value: 0.05}}

// AnchoredRecovery is contract v3's one exception to Q01-RECOVERY's journal
// agreement (DEF-033). Every value is the human's.
type AnchoredRecovery struct {
	// Actuators the exception may apply to (each in AnchoredActuators and
	// with a families entry; proposal: exactly F-POD-CRASH).
	Actuators []string `json:"actuators"`
	// MaxEffectAfterRemovalSeconds bounds how long after the journal's
	// removal the anchored EFFECT phase may end: the post-clearance time
	// Q01 lets the EFFECT phase, not the recovery, account for.
	MaxEffectAfterRemovalSeconds float64 `json:"max_effect_after_removal_seconds"`
	// ConfirmationEvidence must be ConfirmationRecorded.
	ConfirmationEvidence string `json:"confirmation_evidence"`
}

// Window anchors of a family's effect window.
const (
	AnchorApplied = "applied"
	AnchorCleared = "cleared"
)

// Comparators of a criterion.
const (
	OpAtLeast = ">="
	OpAtMost  = "<="
)

// Tolerances is the human pre-registered Q01 record. Every value is the
// human's; the code invents none and defaults none.
type Tolerances struct {
	Schema   string `json:"schema"`
	Contract string `json:"contract"`
	// Status must be PREREGISTERED; an UNSIGNED proposal is refused.
	Status          string `json:"status"`
	PreregisteredBy string `json:"preregistered_by"`
	PreregisteredAt string `json:"preregistered_at"`
	// CampaignID and ClusterUID bind the record to one campaign authority.
	CampaignID        string `json:"campaign_id"`
	ClusterUID        string `json:"cluster_uid"`
	BaselineReference string `json:"baseline_reference"`

	Telemetry    TelemetryTolerances `json:"telemetry"`
	Timing       TimingTolerances    `json:"timing"`
	Baseline     BaselineTolerances  `json:"baseline"`
	PreInjection Stationarity        `json:"pre_injection"`
	PostRecovery Stationarity        `json:"post_recovery"`
	// Families is keyed by actuator id; a gated episode of an actuator with
	// no entry is INCONCLUSIVE (no pre-registered effect threshold).
	Families map[string]FamilyThresholds `json:"families"`
	// RecoveryObservation is required by contracts v2 and v3 and refused
	// by v1.
	RecoveryObservation *RecoveryObservation `json:"recovery_observation,omitempty"`
	// AnchoredRecovery and QueueDrain are contract v3 members (each
	// optional, at least one required) and are refused by v1 and v2. An
	// absent member leaves that part of v3 equal to v2.
	AnchoredRecovery *AnchoredRecovery `json:"anchored_recovery,omitempty"`
	QueueDrain       *QueueDrain       `json:"queue_drain,omitempty"`
	// Shape, Derivation and ContentSHA256 (the record's common.stamp) are
	// contract v4 members, all required by v4 and refused by v1-v3.
	Shape         *Shape      `json:"shape,omitempty"`
	Derivation    *Derivation `json:"derivation,omitempty"`
	ContentSHA256 string      `json:"content_sha256,omitempty"`
	// RecoveryAnchor (v4, optional) is the frozen executor recovery anchor.
	RecoveryAnchor *RecoveryAnchorV4 `json:"recovery_anchor,omitempty"`
	// GuardChecks (v4, optional; I4 1.7) are the contract's guard checks
	// (role baseline / stationarity, guard true, on_fail INCONCLUSIVE).
	GuardChecks []Criterion `json:"guard_checks,omitempty"`
	// StationarityChecks (v4, optional) are the contract's non-guard role
	// baseline / stationarity checks (review delta-2 MINOR).
	StationarityChecks []Criterion `json:"stationarity_checks,omitempty"`
}

// QueueDrain is contract v3's queue drain rule (Q01-QUEUE-DRAIN). It is
// consulted only when a queue-depth gauge judged over the harness recovery
// window R fails its v2 bound. That bound is then judged over
// QJ = [max(R start, removal + DrainSeconds), R end] instead, and only when
// Q01-QUEUE-DRAIN holds (D1-D7, bounded_exceptions.go queueDrain). Otherwise the v2
// FAIL stands, with v2's detail. DrainSeconds must exceed the clock skew and
// must not exceed recovery_observation.start_offset_seconds, so QJ starts no
// later than RJ up to the clock skew (QJ starts at max(cleared, journal
// removal) + D, RJ at cleared + offset; the two removal instants agree within
// the skew): the gauges are never judged over materially less than the
// counters, and with DrainSeconds equal to the offset QJ is RJ up to the
// skew, the window the dataset labels as recovery (d9_dataset_v2_labels.py).
type QueueDrain struct {
	DrainSeconds float64 `json:"drain_seconds"`
	// RequireConsumption (D5) must be true (C13 review MINOR-5; the field
	// stays explicit so the human signs it): every queue that drained from
	// above the limit must show, over the drain, a consume-count increase net
	// of dead-letter publications of at least its excess above the limit (a
	// drain by consumption, not by loss). A record stating false, or not
	// stating it, is refused.
	RequireConsumption *bool `json:"require_consumption"`
}

// RecoveryObservation is contract v2's recovery observation rule. The
// judged recovery window is [removal + StartOffsetSeconds, recovery end]
// (never before the harness recovery start); it must still be at least
// timing.min_recovery_seconds long and covered by telemetry. Counter and
// histogram statistics (non-2xx, p95, op rates) are judged over it; gauges
// (queue depth, up) stay judged over the whole harness recovery window.
// Q01-RECOVERY-WINDOW proves, from the episode's own duration histograms and
// the export's real scrape instants (export_prometheus.py), that no request in
// flight at the removal is counted in it; otherwise the recovery checks are
// not judged (INCONCLUSIVE), never PASS.
type RecoveryObservation struct {
	StartOffsetSeconds float64 `json:"start_offset_seconds"`
}

// TelemetryTolerances bound the evidence each window must carry.
type TelemetryTolerances struct {
	// MinSamples is the fewest export samples of a judged series a window
	// may hold; MaxGapSeconds the longest gap (window edges included).
	MinSamples    int     `json:"min_samples"`
	MaxGapSeconds float64 `json:"max_gap_seconds"`
}

// TimingTolerances bound the windows and their provenance.
type TimingTolerances struct {
	MinBaselineSeconds     float64 `json:"min_baseline_seconds"`
	MinPreInjectionSeconds float64 `json:"min_pre_injection_seconds"`
	// PreInjectionSeconds is the pre-injection segment judged (ending at
	// the fault's application, never starting before the observation).
	PreInjectionSeconds float64 `json:"pre_injection_seconds"`
	MinEffectSeconds    float64 `json:"min_effect_seconds"`
	MinRecoverySeconds  float64 `json:"min_recovery_seconds"`
	// MaxClockSkewSeconds bounds the journal / manifest disagreement on the
	// application and removal instants.
	MaxClockSkewSeconds float64 `json:"max_clock_skew_seconds"`
	// MinGateAGapSeconds is the least time from the Gate-A stage's end to
	// the episode baseline's start (spec Q_min).
	MinGateAGapSeconds float64 `json:"min_gate_a_gap_seconds"`
}

// BaselineTolerances bound the episode's own harness baseline.
type BaselineTolerances struct {
	MaxNon2xxRatio    float64 `json:"max_non2xx_ratio"`
	MaxQueueDepth     float64 `json:"max_queue_depth"`
	RequireTargetsUp  bool    `json:"require_targets_up"`
	MinRequestsPerSec float64 `json:"min_requests_per_second"`
}

// Stationarity bounds a window against the baseline: namespace non-2xx
// ratio |delta|, namespace p95 relative change, and the queue-depth rule
// max <= max(QueueDepthFactor x baseline max, baseline max + QueueDepthAdd).
type Stationarity struct {
	Non2xxAbsDelta   float64 `json:"non2xx_abs_delta"`
	P95RelDelta      float64 `json:"p95_rel_delta"`
	QueueDepthFactor float64 `json:"queue_depth_factor"`
	QueueDepthAdd    float64 `json:"queue_depth_add"`
	RequireTargetsUp bool    `json:"require_targets_up"`
}

// FamilyThresholds are one actuator's effect window and criteria.
type FamilyThresholds struct {
	EffectWindow Window      `json:"effect_window"`
	Effect       []Criterion `json:"effect"`
	// Recovery criteria compare the post-recovery window with the baseline
	// (optional, in addition to PostRecovery).
	Recovery []Criterion `json:"recovery,omitempty"`
}

// Window is [anchor(From)+StartOffset, anchor(To)+EndOffset].
type Window struct {
	From               string  `json:"from"`
	StartOffsetSeconds float64 `json:"start_offset_seconds"`
	To                 string  `json:"to"`
	EndOffsetSeconds   float64 `json:"end_offset_seconds"`
}

// Criterion is metric(window vs baseline) Op Value.
type Criterion struct {
	Metric string  `json:"metric"`
	Op     string  `json:"op"`
	Value  float64 `json:"value"`
	// Check is contract v4's statistical statement of the criterion
	// (required by v4, refused by v1-v3).
	Check *CheckSpec `json:"check,omitempty"`
}

// Metrics is the closed metric catalogue a criterion may name.
var Metrics = map[string]string{
	MetricTargetP95DeltaS:      "target service http p95 (window) - (baseline), seconds",
	MetricTargetNon2xxDelta:    "target service non-2xx ratio (window) - (baseline)",
	MetricNSNon2xxDelta:        "namespace non-2xx ratio (window) - (baseline)",
	MetricSlotOpRateRatio:      "target datastore slot op rate (window) / (baseline)",
	MetricSlotDatastoreP95S:    "target datastore slot p95 (window) - (baseline), seconds",
	MetricSlotQueueDepthGrowth: "target queue slot depth max (window) - max (baseline)",
	MetricTargetPodReplaced:    "1 when no baseline pod of the target reports after the window and a new one does, else 0",
}

// Metric names.
const (
	MetricTargetP95DeltaS      = "target_http_p95_delta_s"
	MetricTargetNon2xxDelta    = "target_non2xx_ratio_delta"
	MetricNSNon2xxDelta        = "ns_non2xx_ratio_delta"
	MetricSlotOpRateRatio      = "slot_op_rate_ratio"
	MetricSlotDatastoreP95S    = "slot_datastore_p95_delta_s"
	MetricSlotQueueDepthGrowth = "slot_queue_depth_growth"
	MetricTargetPodReplaced    = "target_pod_replaced"
)

var operatorRE = regexp.MustCompile(`\S`)

// LoadTolerances reads and validates the record at path, which must hash to
// sha (the run configuration's pin).
func LoadTolerances(path, sha string) (Tolerances, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Tolerances{}, err
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != sha {
		return Tolerances{}, fmt.Errorf("q01 tolerances %s: sha256 %s, pinned %s", path, got, sha)
	}

	return ParseTolerances(raw)
}

// LoadTolerancesV4 is LoadTolerances for the Factory V2 path (quiescence-eval
// -contract): it also accepts a contract v4 record. No V1 production path
// calls it.
func LoadTolerancesV4(path, sha string) (Tolerances, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Tolerances{}, err
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != sha {
		return Tolerances{}, fmt.Errorf("q01 tolerances %s: sha256 %s, pinned %s", path, got, sha)
	}

	return ParseTolerancesV4(raw)
}

// ParseTolerances decodes (unknown fields refused) and validates a record.
//
// It is the V1 production entry point (d9live, productionrun): it accepts
// only the production contract set (KnownContract: v1-v3) and refuses a
// contract v4 record, which only ParseTolerancesV4 (Factory V2) accepts
// (review REVIEW-GEN-F-2960a99 M-4).
func ParseTolerances(raw []byte) (Tolerances, error) {
	t, err := parseTolerances(raw)
	if err == nil && !KnownContract(t.Contract) {
		return t, fmt.Errorf("q01 tolerances refused: contract %q is not a production Q01 contract (%s, %s, %s); a %s record is Factory V2 only",
			t.Contract, ContractV1, ContractV2, ContractV3, ContractV4)
	}

	return t, err
}

// ParseTolerancesV4 is ParseTolerances for the Factory V2 path: v1-v4.
func ParseTolerancesV4(raw []byte) (Tolerances, error) { return parseTolerances(raw) }

func parseTolerances(raw []byte) (Tolerances, error) {
	var t Tolerances
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return t, fmt.Errorf("q01 tolerances: %w", err)
	}
	if t.Contract == ContractV4 {
		// v4 records are stamped (common.stamp over the canonical bytes).
		if err := VerifyStamp(raw, "content_sha256"); err != nil {
			return t, fmt.Errorf("q01 tolerances refused: %w", err)
		}
	}

	return t, t.Validate()
}

// Validate refuses an unsigned, unbound, incomplete or nonsensical record.
func (t Tolerances) Validate() error {
	var why []string
	bad := func(f string, a ...any) { why = append(why, fmt.Sprintf(f, a...)) }
	v1 := t.Schema == TolerancesSchemaV1 && t.Contract == ContractV1
	v2 := t.Schema == TolerancesSchemaV2 && t.Contract == ContractV2
	v3 := t.Schema == TolerancesSchemaV3 && t.Contract == ContractV3
	v4 := t.Schema == TolerancesSchemaV4 && t.Contract == ContractV4
	if !v1 && !v2 && !v3 && !v4 {
		if t.Schema == TolerancesSchemaV4 || t.Contract == ContractV4 {
			bad("schema %q / contract %q, want %s / %s", t.Schema, t.Contract, TolerancesSchemaV4, ContractV4)
		} else {
			bad("schema %q / contract %q, want %s / %s, %s / %s or %s / %s", t.Schema, t.Contract, TolerancesSchemaV1, ContractV1,
				TolerancesSchemaV2, ContractV2, TolerancesSchemaV3, ContractV3)
		}
	}
	// v4 is v3's rule set: v3-only members are admitted by it as well.
	v3rules := v3 || v4
	if t.Status != StatusPreregistered {
		bad("status %q: only a %s record (signed by a named human) is accepted", t.Status, StatusPreregistered)
	}
	if !operatorRE.MatchString(t.PreregisteredBy) || strings.TrimSpace(t.PreregisteredBy) != t.PreregisteredBy || strings.Contains(strings.ToUpper(t.PreregisteredBy), "HUMAN") {
		bad("preregistered_by %q is not a named human", t.PreregisteredBy)
	}
	if at, err := time.Parse(time.RFC3339, t.PreregisteredAt); err != nil || at.IsZero() {
		bad("preregistered_at %q is not an RFC 3339 instant", t.PreregisteredAt)
	}
	if t.CampaignID == "" || t.ClusterUID == "" {
		bad("campaign_id and cluster_uid must bind the record to one campaign")
	}
	if t.BaselineReference != BaselineReferenceEpisodeInternalV1 {
		bad("baseline_reference %q: contract v1 supports only %s (the scientific Gate-A records no pre-injection baseline)", t.BaselineReference, BaselineReferenceEpisodeInternalV1)
	}
	pos := func(name string, v float64) {
		if !(v > 0) || math.IsInf(v, 0) {
			bad("%s must be > 0 (got %v)", name, v)
		}
	}
	nonneg := func(name string, v float64) {
		if !(v >= 0) || math.IsInf(v, 0) {
			bad("%s must be >= 0 (got %v)", name, v)
		}
	}
	if t.Telemetry.MinSamples < 2 {
		bad("telemetry.min_samples must be >= 2")
	}
	pos("telemetry.max_gap_seconds", t.Telemetry.MaxGapSeconds)
	tm := t.Timing
	pos("timing.min_baseline_seconds", tm.MinBaselineSeconds)
	pos("timing.min_pre_injection_seconds", tm.MinPreInjectionSeconds)
	pos("timing.pre_injection_seconds", tm.PreInjectionSeconds)
	pos("timing.min_effect_seconds", tm.MinEffectSeconds)
	pos("timing.min_recovery_seconds", tm.MinRecoverySeconds)
	pos("timing.max_clock_skew_seconds", tm.MaxClockSkewSeconds)
	if tm.MinPreInjectionSeconds > tm.PreInjectionSeconds {
		bad("timing.min_pre_injection_seconds exceeds pre_injection_seconds")
	}
	nonneg("baseline.max_non2xx_ratio", t.Baseline.MaxNon2xxRatio)
	nonneg("baseline.max_queue_depth", t.Baseline.MaxQueueDepth)
	nonneg("baseline.min_requests_per_second", t.Baseline.MinRequestsPerSec)
	for name, s := range map[string]Stationarity{"pre_injection": t.PreInjection, "post_recovery": t.PostRecovery} {
		nonneg(name+".non2xx_abs_delta", s.Non2xxAbsDelta)
		nonneg(name+".p95_rel_delta", s.P95RelDelta)
		if !(s.QueueDepthFactor >= 1) {
			bad("%s.queue_depth_factor must be >= 1", name)
		}
		nonneg(name+".queue_depth_add", s.QueueDepthAdd)
	}
	// Bounds that keep every check meaningful (the values stay the human's):
	// a gap tolerance at least as long as a window, or a skew at least as
	// long as the effect, would make the check vacuous.
	shortest := math.Min(math.Min(tm.MinBaselineSeconds, tm.MinPreInjectionSeconds), math.Min(tm.MinEffectSeconds, tm.MinRecoverySeconds))
	if t.Telemetry.MaxGapSeconds >= shortest {
		bad("telemetry.max_gap_seconds %v must be shorter than the shortest minimum window %v", t.Telemetry.MaxGapSeconds, shortest)
	}
	if tm.MaxClockSkewSeconds >= tm.MinEffectSeconds {
		bad("timing.max_clock_skew_seconds must be shorter than timing.min_effect_seconds")
	}
	pos("timing.min_gate_a_gap_seconds", tm.MinGateAGapSeconds)
	pos("baseline.min_requests_per_second", t.Baseline.MinRequestsPerSec)
	if t.Baseline.MaxNon2xxRatio >= 1 {
		bad("baseline.max_non2xx_ratio must be < 1")
	}
	for name, s := range map[string]Stationarity{"pre_injection": t.PreInjection, "post_recovery": t.PostRecovery} {
		if s.Non2xxAbsDelta >= 1 || s.P95RelDelta >= 1 {
			bad("%s: non2xx_abs_delta and p95_rel_delta must be < 1 (a change of 100%% or more is not stationarity)", name)
		}
	}
	switch ro := t.RecoveryObservation; {
	case v1 && ro != nil:
		bad("recovery_observation is a %s field; a %s record has none", ContractV2, ContractV1)
	case (v2 || v3rules) && ro == nil:
		bad("recovery_observation is required by %s", t.Contract)
	case v2 || v3rules:
		pos("recovery_observation.start_offset_seconds", ro.StartOffsetSeconds)
		// An offset no longer than the skew could never exclude a request
		// in flight at the removal: every window would be INCONCLUSIVE.
		if !(ro.StartOffsetSeconds > tm.MaxClockSkewSeconds) {
			bad("recovery_observation.start_offset_seconds %v must exceed timing.max_clock_skew_seconds %v", ro.StartOffsetSeconds, tm.MaxClockSkewSeconds)
		}
	}
	if v3 && t.AnchoredRecovery == nil && t.QueueDrain == nil {
		bad("%s needs anchored_recovery or queue_drain (a v3 record with neither is v2)", ContractV3)
	}
	switch qd := t.QueueDrain; {
	case !v3rules && qd != nil:
		bad("queue_drain is a %s field; a %s record has none", ContractV3, t.Contract)
	case v3rules && qd != nil:
		if !(qd.DrainSeconds > tm.MaxClockSkewSeconds) || math.IsInf(qd.DrainSeconds, 0) {
			bad("queue_drain.drain_seconds %v must exceed timing.max_clock_skew_seconds %v", qd.DrainSeconds, tm.MaxClockSkewSeconds)
		}
		if ro := t.RecoveryObservation; ro != nil && qd.DrainSeconds > ro.StartOffsetSeconds {
			bad("queue_drain.drain_seconds %v must not exceed recovery_observation.start_offset_seconds %v (QJ must not start after RJ beyond the clock skew)", qd.DrainSeconds, ro.StartOffsetSeconds)
		}
		if qd.RequireConsumption == nil || !*qd.RequireConsumption {
			bad("queue_drain.require_consumption must be true (a drain is admitted only as a drain by consumption, D5)")
		}
	}
	switch ar := t.AnchoredRecovery; {
	case !v3rules && ar != nil:
		bad("anchored_recovery is a %s field; a %s record has none", ContractV3, t.Contract)
	case v3rules && ar != nil:
		if len(ar.Actuators) == 0 {
			bad("anchored_recovery.actuators: the exception names no actuator")
		}
		seen := map[string]bool{}
		for _, id := range ar.Actuators {
			if seen[id] {
				bad("anchored_recovery.actuators: %s twice", id)
			}
			seen[id] = true
			if _, ok := AnchoredActuators[id]; !ok {
				bad("anchored_recovery.actuators: %s is not a self-clearing actuator the exception knows (%v)", id, sortedKeys(AnchoredActuators))
			}
			fam, ok := t.Families[id]
			if !ok {
				bad("anchored_recovery.actuators: %s has no families entry", id)
			}
			if req, known := AnchoredRecoveryCriteria[id]; known && ok {
				has := false
				for _, c := range fam.Recovery {
					has = has || (c.Metric == req.Metric && c.Op == req.Op && c.Value >= 0 && c.Value <= req.Value)
				}
				if !has {
					bad("anchored_recovery.actuators: families.%s.recovery must carry %s %s v with 0 <= v <= %g (the target's own recovery over RJ, judged independently of the harness)",
						id, req.Metric, req.Op, req.Value)
				}
			}
		}
		pos("anchored_recovery.max_effect_after_removal_seconds", ar.MaxEffectAfterRemovalSeconds)
		if ar.ConfirmationEvidence != ConfirmationRecorded {
			bad("anchored_recovery.confirmation_evidence %q, want %s (an inferred confirmation is not evidence)", ar.ConfirmationEvidence, ConfirmationRecorded)
		}
	}
	if len(t.Families) == 0 {
		bad("families: no actuator has a pre-registered effect threshold")
	}
	ids := make([]string, 0, len(t.Families))
	for id := range t.Families {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		f := t.Families[id]
		w := f.EffectWindow
		if (w.From != AnchorApplied && w.From != AnchorCleared) || (w.To != AnchorApplied && w.To != AnchorCleared) {
			bad("families.%s.effect_window anchors %q/%q must be %s or %s", id, w.From, w.To, AnchorApplied, AnchorCleared)
		}
		if w.From == w.To && w.EndOffsetSeconds <= w.StartOffsetSeconds {
			bad("families.%s.effect_window is empty or inverted", id)
		}
		if len(f.Effect) == 0 {
			bad("families.%s has no effect criterion (Affected > 0 alone never qualifies)", id)
		}
		excl := false
		for _, c := range f.Effect {
			excl = excl || (!v4 && ExcludesNoChange(c)) || (v4 && excludesNoChangeV4(c))
		}
		if len(f.Effect) > 0 && !excl {
			bad("families.%s: no effect criterion excludes the no-change value, so an episode without any effect would pass", id)
		}
		for i, c := range append(append([]Criterion{}, f.Effect...), f.Recovery...) {
			if _, ok := Metrics[c.Metric]; (!v4 && !ok) || (v4 && MechanismMetrics[c.Metric].Kind == "") {
				bad("families.%s criterion %d: unknown metric %q", id, i, c.Metric)
			}
			if !v4 && c.Check != nil {
				bad("families.%s criterion %d: check is a %s field; a %s record has none", id, i, ContractV4, t.Contract)
			}
			if c.Op != OpAtLeast && c.Op != OpAtMost {
				bad("families.%s criterion %d: op %q", id, i, c.Op)
			}
			if math.IsNaN(c.Value) || math.IsInf(c.Value, 0) {
				bad("families.%s criterion %d: value %v", id, i, c.Value)
			}
		}
	}
	if v4 {
		why = append(why, t.validateV4()...)
	} else if t.Shape != nil || t.Derivation != nil || t.ContentSHA256 != "" || t.RecoveryAnchor != nil || t.GuardChecks != nil || t.StationarityChecks != nil {
		bad("shape, derivation and content_sha256 are %s fields; a %s record has none", ContractV4, t.Contract)
	}
	if len(why) > 0 {
		return fmt.Errorf("q01 tolerances refused: %s", strings.Join(why, "; "))
	}

	return nil
}

// ExcludesNoChange reports whether criterion c fails for an episode with
// no effect at all: a delta or growth of 0, an op-rate ratio of 1, no pod
// replaced (C10 review MAJOR-2).
func ExcludesNoChange(c Criterion) bool {
	switch c.Metric {
	case MetricSlotOpRateRatio:
		return (c.Op == OpAtLeast && c.Value > 1) || (c.Op == OpAtMost && c.Value < 1)
	case MetricTargetPodReplaced:
		return c.Op == OpAtLeast && c.Value > 0
	}

	return (c.Op == OpAtLeast && c.Value > 0) || (c.Op == OpAtMost && c.Value < 0)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}
