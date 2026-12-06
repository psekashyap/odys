package quiescence

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// C12: contract v2 (recovery observation rule). The fixture's harness
// recovery starts at the removal, as the real harness's does, and lasts the
// structural minimum of 40 s (first check after 20 s, then three
// consecutive checks 10 s apart). Every exported sample is 1 s old unless
// a test makes the scrapes stale.

// v2Tolerances is tolerances() as a v2 record with offset off.
func v2Tolerances(off float64) Tolerances {
	t := tolerances()
	t.Schema, t.Contract = TolerancesSchemaV2, ContractV2
	t.RecoveryObservation = &RecoveryObservation{StartOffsetSeconds: off}

	return t
}

// The seven-family path's families (approved Q01-TOLERANCES.json values).
var v2Families = map[string]FamilyThresholds{
	"F-SERVICE-LATENCY": {EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 15, To: AnchorCleared},
		Effect:   []Criterion{{Metric: MetricTargetP95DeltaS, Op: OpAtLeast, Value: 0.24}},
		Recovery: []Criterion{{Metric: MetricTargetP95DeltaS, Op: OpAtMost, Value: 0.1}}},
	"F-REDIS-LATENCY": {EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 15, To: AnchorCleared},
		Effect:   []Criterion{{Metric: MetricSlotDatastoreP95S, Op: OpAtLeast, Value: 0.24}},
		Recovery: []Criterion{{Metric: MetricSlotDatastoreP95S, Op: OpAtMost, Value: 0.1}}},
	"F-MINIO-LATENCY": {EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 15, To: AnchorCleared},
		Effect:   []Criterion{{Metric: MetricSlotDatastoreP95S, Op: OpAtLeast, Value: 0.21}},
		Recovery: []Criterion{{Metric: MetricSlotDatastoreP95S, Op: OpAtMost, Value: 0.1}}},
	"F-BAD-DEPLOY": {EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 15, To: AnchorCleared},
		Effect:   []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtLeast, Value: 0.12}},
		Recovery: []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtMost, Value: 0.05}}},
	"F-POD-CRASH": {EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 0, To: AnchorApplied, EndOffsetSeconds: 60},
		Effect: []Criterion{{Metric: MetricTargetPodReplaced, Op: OpAtLeast, Value: 1}}},
	"F-KAFKA-CONSUMER-SLOWDOWN": {EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 15, To: AnchorCleared},
		Effect:   []Criterion{{Metric: MetricSlotQueueDepthGrowth, Op: OpAtLeast, Value: 14}},
		Recovery: []Criterion{{Metric: MetricSlotQueueDepthGrowth, Op: OpAtMost, Value: 2.5}}},
	"F-RABBIT-CONSUMER-SLOWDOWN": {EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 15, To: AnchorCleared},
		Effect:   []Criterion{{Metric: MetricSlotQueueDepthGrowth, Op: OpAtLeast, Value: 29}},
		Recovery: []Criterion{{Metric: MetricSlotQueueDepthGrowth, Op: OpAtMost, Value: 2.5}}},
}

var latencyFamilies = []string{"F-SERVICE-LATENCY", "F-REDIS-LATENCY", "F-MINIO-LATENCY"}

// latencyCase is one latency family's episode: the fault slows the target
// (F02: the target's own requests; F05/F09: the target slot's datastore
// operations, and through them the target's requests) from the application
// to drainTo; requests in flight at the removal complete by drainTo.
func latencyCase(family string, drainTo float64, le, dsLE string) *fixture {
	f := newFixture()
	f.errorRPS = 0
	f.recStart, f.recEnd = f.cleared, f.cleared+40.002
	f.slow = []slowSpan{{svc: fxTarget, from: f.applied, to: drainTo, le: le}}
	if family != "F-SERVICE-LATENCY" {
		f.slow = append(f.slow, slowSpan{svc: "ds", from: f.applied, to: drainTo, le: dsLE})
	}

	return f
}

func familyInput(dir, family string, tol Tolerances) Input {
	in := input(dir)
	in.ActuatorID = family
	tol.Families = map[string]FamilyThresholds{family: v2Families[family]}
	in.Tolerances = tol
	if strings.Contains(family, "CONSUMER") {
		in.TargetSlot = "q0"
	}

	return in
}

