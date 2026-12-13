package quiescence

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
)

// F04 bounded-wait check (test-only; no production code changes): the frozen Q01 v2
// rule applied to the episodes a bounded-wait F-PG-LOCK-CONTENTION (lock
// hold for the whole active window, the contending update bounded by
// lock_timeout and a request deadline) can produce. They pin, on the frozen
// evaluator, the two facts the F04 feasibility verdict rests on:
//
//  1. slot_op_rate_ratio counts every datastore operation that completes,
//     whatever its outcome (datastore_ops_total carries outcome; no outcome
//     filter in metric()). Bounded waits complete every admitted attempt's
//     operations inside the hold, so without admission shedding the ratio
//     stays >= 1 and the pre-registered effect (<= 0.765) is not met.
//  2. Q01-RECOVERY-WINDOW needs the namespace drain bound D (highest
//     finite http bucket observed from the application on) to be finite
//     and covered by the 20 s offset: D unbounded (> 10 s) is MISSING;
//     D = 10 s fails at a stale edge scrape where D = 5 s still passes.
//
// The positive control shows the evaluator accepts an F04 episode when both
// an op-rate collapse and D <= 5 s hold: the blocker is the world's
// physics under the frozen effect standard, not the evaluator.

const f04Actuator = "F-PG-LOCK-CONTENTION"

// f04Family is approved/C12/Q01-V2-TOLERANCES.json families.F-PG-LOCK-CONTENTION.
var f04Family = FamilyThresholds{EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 15, To: AnchorCleared},
	Effect: []Criterion{{Metric: MetricSlotOpRateRatio, Op: OpAtMost, Value: 0.765},
		{Metric: MetricNSNon2xxDelta, Op: OpAtLeast, Value: 0.22}},
	Recovery: []Criterion{{Metric: MetricSlotOpRateRatio, Op: OpAtLeast, Value: 0.8},
		{Metric: MetricNSNon2xxDelta, Op: OpAtMost, Value: 0.01}}}

// f04Case is a held lock from the application to the removal. The target
// answers 5 of its 10 rps with 500 (ns_non2xx delta 0.25 >= 0.22); its slot
// completes holdOps operations per second during the hold (20 otherwise);
// slow puts http/datastore observations of the hold into finite or +Inf
// buckets.
func f04Case(t *testing.T, holdOps float64, slow []slowSpan, stale [3]float64) Input {
	t.Helper()
	f := newFixture()
	f.errorRPS = 5
	f.recStart, f.recEnd = f.cleared, f.cleared+40.002
	f.slow = slow
	f.staleScrape = stale
	dir := familyBuild(t, f, f04Actuator)
	// The fixture's slot counter is 100 per 5 s step from t0 on; during
	// (applied, cleared] it advances at holdOps per second instead.
	applied, cleared := f.applied, f.cleared
	editSeries(t, filepath.Join(dir, "prometheus-export", "datastore_ops_total.json"), func(ts float64) string {
		held := math.Max(0, math.Min(ts, cleared)-applied)
		return fmt.Sprint(20*(ts-t0) + 100 - (20-holdOps)*held)
	})
	in := input(dir)
	in.ActuatorID = f04Actuator
	tol := v2Tolerances(20)
	tol.Families = map[string]FamilyThresholds{f04Actuator: f04Family}
	in.Tolerances = tol

	return in
}

func holdSpans(le, dsLE string) []slowSpan {
	f := newFixture()
	s := []slowSpan{{svc: "svc-000", from: f.applied, to: f.cleared, le: le}, {svc: fxTarget, from: f.applied, to: f.cleared, le: le}}
	if dsLE != "" {
		s = append(s, slowSpan{svc: "ds", from: f.applied, to: f.cleared, le: dsLE})
	}

	return s
}

