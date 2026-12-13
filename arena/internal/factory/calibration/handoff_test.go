package calibration

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

func TestRecoveryReceiptRequiresExplicitZeroObservations(t *testing.T) {
	s, _ := production.Load()
	p, _ := BuildPlan(s, "SERVICE_ERROR", targetFamily("SERVICE_ERROR", actuator.KindWorkloadControl), "/x")
	for _, signal := range []string{"mutation_present", p.EffectReceipt.AffectedSignal} {
		var wire map[string]any
		_ = json.Unmarshal(receipt(p, 0, 100, 20, build), &wire)
		wire = wire["receipt"].(map[string]any)
		steps := wire["steps"].([]any)
		evidence := steps[len(steps)-1].(map[string]any)["evidence"].(map[string]any)
		var keep []any
		for _, observation := range evidence["observations"].([]any) {
			if observation.(map[string]any)["signal"] != signal {
				keep = append(keep, observation)
			}
		}
		evidence["observations"] = keep
		inner, _ := json.Marshal(wire)
		raw, _ := json.Marshal(AttemptReceipt{TargetConfig: p.Rungs[0].Targets, TargetPodUID: "test-pod-uid", Binding: p.Binding(0), StartedAt: fixtureTime(0).Add(35 * time.Second), EndedAt: fixtureTime(0).Add(90 * time.Second), Receipt: inner})
		if r := evalAndClean(p, build, 0, baseline(p, 0), raw); r.Passed || r.RestorationOK {
			t.Fatalf("missing %s accepted", signal)
		}
	}
	if r := evalAndClean(p, build, 0, baseline(p, 0), receipt(p, 0, 10, 20, build)); r.Passed {
		t.Fatal("affected exceeds exercised")
	}
}

func TestCalibrationAndSealRevalidateRawEvidence(t *testing.T) {
	s, _ := production.Load()
	p, _ := BuildPlan(s, "SERVICE_ERROR", targetFamily("SERVICE_ERROR", actuator.KindWorkloadControl), "/x")
	weak := evalAndClean(p, build, 0, baseline(p, 0), receipt(p, 0, 100, 1, build))
	weak.Passed = true
	cleanup := finalCleanup(p, []RungResult{weak})
	if _, err := Calibrate(p, build, []RungResult{weak}, cleanup); err == nil {
		t.Fatal("forged pass accepted")
	}
	good := evalAndClean(p, build, 0, baseline(p, 0), receipt(p, 0, 100, 20, build))
	cal, err := Calibrate(p, build, []RungResult{good}, finalCleanup(p, []RungResult{good}))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(cal)
	cal.Rungs[0].Params = map[string]int64{"error_ppm": 100000}
	if _, err := Seal(s, build, []Calibration{cal}, map[string][]byte{p.Family: raw}, "human", time.Now()); err == nil {
		t.Fatal("calibration/raw mismatch accepted")
	}
}

func TestPersistentLadderRefusesRestartBeforeAnyProbe(t *testing.T) {
	s, _ := production.Load()
	p, _ := BuildPlan(s, "SERVICE_ERROR", targetFamily("SERVICE_ERROR", actuator.KindWorkloadControl), filepath.Join(t.TempDir(), "receipts"))
	registryRoot := t.TempDir()
	probes := 0
	probe := func(_ context.Context, p Plan, i int) (Baseline, error) { probes++; return *baseline(p, i), nil }
	qualify := func(_ context.Context, p Plan, i int) ([]byte, error) { return receipt(p, i, 100, 20, build), nil }
	if _, err := testRunOnce(t, registryRoot, p, probe, qualify); err != nil {
		t.Fatal(err)
	}
	if _, err := testRunOnce(t, registryRoot, p, probe, qualify); err == nil {
		t.Fatal("family rerun accepted")
	}
	if probes != 1 {
		t.Fatal("restart probed before refusing")
	}
	p.EffectReceipt.MinAffectedOps = 1
	if err := p.Validate(); err == nil {
		t.Fatal("threshold tuning accepted")
	}
}

func TestLadderStopsOnUnprovenRestoration(t *testing.T) {
	s, _ := production.Load()
	p, _ := BuildPlan(s, "SERVICE_ERROR", targetFamily("SERVICE_ERROR", actuator.KindWorkloadControl), "/x")
	calls := 0
	probe := func(_ context.Context, p Plan, i int) (Baseline, error) { calls++; return *baseline(p, i), nil }
	qualify := func(context.Context, Plan, int) ([]byte, error) { return nil, nil }
	if _, err := RunLadder(context.Background(), p, build, probe, qualify, testCleaner); err == nil || calls != 1 {
		t.Fatalf("continued without restoration: calls=%d err=%v", calls, err)
	}
}

func testRunOnce(t *testing.T, root string, p Plan, probe Prober, q Qualifier) ([]RungResult, error) {
	r, err := OpenRegistry(root, p, build)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return runLadder(context.Background(), p, build, probe, q, r, testCleaner)
}
