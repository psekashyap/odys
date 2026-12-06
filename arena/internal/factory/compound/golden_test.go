package compound

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

// In-tree golden of q01 v1 / v2 / v3 (review MAJOR-1): the unchanged quiescence.Evaluate on a synthetic single-fault E2 stage
// (the generic builder with one error-rate member), under one v1, one v2 and one v3 record, must give these verdict bytes
// (sha256). It runs without the sealed roots, so a change of v1-v3 behaviour is caught in every tree; the sealed 69-case
// replay (TestQ01CNonRetroactivity under ODYS_RELEASE_GATE=1) stays the release gate. The values were computed on
// factory-v2-gen 11127dc (q01 = gen-f a74aea8), whose v1-v3 outputs the 69-case sealed replay showed byte-identical to C13.
var q01SyntheticGolden = map[string]string{
	quiescence.ContractV1: "6d3f24f4a430fd713618daf11fb723ef2d1a6024ff5727ed4e46d038e4a9ec85",
	quiescence.ContractV2: "b12afefb2f8c4de0ab15c622667bd7369aed353b47b35d9426ed9346d017a4bb",
	quiescence.ContractV3: "43cc40c1bf10968eb63f7c9538bb7602834b4e222e10b5a9c5f9c96ccec2207d",
}

func TestQ01SyntheticV1V3Golden(t *testing.T) {
	c := loadCase(t, "f03_f06")
	c.members, c.shape = c.members[:1], "E2"
	m := c.members[0]
	dir := t.TempDir()
	c.build(dir)
	base := quiescence.Tolerances{Status: quiescence.StatusPreregistered, PreregisteredBy: "Test Operator", PreregisteredAt: "2026-10-23T00:00:00Z",
		CampaignID: gCampaign, ClusterUID: gCluster, BaselineReference: quiescence.BaselineReferenceEpisodeInternalV1,
		Telemetry: quiescence.TelemetryTolerances{MinSamples: 4, MaxGapSeconds: 15},
		Timing: quiescence.TimingTolerances{MinBaselineSeconds: 120, MinPreInjectionSeconds: 60, PreInjectionSeconds: 180, MinEffectSeconds: 20,
			MinRecoverySeconds: 20, MaxClockSkewSeconds: 1, MinGateAGapSeconds: 120},
		Baseline:     quiescence.BaselineTolerances{MaxNon2xxRatio: 0.05, MaxQueueDepth: 5, RequireTargetsUp: true, MinRequestsPerSec: 0.5},
		PreInjection: quiescence.Stationarity{Non2xxAbsDelta: 0.005, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5, RequireTargetsUp: true},
		PostRecovery: quiescence.Stationarity{Non2xxAbsDelta: 0.01, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5, RequireTargetsUp: true},
		Families: map[string]quiescence.FamilyThresholds{m.actuator: {EffectWindow: quiescence.Window{From: quiescence.AnchorApplied, StartOffsetSeconds: 15, To: quiescence.AnchorCleared},
			Effect:   []quiescence.Criterion{{Metric: quiescence.MetricTargetNon2xxDelta, Op: quiescence.OpAtLeast, Value: 0.2}},
			Recovery: []quiescence.Criterion{{Metric: quiescence.MetricTargetNon2xxDelta, Op: quiescence.OpAtMost, Value: 0.05}}}}}
	req := true
	recs := map[string]quiescence.Tolerances{}
	v1 := base
	v1.Schema, v1.Contract = quiescence.TolerancesSchemaV1, quiescence.ContractV1
	recs[quiescence.ContractV1] = v1
	v2 := base
	v2.Schema, v2.Contract, v2.RecoveryObservation = quiescence.TolerancesSchemaV2, quiescence.ContractV2, &quiescence.RecoveryObservation{StartOffsetSeconds: 20}
	recs[quiescence.ContractV2] = v2
	v3 := v2
	v3.Schema, v3.Contract, v3.QueueDrain = quiescence.TolerancesSchemaV3, quiescence.ContractV3, &quiescence.QueueDrain{DrainSeconds: 20, RequireConsumption: &req}
	recs[quiescence.ContractV3] = v3
	update := os.Getenv("Q01C_GOLDEN_PRINT") == "1"
	for contract, tol := range recs {
		if err := tol.Validate(); err != nil {
			t.Fatalf("%s: %v", contract, err)
		}
		v := quiescence.Evaluate(quiescence.Input{StageDir: dir, EpisodeID: gEpisode, Seed: gSeed, ActuatorID: m.actuator, TargetService: m.service, TargetSlot: m.slot,
			QueuesDeclared: true, CampaignID: gCampaign, ClusterUID: gCluster, GateAEnd: fxTime(gT0 - 200), Tolerances: tol, TolerancesSHA256: shaHex([]byte(contract))})
		raw, _ := json.MarshalIndent(v, "", "  ")
		if v.Outcome != quiescence.OutcomePass {
			t.Errorf("%s: the synthetic E2 stage is a valid episode, got %s: %v", contract, v.Outcome, v.Reasons)
		}
		got := shaHex(raw)
		if update {
			_ = os.WriteFile(filepath.Join(os.TempDir(), "golden-"+contract+".json"), raw, 0o600)
			t.Logf("%s %s", contract, got)
		}
		if want := q01SyntheticGolden[contract]; got != want {
			t.Errorf("%s: q01 verdict sha256 %s, golden %s (q01 v1-v3 behaviour changed?)", contract, got, want)
		}
	}
}
