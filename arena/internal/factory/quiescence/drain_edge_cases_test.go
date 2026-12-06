package quiescence

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// C13 independent review of Q01 v3 (REPORTS-C11/DAY9-C13-Q01V3-REVIEW.md):
// the reviewer's failure scenarios (scratch tests zz_review_scratch_test.go,
// sha256 2d41838d...) adopted as regression tests, each of which must now
// refuse, and the negatives of every new acceptance condition.

// MAJOR-2 (reviewer TestReviewD5HeavyDeadLetteringPasses): a drain during
// and after which the consumer dead-letters a third of its deliveries PASSed
// D5 (margin 45). D6 bounds the dead letters over [reference step, R end] by
// the consumer's concurrency: FAIL, REJECT, for F07 and F08.
func TestQ01V3ReviewHeavyDeadLetteringRejects(t *testing.T) {
	f := queueCase()
	o := queueOpts{consumed: func(ts float64) float64 { return 30 }, dead: func(ts float64) float64 {
		if ts > f.cleared-5 {
			return 10
		}
		return 0
	}}
	for _, family := range queueFamilies {
		dir := queueStage(t, family, f, []queueSeries{{fxTarget, fxPodTarget, drain(f)}}, o)
		v := Evaluate(v3Input(dir, family, queueTol()))
		qd := check(v, "Q01-QUEUE-DRAIN")
		if v.Outcome != OutcomeReject || qd.Status != StatusFail || !strings.Contains(qd.Detail, "more than its consumer's concurrency 1") {
			t.Fatalf("%s: outcome %s; QUEUE-DRAIN %s %q %v", family, v.Outcome, qd.Status, qd.Detail, qd.Values)
		}
		if pr := check(v, "Q01-POST-RECOVERY"); pr.Status != StatusFail || pr.Detail == QueueDrainPassDetail {
			t.Fatalf("%s: POST-RECOVERY %+v", family, pr)
		}
		if qd.Values["dead_letter_margin_min"] >= 0 {
			t.Fatalf("%s: dead-letter margin %v", family, qd.Values)
		}
	}
}

// MINOR-2 (reviewer TestReviewFlatBacklogDrainCheckPass): a flat backlog
// that never drains recorded Q01-QUEUE-DRAIN PASS in a REJECT verdict. The
// check is NOT_APPLICABLE; no PASS marker appears anywhere.
func TestQ01V3ReviewFlatBacklogIsNotAPassMarker(t *testing.T) {
	f := queueCase()
	for _, family := range queueFamilies {
		dir := queueStage(t, family, f, []queueSeries{{fxTarget, fxPodTarget, depthAt(map[[2]float64]float64{{f.applied + 15, f.recEnd + 100}: 40}, 0)}}, queueOpts{})
		v := Evaluate(v3Input(dir, family, queueTol()))
		qd := check(v, "Q01-QUEUE-DRAIN")
		if v.Outcome != OutcomeReject || qd.Status != StatusNotApplicable || check(v, "Q01-POST-RECOVERY").Status != StatusFail {
			t.Fatalf("%s: outcome %s; QUEUE-DRAIN %s %q", family, v.Outcome, qd.Status, qd.Detail)
		}
		for _, c := range v.Checks {
			if c.Status == StatusPass && (c.ID == "Q01-QUEUE-DRAIN" || strings.HasPrefix(c.Detail, "QUEUE_DRAIN")) {
				t.Fatalf("%s: a drain marker without use: %+v", family, c)
			}
			for k := range c.Values {
				if strings.HasSuffix(k, "_drained") {
					t.Fatalf("%s: %s records %s without use", family, c.ID, k)
				}
			}
		}
	}
}

