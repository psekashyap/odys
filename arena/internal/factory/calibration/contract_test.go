package calibration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
)

func planFixture(t *testing.T, family string) Plan {
	t.Helper()
	s, _ := production.Load()
	f, _ := s.Authority.Family(family)
	p, err := BuildPlan(s, family, targetFamily(family, provider.Kind(f.ProviderKind)), filepath.Join(t.TempDir(), "receipts"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestQualificationTargetUsesProductionEligibility(t *testing.T) {
	s, _ := production.Load()
	for _, family := range []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "DB_LOCK_CONTENTION", "REDIS_SLOW"} {
		p := planFixture(t, family)
		fam, _ := s.Authority.Family(family)
		for _, rung := range p.Rungs {
			if len(production.EligibleTargets(fam, rung.Params, []production.TargetFact{p.Target.Identity.Fact})) != 1 {
				t.Fatal("Gate A admitted production-ineligible target")
			}
		}
		for name, mutate := range map[string]func(*QualificationTarget){
			"rate below one":  func(q *QualificationTarget) { q.Identity.Fact.ExpectedRPS = .999 },
			"wrong service":   func(q *QualificationTarget) { q.Identity.Fact.Service = "svc-999" },
			"wrong slot":      func(q *QualificationTarget) { q.Target.Slot = "d99" },
			"wrong namespace": func(q *QualificationTarget) { q.Target.Namespace = "arena-ep-other" },
			"wrong source": func(q *QualificationTarget) {
				q.Identity.Build.GeneratorSHA = "cccccccccccccccccccccccccccccccccccccccc"
			},
			"wrong world hash":   func(q *QualificationTarget) { q.Identity.WorldBundleSHA256 = build.ArenaGateSHA256 },
			"wrong cohort":       func(q *QualificationTarget) { q.Identity.Build.ClusterUID = "11111111-2222-3333-4444-555555555555" },
			"operator probe URL": func(q *QualificationTarget) { q.Target.ProbeURL = "http://localhost/work" },
		} {
			t.Run(family+"/"+name, func(t *testing.T) {
				q := p.Target
				mutate(&q)
				if _, err := BuildPlan(s, family, q, "/other"); err == nil {
					t.Fatal("invalid target accepted")
				}
			})
		}
		if family == "LATENCY_DEGRADATION" || family == "REDIS_SLOW" {
			fact := p.Target.Identity.Fact
			fact.WorstCallLatencyMs = float64(fact.MinCallerTimeoutMs) - float64(p.Rungs[0].Params["latency_ms"])
			if len(production.EligibleTargets(fam, p.Rungs[0].Params, []production.TargetFact{fact})) != 0 {
				t.Fatal("timeout equality admitted")
			}
			q := p.Target
			q.Identity.Fact = fact
			if _, err := BuildPlan(s, family, q, "/other"); err == nil {
				t.Fatal("timeout/wrong claimed facts admitted")
			}
		}
	}
}

func TestBoundBaselineRejectsActiveOrLeftoverFaultAndAcceptsNaturalErrors(t *testing.T) {
	for _, family := range []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "DB_LOCK_CONTENTION", "REDIS_SLOW"} {
		p := planFixture(t, family)
		base := baseline(p, 0)
		base.Errors = 1
		if r := EvaluateRung(p, build, 0, base, receipt(p, 0, 100, 100, build)); !r.Passed {
			t.Fatalf("natural application error confused with injected state: %s %v", family, r.Failures)
		}
		for _, which := range []string{"before", "after"} {
			base := baseline(p, 0)
			state := &base.StateBefore
			if which == "after" {
				state = &base.StateAfter
			}
			var raw stateRaw
			_ = json.Unmarshal(state.Raw, &raw)
			if family == "DB_LOCK_CONTENTION" {
				raw.Postgres.Active = 1
				raw.Postgres.KeyHeld = true
			} else {
				entries := []intervention.InventoryEntry{{Spec: intervention.Spec{Key: "unrelated-prior-rung"}, Status: intervention.Status{Found: true, Active: true}}}
				raw.Inventory = &entries
			}
			state.Raw, _ = json.Marshal(raw) // typed assertion still says zero: raw evidence wins
			if r := EvaluateRung(p, build, 0, base, receipt(p, 0, 100, 100, build)); r.BaselineOK || r.Passed {
				t.Fatal("active fault accepted")
			}
		}
		base = baseline(p, 0)
		base.StateAfter.TelemetryHealthy = false
		if r := EvaluateRung(p, build, 0, base, receipt(p, 0, 100, 100, build)); r.BaselineOK {
			t.Fatal("unhealthy telemetry accepted")
		}
		base = baseline(p, 0)
		base.StateAfter.Binding.AttemptID = "other"
		if r := EvaluateRung(p, build, 0, base, receipt(p, 0, 100, 100, build)); r.BaselineOK {
			t.Fatal("other baseline attempt accepted")
		}
		base = baseline(p, 0)
		var transient stateRaw
		_ = json.Unmarshal(base.StateAfter.Raw, &transient)
		if family == "DB_LOCK_CONTENTION" {
			transient.Postgres.LastAppliedAt = fixtureTime(0).Add(20 * time.Second)
		} else {
			entries := []intervention.InventoryEntry{{Spec: intervention.Spec{Key: "transient-unknown"}, Status: intervention.Status{Found: true, AppliedAt: fixtureTime(0).Add(20 * time.Second), EndedAt: fixtureTime(0).Add(21 * time.Second), Cause: intervention.CauseRemoved}}}
			transient.Inventory = &entries
		}
		base.StateAfter.Raw, _ = json.Marshal(transient)
		if r := EvaluateRung(p, build, 0, base, receipt(p, 0, 100, 100, build)); r.BaselineOK {
			t.Fatal("fault that disappeared during baseline accepted")
		}
	}
}

func TestAttemptReceiptAndRestorationRejectCrossBinding(t *testing.T) {
	p := planFixture(t, "SERVICE_ERROR")
	for name, mutate := range map[string]func(*AttemptReceipt){
		"attempt":   func(r *AttemptReceipt) { r.Binding.AttemptID = "other" },
		"authority": func(r *AttemptReceipt) { r.Binding.AuthoritySHA256 = build.ArenaGateSHA256 },
		"source":    func(r *AttemptReceipt) { r.Binding.Identity.Build.GeneratorSHA = "other" },
		"binary":    func(r *AttemptReceipt) { r.Binding.Identity.Build.ArenaGateSHA256 = "other" },
		"world":     func(r *AttemptReceipt) { r.Binding.Identity.WorldID = "other" },
		"rung":      func(r *AttemptReceipt) { r.Binding.RungIndex = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			var envelope AttemptReceipt
			_ = json.Unmarshal(receipt(p, 0, 100, 20, build), &envelope)
			mutate(&envelope)
			raw, _ := json.Marshal(envelope)
			if r := EvaluateRung(p, build, 0, baseline(p, 0), raw); r.Passed {
				t.Fatal("cross-bound receipt accepted")
			}
		})
	}
	var envelope AttemptReceipt
	_ = json.Unmarshal(receipt(p, 0, 100, 20, build), &envelope)
	var wire map[string]any
	_ = json.Unmarshal(envelope.Receipt, &wire)
	for _, s := range wire["steps"].([]any) {
		step := s.(map[string]any)
		if step["name"] == "verify_recovery" {
			step["evidence"].(map[string]any)["idempotency_key"] = "other-actuator-instance"
		}
	}
	envelope.Receipt, _ = json.Marshal(wire)
	raw, _ := json.Marshal(envelope)
	if r := EvaluateRung(p, build, 0, baseline(p, 0), raw); r.Passed || r.RestorationOK {
		t.Fatal("other-instance restoration accepted")
	}
}

