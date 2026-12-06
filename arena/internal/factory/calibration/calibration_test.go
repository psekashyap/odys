package calibration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

var build = Build{ArenaGateSHA256: strings.Repeat("a", 64), GeneratorSHA: strings.Repeat("b", 40), KubeContext: "kind-arena-day6", ClusterUID: "5e5e0006-0000-4000-8000-5e5e00000006"}

var targetCache = map[string]QualificationTarget{}

func targetFamily(family string, kind provider.Kind) QualificationTarget {
	if t, ok := targetCache[family]; ok {
		return t
	}
	s, _ := production.Load()
	fam, _ := s.Authority.Family(family)
	for seed := int64(100000000); seed < 100000100; seed++ {
		bundle, err := worldgen.Generate(production.GenerationInput(s.Authority, production.Runtime{GeneratorSHA: build.GeneratorSHA}, "small_sparse", seed, "HEALTHY_NORMAL"))
		if err != nil {
			continue
		}
		facts, err := production.TargetFacts(bundle)
		if err != nil {
			panic(err)
		}
		candidates := production.EligibleTargets(fam, fam.Ladder[len(fam.Ladder)-1], facts)
		if len(candidates) == 0 {
			continue
		}
		f := candidates[0]
		t := QualificationTarget{Ref: "target/gatea-" + strings.ToLower(family), PhaseSec: 30, Target: live.Target{Kind: kind, Namespace: "arena-ep-gatea-q", Deployment: f.Service, Container: "arena-node", Slot: f.Slot}, Identity: TargetIdentity{Build: build, WorldID: "ep-gatea-q", NamespaceUID: build.ClusterUID, RuntimeImage: "example/arena@sha256:" + strings.Repeat("d", 64), Regime: "small_sparse", Seed: seed, WorldBundleSHA256: bundle.WorldBundleSHA256, Fact: f}}
		if kind == provider.KindPostgreSQL {
			t.Target.PostgresDSNEnv = "ARENA_GATEA_PG_DSN"
		}
		t.Identity.ServiceDeploySHA, t.Identity.BuildProvenance = worldArtifactIdentity(bundle, t.Identity.RuntimeImage, build.GeneratorSHA)
		targetCache[family] = t
		return t
	}
	panic("no eligible fixed fixture")
}
func target(kind provider.Kind) QualificationTarget {
	family := "LATENCY_DEGRADATION"
	if kind == provider.KindRedis {
		family = "REDIS_SLOW"
	}
	if kind == provider.KindPostgreSQL {
		family = "DB_LOCK_CONTENTION"
	}
	return targetFamily(family, kind)
}

func fixtureTime(idx int) time.Time {
	return time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC).Add(time.Duration(idx) * 10 * time.Minute)
}
func stateFixture(p Plan, idx int, at time.Time, restored bool) StateObservation {
	b := p.Binding(idx)
	zero := 0
	raw := stateRaw{Worlds: []string{b.Namespace}, NamespaceUID: b.Identity.NamespaceUID, PodUID: "test-pod-uid", WorldBundleSHA256: b.Identity.WorldBundleSHA256}
	entries := []intervention.InventoryEntry{}
	if restored {
		entries = append(entries, intervention.InventoryEntry{Spec: intervention.Spec{Key: b.ActuatorInstance, Params: b.Params, Slot: b.Identity.Fact.Slot, Operation: map[string]intervention.Operation{"LATENCY_DEGRADATION": intervention.ServiceLatency, "SERVICE_ERROR": intervention.ServiceErrorRate, "REDIS_SLOW": intervention.DatastoreLatency}[p.Family], ProviderKind: func() string {
			if p.Family == "REDIS_SLOW" {
				return "redis"
			}
			return ""
		}()}, Status: intervention.Status{Found: true, EndedAt: at.Add(-time.Second), Cause: intervention.CauseRemoved}})
	}
	raw.Inventory = &entries
	if p.Family == "DB_LOCK_CONTENTION" {
		raw.Inventory = nil
		raw.Postgres = &pgState{RowPresent: true, KeyApplied: restored, KeyReleased: restored}
	}
	encoded, _ := json.Marshal(raw)
	return StateObservation{Binding: b, StartedAt: at, EndedAt: at.Add(time.Second), NamespaceUID: b.Identity.NamespaceUID, PodUID: raw.PodUID, WorldBundleSHA256: b.Identity.WorldBundleSHA256, TelemetryHealthy: true, ActiveActuators: &zero, LeftoverState: &zero, Raw: encoded}
}
func cleanupFixture(p Plan, r RungResult, final bool) CleanupProof {
	active := false
	state := stateFixture(p, r.Index, fixtureTime(r.Index).Add(100*time.Second), true)
	worlds := []string{p.Target.Target.Namespace}
	if final {
		worlds = []string{}
	}
	return CleanupProof{Schema: CleanupSchema, Binding: p.Binding(r.Index), ActuatorActive: &active, TargetRestored: true, WorldCleanupComplete: final, Final: final, RestorationSHA256: r.AttemptReceiptSHA256, WorldsAfter: worlds, ObservedAt: fixtureTime(r.Index).Add(110 * time.Second), ObservedBy: "test-observer", State: &state}
}
func testCleaner(_ context.Context, p Plan, _ int, r RungResult) (CleanupProof, error) {
	return cleanupFixture(p, r, false), nil
}
func finalCleanup(p Plan, results []RungResult) CleanupProof {
	c := cleanupFixture(p, results[len(results)-1], true)
	c.ObservedAt = c.ObservedAt.Add(time.Second)
	c.PreviousCleanupSHA256 = digest(results[len(results)-1].Cleanup)
	return c
}
func evalAndClean(p Plan, b Build, i int, base *Baseline, raw []byte) RungResult {
	r := EvaluateRung(p, b, i, base, raw)
	c := cleanupFixture(p, r, false)
	r.Cleanup = &c
	return r
}

