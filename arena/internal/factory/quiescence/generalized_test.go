package quiescence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

// Contract v4 (Factory V2 generalized acceptance). The fixture is the
// error-rate episode of evaluate_test.go: svc-001 serves 10 rps, 3 rps of them
// non-2xx from application + 15 s to the removal (k/n = 0.3).

const (
	v4Derivation = "1111111111111111111111111111111111111111111111111111111111111111"
	v4Policy     = "2222222222222222222222222222222222222222222222222222222222222222"
)

func f64(v float64) *float64 { return &v }

// spec is a check in its own one-check Holm family at alpha (m = 1).
func spec(id, test, dir string, alpha float64, nReq int64, unit string) *CheckSpec {
	return &CheckSpec{ID: id, H0: "no " + id + " effect", H1: id + " effect at least the declared minimum", Direction: dir, Test: test,
		Alpha: AlphaAllocation{HolmFamily: "fam-" + id, FamilyAlpha: alpha, M: 1, DesignAlpha: alpha, RankRule: RankRuleBonferroni}, NRequired: NRequired{Value: nReq, Unit: unit}}
}

func inFamily(c *CheckSpec, fam string, alpha float64, m int) *CheckSpec {
	c.Alpha = AlphaAllocation{HolmFamily: fam, FamilyAlpha: alpha, M: m, DesignAlpha: alpha / float64(m), RankRule: RankRuleBonferroni}

	return c
}

func v4Tolerances() Tolerances {
	t := v2Tolerances(20)
	t.Schema, t.Contract = TolerancesSchemaV4, ContractV4
	t.Shape = &Shape{ScenarioShape: "E2", FaultCount: 1}
	t.Derivation = &Derivation{DerivationSHA256: v4Derivation, PolicySHA256: v4Policy, FrozenAt: "2026-10-23T00:00:00Z"}
	t.ContentSHA256 = strings.Repeat("c", 64) // format only: ParseTolerances verifies the stamp over bytes
	band := spec("F03-C4", TestBinomialBand, "decrease", 0.05, 100, "requests")
	band.P0 = f64(0.3)
	t.Families = map[string]FamilyThresholds{
		fxActuator: {EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 15, To: AnchorCleared},
			Effect: []Criterion{
				{Metric: MetricTargetNon2xxDelta, Op: OpAtLeast, Value: 0.25, Check: spec("eff-delta", TestThreshold, "increase", 0.05, 100, "requests")},
				{Metric: MetricTargetNon2xxExactBinomial, Op: OpAtMost, Value: 0.05, Check: band},
			},
			Recovery: []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtMost, Value: 0.05, Check: spec("rec-delta", TestThreshold, "decrease", 0.05, 50, "requests")}}},
	}

	return t
}

func v4Input(t *testing.T, tol Tolerances) Input {
	t.Helper()
	in := input(newFixture().build(t))
	in.Tolerances = tol

	return in
}

func TestQ01V4ValidEpisodePasses(t *testing.T) {
	v := Evaluate(v4Input(t, v4Tolerances()))
	want(t, v, OutcomePass, "Q01-EFFECT:F03-C4", StatusPass)
	if v.Schema != VerdictSchemaV4 || v.Contract != ContractV4 {
		t.Fatalf("verdict %s / %s", v.Schema, v.Contract)
	}
	for _, id := range []string{"Q01-FREEZE", "Q01-EFFECT:eff-delta", "Q01-FAMILY-RECOVERY:rec-delta", "Q01-RECOVERY-WINDOW", "Q01-POST-RECOVERY"} {
		if c := check(v, id); c.Status != StatusPass {
			t.Fatalf("%s %+v", id, c)
		}
	}
	band := check(v, "Q01-EFFECT:F03-C4")
	if math.Abs(band.Values["value"]-0.3) > 1e-9 || band.Values["n"] < 100 || band.Values["k"] != math.Round(0.3*band.Values["n"]) || !(band.Values["alpha_n"] <= 0.05) {
		t.Fatalf("band values %+v", band.Values)
	}
	if check(v, "Q01-EFFECT").Status != "ABSENT" {
		t.Fatal("v4 judges per criterion, never the grouped v1-v3 check")
	}
}

func TestQ01V4FreezeAfterInjectionRejects(t *testing.T) {
	tol := v4Tolerances()
	tol.Derivation.FrozenAt = iso(t0 + 501) // after the application at t0 + 500
	v := Evaluate(v4Input(t, tol))
	want(t, v, OutcomeReject, "Q01-FREEZE", StatusFail)
}

func TestQ01V4SampleSufficiencyIsInconclusive(t *testing.T) {
	tol := v4Tolerances()
	fam := tol.Families[fxActuator]
	fam.Effect[0].Check.NRequired.Value = 1_000_000
	v := Evaluate(v4Input(t, tol))
	want(t, v, OutcomeInconclusive, "Q01-EFFECT:eff-delta", StatusMissing)
	if !strings.Contains(check(v, "Q01-EFFECT:eff-delta").Detail, "sample-sufficiency") {
		t.Fatalf("%+v", check(v, "Q01-EFFECT:eff-delta"))
	}
}

func TestQ01V4BinomialBand(t *testing.T) {
	t.Run("outside the band rejects", func(t *testing.T) {
		tol := v4Tolerances()
		tol.Families[fxActuator].Effect[1].Check.P0 = f64(0.5)
		want(t, Evaluate(v4Input(t, tol)), OutcomeReject, "Q01-EFFECT:F03-C4", StatusFail)
	})
	t.Run("alpha(n) above the allocation is inconclusive", func(t *testing.T) {
		tol := v4Tolerances()
		tol.Families[fxActuator].Effect[1].Check.Alpha = AlphaAllocation{HolmFamily: "f", FamilyAlpha: 1e-9, M: 1, DesignAlpha: 1e-9, RankRule: RankRuleBonferroni}
		want(t, Evaluate(v4Input(t, tol)), OutcomeInconclusive, "Q01-EFFECT:F03-C4", StatusMissing)
	})
}

// F03-V2-RESOLUTION §2-3's exact figures (p = 0.5, tolerance 0.05).
func TestQ01V4BandAlphaMatchesTheF03Resolution(t *testing.T) {
	for _, c := range []struct {
		n    int64
		want float64
	}{{564, 0.0163}, {700, 0.0072}, {709, 0.0085}, {821, 0.0042}} {
		if got := bandAlpha(c.n, 0.5, 0.05); math.Abs(got-c.want) > 0.00006 {
			t.Errorf("alpha(%d) = %.5f, want %.4f", c.n, got, c.want)
		}
	}
	if p := binomialUpperTail(7, 10, 0.5); math.Abs(p-0.171875) > 1e-12 {
		t.Fatalf("P(X >= 7 | 10, 0.5) = %v", p)
	}
}

// upperCheck tests H0: p <= p_baseline + margin (the fixture's baseline
// non-2xx proportion is 0, so the null is the margin).
func upperCheck(id string, margin, alpha float64) Criterion {
	return Criterion{Metric: MetricTargetNon2xxExactBinomial, Op: OpAtLeast, Value: margin, Check: spec(id, TestBinomialUpper, "increase", alpha, 100, "requests")}
}

func TestQ01V4BinomialUpperAndHolm(t *testing.T) {
	t.Run("single test", func(t *testing.T) {
		tol := v4Tolerances()
		fam := tol.Families[fxActuator]
		fam.Effect = append(fam.Effect, upperCheck("up-20", 0.2, 0.01), upperCheck("up-35", 0.35, 0.01))
		tol.Families[fxActuator] = fam
		v := Evaluate(v4Input(t, tol))
		if c := check(v, "Q01-EFFECT:up-20"); c.Status != StatusPass || !(c.Values["p_value"] < 1e-6) {
			t.Fatalf("up-20 %+v", c)
		}
		want(t, v, OutcomeReject, "Q01-EFFECT:up-35", StatusFail)
	})
	t.Run("holm", func(t *testing.T) {
		tol := v4Tolerances()
		fam := tol.Families[fxActuator]
		for _, id := range []string{"h-20", "h-25", "h-29"} {
			margin := map[string]float64{"h-20": 0.2, "h-25": 0.25, "h-29": 0.29}[id]
			c := upperCheck(id, margin, 0.05)
			inFamily(c.Check, "holm-up", 0.05, 3).Alpha.RankRule = RankRuleHolm
			fam.Effect = append(fam.Effect, c)
		}
		tol.Families[fxActuator] = fam
		v := Evaluate(v4Input(t, tol))
		// k/n = 0.3 over n ~ 1000: H0 p <= 0.2 and p <= 0.25 are rejected
		// (p-values far below 0.05/3 and 0.05/2); p <= 0.29 is not
		// (p ~ 0.25 > 0.05), so Holm stops there.
		for id, st := range map[string]string{"h-20": StatusPass, "h-25": StatusPass, "h-29": StatusFail} {
			c := check(v, "Q01-EFFECT:"+id)
			if c.Status != st || c.Values["holm_m"] != 3 || c.Values["rule_holm"] != 1 {
				raw, _ := json.MarshalIndent(v, "", " ")
				t.Fatalf("%s %+v, want %s\n%s", id, c, st, raw)
			}
		}
		if thr := check(v, "Q01-EFFECT:h-20").Values["holm_threshold"]; math.Abs(thr-0.05/3) > 1e-12 {
			t.Fatalf("first Holm threshold %v", thr)
		}
	})
	t.Run("bonferroni when the family has a threshold check", func(t *testing.T) {
		tol := v4Tolerances()
		fam := tol.Families[fxActuator]
		c := upperCheck("b-25", 0.25, 0.05)
		inFamily(c.Check, "mixed", 0.05, 2)
		inFamily(fam.Effect[0].Check, "mixed", 0.05, 2)
		fam.Effect = append(fam.Effect, c)
		tol.Families[fxActuator] = fam
		v := Evaluate(v4Input(t, tol))
		if c := check(v, "Q01-EFFECT:b-25"); c.Status != StatusPass || c.Values["rule_holm"] != 0 || c.Values["design_alpha"] != 0.025 {
			t.Fatalf("%+v", c)
		}
	})
}