func TestCleanupRejectsWrongAttemptAndPrematureTeardown(t *testing.T) {
	p := planFixture(t, "SERVICE_ERROR")
	r := evalAndClean(p, build, 0, baseline(p, 0), receipt(p, 0, 100, 20, build))
	for name, mutate := range map[string]func(*CleanupProof){
		"attempt":                func(c *CleanupProof) { c.Binding.AttemptID = "other" },
		"namespace":              func(c *CleanupProof) { c.Binding.Namespace = "arena-ep-other" },
		"world":                  func(c *CleanupProof) { c.Binding.Identity.WorldID = "other" },
		"before restoration":     func(c *CleanupProof) { c.ObservedAt = r.RestoredAt.Add(-time.Second) },
		"omitted worlds":         func(c *CleanupProof) { c.WorldsAfter = nil },
		"live world":             func(c *CleanupProof) { c.WorldsAfter = []string{p.Target.Target.Namespace} },
		"wrong restoration hash": func(c *CleanupProof) { c.RestorationSHA256 = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			c := finalCleanup(p, []RungResult{r})
			mutate(&c)
			cal, err := Calibrate(p, build, []RungResult{r}, c)
			if err == nil && cal.Verdict == VerdictSealable {
				t.Fatal("bad cleanup sealed")
			}
		})
	}
}