func baseline(p Plan, idx int) *Baseline {
	return &Baseline{Schema: BaselineSchema, Family: p.Family, LadderIndex: idx, TargetRef: p.Target.Ref, Requests: 60, Errors: 0,
		DurationSeconds: 30, P50LatencyMs: 12, P95LatencyMs: 30, ObservedAt: fixtureTime(idx).Add(34 * time.Second), StateBefore: stateFixture(p, idx, fixtureTime(idx), false), StateAfter: stateFixture(p, idx, fixtureTime(idx).Add(32*time.Second), false)}
}

// receipt fabricates an arena-gate receipt with the given effect counts.
func receipt(p Plan, idx int, exercised, affected float64, b Build) []byte {
	params := []map[string]any{}
	for k, v := range p.Rungs[idx].Params {
		params = append(params, map[string]any{"name": k, "value": v})
	}
	ev := func(kind string, obs map[string]float64) map[string]any {
		o := []map[string]any{}
		for k, v := range obs {
			o = append(o, map[string]any{"signal": k, "value": v, "unit": "COUNT"})
		}

		return map[string]any{"kind": kind, "observations": o, "fault_id": p.ActuatorID, "idempotency_key": p.Binding(idx).ActuatorInstance, "observed_at": fixtureTime(idx).Add(85 * time.Second)}
	}
	sig := p.EffectReceipt.AffectedSignal
	r := map[string]any{"qualification_episode_id": p.Binding(idx).AttemptID, "issued_at": fixtureTime(idx).Add(86 * time.Second), "schema": "arena.fault.qualification.receipt.v1", "actuator_id": p.ActuatorID, "result": "QUALIFIED", "target_ref": p.Target.Ref, "params": params,
		"steps": []map[string]any{
			{"name": "prepare", "status": "OK"}, {"name": "inject", "status": "APPLIED"},
			{"name": "observe_actuation", "status": "APPLIED", "evidence": ev("ACTUATION", map[string]float64{"target_reachable": 1, "mutation_present": 1, "mutation_applied": 1})},
			{"name": "observe_effect", "status": "OBSERVED", "evidence": ev("EFFECT", map[string]float64{"exercised_ops": exercised, sig: affected})},
			{"name": "recover", "status": "OK"},
			{"name": "verify_recovery", "status": "RECOVERED", "evidence": ev("RECOVERY", map[string]float64{"mutation_present": 0, "exercised_ops": 40, sig: 0})},
		},
		"binding": map[string]any{"build": map[string]any{"executable_sha256": b.ArenaGateSHA256, "vcs_revision": b.GeneratorSHA, "vcs_modified": false},
			"environment": map[string]any{"kube_context": b.KubeContext, "cluster_uid": b.ClusterUID}}}
	raw, _ := json.Marshal(r)
	envelope, _ := json.Marshal(AttemptReceipt{TargetConfig: p.Rungs[idx].Targets, TargetPodUID: "test-pod-uid", Binding: p.Binding(idx), StartedAt: fixtureTime(idx).Add(35 * time.Second), EndedAt: fixtureTime(idx).Add(90 * time.Second), Receipt: raw})
	return envelope
}

func TestLadderPlansAreValidLiveConfigs(t *testing.T) {
	s, _ := production.Load()
	for fam, kind := range map[string]provider.Kind{"LATENCY_DEGRADATION": actuator.KindWorkloadControl, "SERVICE_ERROR": actuator.KindWorkloadControl,
		"REDIS_SLOW": provider.KindRedis, "DB_LOCK_CONTENTION": provider.KindPostgreSQL} {
		p, err := BuildPlan(s, fam, targetFamily(fam, kind), "/x/receipts")
		if err != nil {
			t.Fatalf("%s: %v", fam, err)
		}
		f, _ := s.Authority.Family(fam)
		if len(p.Rungs) != len(f.Ladder) {
			t.Fatal("rungs")
		}
		for i, r := range p.Rungs {
			cfg, err := live.LoadConfig(bytes.NewReader(r.Targets))
			if err != nil || !sameParams(cfg.Params[f.ActuatorID], f.Ladder[i]) || cfg.Qualify[f.ActuatorID] != provider.Ref(p.Target.Ref) || cfg.QualificationAttemptID != p.Binding(i).AttemptID {
				t.Fatalf("%s rung %d config %v", fam, i, err)
			}
		}
	}
	if _, err := BuildPlan(s, "BAD_DEPLOY", target(provider.KindKubernetes), "/x"); !errors.Is(err, ErrGateA) {
		t.Fatal("deferred family planned")
	}
	if _, err := BuildPlan(s, "REDIS_SLOW", target(actuator.KindWorkloadControl), "/x"); !errors.Is(err, ErrGateA) {
		t.Fatal("wrong target kind planned")
	}
}