func TestQ01V4ShapeIsTheRecords(t *testing.T) {
	tol := v4Tolerances()
	tol.Shape.ScenarioShape = "E7"
	v := Evaluate(v4Input(t, tol))
	want(t, v, OutcomeReject, "Q01-ID", StatusFail)
	if !strings.Contains(check(v, "Q01-ID").Detail, `scenario shape "E2" is not E7`) {
		t.Fatalf("%+v", check(v, "Q01-ID"))
	}
}

func TestQ01V4ToleranceRefusals(t *testing.T) {
	for name, edit := range map[string]func(*Tolerances){
		"no shape":           func(t *Tolerances) { t.Shape = nil },
		"compound shape":     func(t *Tolerances) { t.Shape.FaultCount = 2 },
		"no derivation":      func(t *Tolerances) { t.Derivation = nil },
		"bad derivation sha": func(t *Tolerances) { t.Derivation.PolicySHA256 = "abc" },
		"no check":           func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check = nil },
		"direction vs op":    func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.Direction = "decrease" },
		"direction enum":     func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.Direction = "within" },
		"alpha":              func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.Alpha.FamilyAlpha = 0 },
		"design alpha": func(t *Tolerances) {
			inFamily(t.Families[fxActuator].Effect[0].Check, "x", 0.05, 2).Alpha.DesignAlpha = 0.05
		},
		"family disagrees": func(t *Tolerances) {
			inFamily(t.Families[fxActuator].Effect[0].Check, "x", 0.05, 2)
			inFamily(t.Families[fxActuator].Recovery[0].Check, "x", 0.05, 3)
		},
		"family exceeds m": func(t *Tolerances) {
			inFamily(t.Families[fxActuator].Effect[0].Check, "x", 0.05, 1)
			inFamily(t.Families[fxActuator].Recovery[0].Check, "x", 0.05, 1)
		},
		"n_required":      func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.NRequired.Value = 0 },
		"n_required unit": func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.NRequired.Unit = "operations" },
		"no stamp":        func(t *Tolerances) { t.ContentSHA256 = "" },
		"compound metric": func(t *Tolerances) {
			t.Families[fxActuator].Effect[0].Metric = MetricCompoundOverlapErrorExcess
		},
		"slow fraction without threshold": func(t *Tolerances) {
			c := &t.Families[fxActuator].Effect[0]
			c.Metric, c.Check.NRequired.Unit = MetricSlotDatastoreSlowFraction, "observations"
		},
		"no h1":           func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.H1 = " " },
		"band without p0": func(t *Tolerances) { t.Families[fxActuator].Effect[1].Check.P0 = nil },
		"band on a delta": func(t *Tolerances) {
			c := &t.Families[fxActuator].Effect[1]
			c.Metric = MetricTargetNon2xxDelta
		},
		"duplicate id": func(t *Tolerances) { t.Families[fxActuator].Recovery[0].Check.ID = "eff-delta" },
		"unknown test": func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.Test = "t_test" },
		"unknown metric": func(t *Tolerances) {
			t.Families[fxActuator].Effect[0].Metric = "made_up_metric"
		},
		"vacuous effect": func(t *Tolerances) {
			t.Families[fxActuator] = FamilyThresholds{EffectWindow: t.Families[fxActuator].EffectWindow,
				Effect: []Criterion{{Metric: MetricSlotOpRateRatio, Op: OpAtLeast, Value: 1, Check: spec("vac", TestThreshold, "increase", 0.05, 1, "operations")}}}
		},
	} {
		tol := v4Tolerances()
		edit(&tol)
		if err := tol.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := v4Tolerances().Validate(); err != nil {
		t.Fatal(err)
	}
}

// v1-v3 records cannot carry v4 members, and v4 metric names stay unknown
// to them: the v1-v3 rule sets are unchanged.
func TestQ01V4MembersRefusedByV1ToV3(t *testing.T) {
	for name, base := range map[string]Tolerances{"v1": tolerances(), "v2": v2Tolerances(20)} {
		for what, edit := range map[string]func(*Tolerances){
			"check": func(t *Tolerances) {
				t.Families[fxActuator].Effect[0].Check = spec("x", TestThreshold, "increase", 0.05, 1, "requests")
			},
			"shape":      func(t *Tolerances) { t.Shape = &Shape{ScenarioShape: "E2", FaultCount: 1} },
			"derivation": func(t *Tolerances) { t.Derivation = &Derivation{} },
			"stamp":      func(t *Tolerances) { t.ContentSHA256 = strings.Repeat("a", 64) },
			"v4 metric": func(t *Tolerances) {
				t.Families[fxActuator].Effect[0].Metric = MetricTargetNon2xxExactBinomial
			},
		} {
			tol := base
			tol.Families = map[string]FamilyThresholds{fxActuator: {EffectWindow: base.Families[fxActuator].EffectWindow,
				Effect: []Criterion{base.Families[fxActuator].Effect[0]}, Recovery: base.Families[fxActuator].Recovery}}
			edit(&tol)
			if err := tol.Validate(); err == nil {
				t.Errorf("%s with v4 %s accepted", name, what)
			}
		}
		if err := base.Validate(); err != nil {
			t.Fatalf("%s base: %v", name, err)
		}
	}
	// A v1-v3 record marshals exactly as before: no v4 key appears.
	raw, _ := json.Marshal(v2Tolerances(20))
	for _, k := range []string{`"shape"`, `"derivation"`, `"content_sha256"`, `"check"`} {
		if strings.Contains(string(raw), k) {
			t.Fatalf("a v2 record marshals %s", k)
		}
	}
}