func TestRegistryCrashRestartConsumesEveryPostStartState(t *testing.T) {
	for _, stop := range []string{"STARTED", "FAIL", "RESTORED"} {
		t.Run(stop, func(t *testing.T) {
			p := planFixture(t, "SERVICE_ERROR")
			root := t.TempDir()
			registry, err := OpenRegistry(root, p, build)
			if err != nil {
				t.Fatal(err)
			}
			r := evalAndClean(p, build, 0, baseline(p, 0), receipt(p, 0, 100, 1, build))
			for _, state := range []string{"PLANNED", "STARTED", "FAIL", "RESTORED"} {
				var result *RungResult
				if state == "FAIL" || state == "RESTORED" {
					result = &r
				}
				if err = registry.Append(state, 0, result); err != nil {
					t.Fatal(err)
				}
				if state == stop {
					break
				}
			}
			before, _ := json.Marshal(registry.Events)
			registry.Close()
			// Changing output paths does not change authority-wide consumption.
			s, _ := production.Load()
			moved, err := BuildPlan(s, p.Family, p.Target, "/different/receipt/root")
			if err != nil {
				t.Fatal(err)
			}
			registry, err = OpenRegistry(root, moved, build)
			if err != nil {
				t.Fatal(err)
			}
			defer registry.Close()
			after, _ := json.Marshal(registry.Events)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("restart history changed")
			}
			if _, err = registry.Next(); err == nil {
				t.Fatal("interrupted attempt rerunnable")
			}
			if err = registry.Append("PLANNED", 0, nil); err == nil {
				t.Fatal("same rung rerunnable")
			}
			if err = registry.Append("PLANNED", 1, nil); err == nil {
				t.Fatal("stronger rung before cleanup accepted")
			}
			calls := 0
			probe := func(context.Context, Plan, int) (Baseline, error) { calls++; return Baseline{}, nil }
			if _, err = runLadder(context.Background(), moved, build, probe, func(context.Context, Plan, int) ([]byte, error) {
				t.Fatal("consumed rung reached qualifier")
				return nil, nil
			}, registry, testCleaner); err == nil || calls != 0 {
				t.Fatal("restart probed/reran consumed rung")
			}
		})
	}
}