// MINOR-1 (reviewer TestReviewSubLimitRelapseFamilyCeiling): the target
// queue relapses to 5 inside the drain interval -- at the POST-RECOVERY limit
// 5, above the family ceiling bQ_t + 2.5 = 2.5. v2 REJECTs on
// Q01-FAMILY-RECOVERY (growth 5 > 2.5); v3 PASSed it. The family
// re-judgement now requires a monotone drain against the family ceiling:
// REJECT on Q01-FAMILY-RECOVERY under v3 too, and the unused drain proof is
// NOT_APPLICABLE.
func TestQ01V3ReviewSubLimitRelapseFamilyCeilingRejects(t *testing.T) {
	f := queueCase()
	d := depthAt(map[[2]float64]float64{{f.applied + 15, f.cleared - 5}: 40, {f.cleared - 5, f.cleared}: 4, {f.cleared + 5, f.cleared + 10}: 5}, 0)
	for _, family := range queueFamilies {
		dir := queueStage(t, family, f, []queueSeries{{fxTarget, fxPodTarget, d}}, queueOpts{})
		for _, tol := range []Tolerances{v2Tolerances(20), queueTol()} {
			v := Evaluate(v3Input(dir, family, tol))
			fr := check(v, "Q01-FAMILY-RECOVERY")
			if v.Outcome != OutcomeReject || fr.Status != StatusFail || check(v, "Q01-POST-RECOVERY").Status != StatusPass {
				t.Fatalf("%s %s: outcome %s; FAMILY-RECOVERY %+v; POST %+v", family, tol.Contract, v.Outcome, fr, check(v, "Q01-POST-RECOVERY"))
			}
			if tol.Contract == ContractV3 {
				if !strings.Contains(fr.Detail, "family ceiling 2.5") || !strings.Contains(fr.Detail, "rose to 5 from 0") {
					t.Fatalf("%s: FAMILY-RECOVERY detail %q", family, fr.Detail)
				}
				if qd := check(v, "Q01-QUEUE-DRAIN"); qd.Status != StatusNotApplicable {
					t.Fatalf("%s: QUEUE-DRAIN %+v", family, qd)
				}
				if _, ok := fr.Values[MetricSlotQueueDepthGrowth+"_drained"]; ok {
					t.Fatalf("%s: _drained recorded: %v", family, fr.Values)
				}
			}
		}
	}
	// A relapse from below the ceiling to below it again is a monotone drain
	// against the ceiling: the re-judgement applies (control).
	ok := depthAt(map[[2]float64]float64{{f.applied + 15, f.cleared - 5}: 40, {f.cleared - 5, f.cleared}: 4, {f.cleared + 5, f.cleared + 10}: 2}, 0)
	for _, family := range queueFamilies {
		v := Evaluate(v3Input(queueStage(t, family, f, []queueSeries{{fxTarget, fxPodTarget, ok}}, queueOpts{}), family, queueTol()))
		fr := check(v, "Q01-FAMILY-RECOVERY")
		if v.Outcome != OutcomePass || fr.Values[MetricSlotQueueDepthGrowth+"_drained"] != 0 || check(v, "Q01-QUEUE-DRAIN").Status != StatusPass {
			t.Fatalf("%s: control %s %+v", family, v.Outcome, fr)
		}
	}
}