// The I10 mechanism metrics on hand-built exports and a sealed world in
// which svc-000 (front_door) and svc-001 both call svc-008 on slot c0.
func TestQ01V4MechanismMetrics(t *testing.T) {
	B, W := window{0, 100}, window{100, 200}
	grid := func(f func(t float64) float64) ([]float64, []float64) {
		var ts, vs []float64
		for x := 0.0; x <= 200; x += 10 {
			ts, vs = append(ts, x), append(vs, f(x))
		}

		return ts, vs
	}
	// counter integrates rate(t) over each 10 s step.
	counter := func(rate func(t float64) float64) ([]float64, []float64) {
		acc := 0.0

		return grid(func(x float64) float64 {
			if x > 0 {
				acc += rate(x) * 10
			}

			return acc
		})
	}
	step := func(b, w float64) func(float64) float64 {
		return func(x float64) float64 {
			if x > 100 {
				return w
			}

			return b
		}
	}
	mk := func(labels map[string]string, tv func() ([]float64, []float64)) series {
		ts, vs := tv()

		return series{labels: labels, t: ts, v: vs}
	}
	c := func(rate func(float64) float64) func() ([]float64, []float64) {
		return func() ([]float64, []float64) { return counter(rate) }
	}
	g := func(f func(float64) float64) func() ([]float64, []float64) {
		return func() ([]float64, []float64) { return grid(f) }
	}
	lbl := func(kv ...string) map[string]string {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}

		return m
	}
	const tgt, sl = "svc-008", "d0"
	oldPod, newPod := tgt+"-5f6d7c8b9-kxzqp", tgt+"-5f6d7c8b9-wvnmr"
	x := &export{start: 0, end: 200, step: 10, metrics: map[string][]series{
		"datastore_ops_total": {
			mk(lbl("service", tgt, "datastore_slot", sl, "outcome", "ok"), c(step(10, 8))),
			mk(lbl("service", tgt, "datastore_slot", sl, "outcome", "timeout"), c(step(0, 2))),
		},
		// 10 ops/s; in the window 2 of them (20 %) wait above 250 ms.
		"datastore_duration_seconds_bucket": {
			mk(lbl("service", tgt, "datastore_slot", sl, "le", "0.25"), c(step(10, 8))),
			mk(lbl("service", tgt, "datastore_slot", sl, "le", "+Inf"), c(step(10, 10))),
		},
		// svc-008's own requests: all <= 0.1 s in the baseline, all in (0.1, 0.5] in the window.
		"http_request_duration_seconds_bucket": {
			mk(lbl("service", tgt, "le", "0.1"), c(step(10, 0))),
			mk(lbl("service", tgt, "le", "0.5"), c(step(10, 10))),
			mk(lbl("service", tgt, "le", "+Inf"), c(step(10, 10))),
		},
		"http_requests_total": {
			mk(lbl("service", "svc-000", "status", "200"), c(step(5, 5))),
			mk(lbl("service", "svc-001", "status", "200"), c(step(5, 10))),
			mk(lbl("service", tgt, "status", "200"), c(step(10, 7))),
			mk(lbl("service", tgt, "status", "500"), c(step(0, 3))),
		},
		"downstream_calls_total": {
			mk(lbl("service", "svc-000", "call_slot", "r0", "outcome", "ok"), c(step(5, 4))),
			mk(lbl("service", "svc-000", "call_slot", "r0", "outcome", "error"), c(step(0, 1))),
			mk(lbl("service", "svc-001", "call_slot", "c0", "outcome", "ok"), c(step(5, 4))),
			mk(lbl("service", "svc-001", "call_slot", "c0", "outcome", "error"), c(step(0, 1))),
		},
		"downstream_attempts_total": {
			mk(lbl("service", "svc-000", "call_slot", "r0", "attempt", "first"), c(step(5, 5))),
			mk(lbl("service", "svc-000", "call_slot", "r0", "attempt", "retry"), c(step(0, 2.5))),
			mk(lbl("service", "svc-001", "call_slot", "c0", "attempt", "first"), c(step(5, 5))),
			mk(lbl("service", "svc-001", "call_slot", "c0", "attempt", "retry"), c(step(0, 2.5))),
			mk(lbl("service", "svc-001", "call_slot", "c9", "attempt", "retry"), c(step(0, 50))), // not an edge into svc-008
		},
		"queue_depth": {mk(lbl("service", tgt, "queue_slot", sl), g(func(x float64) float64 {
			if x > 100 {
				return 1.5 * (x - 100)
			}

			return 0
		}))},
		metricConsumeCount:                   {mk(lbl("service", tgt, "queue_slot", sl), c(step(4, 1)))},
		"queue_consume_duration_seconds_sum": {mk(lbl("service", tgt, "queue_slot", sl), c(step(0.4, 0.5)))},
		"up": {
			mk(lbl("pod", oldPod), func() ([]float64, []float64) {
				ts, vs := grid(func(float64) float64 { return 1 })
				return ts[:15], vs[:15] // reports until t = 140
			}),
			mk(lbl("pod", newPod), func() ([]float64, []float64) {
				ts, vs := grid(func(x float64) float64 {
					if x >= 170 {
						return 1
					}

					return 0
				})
				return ts[15:], vs[15:] // first scraped at 150, Ready at 170
			}),
		},
	}}
	dir := t.TempDir()
	// The front door routes round-robin to svc-008 and svc-001 (r0): a
	// shared route, so it is not an edge into svc-008; svc-001's c0 is.
	front := `service:
    name: svc-000
    role: front_door
    version: v1
    deploy_sha: 970428482ea627741b65b9580209f74c3f7f5b51
server:
    port: 8080
    max_concurrent: 64
endpoints:
    - path: /work
      weight: 100
      work:
        cpu_ms:
            dist: fixed
            value: 1
        alloc_kb:
            dist: fixed
            value: 1
      calls: []
      routing:
        policy: round_robin
        targets:
            - svc-008
            - svc-001
consumers: []
telemetry:
    otel_endpoint_env: OTEL_EXPORTER_OTLP_ENDPOINT
    metric_dialect: canonical
    log_format: json
    sample_ratio: 1
behaviour:
    queue_depth_metric: true
    shed_load_above: 0.85
    graceful_degrade: true
`
	writeWorld(t, dir, fxEpisode, map[string]string{"svc-000": front, "svc-001": fxWorldConfig("svc-001", 1, true)})
	tol := v4Tolerances()
	e := &evaluation{in: Input{StageDir: dir, EpisodeID: fxEpisode, TargetService: tgt, TargetSlot: sl}, tol: tol}
	thr := 0.25
	slow := Criterion{Metric: MetricSlotDatastoreSlowFraction, Check: &CheckSpec{SlowThresholdS: &thr}}
	after := window{150, 200}
	for name, wantV := range map[string]float64{
		MetricSlotLockTimeoutRate:        2,
		MetricSlotLockWaitFraction:       0.2,
		MetricSlotDatastoreSlowFraction:  0.2,
		MetricTargetP95Ratio:             (0.1 + 0.95*0.4) / 0.095,
		MetricTargetNon2xxExactBinomial:  0.3,
		MetricCallerVisibleErrorDelta:    0.2,                    // svc-001 c0: 1 failed of 5 calls/s, 0 in the baseline (svc-000 r0 is shared: ignored)
		MetricDownstreamRetryFraction:    2.5 / 7.5,              // retries among svc-001 c0 attempts
		MetricNSInternalHTTPRateRatio:    (10.0 + 10) / (5 + 10), // everything but the front door svc-000
		MetricSlotQueueGrowthRate:        1.5,
		MetricSlotQueueArrivalRate:       1.5 + 1,
		MetricSlotQueueConsumeRateRatio:  0.25,
		MetricSlotQueueHandlerMeanS:      0.5 - 0.1,
		MetricTargetReadinessGapS:        30,
		MetricBaselineNon2xxLevel:        0,
		MetricNSRequestRate:              5 + 10 + 7 + 3,
		MetricLatencyExceedanceFraction:  1,
		MetricNSHTTPP95RelDelta:          ((0.1 + 0.95*0.4) - 0.095) / 0.095,
		MetricQueueArrivalCount:          150 + 100,
		MetricBinomialFractionConsistent: 0.3,
	} {
		cr := Criterion{Metric: name}
		if name == MetricSlotDatastoreSlowFraction {
			cr = slow
		}
		if name == MetricLatencyExceedanceFraction {
			lt := 0.1
			cr = Criterion{Metric: name, Check: &CheckSpec{ThresholdS: &lt}}
		}
		m := e.metricV4(x, cr, B, W, after, W)
		if m.why != "" || math.Abs(m.v-wantV) > 1e-9 || !(m.n > 0) {
			t.Errorf("%s = %v (n %v, why %q), want %v", name, m.v, m.n, m.why, wantV)
		}
	}
	if m := e.metricV4(x, Criterion{Metric: MetricTargetNon2xxExactBinomial}, B, W, after, W); m.k != 300 || m.n != 1000 || m.base != 0 {
		t.Fatalf("binomial counts %+v", m)
	}
	other := 0.3
	if m := e.metricV4(x, Criterion{Metric: MetricSlotDatastoreSlowFraction, Check: &CheckSpec{SlowThresholdS: &other}}, B, W, after, W); !strings.Contains(m.why, "bucket bound") {
		t.Fatalf("a threshold between bucket bounds was measured: %+v", m)
	}
	if m := (&evaluation{in: Input{TargetService: tgt}, tol: tol}).metricV4(x, Criterion{Metric: MetricSlotLockTimeoutRate}, B, W, W, W); m.why == "" {
		t.Fatal("a slot metric without a target slot was measured")
	}
	if m := (&evaluation{in: Input{StageDir: t.TempDir(), EpisodeID: fxEpisode, TargetService: tgt}, tol: tol}).metricV4(x, Criterion{Metric: MetricCallerVisibleErrorDelta}, B, W, W, W); !strings.Contains(m.why, "sealed materialized world") {
		t.Fatalf("an edge metric without a sealed world: %+v", m)
	}
	// Every I10 name is in the v4 catalogue (pinned against iface/metrics.py
	// by the evaluator's Python tests).
	if len(MechanismMetrics) != 35 {
		t.Fatalf("%d v4 catalogue metrics, the I10 1.7 catalogue has 35", len(MechanismMetrics))
	}
}

func TestQ01V4CanonicalMatchesPython(t *testing.T) {
	// Expected bytes: python3 -c 'import json; print(json.dumps(json.loads(S), sort_keys=True, separators=(",",":"), ensure_ascii=True))'
	in := `{"b": [1, 1.0, 0.25, 1e-05, 1.5e-07, 12345678901234567, 1e16, 100000.0, -0.0, true, null], "a": "x\u00e9\ud83d\ude00\"/<>\n\u007f", "c": {"z": 0, "y": -0}}`
	want := `{"a":"x\u00e9\ud83d\ude00\"/<>\n\u007f","b":[1,1.0,0.25,1e-05,1.5e-07,12345678901234567,1e+16,100000.0,-0.0,true,null],"c":{"y":0,"z":0}}`
	got, err := CanonicalJSON([]byte(in))
	if err != nil || string(got) != want {
		t.Fatalf("canonical\n got %s (%v)\nwant %s", got, err, want)
	}
}

// C-F03: the binomial counts exclude any scrape interval straddling a window
// edge; every endpoint counts (I10 1.6: no query filters endpoints).
func TestQ01V4BinomialCountsInsideTheWindowOnly(t *testing.T) {
	ser := func(labels map[string]string, rate func(x float64) float64) series {
		s := series{labels: labels}
		acc := 0.0
		for x := 0.0; x <= 200; x += 10 {
			if x > 0 {
				acc += rate(x) * 10
			}
			s.t, s.v = append(s.t, x), append(s.v, acc)
		}

		return s
	}
	const tgt = "svc-008"
	ok := func(x float64) float64 { return 7 }
	bad := func(x float64) float64 {
		if x > 100 {
			return 3
		}

		return 0
	}
	x := &export{start: 0, end: 200, step: 10, metrics: map[string][]series{"http_requests_total": {
		ser(map[string]string{"service": tgt, "status": "200", "endpoint": "/work"}, ok),
		ser(map[string]string{"service": tgt, "status": "500", "endpoint": "/work"}, bad),
		ser(map[string]string{"service": tgt, "status": "200", "endpoint": "/healthz"}, func(float64) float64 { return 100 }),
		ser(map[string]string{"service": tgt, "status": "503", "endpoint": "/readyz"}, func(float64) float64 { return 50 }),
	}}}
	e := &evaluation{in: Input{TargetService: tgt}, tol: v4Tolerances()}
	B := window{0, 100}
	m := e.metricV4(x, Criterion{Metric: MetricTargetNon2xxExactBinomial}, B, window{100, 200}, window{100, 200}, window{100, 200})
	// /work 7 + 3 rps, /healthz 100 rps (200), /readyz 50 rps (503), all counted
	if m.why != "" || m.n != 16000 || m.k != 300+5000 || m.base != 50.0/157 {
		t.Fatalf("aligned window %+v", m)
	}
	// [105, 200]: the interval (100, 110] straddles the edge and is not counted.
	m = e.metricV4(x, Criterion{Metric: MetricTargetNon2xxExactBinomial}, B, window{105, 200}, window{105, 200}, window{105, 200})
	if m.why != "" || m.n != 14400 || m.k != 270+4500 {
		t.Fatalf("straddling window %+v", m)
	}
}