func TestRegistryRequiresFailAndCleanupAndStopsAfterPass(t *testing.T) {
	for _, pass := range []bool{false, true} {
		p := planFixture(t, "SERVICE_ERROR")
		root := t.TempDir()
		registry, err := OpenRegistry(root, p, build)
		if err != nil {
			t.Fatal(err)
		}
		affected := 1.0
		state := "FAIL"
		if pass {
			affected = 20
			state = "PASS"
		}
		r := evalAndClean(p, build, 0, baseline(p, 0), receipt(p, 0, 100, affected, build))
		for _, s := range []string{"PLANNED", "STARTED", state, "RESTORED", "CLEANED"} {
			var result *RungResult
			if s != "PLANNED" && s != "STARTED" {
				result = &r
			}
			if err = registry.Append(s, 0, result); err != nil {
				t.Fatal(err)
			}
		}
		registry.Close()
		registry, err = OpenRegistry(root, p, build)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := registry.Next()
		if pass && err == nil || !pass && (err != nil || idx != 1) {
			t.Fatalf("next=%d err=%v pass=%v", idx, err, pass)
		}
		err = registry.Append("PLANNED", 1, nil)
		if pass && err == nil || !pass && err != nil {
			t.Fatal("wrong stronger-rung rule")
		}
		registry.Close()
	}
}

func TestRegistryRejectsTargetSwitchAndDamagedHistory(t *testing.T) {
	p := planFixture(t, "SERVICE_ERROR")
	root := t.TempDir()
	r, err := OpenRegistry(root, p, build)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Append("PLANNED", 0, nil); err != nil {
		t.Fatal(err)
	}
	dir := r.dir
	r.Close()
	q := p.Target
	q.Ref = "target/other"
	s, _ := production.Load()
	other, err := BuildPlan(s, p.Family, q, "/other")
	if err != nil {
		t.Fatal(err)
	}
	if otherRegistry, err := OpenRegistry(root, other, build); err == nil {
		otherRegistry.Close()
		t.Fatal("authority retargeted")
	}
	if err = os.WriteFile(filepath.Join(dir, "00000002.event"), []byte("partial"), 0400); err != nil {
		t.Fatal(err)
	}
	if r, err := OpenRegistry(root, p, build); err == nil {
		r.Close()
		t.Fatal("partial durable evidence silently repaired")
	}
}

func TestDBSingleRungBindsFixedActiveIntervalAndRowOne(t *testing.T) {
	p := planFixture(t, "DB_LOCK_CONTENTION")
	if len(p.Rungs) != 1 || p.Rungs[0].Params["lock_rows"] != 1 || p.Rungs[0].Params["hold_ms"] != 240*1000 {
		t.Fatal("DB pretends row count is calibrated severity")
	}
	s, _ := production.Load()
	a := s.Authority
	for i := range a.FaultFamilies {
		if a.FaultFamilies[i].Family == "DB_LOCK_CONTENTION" {
			a.FaultFamilies[i].Ladder = append(a.FaultFamilies[i].Ladder, map[string]int64{"hold_ms": 240000, "lock_rows": 2})
		}
	}
	if err := a.Validate(); err == nil {
		t.Fatal("multi-row severity pretence accepted")
	}
}

func TestRawQualificationHashRemainsProductionCompatible(t *testing.T) {
	p := planFixture(t, "SERVICE_ERROR")
	raw := receipt(p, 0, 100, 20, build)
	var envelope AttemptReceipt
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	r := EvaluateRung(p, build, 0, baseline(p, 0), raw)
	if !r.Passed || r.ReceiptSHA256 != hexDigest(envelope.Receipt) || r.AttemptReceiptSHA256 != hexDigest(raw) || r.ReceiptSHA256 == r.AttemptReceiptSHA256 {
		t.Fatal("production receipt admission hash confused with richer attempt envelope")
	}
	base := baseline(p, 0)
	base.TransportErrors = 1
	if got := EvaluateRung(p, build, 0, base, raw); got.BaselineOK {
		t.Fatal("failed collection counted as exercised baseline")
	}
}

func TestLiveQualifierCannotBypassRegistryThroughUnreservedLadder(t *testing.T) {
	p := planFixture(t, "SERVICE_ERROR")
	_, err := ArenaGateQualifier("/nonexistent/binary", build.KubeContext, t.TempDir())(context.Background(), p, 0)
	if err == nil || !strings.Contains(err.Error(), "durable START permit") {
		t.Fatalf("qualifier reached live setup before requiring reservation: %v", err)
	}
}