// (1) Bounded waits without shedding: every admitted attempt still counts
// its operations inside the hold (ratio 1.0; with caller retries 1.5), so
// the frozen effect criterion fails although the namespace errors meet
// theirs: the effect is not established.
func TestQ01C13F04BoundedWaitOpsStillCountedIsNoEffect(t *testing.T) {
	for _, ops := range []float64{20, 30} {
		v := Evaluate(f04Case(t, ops, holdSpans("2.5", "2.5"), [3]float64{}))
		want(t, v, OutcomeReject, "Q01-EFFECT", StatusFail)
		if r := check(v, "Q01-EFFECT").Values[MetricSlotOpRateRatio]; math.Abs(r-ops/20) > 0.02 {
			t.Fatalf("slot_op_rate_ratio %v, want %v", r, ops/20)
		}
		if d := check(v, "Q01-EFFECT").Values[MetricNSNon2xxDelta]; d < 0.22 {
			t.Fatalf("ns_non2xx_ratio_delta %v: the fixture must meet the namespace criterion", d)
		}
	}
}

// (2) Positive control: an op-rate collapse (8 of 20 ops/s, ratio 0.4) with
// every hold observation <= 5 s passes, the drain proof included.
func TestQ01C13F04CollapseWithFiniteDrainPasses(t *testing.T) {
	v := Evaluate(f04Case(t, 8, holdSpans("5", "2.5"), [3]float64{}))
	want(t, v, OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
	if r := check(v, "Q01-EFFECT").Values[MetricSlotOpRateRatio]; math.Abs(r-0.4) > 0.02 {
		t.Fatalf("slot_op_rate_ratio %v, want 0.4", r)
	}
	t.Logf("effect %v; recovery window %v", check(v, "Q01-EFFECT").Values, check(v, "Q01-RECOVERY-WINDOW").Values)
	if d := check(v, "Q01-RECOVERY-WINDOW").Values["http_drain_bound_s"]; d != 5 {
		t.Fatalf("http drain bound %v, want 5", d)
	}
	if d := check(v, "Q01-RECOVERY-WINDOW").Values["datastore_drain_bound_s"]; d != 2.5 {
		t.Fatalf("datastore drain bound %v, want 2.5 (the slot group is judged: slot_op_rate_ratio is a recovery criterion)", d)
	}
}

// (3) Unbounded drain refused: the same collapse with one namespace service
// (an ancestor whose sequential calls into the failing subtree each take
// two 1 s attempts) beyond the last finite bucket is INCONCLUSIVE, never
// PASS; so is a target slot whose waits exceed the slot's last bucket.
func TestQ01C13F04UnboundedDrainRefused(t *testing.T) {
	f := newFixture()
	anc := []slowSpan{{svc: "svc-000", from: f.applied, to: f.cleared, le: "+Inf"}, {svc: fxTarget, from: f.applied, to: f.cleared, le: "5"},
		{svc: "ds", from: f.applied, to: f.cleared, le: "2.5"}}
	v := Evaluate(f04Case(t, 8, anc, [3]float64{}))
	want(t, v, OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
	want(t, v, OutcomeInconclusive, "Q01-FAMILY-RECOVERY", StatusMissing)
	if d := check(v, "Q01-RECOVERY-WINDOW").Detail; !strings.Contains(d, "http: an observation lies beyond the last finite bucket") {
		t.Fatalf("detail %q", d)
	}
	ds := Evaluate(f04Case(t, 8, holdSpans("5", "+Inf"), [3]float64{}))
	want(t, ds, OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
	if d := check(ds, "Q01-RECOVERY-WINDOW").Detail; !strings.Contains(d, "datastore: an observation lies beyond the last finite bucket") {
		t.Fatalf("detail %q", d)
	}
}

// (4) D = 10 s is not a robust bound under the 20 s offset: with the edge
// step holding a 12 s old scrape (Prometheus lookback after a missed
// scrape) the window counts completions from 7 s after the removal, which
// D = 5 s covers and D = 10 s does not.
func TestQ01C13F04TenSecondDrainIsNotRobust(t *testing.T) {
	f := newFixture()
	stale := [3]float64{f.cleared + 17, f.cleared + 22, 12}
	want(t, Evaluate(f04Case(t, 8, holdSpans("10", "2.5"), [3]float64{})), OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
	want(t, Evaluate(f04Case(t, 8, holdSpans("10", "2.5"), stale)), OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
	want(t, Evaluate(f04Case(t, 8, holdSpans("5", "2.5"), stale)), OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
}