func TestQ01V4TwoSidedAndRecoveryAnchor(t *testing.T) {
	if p := binomialTwoSided(7, 10, 0.5); math.Abs(p-0.34375) > 1e-12 {
		t.Fatalf("two-sided p(7 | 10, 0.5) = %v", p)
	}
	tol := v4Tolerances()
	fam := tol.Families[fxActuator]
	c := Criterion{Metric: MetricTargetNon2xxExactBinomial, Op: OpAtMost, Value: 0,
		Check: spec("cons", TestBinomialTwoSided, "decrease", 0.05, 100, "requests")}
	c.Check.P0 = f64(0.3)
	fam.Effect = append(fam.Effect, c)
	tol.Families[fxActuator] = fam
	v := Evaluate(v4Input(t, tol))
	want(t, v, OutcomePass, "Q01-EFFECT:cons", StatusPass)
	want(t, v, OutcomePass, "Q01-RECOVERY-ANCHOR", StatusPass)
	tol.Families[fxActuator].Effect[len(fam.Effect)-1].Check.P0 = f64(0.4)
	want(t, Evaluate(v4Input(t, tol)), OutcomeReject, "Q01-EFFECT:cons", StatusFail)

	// A frozen AFTER_RESTORE_TAIL anchor the episode did not use is a FAIL.
	tol = v4Tolerances()
	tol.RecoveryAnchor = &RecoveryAnchorV4{Mode: RecoveryAnchorAfterRestoreTail, TailS: 20}
	want(t, Evaluate(v4Input(t, tol)), OutcomeReject, "Q01-RECOVERY-ANCHOR", StatusFail)
	// The fixture's RECOVERY starts 20 s after the removal: with the
	// manifest recording the anchor and its tail, it is exactly the frozen one.
	f := newFixture()
	dir := f.build(t)
	editJSON(t, dir+"/run/dataset/"+fxEpisode+".json", func(m map[string]any) {
		ff := m["phases"].(map[string]any)["faults"].([]any)[0].(map[string]any)
		ff["recovery_anchor"], ff["recovery_tail_ns"] = RecoveryAnchorAfterRestoreTail, 20e9
	})
	in := input(dir)
	in.Tolerances = tol
	// ... but without its recovery_confirmation there is no tail decision:
	// fail-closed (review delta-4 MINOR-2; the confirmed paths are in
	// TestQ01V4TailConfirmationBound).
	if got := check(Evaluate(in), "Q01-RECOVERY-ANCHOR"); got.Status != StatusFail || !strings.Contains(got.Detail, "without its recovery_confirmation") {
		t.Fatalf("AFTER_RESTORE_TAIL without a confirmation: %+v", got)
	}
	tol.RecoveryAnchor.TailS = 30
	in.Tolerances = tol
	want(t, Evaluate(in), OutcomeReject, "Q01-RECOVERY-ANCHOR", StatusFail)
	for _, bad := range []*RecoveryAnchorV4{{Mode: "REMOVED", TailS: 20}, {Mode: RecoveryAnchorAfterRestoreTail, TailS: 0}, {Mode: RecoveryAnchorAfterRestoreTail, TailS: 301}} {
		tol.RecoveryAnchor = bad
		if tol.Validate() == nil {
			t.Errorf("anchor %+v accepted", bad)
		}
	}
	// onset_shift_ns (additive manifest field) is read and ignored.
	editJSON(t, dir+"/run/dataset/"+fxEpisode+".json", func(m map[string]any) { m["onset_shift_ns"] = 1234 })
	in.Tolerances = v4Tolerances()
	want(t, Evaluate(in), OutcomeReject, "Q01-RECOVERY-ANCHOR", StatusFail) // the anchor without a frozen one stays a FAIL
}

func TestQ01V4RankRuleAndNonInferiority(t *testing.T) {
	for name, edit := range map[string]func(*Tolerances){
		"holm on a threshold family": func(t *Tolerances) {
			inFamily(t.Families[fxActuator].Effect[0].Check, "x", 0.05, 2).Alpha.RankRule = RankRuleHolm
			inFamily(t.Families[fxActuator].Recovery[0].Check, "x", 0.05, 2).Alpha.RankRule = RankRuleHolm
		},
		"unknown rank rule": func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.Alpha.RankRule = "hochberg" },
		"mixed rank rules": func(t *Tolerances) {
			inFamily(t.Families[fxActuator].Effect[0].Check, "x", 0.05, 2).Alpha.RankRule = RankRuleBonferroni
			inFamily(t.Families[fxActuator].Recovery[0].Check, "x", 0.05, 2).Alpha.RankRule = RankRuleHolm
		},
		"free-text rank rule": func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.Alpha.RankRule = "Holm step-down: ..." },
		"empty rank rule":     func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.Alpha.RankRule = "" },
		"bar is not the criterion": func(t *Tolerances) {
			t.Families[fxActuator].Effect[0].Check.NonInferiority = &NonInferiority{Rho: 0.5, Nominal: 0.6, Bar: 0.3}
		},
		"rho": func(t *Tolerances) {
			t.Families[fxActuator].Effect[0].Check.NonInferiority = &NonInferiority{Rho: 1.5, Nominal: 0.6, Bar: 0.25}
		},
	} {
		tol := v4Tolerances()
		edit(&tol)
		if tol.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	tol := v4Tolerances()
	tol.Families[fxActuator].Effect[0].Check.NonInferiority = &NonInferiority{Rho: 0.5, Nominal: 0.5, Bar: 0.25}
	tol.Families[fxActuator].Effect[0].Check.Alpha.RankRule = RankRuleBonferroni
	v := Evaluate(v4Input(t, tol))
	c := check(v, "Q01-EFFECT:eff-delta")
	if c.Status != StatusPass || c.Values["rho"] != 0.5 || c.Values["nominal"] != 0.5 {
		t.Fatalf("%+v", c)
	}
}

// I10 1.4: kafka_offset_lag_growth is log_end - position (not committed).
func TestQ01V4KafkaLagIsLogEndMinusPosition(t *testing.T) {
	mk := func(off string, f func(x float64) float64) series {
		s := series{labels: map[string]string{"service": "svc-008", "queue_slot": "q0", "partition": "0", "offset": off}}
		for x := 0.0; x <= 200; x += 10 {
			s.t, s.v = append(s.t, x), append(s.v, f(x))
		}

		return s
	}
	x := &export{start: 0, end: 200, step: 10, metrics: map[string][]series{"queue_kafka_partition_offset": {
		mk("log_end", func(x float64) float64 { return 10 * x }),
		// position lags log_end by 5 in the baseline and by 50 in the window
		mk("position", func(x float64) float64 {
			if x > 100 {
				return 10*x - 50
			}

			return 10*x - 5
		}),
		// committed lags far more (so log_end - committed would differ)
		mk("committed", func(x float64) float64 { return 10*x - 500 }),
	}}}
	e := &evaluation{in: Input{TargetService: "svc-008", TargetSlot: "q0"}, tol: v4Tolerances()}
	m := e.metricV4(x, Criterion{Metric: MetricKafkaOffsetLagGrowth}, window{0, 100}, window{100, 200}, window{100, 200}, window{100, 200})
	if m.why != "" || m.v != 45 {
		t.Fatalf("lag growth %+v, want 50 - 5 = 45", m)
	}
}

// Review REVIEW-GEN-F-DELTA-7ab50ff N-1 (probe d1_record_guard): a guard
// flag in the record alone must not weaken the contract. The record is
// refused (until I4 defines guard checks), so quiescence-eval -contract exits 2 and the
// independent evaluator is INVALID; without the flag the same episode REJECTs.
func TestQ01V4RecordGuardRefused(t *testing.T) {
	tol := v4Tolerances()
	tol.Families[fxActuator].Effect[0].Value = 1.0 // measured 0.3: a real FAIL
	want(t, Evaluate(v4Input(t, tol)), OutcomeReject, "Q01-EFFECT:eff-delta", StatusFail)
	tol.Families[fxActuator].Effect[0].Check.Guard = true
	tol.Families[fxActuator].Effect[0].Check.OnFail = OnFailInconclusive
	if err := tol.Validate(); err == nil || !strings.Contains(err.Error(), "may not be a guard") {
		t.Fatalf("a guard on an effect criterion was accepted: %v", err)
	}
	if v := Evaluate(v4Input(t, tol)); v.Outcome == OutcomeInconclusive && check(v, "Q01-EFFECT:eff-delta").Status == StatusMissing {
		t.Fatal("the guard downgraded the REJECT to INCONCLUSIVE")
	}
}

// I10 1.5: binomial_fraction_consistency's expected fraction is
// p + (1 - p) x baseline; slot_lock_wait_fraction uses the first bound >= 0.25 s.
func TestQ01V4Interface15(t *testing.T) {
	tol := v4Tolerances()
	fam := tol.Families[fxActuator]
	ppm := 300000.0 // p = 0.3; the fixture's baseline non-2xx is 0: expected 0.3
	c := Criterion{Metric: MetricBinomialFractionConsistent, Op: OpAtMost, Value: 0,
		Check: spec("cons15", TestBinomialTwoSided, "decrease", 0.05, 100, "requests")}
	c.Check.ErrorPPM = &ppm
	fam.Effect = append(fam.Effect, c)
	tol.Families[fxActuator] = fam
	v := Evaluate(v4Input(t, tol))
	if k := check(v, "Q01-EFFECT:cons15"); k.Status != StatusPass || k.Values["p0"] != 0.3 || k.Values["p_injected"] != 0.3 {
		t.Fatalf("%+v", k)
	}
	ppm = 400000
	if k := check(Evaluate(v4Input(t, tol)), "Q01-EFFECT:cons15"); k.Status != StatusFail {
		t.Fatalf("p = 0.4: %+v", k)
	}
	tol.Families[fxActuator].Effect[len(fam.Effect)-1].Check.P0 = f64(0.3)
	if tol.Validate() == nil {
		t.Fatal("binomial_fraction_consistency with p0 accepted")
	}

	mk := func(le string) series {
		s := series{labels: map[string]string{"le": le}}
		return s
	}
	for _, c := range []struct {
		les  []string
		want float64
		ok   bool
	}{
		{[]string{"0.1", "0.25", "0.5", "+Inf"}, 0.25, true},
		{[]string{"0.1", "0.25033", "0.5", "+Inf"}, 0.25033, true},
		{[]string{"0.1", "0.2", "1", "+Inf"}, 0, false},
		{[]string{"0.1", "+Inf"}, 0, false},
	} {
		var hs []series
		for _, le := range c.les {
			hs = append(hs, mk(le))
		}
		if b, ok := lockWaitBound(hs); ok != c.ok || (ok && b != c.want) {
			t.Errorf("bounds %v: %v %v, want %v %v", c.les, b, ok, c.want, c.ok)
		}
	}
}