// MAJOR-3 (reviewer TestReviewMissingDLQFileIsZero): with the DLQ file D5
// FAILs ("80 consumed and 60 dead-lettered"); with queue_dlq_publish_total
// listed in SUMMARY.json but its file absent the stage PASSed (absent
// evidence read as zero). Now MISSING, REJECT. The other D5 evidence rules:
// a listed metric whose target series is absent, a truncated file, an
// unlisted file and an export without the enumeration are MISSING; a metric
// absent from the namespace (not listed, no file) is the one way "no dead
// letter" is established.
func TestQ01V3ReviewMissingDLQEvidenceIsNeverZero(t *testing.T) {
	f := queueCase()
	r := f.cleared
	export := func(dir string) string { return filepath.Join(dir, "prometheus-export") }
	for _, family := range queueFamilies {
		heavy := queueOpts{consumed: func(ts float64) float64 { return 20 }, dead: func(ts float64) float64 { return 15 }}
		dir := queueStage(t, family, f, []queueSeries{{fxTarget, fxPodTarget, drain(f)}}, heavy)
		v := Evaluate(v3Input(dir, family, queueTol()))
		if qd := check(v, "Q01-QUEUE-DRAIN"); qd.Status != StatusFail || !strings.Contains(qd.Detail, "80 messages consumed and 60 dead-lettered") {
			t.Fatalf("%s with the DLQ file: %s %q", family, qd.Status, qd.Detail)
		}
		if err := os.Remove(filepath.Join(export(dir), metricDLQPublish+".json")); err != nil {
			t.Fatal(err)
		}
		v = Evaluate(v3Input(dir, family, queueTol()))
		qd := check(v, "Q01-QUEUE-DRAIN")
		if v.Outcome == OutcomePass || qd.Status != StatusMissing || !strings.Contains(qd.Detail, "listed in SUMMARY.json") {
			t.Fatalf("%s without the DLQ file: outcome %s; QUEUE-DRAIN %s %q", family, v.Outcome, qd.Status, qd.Detail)
		}

		cases := map[string]struct {
			o      queueOpts
			edit   func(t *testing.T, dir string)
			drain  string
			detail string
		}{
			"listed, the target's own series absent (another queue dead-lettered)": {
				o: queueOpts{dead: func(ts float64) float64 {
					if ts == r+5 {
						return 1
					}
					return 0
				}, deadOnly: map[string]bool{"svc-000": true}},
				drain: StatusMissing, detail: "an absent or unreadable series is never read as zero"},
			"listed, a truncated file (fewer series than listed)": {
				o: queueOpts{dead: func(ts float64) float64 { return 0 }},
				edit: func(t *testing.T, dir string) {
					editJSON(t, filepath.Join(export(dir), metricDLQPublish+".json"), func(m map[string]any) {
						m["data"].(map[string]any)["result"] = []any{}
					})
				}, drain: StatusMissing, detail: "SUMMARY.json lists"},
			"listed, an unreadable file": {
				o: queueOpts{dead: func(ts float64) float64 { return 0 }},
				edit: func(t *testing.T, dir string) {
					if err := os.WriteFile(filepath.Join(export(dir), metricDLQPublish+".json"), []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
				}, drain: StatusMissing, detail: "absent or unreadable"},
			"a DLQ file SUMMARY.json does not list": {
				o: queueOpts{dead: func(ts float64) float64 { return 0 }},
				edit: func(t *testing.T, dir string) {
					editJSON(t, filepath.Join(export(dir), "SUMMARY.json"), func(m map[string]any) {
						delete(m["metrics"].(map[string]any), metricDLQPublish)
					})
				}, drain: StatusMissing, detail: "does not list"},
			"an export without the metric enumeration": {
				edit: func(t *testing.T, dir string) {
					editJSON(t, filepath.Join(export(dir), "SUMMARY.json"), func(m map[string]any) { delete(m, "metrics") })
				}, drain: StatusMissing, detail: "does not enumerate"},
			"the consume count listed but its file absent": {
				edit: func(t *testing.T, dir string) {
					if err := os.Remove(filepath.Join(export(dir), metricConsumeCount+".json")); err != nil {
						t.Fatal(err)
					}
				}, drain: StatusMissing, detail: metricConsumeCount + " is listed in SUMMARY.json"},
			// Control: no DLQ series anywhere in the namespace (not listed,
			// no file), consumption sufficient: a drain by consumption.
			"no dead letter in the namespace (control)": {drain: StatusPass},
		}
		for name, c := range cases {
			dir := queueStage(t, family, f, []queueSeries{{fxTarget, fxPodTarget, drain(f)}, {"svc-000", fxPod000, func(float64) float64 { return 0 }}}, c.o)
			if c.edit != nil {
				c.edit(t, dir)
			}
			v := Evaluate(v3Input(dir, family, queueTol()))
			qd := check(v, "Q01-QUEUE-DRAIN")
			if qd.Status != c.drain || !strings.Contains(qd.Detail, c.detail) || (c.drain != StatusPass && v.Outcome == OutcomePass) {
				raw, _ := json.MarshalIndent(qd, "", " ")
				t.Fatalf("%s %s: outcome %s; QUEUE-DRAIN\n%s", family, name, v.Outcome, raw)
			}
		}
	}
}

// MAJOR-1: anchored_recovery requires the F01 target-level recovery
// criterion. The reviewer's dilution scenario: the target is ~7 % of the
// namespace's traffic (svc-000 130 rps, the target 10 rps) and its
// replacement answers 13 % of its requests with 5xx through R while every
// harness read is clean. The namespace non-2xx delta (~0.0093) stays within
// Q01-POST-RECOVERY's 0.01, so without the target criterion only the
// harness stood between it and a PASS: a record without the criterion is now
// refused, and with it the target's own non-2xx (0.13 > 0.05) REJECTs.
func TestQ01V3ReviewDilutedTargetErrorsReject(t *testing.T) {
	f := def033()
	f.bgRPS = 130
	f.errorRPS, f.errorUntil = 1.3, f.recEnd
	dir := def033Build(t, f, nil)
	v := Evaluate(v3Input(dir, f01, v3Tolerances()))
	fr := check(v, "Q01-FAMILY-RECOVERY")
	if v.Outcome != OutcomeReject || fr.Status != StatusFail || math.Abs(fr.Values[MetricTargetNon2xxDelta]-0.13) > 0.005 {
		t.Fatalf("outcome %s; FAMILY-RECOVERY %+v", v.Outcome, fr)
	}
	pr := check(v, "Q01-POST-RECOVERY")
	if pr.Status != StatusPass || !(math.Abs(pr.Values["non2xx"]-pr.Values["non2xx_baseline"]) > 0.005) {
		t.Fatalf("the scenario must dilute below the namespace bound: POST-RECOVERY %+v", pr)
	}
	if r := check(v, "Q01-RECOVERY"); r.Status != StatusPass {
		t.Fatalf("every harness read is clean in this scenario: %+v", r)
	}
	// The record without the criterion (the withdrawn NO-F01-CRITERION
	// template) is refused, so it can never PASS this stage.
	in := v3Input(dir, f01, v3Tolerances())
	fam := in.Tolerances.Families[f01]
	fam.Recovery = nil
	in.Tolerances.Families[f01] = fam
	if err := in.Tolerances.Validate(); err == nil || !strings.Contains(err.Error(), "families.F-POD-CRASH.recovery must carry target_non2xx_ratio_delta") {
		t.Fatalf("a record without the F01 criterion validated: %v", err)
	}
	if v := Evaluate(in); v.Established() || check(v, "Q01-TOL").Status != StatusMissing {
		t.Fatalf("%s %+v", v.Outcome, check(v, "Q01-TOL"))
	}
	// Control: the same diluted world with a clean replacement PASSes.
	ok := def033()
	ok.bgRPS = 130
	if v := Evaluate(v3Input(def033Build(t, ok, nil), f01, v3Tolerances())); v.Outcome != OutcomePass {
		t.Fatalf("control: %s %v", v.Outcome, v.Reasons)
	}
}

// MAJOR-1 (C15): the replacement must serve successful (2xx) responses in
// RJ, not merely responses.
func TestQ01V3ReplacementServingOnlyErrorsFailsC15(t *testing.T) {
	f := def033()
	f.errorRPS, f.errorUntil = 10, f.recEnd // every request of the replacement is a 5xx
	v := Evaluate(v3Input(def033Build(t, f, nil), f01, v3Tolerances()))
	r := check(v, "Q01-RECOVERY")
	if v.Established() || r.Status != StatusFail || !strings.Contains(r.Detail, "C15 the replacement served no successful (2xx) request") {
		t.Fatalf("%s: %+v", v.Outcome, r)
	}
	if !(r.Values["replacement_requests_judged"] > 0) {
		t.Fatalf("the replacement did serve (errors): %v", r.Values)
	}
	ok := Evaluate(v3Input(def033Build(t, def033(), nil), f01, v3Tolerances()))
	if c := check(ok, "Q01-RECOVERY"); !(c.Values["replacement_2xx_judged"] > 0) || c.Values["replacement_2xx_judged"] != c.Values["replacement_requests_judged"] {
		t.Fatalf("control: %v", c.Values)
	}
}

// MINOR-3: C6 is also anchored at the application (the 90 s bound's own
// derivation), and the post-Ready failure window bound is recorded.
func TestQ01V3EffectBoundAnchoredAtTheApplication(t *testing.T) {
	f := def033()
	// The replacement Ready 40 s after the crash and the effect phase
	// stretched to applied + 125 s: 85 s after the removal (<= 90), 125 s
	// after the application (> 90).
	dir := def033Build(t, f, func(m, fault, conf, j map[string]any) {
		def033Journal(f, j)
		j["applied_at"] = iso(f.effectEnd - 125)
		j["removed_at"] = iso(f.effectEnd - 85)
	})
	v := Evaluate(v3Input(dir, f01, v3Tolerances()))
	r := check(v, "Q01-RECOVERY")
	if v.Established() || !strings.Contains(r.Detail, "C6 the effect ends 125.0 s after the application") || strings.Contains(r.Detail, "C6 the effect ends 85.0 s after the removal") {
		t.Fatalf("%+v", r)
	}
	ok := check(Evaluate(v3Input(def033Build(t, def033(), nil), f01, v3Tolerances())), "Q01-RECOVERY")
	for k, w := range map[string]float64{"effect_end_after_applied_s": 75, "post_ready_failure_window_bound_s": 73} {
		if math.Abs(ok.Values[k]-w) > 0.01 {
			t.Errorf("%s = %v, want %v", k, ok.Values[k], w)
		}
	}
}

// MAJOR-1, MINOR-5: the new record refusals.
func TestQ01V3ReviewRecordRefusals(t *testing.T) {
	for name, edit := range map[string]func(*Tolerances){
		"require_consumption false": func(x *Tolerances) { x.QueueDrain.RequireConsumption = boolPtr(false) },
		"no F01 recovery criterion": func(x *Tolerances) { f := x.Families[f01]; f.Recovery = nil; x.Families[f01] = f },
		"a looser F01 criterion (0.06)": func(x *Tolerances) {
			f := x.Families[f01]
			f.Recovery = []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtMost, Value: 0.06}}
			x.Families[f01] = f
		},
		"a negative F01 criterion": func(x *Tolerances) {
			f := x.Families[f01]
			f.Recovery = []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtMost, Value: -0.01}}
			x.Families[f01] = f
		},
		"the F01 criterion as a floor": func(x *Tolerances) {
			f := x.Families[f01]
			f.Recovery = []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtLeast, Value: 0.05}}
			x.Families[f01] = f
		},
		"another F01 criterion only": func(x *Tolerances) {
			f := x.Families[f01]
			f.Recovery = []Criterion{{Metric: MetricNSNon2xxDelta, Op: OpAtMost, Value: 0.05}}
			x.Families[f01] = f
		},
	} {
		x := withFamilies(v3Tolerances(), fxActuator)
		qd := *x.QueueDrain
		x.QueueDrain = &qd
		edit(&x)
		if err := x.Validate(); err == nil {
			t.Errorf("%s: validated", name)
		}
	}
	// A tighter F01 criterion, and a queue-only v3 record (no anchored
	// member, so no F01 criterion needed), are valid.
	x := withFamilies(v3Tolerances(), fxActuator)
	f := x.Families[f01]
	f.Recovery = []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtMost, Value: 0.02}}
	x.Families[f01] = f
	if err := x.Validate(); err != nil {
		t.Fatal(err)
	}
	q := withFamilies(v3Tolerances(), fxActuator)
	q.AnchoredRecovery = nil
	f = q.Families[f01]
	f.Recovery = nil
	q.Families[f01] = f
	if err := q.Validate(); err != nil {
		t.Fatal(err)
	}
}

// MAJOR-1: the withdrawn revision-1 template without the F01 criterion
// (Q01_C13_WITHDRAWN) is refused even with the human fields filled, and for
// the F01 criterion only.
func TestQ01V3WithdrawnTemplateRefused(t *testing.T) {
	p := os.Getenv("Q01_C13_WITHDRAWN")
	if p == "" {
		t.Skip("Q01_C13_WITHDRAWN not set")
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var x Tolerances
	if err := json.Unmarshal(raw, &x); err != nil {
		t.Fatal(err)
	}
	x.Status, x.PreregisteredBy, x.PreregisteredAt = StatusPreregistered, "Template Check", "2026-10-24T00:00:00Z"
	err = x.Validate()
	if err == nil || !strings.Contains(err.Error(), "families.F-POD-CRASH.recovery must carry") || strings.Count(err.Error(), ";") != 0 {
		t.Fatalf("the withdrawn template: %v", err)
	}
}