// The least-severe rung meeting the predeclared criterion is selected, the
// ladder stops there, and the sealed parameter is exactly that rung.
func TestLadderStopsAtTheLeastSevereSufficientRungAndSeals(t *testing.T) {
	s, _ := production.Load()
	p, _ := BuildPlan(s, "LATENCY_DEGRADATION", target(actuator.KindWorkloadControl), "/x")
	ran := []int{}
	probe := func(_ context.Context, p Plan, i int) (Baseline, error) { return *baseline(p, i), nil }
	qualify := func(_ context.Context, p Plan, i int) ([]byte, error) {
		ran = append(ran, i)
		affected := 5.0 // rungs 0, 1 too weak
		if i >= 2 {
			affected = 48
		}

		return receipt(p, i, 50, affected, build), nil
	}
	results, err := RunLadder(context.Background(), p, build, probe, qualify, testCleaner)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ran) != "[0 1 2]" || !results[2].Passed || results[0].Passed {
		t.Fatalf("ran %v results %+v", ran, results)
	}
	cal, err := Calibrate(p, build, results, finalCleanup(p, results))
	if err != nil || cal.Verdict != VerdictSealable || *cal.SelectedIndex != 2 {
		t.Fatalf("%v %+v", err, cal)
	}
	raw, _ := json.Marshal(cal)
	sp, err := Seal(s, build, []Calibration{cal}, map[string][]byte{"LATENCY_DEGRADATION": raw}, "human", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(sp.Families) != 1 || sp.Families[0].Params["latency_ms"] != 300 || sp.Families[0].LadderIndex != 2 || sp.Families[0].ReceiptSHA256 != results[2].ReceiptSHA256 {
		t.Fatalf("sealed %+v", sp.Families)
	}
}

func TestRungEvidenceFailsClosed(t *testing.T) {
	s, _ := production.Load()
	p, _ := BuildPlan(s, "SERVICE_ERROR", targetFamily("SERVICE_ERROR", actuator.KindWorkloadControl), "/x")
	good := receipt(p, 0, 100, 20, build)
	if r := evalAndClean(p, build, 0, baseline(p, 0), good); !r.Passed {
		t.Fatalf("good rung failed: %v", r.Failures)
	}
	other := build
	other.ArenaGateSHA256 = strings.Repeat("c", 64)
	slow := baseline(p, 0)
	slow.Requests, slow.DurationSeconds = 30, 60 // 0.5 req/s
	for name, r := range map[string]RungResult{
		"no baseline":        evalAndClean(p, build, 0, nil, good),
		"baseline below 1/s": evalAndClean(p, build, 0, slow, good),
		"effect too weak":    evalAndClean(p, build, 0, baseline(p, 0), receipt(p, 0, 100, 1, build)),
		"other build":        evalAndClean(p, build, 0, baseline(p, 0), receipt(p, 0, 100, 20, other)),
		"wrong rung params":  evalAndClean(p, build, 1, baseline(p, 1), good),
		"no receipt":         evalAndClean(p, build, 0, baseline(p, 0), nil),
	} {
		if r.Passed {
			t.Errorf("%s passed", name)
		}
	}
	// A pass followed by a more severe rung, an open cleanup or no pass at
	// all is never sealable.
	pass := evalAndClean(p, build, 0, baseline(p, 0), good)
	weak := evalAndClean(p, build, 1, baseline(p, 1), receipt(p, 1, 100, 1, build))
	if _, err := Calibrate(p, build, []RungResult{pass, weak}, CleanupProof{}); !errors.Is(err, ErrGateA) {
		t.Fatal("rung run after a pass accepted")
	}
	cal, _ := Calibrate(p, build, []RungResult{pass}, CleanupProof{Schema: CleanupSchema, WorldsAfter: []string{"arena-gatea-q"}, ObservedAt: time.Now(), ObservedBy: "h"})
	if cal.Verdict != VerdictCleanupOpen {
		t.Fatal("cleanup with a live world accepted")
	}
	var all []RungResult
	for i := range p.Rungs {
		all = append(all, evalAndClean(p, build, i, baseline(p, i), receipt(p, i, 100, 1, build)))
	}
	cal, _ = Calibrate(p, build, all, finalCleanup(p, all))
	if cal.Verdict != VerdictNoRungMet || cal.SelectedIndex != nil {
		t.Fatalf("no-rung calibration %+v", cal)
	}
	sp, err := Seal(s, build, []Calibration{cal}, nil, "h", time.Now())
	if err != nil || len(sp.Families) != 0 {
		t.Fatal("a family with no sufficient rung was sealed")
	}
}