// Review M-4: the V1 production entry point refuses a v4 record; only the
// Factory V2 entry point accepts it.
func TestQ01V4RefusedByTheProductionParser(t *testing.T) {
	tol := v4Tolerances()
	tol.ContentSHA256 = ""
	raw, _ := json.Marshal(tol)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	delete(m, "content_sha256")
	b, _ := json.Marshal(m)
	sum, err := CanonicalSHA256(b)
	if err != nil {
		t.Fatal(err)
	}
	m["content_sha256"] = sum
	stamped, _ := json.Marshal(m)
	if _, err := ParseTolerancesV4(stamped); err != nil {
		t.Fatalf("the V2 entry point refused a valid v4 record: %v", err)
	}
	if _, err := ParseTolerances(stamped); err == nil || !strings.Contains(err.Error(), "not a production Q01 contract") {
		t.Fatalf("the production entry point accepted v4: %v", err)
	}
	p := t.TempDir() + "/v4.json"
	if err := os.WriteFile(p, stamped, 0o600); err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(stamped)
	if _, err := LoadTolerances(p, hex.EncodeToString(s[:])); err == nil {
		t.Fatal("LoadTolerances (production) accepted v4")
	}
	if _, err := LoadTolerancesV4(p, hex.EncodeToString(s[:])); err != nil {
		t.Fatal(err)
	}
}

// Review M-2 (lead ruling): binomial_upper bounds the baseline by its
// Clopper-Pearson upper bound at a/2 and tests the window at a/2. Its exact
// size at the H0 boundary p_w = p_B + d is <= design alpha in every row of
// the reviewer's p4_plugin table (where the plug-in rule reached 1.05x-2.92x).
func TestQ01V4BinomialUpperSizeAtMostAlpha(t *testing.T) {
	size := func(nB, nw int64, pB, d, a float64) float64 {
		pw := pB + d
		tot := 0.0
		for kB := int64(0); kB <= nB; kB++ {
			wB := binomPMF(kB, nB, pB)
			if wB < 1e-15 {
				continue
			}
			// the smallest kw that rejects (rejection is monotone in kw)
			lo, hi := int64(0), nw+1
			for lo < hi {
				mid := (lo + hi) / 2
				if upperRejects(kB, nB, mid, nw, d, a) {
					hi = mid
				} else {
					lo = mid + 1
				}
			}
			tot += wB * binomialUpperTail(lo, nw, pw)
		}

		return tot
	}
	for _, r := range []struct {
		nB, nw   int64
		pB, d, a float64
	}{{720, 420, 0.02, 0.10, 0.05}, {720, 420, 0.02, 0.01, 0.05}, {720, 420, 0.05, 0.02, 0.025}, {360, 420, 0.05, 0.02, 0.025}, {2000, 400, 0.02, 0.01, 0.05}} {
		sz := size(r.nB, r.nw, r.pB, r.d, r.a)
		t.Logf("nB=%d nw=%d pB=%.3f d=%.3f design_alpha=%.3f -> exact size %.4f (%.2fx)", r.nB, r.nw, r.pB, r.d, r.a, sz, sz/r.a)
		if sz > r.a {
			t.Errorf("size %.5f > design alpha %g", sz, r.a)
		}
	}
	// The p-value is the least rejecting level.
	p := upperPValue(5, 720, 60, 420, 0.05)
	if !upperRejects(5, 720, 60, 420, 0.05, p*1.0001) || upperRejects(5, 720, 60, 420, 0.05, p*0.999) {
		t.Fatalf("p* = %v is not the least rejecting level", p)
	}
	if u := cpUpper(0, 1000, 0.025); math.Abs(u-(1-math.Pow(0.025, 1.0/1000))) > 1e-9 {
		t.Fatalf("CP upper bound for k = 0: %v", u)
	}
}

// Review M-1: with histogram_resolution applying, a judged histogram whose
// bounds are not bounds_s is MISSING, and a p95 criterion within the full
// bucket widths of the estimates is MISSING, never PASS.
func TestQ01V4HistogramResolution(t *testing.T) {
	mk := func(le string, rate func(x float64) float64) series {
		s := series{labels: map[string]string{"service": "svc-008", "le": le}}
		acc := 0.0
		for x := 0.0; x <= 200; x += 10 {
			if x > 0 {
				acc += rate(x) * 10
			}
			s.t, s.v = append(s.t, x), append(s.v, acc)
		}

		return s
	}
	step := func(b, w float64) func(float64) float64 {
		return func(x float64) float64 {
			if x > 100 {
				return w
			}

			return b
		}
	}
	// coarse buckets 0.25 / 0.5 / 1: baseline all in (0, 0.25], window all in (0.25, 0.5]
	x := &export{start: 0, end: 200, step: 10, metrics: map[string][]series{"http_request_duration_seconds_bucket": {
		mk("0.25", step(10, 0)), mk("0.5", step(10, 10)), mk("1", step(10, 10)), mk("+Inf", step(10, 10)),
	}}}
	tol := v4Tolerances()
	e := &evaluation{in: Input{TargetService: "svc-008"}, tol: tol}
	B, W := window{0, 100}, window{100, 200}
	m := e.metricV4(x, Criterion{Metric: MetricTargetP95DeltaS}, B, W, W, W)
	if m.why != "" || !m.quantile || m.wb != 0.25 || m.ws != 0.25 {
		t.Fatalf("%+v", m)
	}
	vals := map[string]float64{}
	hr := &HistogramResolution{Applies: true, BoundsS: []float64{0.25, 0.5, 1}}
	// delta = 0.4875 - 0.2375 = 0.25; a 0.1 criterion is within w_b + w_s = 0.5
	if why := resolutionMiss(Criterion{Metric: MetricTargetP95DeltaS, Value: 0.1}, m, hr, vals); !strings.HasPrefix(why, "HISTOGRAM_RESOLUTION") {
		t.Fatalf("criterion inside the bucket widths was judged: %q", why)
	}
	if why := resolutionMiss(Criterion{Metric: MetricTargetP95DeltaS, Value: 0.1}, m, &HistogramResolution{Applies: true, BoundsS: []float64{0.005, 0.01, 0.25}}, vals); !strings.Contains(why, "bounds_s") {
		t.Fatalf("other bounds were accepted: %q", why)
	}
	if why := resolutionMiss(Criterion{Metric: MetricTargetP95DeltaS, Value: -0.3}, m, hr, vals); why != "" {
		t.Fatalf("a criterion outside the widths was not judged: %q", why)
	}
	// Validation: bounds must be increasing; only histogram metrics.
	bad := v4Tolerances()
	bad.Families[fxActuator].Effect[0].Check.HistogramResolution = &HistogramResolution{Applies: true, BoundsS: []float64{0.5, 0.25}}
	if bad.Validate() == nil {
		t.Fatal("decreasing bounds accepted / a non-histogram metric accepted")
	}
}

// Review NIT: a lone surrogate cannot be hashed identically to Python.
func TestCanonicalRefusesLoneSurrogates(t *testing.T) {
	for _, in := range []string{`{"a":"\ud800"}`, `{"a":"\udc00x"}`, `{"a":"\ud800A"}`} {
		if _, err := CanonicalJSON([]byte(in)); err == nil {
			t.Errorf("%s hashed", in)
		}
	}
	for _, in := range []string{`{"a":"😀"}`, `{"a":"\\ud800"}`, `{"a":"é"}`} {
		if _, err := CanonicalJSON([]byte(in)); err != nil {
			t.Errorf("%s refused: %v", in, err)
		}
	}
}