// familyBuild writes the case's stage with the manifest and journal naming
// family.
func familyBuild(t *testing.T, f *fixture, family string) string {
	t.Helper()
	dir := f.build(t)
	editJSON(t, dir+"/run/dataset/"+fxEpisode+".json", func(m map[string]any) {
		m["phases"].(map[string]any)["faults"].([]any)[0].(map[string]any)["fault_id"] = family
	})
	editJSON(t, dir+"/run/journal/"+fxEpisode+"/"+fxActuator+".json", func(m map[string]any) { m["fault_id"] = family })
	if err := os.Rename(dir+"/run/journal/"+fxEpisode+"/"+fxActuator+".json", dir+"/run/journal/"+fxEpisode+"/"+family+".json"); err != nil {
		t.Fatal(err)
	}

	return dir
}

// A valid v2 episode (the error-rate fixture) passes, with the judged
// recovery window and its proof recorded; the verdict names contract v2.
func TestQ01V2ValidEpisodePasses(t *testing.T) {
	in := input(newFixture().build(t))
	in.Tolerances = v2Tolerances(20)
	v := Evaluate(in)
	want(t, v, OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
	if v.Contract != ContractV2 || v.Schema != VerdictSchemaV2 {
		t.Fatalf("verdict contract %s schema %s", v.Contract, v.Schema)
	}
	if got := check(v, "Q01-WINDOWS").Values["judged_recovery_s"]; got != 60 {
		t.Fatalf("judged recovery %v, want 60 (the harness recovery starts 20 s after the removal)", got)
	}
	if age := check(v, "Q01-RECOVERY-WINDOW").Values["http_max_edge_scrape_age_s"]; age != 1 {
		t.Fatalf("edge scrape age %v, want the fixture's 1 s", age)
	}
	// A v1 record's verdict has no v2 check and no judged window.
	v1 := Evaluate(input(newFixture().build(t)))
	if check(v1, "Q01-RECOVERY-WINDOW").Status != "ABSENT" || v1.Contract != ContractV1 || v1.Schema != VerdictSchemaV1 {
		t.Fatalf("v1 verdict changed: %+v", v1)
	}
	if _, ok := check(v1, "Q01-WINDOWS").Values["judged_recovery_s"]; ok {
		t.Fatal("v1 verdict carries a v2 value")
	}
	// v1 never reads the scrape timestamps (an export without them is v1's).
	g := newFixture()
	g.noScrapes = true
	want(t, Evaluate(input(g.build(t))), OutcomePass, "Q01-POST-RECOVERY", StatusPass)
}

// Delayed requests: fault-era requests still completing for up to 8 s
// after the removal fail v1's recovery checks (the window starts at the
// removal) while the world itself has recovered; v2 judges the window from
// the offset on, proves it post-fault and passes, for F02, F05 and F09, also
// with a removal off the export's 5 s grid.
func TestQ01V2DelayedRequestsAfterRemoval(t *testing.T) {
	for _, family := range latencyFamilies {
		for _, shift := range []float64{0, 2.3} {
			t.Run(family, func(t *testing.T) {
				f := latencyCase(family, newFixture().cleared+shift+8, "1", "0.5")
				f.cleared += shift
				f.recStart, f.recEnd = f.cleared, f.cleared+40.002
				dir := familyBuild(t, f, family)
				v1 := Evaluate(familyInput(dir, family, tolerances()))
				want(t, v1, OutcomeReject, "Q01-FAMILY-RECOVERY", StatusFail)
				want(t, v1, OutcomeReject, "Q01-EFFECT", StatusPass)
				v := Evaluate(familyInput(dir, family, v2Tolerances(20)))
				want(t, v, OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
				want(t, v, OutcomePass, "Q01-FAMILY-RECOVERY", StatusPass)
				want(t, v, OutcomePass, "Q01-POST-RECOVERY", StatusPass)
				rw := check(v, "Q01-RECOVERY-WINDOW").Values
				if rw["http_drain_bound_s"] != 1 || rw["http_margin_s"] < 0 {
					t.Fatalf("http drain bound/margin %v", rw)
				}
				if _, ds := rw["datastore_drain_bound_s"]; ds != (family != "F-SERVICE-LATENCY") {
					t.Fatalf("datastore group judged=%t for %s: %v", ds, family, rw)
				}
				if family != "F-SERVICE-LATENCY" && rw["datastore_drain_bound_s"] != 0.5 {
					t.Fatalf("datastore drain bound %v", rw["datastore_drain_bound_s"])
				}
			})
		}
	}
}

// Persistent failure: the slowdown never ends. Even when the harness
// claims RECOVERED, v2 judges a provably post-fault window and REJECTs;
// with the harness's own RECOVERY_NOT_OBSERVED it REJECTs on Q01-RECOVERY.
func TestQ01V2PersistentFailureRejects(t *testing.T) {
	for _, family := range latencyFamilies {
		t.Run(family, func(t *testing.T) {
			f := latencyCase(family, newFixture().cleared+60, "1", "0.5")
			v := Evaluate(familyInput(familyBuild(t, f, family), family, v2Tolerances(20)))
			want(t, v, OutcomeReject, "Q01-FAMILY-RECOVERY", StatusFail)
			want(t, v, OutcomeReject, "Q01-RECOVERY-WINDOW", StatusPass)
			g := latencyCase(family, newFixture().cleared+60, "1", "0.5")
			g.journal = map[string]any{"recovery": "NOT_OBSERVED", "state": "RECOVERY_TIMEOUT"}
			want(t, Evaluate(familyInput(familyBuild(t, g, family), family, v2Tolerances(20))), OutcomeReject, "Q01-RECOVERY", StatusFail)
		})
	}
	// Error faults (the fixture's F03-like F-ERROR-RATE, and F06) whose
	// errors never stop.
	e := newFixture()
	e.errorUntil = e.recEnd + 100
	in := input(e.build(t))
	in.Tolerances = v2Tolerances(20)
	want(t, Evaluate(in), OutcomeReject, "Q01-FAMILY-RECOVERY", StatusFail)
	b := newFixture()
	b.errorUntil = b.recEnd + 100
	want(t, Evaluate(familyInput(familyBuild(t, b, "F-BAD-DEPLOY"), "F-BAD-DEPLOY", v2Tolerances(20))), OutcomeReject, "Q01-FAMILY-RECOVERY", StatusFail)
}

// F06 and F01 under v2: a bad deploy whose errors stop at the removal
// passes; a pod crash (no family recovery criterion) passes its
// post-recovery stationarity on the judged window, the replacement pod's
// series being sampled well before it.
func TestQ01V2BadDeployAndPodCrash(t *testing.T) {
	bd := newFixture()
	v := Evaluate(familyInput(familyBuild(t, bd, "F-BAD-DEPLOY"), "F-BAD-DEPLOY", v2Tolerances(20)))
	want(t, v, OutcomePass, "Q01-FAMILY-RECOVERY", StatusPass)
	pc := newFixture()
	pc.errorRPS, pc.podReplaced = 0, true
	v = Evaluate(familyInput(familyBuild(t, pc, "F-POD-CRASH"), "F-POD-CRASH", v2Tolerances(20)))
	want(t, v, OutcomePass, "Q01-EFFECT", StatusPass)
	want(t, v, OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
	want(t, v, OutcomePass, "Q01-POST-RECOVERY", StatusPass)
	if check(v, "Q01-FAMILY-RECOVERY").Status != "ABSENT" {
		t.Fatal("F01 has no family recovery criterion")
	}
}

// Queue families (F07, F08): queue depth is a gauge, so a backlog right
// after the removal is the world's real state, not boundary contamination.
// v2 keeps the gauge judged over the whole harness recovery window: a
// backlog that drains only 10 s after the removal still fails the family
// criterion and the post-recovery stationarity, exactly as under v1.
func TestQ01V2QueueGaugesStayOnTheHarnessWindow(t *testing.T) {
	for _, family := range []string{"F-KAFKA-CONSUMER-SLOWDOWN", "F-RABBIT-CONSUMER-SLOWDOWN"} {
		t.Run(family, func(t *testing.T) {
			ok := newFixture()
			ok.errorRPS = 0
			v := Evaluate(familyInput(familyBuild(t, ok, family), family, v2Tolerances(20)))
			want(t, v, OutcomePass, "Q01-FAMILY-RECOVERY", StatusPass)
			f := newFixture()
			f.errorRPS, f.queueRecovery = 0, 30
			f.recStart, f.recEnd = f.cleared, f.cleared+40.002
			f.queueRecoveryUntil = f.cleared + 10
			dir := familyBuild(t, f, family)
			for _, tol := range []Tolerances{tolerances(), v2Tolerances(20)} {
				v := Evaluate(familyInput(dir, family, tol))
				want(t, v, OutcomeReject, "Q01-FAMILY-RECOVERY", StatusFail)
				want(t, v, OutcomeReject, "Q01-POST-RECOVERY", StatusFail)
			}
		})
	}
}

// Insufficient recovery evidence is INCONCLUSIVE, never PASS: requests with
// no duration bound, a bound the offset does not cover, a judged window
// shorter than the minimum recovery, too little telemetry inside it, or no
// scrape timestamps.
func TestQ01V2InsufficientRecoveryEvidenceIsInconclusive(t *testing.T) {
	for _, family := range latencyFamilies {
		t.Run(family, func(t *testing.T) {
			f := latencyCase(family, newFixture().cleared+8, "+Inf", "+Inf")
			v := Evaluate(familyInput(familyBuild(t, f, family), family, v2Tolerances(20)))
			want(t, v, OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
			want(t, v, OutcomeInconclusive, "Q01-FAMILY-RECOVERY", StatusMissing)
			want(t, v, OutcomeInconclusive, "Q01-POST-RECOVERY", StatusMissing)
			if !strings.Contains(check(v, "Q01-RECOVERY-WINDOW").Detail, "no bound") {
				t.Fatalf("detail %q", check(v, "Q01-RECOVERY-WINDOW").Detail)
			}
		})
	}
	// Requests of up to 10 s: offset 10 counts completions from 8 s after
	// the removal on (edge step +10, scrape 1 s old, skew 1): it cannot
	// exclude them; offset 15 (from 13 s) can.
	long := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "10", "")
	dir := familyBuild(t, long, "F-SERVICE-LATENCY")
	want(t, Evaluate(familyInput(dir, "F-SERVICE-LATENCY", v2Tolerances(10))), OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
	want(t, Evaluate(familyInput(dir, "F-SERVICE-LATENCY", v2Tolerances(15))), OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
	// Judged window shorter than the minimum recovery (harness 40 s,
	// offset 21: 19 s < 20 s).
	short := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "1", "")
	short.recEnd = short.cleared + 40
	sdir := familyBuild(t, short, "F-SERVICE-LATENCY")
	want(t, Evaluate(familyInput(sdir, "F-SERVICE-LATENCY", v2Tolerances(21))), OutcomeInconclusive, "Q01-WINDOWS", StatusMissing)
	want(t, Evaluate(familyInput(sdir, "F-SERVICE-LATENCY", v2Tolerances(20))), OutcomePass, "Q01-WINDOWS", StatusPass)
	// Too few samples inside the judged window although the harness window
	// is covered (no gap > 15 s): samples at removal + 25 and + 30 missing
	// leave 3 instants in [removal + 20, removal + 40].
	gap := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "1", "")
	gap.gap = [2]float64{gap.cleared + 22, gap.cleared + 33}
	gdir := familyBuild(t, gap, "F-SERVICE-LATENCY")
	v := Evaluate(familyInput(gdir, "F-SERVICE-LATENCY", v2Tolerances(20)))
	want(t, v, OutcomeInconclusive, "Q01-TELEMETRY", StatusMissing)
	if d := check(v, "Q01-TELEMETRY").Detail; !strings.Contains(d, "judged recovery") || strings.Contains(d, "total recovery:") {
		t.Fatalf("telemetry detail %q", d)
	}
	if c := check(Evaluate(familyInput(gdir, "F-SERVICE-LATENCY", tolerances())), "Q01-TELEMETRY"); c.Status != StatusPass {
		t.Fatalf("v1 telemetry %+v", c)
	}
	// An export without scrape timestamps (exporter v2) cannot prove v2.
	ns := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "1", "")
	ns.noScrapes = true
	v = Evaluate(familyInput(familyBuild(t, ns, "F-SERVICE-LATENCY"), "F-SERVICE-LATENCY", v2Tolerances(20)))
	want(t, v, OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
}

// A missed scrape at the window's edge: Prometheus' lookback holds a
// 12 s old scrape at the edge step, so the window counts completions from
// 7 s after the removal although the step itself is 20 s after it; with
// requests of up to 10 s that is MISSING, where a fresh scrape passes.
func TestQ01V2StaleScrapeAtTheEdge(t *testing.T) {
	fresh := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "10", "")
	want(t, Evaluate(familyInput(familyBuild(t, fresh, "F-SERVICE-LATENCY"), "F-SERVICE-LATENCY", v2Tolerances(20))), OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
	stale := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "10", "")
	stale.staleScrape = [3]float64{stale.cleared + 17, stale.cleared + 22, 12}
	v := Evaluate(familyInput(familyBuild(t, stale, "F-SERVICE-LATENCY"), "F-SERVICE-LATENCY", v2Tolerances(20)))
	want(t, v, OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
	if age := check(v, "Q01-RECOVERY-WINDOW").Values["http_max_edge_scrape_age_s"]; age != 12 {
		t.Fatalf("edge scrape age %v", age)
	}
	// A scrape instant after its step is not a valid instant.
	bad := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "1", "")
	bad.staleScrape = [3]float64{bad.cleared + 17, bad.cleared + 22, -3}
	want(t, Evaluate(familyInput(familyBuild(t, bad, "F-SERVICE-LATENCY"), "F-SERVICE-LATENCY", v2Tolerances(20))), OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
}

// Series first sampled inside the judged window: a new status series of a
// target scraped before the window counts from that target's last scrape
// (PASS); a target first scraped inside the window counts from its process
// start, which the export cannot bound (MISSING); a target first scraped
// before the window is an ordinary contributing target (PASS).
func TestQ01V2SeriesBornInsideTheWindow(t *testing.T) {
	born := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "1", "")
	born.bornStatusAt = born.cleared + 30
	want(t, Evaluate(familyInput(familyBuild(t, born, "F-SERVICE-LATENCY"), "F-SERVICE-LATENCY", v2Tolerances(20))), OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
	inside := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "1", "")
	inside.newPodAt = inside.cleared + 25
	v := Evaluate(familyInput(familyBuild(t, inside, "F-SERVICE-LATENCY"), "F-SERVICE-LATENCY", v2Tolerances(20)))
	want(t, v, OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
	if !strings.Contains(check(v, "Q01-RECOVERY-WINDOW").Detail, "first scraped inside the judged window") {
		t.Fatalf("detail %q", check(v, "Q01-RECOVERY-WINDOW").Detail)
	}
	before := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "1", "")
	before.newPodAt = before.cleared + 5
	want(t, Evaluate(familyInput(familyBuild(t, before, "F-SERVICE-LATENCY"), "F-SERVICE-LATENCY", v2Tolerances(20))), OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
}

// Boundary of the proof: completions counted from exactly removal + D
// pass; 0.1 s earlier is MISSING. The removal is the later of the
// manifest's and the journal's instants.
func TestQ01V2RecoveryWindowBoundary(t *testing.T) {
	f := latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "2.5", "")
	dir := familyBuild(t, f, "F-SERVICE-LATENCY")
	// offset 12: the edge step is removal + 10, its scrape removal + 9;
	// less skew 6.5 is removal + 2.5 = removal + D.
	at := func(skew, removedLater float64) Verdict {
		tol := v2Tolerances(12)
		tol.Timing.MaxClockSkewSeconds = skew
		d := dir
		if removedLater > 0 {
			d = familyBuild(t, latencyCase("F-SERVICE-LATENCY", newFixture().cleared+8, "2.5", ""), "F-SERVICE-LATENCY")
			editJSON(t, d+"/run/journal/"+fxEpisode+"/F-SERVICE-LATENCY.json", func(m map[string]any) { m["removed_at"] = iso(f.cleared + removedLater) })
		}
		return Evaluate(familyInput(d, "F-SERVICE-LATENCY", tol))
	}
	v := at(6.5, 0)
	want(t, v, OutcomePass, "Q01-RECOVERY-WINDOW", StatusPass)
	if m := check(v, "Q01-RECOVERY-WINDOW").Values["http_margin_s"]; m != 0 {
		t.Fatalf("margin %v, want exactly 0", m)
	}
	want(t, at(6.6, 0), OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
	// A journal removal 0.5 s after the manifest's (within the skew): the
	// proof starts from it.
	want(t, at(6.5, 0.5), OutcomeInconclusive, "Q01-RECOVERY-WINDOW", StatusMissing)
}

// A v2 record is validated: it must carry the rule, v1 must not, the
// offset must exceed the skew, and the schema must match the contract.
func TestQ01V2ToleranceRefusals(t *testing.T) {
	ok := v2Tolerances(20)
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Tolerances){
		"v2 without the rule":          func(t *Tolerances) { t.RecoveryObservation = nil },
		"v1 with the rule":             func(t *Tolerances) { t.Schema, t.Contract = TolerancesSchemaV1, ContractV1 },
		"v2 schema, v1 contract":       func(t *Tolerances) { t.Contract = ContractV1 },
		"v1 schema, v2 contract":       func(t *Tolerances) { t.Schema = TolerancesSchemaV1 },
		"offset = skew":                func(t *Tolerances) { t.RecoveryObservation.StartOffsetSeconds = 1 },
		"zero offset":                  func(t *Tolerances) { t.RecoveryObservation.StartOffsetSeconds = 0 },
		"unsigned v2 proposal":         func(t *Tolerances) { t.Status = "UNSIGNED" },
		"v2 min recovery not positive": func(t *Tolerances) { t.Timing.MinRecoverySeconds = 0 },
	} {
		x := v2Tolerances(20)
		ro := *x.RecoveryObservation
		x.RecoveryObservation = &ro
		edit(&x)
		if err := x.Validate(); err == nil {
			t.Errorf("%s: validated", name)
		}
		in := input(newFixture().build(t))
		in.Tolerances = x
		if v := Evaluate(in); v.Established() {
			t.Errorf("%s: PASS with a refused record", name)
		}
	}
	for _, raw := range []string{
		`{"schema":"arena.d9.q01-tolerances.v2","recovery_observation":{"start_offset_seconds":20,"extra":1}}`,
		`{"schema":"arena.d9.q01-tolerances.v2","recovery_observation":{"start_offset_seconds":20,"scrape_interval_seconds":5}}`,
	} {
		if _, err := ParseTolerances([]byte(raw)); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Fatalf("unknown recovery_observation field accepted: %v", err)
		}
	}
	// C13: contract v3 is known (anchored_recovery_test.go pins its identities);
	// an unknown contract still is not.
	if !KnownContract(ContractV1) || !KnownContract(ContractV2) || KnownContract("arena.d9.q01.v4") || KnownContract("") {
		t.Fatal("KnownContract")
	}
}

// drainBound and the scrape-instant edge rule, directly.
func TestQ01V2DrainBoundAndEdge(t *testing.T) {
	mk := func(labels map[string]string, pts ...[2]float64) series {
		s := series{labels: labels}
		for _, p := range pts {
			s.t, s.v = append(s.t, p[0]), append(s.v, p[1])
		}
		return s
	}
	le := func(v string) map[string]string { return map[string]string{"le": v} }
	w := window{100, 200}
	ss := []series{mk(le("0.5"), [2]float64{100, 0}, [2]float64{150, 10}), mk(le("2.5"), [2]float64{100, 0}, [2]float64{150, 12}), mk(le("+Inf"), [2]float64{100, 0}, [2]float64{150, 12})}
	if d, why := drainBound(ss, w); d != 2.5 || why != "" {
		t.Fatalf("bound %v %q", d, why)
	}
	ss[2] = mk(le("+Inf"), [2]float64{100, 0}, [2]float64{150, 13})
	if _, why := drainBound(ss, w); !strings.Contains(why, "no bound") {
		t.Fatalf("unbounded: %q", why)
	}
	if d, why := drainBound([]series{mk(le("1"), [2]float64{100, 5}), mk(le("+Inf"), [2]float64{100, 5})}, w); d != 0 || why != "" {
		t.Fatalf("no observation: %v %q", d, why)
	}
	if _, why := drainBound([]series{mk(le("1"), [2]float64{100, 5}, [2]float64{150, 3}), mk(le("+Inf"), [2]float64{100, 5}, [2]float64{150, 3})}, w); !strings.Contains(why, "reset") {
		t.Fatalf("reset: %q", why)
	}
	if _, why := drainBound([]series{mk(le("1"), [2]float64{100, 5})}, w); why != "no +Inf bucket" {
		t.Fatalf("no +Inf: %q", why)
	}

	// The edge rule over a synthetic stage: removal 1000, RJ [1020, 1060],
	// drain bound 1 s, skew 1. Target a (scraped 1 s before each step) with
	// a series first sampled inside RJ (503), and target old (stopped
	// before RJ: adds nothing).
	tgt := func(pod string, extra map[string]string) map[string]string {
		l := map[string]string{"job": "arena-node", "instance": pod + ":8080", "pod": pod}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}
	removal, RJ := 1000.0, window{1020, 1060}
	stage := t.TempDir()
	_ = os.MkdirAll(filepath.Join(stage, "prometheus-export"), 0o700)
	writeScrapes := func(targets map[string][][2]any) {
		var res []map[string]any
		for pod, vals := range targets {
			res = append(res, map[string]any{"metric": tgt(pod, nil), "values": vals})
		}
		raw, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"result": res}})
		if err := os.WriteFile(filepath.Join(stage, "prometheus-export", ScrapeTimestampsFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	steps := func(from, to, age float64) [][2]any {
		var v [][2]any
		for s := from; s <= to; s += 5 {
			v = append(v, [2]any{s, jsonNum(s - age)})
		}
		return v
	}
	withEdge := func(scrape float64) [][2]any {
		return append(append(steps(900, 1015, 1), [2]any{1020.0, jsonNum(scrape)}), steps(1025, 1060, 1)...)
	}
	x := &export{metrics: map[string][]series{
		"http_request_duration_seconds_bucket": {mk(tgt("a", le("1")), [2]float64{1015, 0}, [2]float64{1020, 0}, [2]float64{1060, 50}),
			mk(tgt("a", le("+Inf")), [2]float64{1015, 0}, [2]float64{1020, 0}, [2]float64{1060, 50})},
		"http_requests_total": {mk(tgt("a", nil), [2]float64{1015, 1}, [2]float64{1020, 2}, [2]float64{1060, 9}),
			mk(tgt("old", nil), [2]float64{900, 1}, [2]float64{950, 4}),
			mk(tgt("a", map[string]string{"status": "503"}), [2]float64{1030, 1}, [2]float64{1060, 3})},
	}}
	run := func() Check {
		e := &evaluation{in: Input{StageDir: stage}, tol: v2Tolerances(20)}
		e.recoveryWindow(x, FamilyThresholds{}, 900, removal, RJ)
		return e.checks[0]
	}
	writeScrapes(map[string][][2]any{"a": steps(900, 1060, 1), "old": steps(900, 950, 1)})
	if c := run(); c.Status != StatusPass || c.Values["http_earliest_counted_after_removal_s"] != 18 {
		t.Fatalf("edge rule: %+v", c)
	}
	// The edge step holding a 15 s old scrape: completions from 4 s after
	// the removal (less skew 1 = 4 >= 1): still PASS; 18.5 s old: MISSING.
	writeScrapes(map[string][][2]any{"a": withEdge(1005), "old": steps(900, 950, 1)})
	if c := run(); c.Status != StatusPass || c.Values["http_earliest_counted_after_removal_s"] != 4 {
		t.Fatalf("stale edge 15 s: %+v", c)
	}
	writeScrapes(map[string][][2]any{"a": withEdge(1001.5), "old": steps(900, 950, 1)})
	if c := run(); c.Status != StatusMissing {
		t.Fatalf("stale edge 18.5 s: %+v", c)
	}
	// A contributing target without scrape instants: MISSING.
	writeScrapes(map[string][][2]any{"old": steps(900, 950, 1)})
	if c := run(); c.Status != StatusMissing || !strings.Contains(c.Detail, "no scrape timestamps") {
		t.Fatalf("missing target: %+v", c)
	}
}

func jsonNum(v float64) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