// gen-b delta-3 N-5 / review delta-2 D-3: an AFTER_RESTORE_TAIL confirmation
// carries tail_affected, inflight_bound, pre_removal ([applied, clearance))
// and tail_decision; the bound and the verdict are recomputed from
// pre_removal and the frozen max_inflight_s, and only IN_FLIGHT_ONLY lets a
// confirmed recovery exclude the tail.
func TestQ01V4TailConfirmationBound(t *testing.T) {
	mi := 20.0
	tol := v4Tolerances()
	tol.RecoveryAnchor = &RecoveryAnchorV4{Mode: RecoveryAnchorAfterRestoreTail, TailS: 20, MaxInflightS: &mi, MaxInflightProvenance: "MEASURED"}
	f := newFixture() // applied t0+500, cleared t0+620 (pre window 120 s), recovery t0+640 (tail 20 s)
	dir := f.build(t)
	// conf is the recorder's AFTER_RESTORE_TAIL confirmation: the two raw
	// reads, and the tail decision the recorder derived from them (mut then
	// corrupts it).
	conf := func(confirmed bool, nPre, fPre, nTail, k int64, mut func(c, td map[string]any)) map[string]any {
		d := tailVerdict(nPre, fPre, 120*time.Second, 20*time.Second, 20*time.Second, nTail, k)
		raw, _ := json.Marshal(d)
		td := map[string]any{}
		_ = json.Unmarshal(raw, &td)
		c := map[string]any{"confirmed": confirmed, "tail_affected": k, "inflight_bound": d.InflightBound, "tail_decision": td,
			"pre_removal": map[string]any{"window_start": iso(f.applied), "window_end": iso(f.cleared), "observations": map[string]any{"exercised_ops": nPre, "errors_5xx": fPre}},
			"attribution": map[string]any{"window_start": iso(f.cleared), "window_end": iso(f.recStart), "observations": map[string]any{"exercised_ops": nTail, "errors_5xx": k, "target_reachable": 1}}}
		if mut != nil {
			mut(c, td)
		}
		return c
	}
	in := input(dir)
	in.Tolerances = tol
	for name, c := range map[string]struct {
		conf   map[string]any
		status string
		detail string
	}{
		"no confirmation (fail-closed)":          {nil, StatusFail, "without its recovery_confirmation"},
		"in flight only (2400/2400, tail 3/400)": {conf(true, 2400, 2400, 400, 3, nil), StatusPass, ""},
		"in flight only (240/2400, tail 1/60)":   {conf(true, 2400, 240, 60, 1, nil), StatusPass, ""},
		"above the bound, confirmed":             {conf(true, 2400, 2400, 2000, 390, nil), StatusFail, "IN_FLIGHT_ONLY"},
		"above the bound, unconfirmed":           {conf(false, 2400, 2400, 2000, 390, nil), StatusPass, ""},
		"not separable (cdf), confirmed":         {conf(true, 2400, 240, 10, 1, nil), StatusFail, "IN_FLIGHT_ONLY"},
		"not separable (no pre failures)":        {conf(true, 2400, 0, 400, 0, nil), StatusFail, "IN_FLIGHT_ONLY"},
		"not separable (no tail calls)":          {conf(true, 2400, 2400, 0, 0, nil), StatusFail, "IN_FLIGHT_ONLY"},
		"pre count low, confirmed":               {conf(true, 10, 10, 400, 0, nil), StatusFail, "IN_FLIGHT_ONLY"},
		"read failed (pre reason)": {conf(false, 2400, 2400, 400, 3, func(c, td map[string]any) {
			c["pre_removal"].(map[string]any)["reason"] = "scrape failed"
		}), StatusFail, "does not match"},
		"read failed recorded (pre reason)": {conf(false, 2400, 2400, 400, 3, func(c, td map[string]any) {
			c["pre_removal"].(map[string]any)["reason"] = "scrape failed"
			td["verdict"] = TailReadFailed
		}), StatusPass, ""},
		"recorded verdict wrong": {conf(false, 2400, 2400, 400, 3, func(c, td map[string]any) { td["verdict"] = TailAboveBound }), StatusFail, "does not match"},
		"recorded bound wrong": {conf(true, 2400, 2400, 400, 3, func(c, td map[string]any) {
			td["inflight_bound"], c["inflight_bound"] = 386, 386
		}), StatusFail, "does not match"},
		"recorded broken_cdf wrong":           {conf(true, 2400, 240, 60, 1, func(c, td map[string]any) { td["broken_cdf"] = 0.0236 }), StatusFail, "does not match"},
		"recorded failure_lower_p wrong":      {conf(true, 2400, 240, 60, 1, func(c, td map[string]any) { td["failure_lower_p"] = 0.1 }), StatusFail, "does not match"},
		"recorded pre_failures wrong":         {conf(true, 2400, 240, 60, 1, func(c, td map[string]any) { td["pre_failures"] = 241 }), StatusFail, "inputs"},
		"recorded tail_exercised wrong":       {conf(true, 2400, 240, 60, 1, func(c, td map[string]any) { td["tail_exercised"] = 61 }), StatusFail, "inputs"},
		"recorded pre_window_ns wrong":        {conf(true, 2400, 240, 60, 1, func(c, td map[string]any) { td["pre_window_ns"] = 119e9 }), StatusFail, "inputs"},
		"tail_affected not the attribution's": {conf(true, 2400, 2400, 400, 3, func(c, td map[string]any) { c["tail_affected"] = 2 }), StatusFail, "attribution read's"},
		"pre_removal missing":                 {conf(true, 2400, 2400, 400, 3, func(c, td map[string]any) { delete(c, "pre_removal") }), StatusFail, "without"},
		"attribution missing":                 {conf(true, 2400, 2400, 400, 3, func(c, td map[string]any) { delete(c, "attribution") }), StatusFail, "without"},
		"attribution over another window": {conf(true, 2400, 2400, 400, 3, func(c, td map[string]any) {
			c["attribution"].(map[string]any)["window_end"] = iso(f.recStart + 1)
		}), StatusFail, "attribution read is not the tail"},
		"pre_removal over another window": {conf(true, 2400, 2400, 400, 3, func(c, td map[string]any) {
			c["pre_removal"].(map[string]any)["window_start"] = iso(f.applied + 1)
		}), StatusFail, "fault-active period"},
		"alpha not the rule's": {conf(true, 2400, 2400, 400, 3, func(c, td map[string]any) { td["alpha"] = 0.1 }), StatusFail, "alpha"},
	} {
		editJSON(t, dir+"/run/dataset/"+fxEpisode+".json", func(m map[string]any) {
			ff := m["phases"].(map[string]any)["faults"].([]any)[0].(map[string]any)
			ff["recovery_anchor"], ff["recovery_tail_ns"] = RecoveryAnchorAfterRestoreTail, 20e9
			if c.conf == nil {
				delete(ff, "recovery_confirmation")
			} else {
				ff["recovery_confirmation"] = c.conf
			}
		})
		got := check(Evaluate(in), "Q01-RECOVERY-ANCHOR")
		if got.Status != c.status || !strings.Contains(got.Detail, c.detail) {
			t.Errorf("%s: %+v, want %s (%q)", name, got, c.status, c.detail)
		}
	}
	editJSON(t, dir+"/run/dataset/"+fxEpisode+".json", func(m map[string]any) {
		m["phases"].(map[string]any)["faults"].([]any)[0].(map[string]any)["recovery_confirmation"] = conf(true, 2400, 2400, 400, 3, nil)
	})
	tol.RecoveryAnchor.MaxInflightS, tol.RecoveryAnchor.MaxInflightProvenance = nil, ""
	in.Tolerances = tol
	if got := check(Evaluate(in), "Q01-RECOVERY-ANCHOR"); got.Status != StatusFail || !strings.Contains(got.Detail, "max_inflight_s is not frozen") {
		t.Fatalf("unfrozen max_inflight_s: %+v", got)
	}
	tol.RecoveryAnchor.MaxInflightS, tol.RecoveryAnchor.MaxInflightProvenance = &mi, "MEASURED"

	// The rule itself (gen-b delta-4 N5-a), pinned against values computed
	// independently (Python, exact rational binomial sums).
	s := time.Second
	for _, c := range []struct {
		nPre, fPre, nTail, k int64
		verdict              string
		bound                int64
		rateLo, pLo, cdf     float64
	}{
		{2400, 2400, 400, 3, TailInFlightOnly, 387, 19.333262858419765, 0.9988739596237807, 0},
		{2400, 2400, 2000, 390, TailAboveBound, 387, 19.333262858419765, 0.9988739596237807, 0},
		{2400, 240, 10, 1, TailNotSeparable, 387, 19.333262858419765, 0.09037338739353944, 0.7731300768973122},
		{2400, 240, 400, 3, TailInFlightOnly, 387, 19.333262858419765, 0.09037338739353944, 3.934597692282952e-13},
		{2400, 240, 60, 1, TailInFlightOnly, 387, 19.333262858419765, 0.09037338739353944, 0.023684775225306515},
		{2400, 0, 400, 0, TailNotSeparable, 387, 19.333262858419765, 0, 1},
		{2400, 2400, 0, 0, TailNotSeparable, 387, 19.333262858419765, 0.9988739596237807, 1},
		{10, 10, 400, 0, TailPreCountLow, 1, 0.04519604000813606, 0, 1},
		{25, 25, 30, 0, TailInFlightOnly, 3, 0.14484745800442017, 0.9023464939939491, 4.9049570062593975e-31},
	} {
		d := tailVerdict(c.nPre, c.fPre, 120*s, 20*s, 20*s, c.nTail, c.k)
		cdfOK := math.Abs(d.BrokenCDF-c.cdf) <= 1e-9*c.cdf || (c.cdf == 0 && d.BrokenCDF < 1e-300)
		if d.Verdict != c.verdict || d.InflightBound != c.bound || !tailFloatEq(d.RateLowerPerS, c.rateLo) || !tailFloatEq(d.FailureLowerP, c.pLo) || !cdfOK {
			t.Errorf("tailVerdict(%d, %d, 120 s, 20 s, 20 s, %d, %d) = %+v, want %s bound %d rate_lo %v p_lo %v cdf %v", c.nPre, c.fPre, c.nTail, c.k, d, c.verdict, c.bound, c.rateLo, c.pLo, c.cdf)
		}
	}
	for name, d := range map[string]tailDecision{
		"fPre > nPre":     tailVerdict(10, 11, 120*s, 20*s, 20*s, 5, 0),
		"k > nTail":       tailVerdict(2400, 2400, 120*s, 20*s, 20*s, 5, 6),
		"no pre window":   tailVerdict(2400, 2400, 0, 20*s, 20*s, 5, 0),
		"no tail":         tailVerdict(2400, 2400, 120*s, 0, 20*s, 5, 0),
		"no max_inflight": tailVerdict(2400, 2400, 120*s, 20*s, 0, 5, 0),
		"negative k":      tailVerdict(2400, 2400, 120*s, 20*s, 20*s, 5, -1),
	} {
		if d.Verdict != TailReadFailed || d.BrokenCDF != 1 {
			t.Errorf("%s: %+v, want READ_FAILED", name, d)
		}
	}
	mi = 10.0 // tail 20 > 10
	if tol.Validate() == nil {
		t.Fatal("tail_s above max_inflight_s accepted")
	}
	mi = 30
	tol.RecoveryAnchor.MaxInflightProvenance = ""
	if tol.Validate() == nil {
		t.Fatal("max_inflight_s without its provenance accepted")
	}
	tol.RecoveryAnchor.MaxInflightProvenance = "GUESSED"
	if tol.Validate() == nil {
		t.Fatal("an unknown provenance accepted")
	}
}

// I4 1.7: guard checks and on_fail. A guard_checks entry (gate_a_departure,
// guard, on_fail INCONCLUSIVE) is judged after the family criteria and is
// MISSING until A specifies two_sample_departure; family criteria cannot be
// guards; a non-guard check with on_fail INCONCLUSIVE that does not hold is
// MISSING (INCONCLUSIVE), never FAIL.
func TestQ01V4GuardChecksAndOnFail(t *testing.T) {
	tol := v4Tolerances()
	g := Criterion{Metric: MetricGateADeparture, Op: OpAtMost, Value: 2,
		Check: spec("gate-a-guard", TestThreshold, "decrease", 0.05, 12, "windows")}
	g.Check.Guard, g.Check.OnFail = true, OnFailInconclusive
	g.Check.ToleranceRef = gateRef("lograte", "baseline", 120, 5, 0, 1, 2)
	tol.GuardChecks = []Criterion{g}
	if err := tol.Validate(); err != nil {
		t.Fatal(err)
	}
	v := Evaluate(v4Input(t, tol))
	want(t, v, OutcomeInconclusive, "Q01-GUARD:gate-a-guard", StatusMissing)
	if last := v.Checks[len(v.Checks)-1]; last.ID != "Q01-GUARD:gate-a-guard" || !strings.Contains(last.Detail, "not specified yet") {
		t.Fatalf("%+v", last)
	}
	for name, edit := range map[string]func(*Tolerances){
		"guard on a family criterion":  func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.Guard = true },
		"guard with on_fail REJECT":    func(t *Tolerances) { t.GuardChecks[0].Check.OnFail = OnFailReject },
		"guard_checks entry not guard": func(t *Tolerances) { t.GuardChecks[0].Check.Guard = false },
		"guard on another metric":      func(t *Tolerances) { t.GuardChecks[0].Metric = MetricTargetNon2xxDelta },
		"gate_a_departure as a family criterion": func(t *Tolerances) {
			t.Families[fxActuator].Effect[0].Metric = MetricGateADeparture
		},
		"bad on_fail": func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.OnFail = "WARN" },
	} {
		bad := v4Tolerances()
		gg := g
		cs := *g.Check
		gg.Check = &cs
		bad.GuardChecks = []Criterion{gg}
		edit(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// I4 1.8: on_fail INCONCLUSIVE only on guards.
	tol = v4Tolerances()
	tol.Families[fxActuator].Effect[0].Check.OnFail = OnFailInconclusive
	if err := tol.Validate(); err == nil || !strings.Contains(err.Error(), "allowed only on a guard check") {
		t.Fatalf("on_fail INCONCLUSIVE on an effect check accepted: %v", err)
	}
}

// D-STAT-5 (replaces L-1): a measured guard departure turns EVERY FAIL into
// MISSING (GUARD_DEPARTURE): departure + recovery FAIL is INCONCLUSIVE; an
// unmeasured guard changes nothing.
func TestQ01V4GuardPrecedence(t *testing.T) {
	run := func(checks []Check) (string, []Check) {
		e := &evaluation{tol: v4Tolerances(), checks: checks}
		for _, c := range checks {
			e.fail = e.fail || c.Status == StatusFail
			e.miss = e.miss || c.Status == StatusMissing
		}
		e.guardPrecedenceV4()
		switch {
		case e.fail:
			return OutcomeReject, e.checks
		case e.miss:
			return OutcomeInconclusive, e.checks
		}

		return OutcomePass, e.checks
	}
	dep := func() Check {
		return Check{ID: "Q01-GUARD:g", Status: StatusMissing, Detail: "GUARD_DEPARTURE: departs"}
	}
	unmeasured := Check{ID: "Q01-GUARD:g", Status: StatusMissing, Detail: "gate_a_departure: two_sample_departure is not specified yet (fail-closed)"}
	eff := func() Check { return Check{ID: "Q01-EFFECT:e", Status: StatusFail, Detail: "below"} }
	rec := func() Check { return Check{ID: "Q01-FAMILY-RECOVERY:r", Status: StatusFail, Detail: "not recovered"} }
	if o, cs := run([]Check{eff(), dep()}); o != OutcomeInconclusive || !strings.HasPrefix(cs[0].Detail, "GUARD_DEPARTURE") {
		t.Fatalf("departure + effect FAIL: %s %+v", o, cs)
	}
	if o, cs := run([]Check{eff(), rec(), dep()}); o != OutcomeInconclusive || cs[1].Status != StatusMissing || !strings.HasPrefix(cs[1].Detail, "GUARD_DEPARTURE") {
		t.Fatalf("departure + recovery FAIL: %s %+v", o, cs)
	}
	if o, _ := run([]Check{eff(), rec(), unmeasured}); o != OutcomeReject {
		t.Fatalf("unmeasured guard + FAILs: %s", o)
	}
	// D-STAT-5a: integrity checks are never downgraded -- a departure plus a
	// Q01-FREEZE FAIL stays a FAIL (REJECT here; INVALID in the independent
	// evaluator, whose lifecycle precondition fails), while the effect FAIL
	// beside it is downgraded.
	frz := Check{ID: "Q01-FREEZE", Status: StatusFail, Detail: "frozen after the application"}
	o, cs := run([]Check{frz, eff(), dep()})
	if o != OutcomeReject || cs[0].Status != StatusFail || cs[1].Status != StatusMissing {
		t.Fatalf("departure + Q01-FREEZE FAIL: %s %+v", o, cs)
	}
	for id, sci := range map[string]bool{"Q01-EFFECT:x": true, "Q01-FAMILY-RECOVERY:x": true, "Q01-STATIONARITY:x": true, "Q01-RECOVERY": true,
		"Q01-POST-RECOVERY": true, "Q01-BASELINE": true, "Q01-PRE-INJECTION": true, "Q01-FREEZE": false, "Q01-ID": false, "Q01-TOL": false,
		"Q01-TELEMETRY": false, "Q01-WINDOWS": false, "Q01-RECOVERY-ANCHOR": false, "Q01-RECOVERY-WINDOW": false, "Q01-GUARD:g": false} {
		if scientificCheck(id) != sci {
			t.Errorf("scientificCheck(%s) = %v", id, !sci)
		}
	}
}

// D-STAT-1: binomial_upper on dispersion-deflated counts keeps its size at
// or below alpha under beta-binomial over-dispersion phi when infl = phi
// (the reviewer's od.py rows); without deflation it exceeds alpha at phi = 3.
func TestQ01V4DeflationUnderOverdispersion(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: simulates the overdispersed qualification corpus")
	}
	bb := func(n int64, p, phi float64) map[int64]float64 {
		out := map[int64]float64{}
		if phi <= 1+1e-12 {
			for k := int64(0); k <= n; k++ {
				if v := binomPMF(k, n, p); v > 1e-30 {
					out[k] = v
				}
			}

			return out
		}
		rho := (phi - 1) / float64(n-1)
		s := 1/rho - 1
		a, b := p*s, (1-p)*s
		lg := func(x float64) float64 { r, _ := math.Lgamma(x); return r }
		m, sd := float64(n)*p, math.Sqrt(float64(n)*p*(1-p)*phi)+1
		lo, hi := int64(math.Max(0, m-25*sd)), int64(math.Min(float64(n), m+25*sd+1))
		lb := lg(a+b) - lg(a) - lg(b)
		for k := lo; k <= hi; k++ {
			lp := lg(float64(n)+1) - lg(float64(k)+1) - lg(float64(n-k)+1) + lg(float64(k)+a) + lg(float64(n-k)+b) - lg(float64(n)+a+b) + lb
			if lp > -70 {
				out[k] = math.Exp(lp)
			}
		}

		return out
	}
	size := func(nb, nw int64, pb, d, a, phi, infl float64) float64 {
		W, B := bb(nw, math.Min(1, pb+d), phi), bb(nb, pb, phi)
		// tail[k] = P(Kw >= k) under W
		tail := make([]float64, nw+2)
		for k := nw; k >= 0; k-- {
			tail[k] = tail[k+1] + W[k]
		}
		tot := 0.0
		for kb, pr := range B {
			// rejection is monotone in kw: the smallest rejecting kw
			lo, hi := int64(0), nw+1
			for lo < hi {
				mid := (lo + hi) / 2
				kBe, nBe, kwe, nwe := upperEff(float64(kb), float64(nb), float64(mid), float64(nw), infl)
				if upperRejects(kBe, nBe, kwe, nwe, d, a) {
					hi = mid
				} else {
					lo = mid + 1
				}
			}
			tot += pr * tail[lo]
		}

		return tot
	}
	over := false
	for _, r := range []struct {
		nb, nw   int64
		pb, d, a float64
	}{{720, 420, 0.01, 0.05, 0.05}, {720, 420, 0.05, 0.02, 0.025}, {12000, 3000, 0.004, 0.006, 0.025}} {
		for _, phi := range []float64{1, 1.5, 2, 3} {
			sd := size(r.nb, r.nw, r.pb, r.d, r.a, phi, phi)
			t.Logf("nB=%d nW=%d pB=%.3f d=%.3f a=%.3f phi=%.1f: deflated size %.3fa", r.nb, r.nw, r.pb, r.d, r.a, phi, sd/r.a)
			if sd > r.a {
				t.Errorf("deflated size %.4f > alpha %g at phi %g", sd, r.a, phi)
			}
			if phi == 3 {
				su := size(r.nb, r.nw, r.pb, r.d, r.a, phi, 1)
				t.Logf("  undeflated at phi=3: %.3fa", su/r.a)
				over = over || su > r.a
			}
		}
	}
	if !over {
		t.Error("the undeflated test never exceeded alpha at phi = 3 (the reviewer's NEW-2 finding is not reproduced)")
	}
}

// Review delta-2 D-1 / D-2 (probe d5_rounding): directional rounding of the
// effective counts, and exact multiples are exact.
func TestQ01V4DirectionalRounding(t *testing.T) {
	if effFloor(33, 1.1) != 30 || effCeil(33, 1.1) != 30 {
		t.Fatalf("33 / 1.1: floor %d ceil %d, want 30 / 30", effFloor(33, 1.1), effCeil(33, 1.1))
	}
	exact := 0
	for k := 0; k <= 2000; k++ {
		for _, infl := range []float64{1.1, 1.2, 1.4, 1.5, 2, 3} {
			if f, c := effFloor(float64(k), infl), effCeil(float64(k), infl); f > c || c-f > 1 {
				t.Fatalf("k %d infl %g: floor %d ceil %d", k, infl, f, c)
			} else if f == c {
				exact++
			}
		}
	}
	if exact == 0 {
		t.Fatal("no exact multiple found")
	}
	// binomial_upper: k_w down, n_w up, k_B up, n_B down -- at least as hard
	// to reject as flooring everything (the probe's rows).
	for _, r := range []struct{ kw, nw, kB, nB, d, infl float64 }{
		{84, 212, 36, 362, 0.10, 3.0}, {60, 214, 20, 361, 0.10, 3.0}, {84, 210, 36, 360, 0.20, 1.4}, {47, 143, 13, 251, 0.10, 2.0},
	} {
		kBe, nBe, kwe, nwe := upperEff(r.kB, r.nB, r.kw, r.nw, r.infl)
		if kwe != effFloor(r.kw, r.infl) || nwe != effCeil(r.nw, r.infl) || kBe != effCeil(r.kB, r.infl) || nBe != effFloor(r.nB, r.infl) {
			t.Fatalf("%+v: eff %d %d %d %d", r, kBe, nBe, kwe, nwe)
		}
		pCons := upperPValue(kBe, nBe, kwe, nwe, r.d)
		pFloor := upperPValue(effFloor(r.kB, r.infl), effFloor(r.nB, r.infl), effFloor(r.kw, r.infl), effFloor(r.nw, r.infl), r.d)
		t.Logf("%+v: p* floor-all %.4g, directional %.4g", r, pFloor, pCons)
		if pCons < pFloor-1e-15 {
			t.Errorf("%+v: the directional p* %.4g is below floor-all %.4g", r, pCons, pFloor)
		}
	}
}

// Review delta-2 MINOR: non-guard baseline / stationarity checks are record
// stationarity_checks, judged after the family criteria, before the guards.
func TestQ01V4StationarityChecks(t *testing.T) {
	tol := v4Tolerances()
	b := Criterion{Metric: MetricBaselineNon2xxLevel, Op: OpAtMost, Value: 0.01, Check: spec("base-err", TestThreshold, "decrease", 0.05, 100, "requests")}
	b.Check.Role = "baseline"
	st := Criterion{Metric: MetricNSNon2xxDelta, Op: OpAtMost, Value: 0.05, Check: spec("pre-stat", TestThreshold, "decrease", 0.05, 100, "requests")}
	st.Check.Role = "stationarity"
	tol.StationarityChecks = []Criterion{b, st}
	if err := tol.Validate(); err != nil {
		t.Fatal(err)
	}
	v := Evaluate(v4Input(t, tol))
	want(t, v, OutcomePass, "Q01-STATIONARITY:base-err", StatusPass)
	if check(v, "Q01-STATIONARITY:pre-stat").Status != StatusPass {
		t.Fatalf("%+v", check(v, "Q01-STATIONARITY:pre-stat"))
	}
	for name, edit := range map[string]func(*Tolerances){
		"baseline role on a delta metric": func(t *Tolerances) { t.StationarityChecks[0].Metric = MetricNSNon2xxDelta },
		"stationarity on a level metric":  func(t *Tolerances) { t.StationarityChecks[1].Metric = MetricBaselineNon2xxLevel },
		"unknown role":                    func(t *Tolerances) { t.StationarityChecks[1].Check.Role = "effect" },
		"role on a family criterion":      func(t *Tolerances) { t.Families[fxActuator].Effect[0].Check.Role = "baseline" },
		"a guard as a stationarity check": func(t *Tolerances) { t.StationarityChecks[0].Check.Guard = true },
	} {
		bad := v4Tolerances()
		bb, ss := b, st
		bc, sc := *b.Check, *st.Check
		bb.Check, ss.Check = &bc, &sc
		bad.StationarityChecks = []Criterion{bb, ss}
		edit(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func gateRef(stat, win string, length, step, ref, se, z float64) string {
	return fmt.Sprintf("gate_a_departure.v1 statistic=%s series=namespace window=%s length_s=%v step_s=%v base_windows=%d q=0.95 reference=%v se=%v z_crit=%v alpha=0.05 V_window=1.0 V_reference=0.1 V_between=0.0 nu=20.0 blocks=10.0 tau_hi_windows=1.0",
		stat, win, length, step, int(math.Round(length/step)), ref, se, z)
}

// gate_a_departure.v1 section 4 (behind the review gate): S(W), D, the
// departure, a missing base window, a length mismatch, and the gate itself.
func TestQ01V4GateADeparture(t *testing.T) {
	guard := func(ref string) Criterion {
		g := Criterion{Metric: MetricGateADeparture, Op: OpAtMost, Value: 2,
			Check: spec("gate-a-guard", TestThreshold, "decrease", 0.05, 24, "windows")}
		g.Check.Guard, g.Check.OnFail, g.Check.ToleranceRef = true, OnFailInconclusive, ref
		return g
	}
	run := func(ref string, f *fixture) Check {
		tol := v4Tolerances()
		tol.GuardChecks = []Criterion{guard(ref)}
		if err := tol.Validate(); err != nil {
			t.Fatal(err)
		}
		in := input(f.build(t))
		in.Tolerances = tol
		return check(Evaluate(in), "Q01-GUARD:gate-a-guard")
	}
	// The gate is closed by default: fail-closed MISSING.
	if c := run(gateRef("lograte", "baseline", 120, 5, 0, 1, 2), newFixture()); c.Status != StatusMissing || !strings.Contains(c.Detail, "not specified yet") {
		t.Fatalf("closed gate: %+v", c)
	}
	defer SetGateADepartureEnabled(true)()
	// The baseline [t0+100, t0+220] is 120 s = 24 base windows of 5 s.
	c := run(gateRef("lograte", "baseline", 120, 5, 0, 1e6, 2), newFixture())
	if c.Status != StatusPass {
		t.Fatalf("lograte with a wide se: %+v", c)
	}
	S := c.Values["value"]
	if c := run(gateRef("lograte", "baseline", 120, 5, S, 0.1, 2), newFixture()); c.Status != StatusPass || math.Abs(c.Values["d"]) > 1e-12 {
		t.Fatalf("lograte at its reference: %+v", c)
	}
	if c := run(gateRef("lograte", "baseline", 120, 5, S-1, 0.1, 2), newFixture()); c.Status != StatusMissing || !strings.HasPrefix(c.Detail, "GUARD_DEPARTURE") || math.Abs(c.Values["d"]-10) > 1e-9 {
		t.Fatalf("a departure: %+v", c)
	}
	if c := run(gateRef("ratio", "baseline", 120, 5, 0, 0.01, 2), newFixture()); c.Status != StatusPass || c.Values["value"] != 0 {
		t.Fatalf("ratio (no baseline error): %+v", c)
	}
	if c := run(gateRef("p95", "baseline", 120, 5, 0, 10, 2), newFixture()); c.Status != StatusPass || !(c.Values["value"] > 0) {
		t.Fatalf("p95: %+v", c)
	}
	if c := run(gateRef("lograte", "baseline", 100, 5, 0, 1, 2), newFixture()); c.Status != StatusFail || !strings.HasPrefix(c.Detail, "INVALID") {
		t.Fatalf("length mismatch: %+v", c)
	}
	f := newFixture()
	f.gap = [2]float64{t0 + 150, t0 + 160} // a scrape gap inside the baseline
	if c := run(gateRef("lograte", "baseline", 120, 5, 0, 1e6, 2), f); c.Status != StatusMissing || strings.HasPrefix(c.Detail, "GUARD_DEPARTURE") {
		t.Fatalf("missing base window: %+v", c)
	}
	// criterion.value must be z_crit (10 significant digits).
	tol := v4Tolerances()
	tol.GuardChecks = []Criterion{guard(gateRef("lograte", "baseline", 120, 5, 0, 1, 2.5))}
	if tol.Validate() == nil {
		t.Fatal("criterion 2 with z_crit 2.5 accepted")
	}
}

// The q01c exports are the unexported implementations (no behaviour change).
func TestQ01V4ExportsAreThinWrappers(t *testing.T) {
	for _, id := range []string{"Q01-EFFECT:x", "Q01-FAMILY-RECOVERY:y", "Q01-STATIONARITY:z", "Q01-RECOVERY", "Q01-POST-RECOVERY", "Q01-BASELINE",
		"Q01-PRE-INJECTION", "Q01-FREEZE", "Q01-IDENTITY", "Q01-WINDOWS", "Q01-GUARD:g", "Q01-RECOVERY-ANCHOR"} {
		if ScientificCheck(id) != scientificCheck(id) {
			t.Fatalf("ScientificCheck(%s)", id)
		}
	}
	if ScientificCheck("Q01-FREEZE") || !ScientificCheck("Q01-EFFECT:x") {
		t.Fatal("D-STAT-5a classification")
	}
	a, b, c, d := BinomialUpperEffectiveCounts(33, 33, 10, 400, 1.1)
	e, f, g, h := upperEff(33, 33, 10, 400, 1.1)
	if a != e || b != f || c != g || d != h || a > b {
		t.Fatalf("effective counts %d %d %d %d", a, b, c, d)
	}
	if BinomialUpperPValue(2, 400, 30, 400, 0.01) != upperPValue(2, 400, 30, 400, 0.01) ||
		BinomialUpperRejects(2, 400, 30, 400, 0.01, 0.05) != upperRejects(2, 400, 30, 400, 0.01, 0.05) {
		t.Fatal("binomial_upper wrappers")
	}
}
