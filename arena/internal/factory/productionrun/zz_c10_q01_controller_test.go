package productionrun

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
)

// C10 Q01 at the controller: with a pre-registered record the contract
// judges the sealed episode stage at SLOT_ACCEPT; only a PASS leaves an
// otherwise INCLUDE gated episode INCLUDE. Without a record (C9) every gated
// episode stays REVIEW. A Q01 PASS never upgrades anything, and a healthy
// slot is never judged.

func q01Record(d *d9Harness) *QuiescenceTolerances {
	a := d.pilot.Authority
	return &QuiescenceTolerances{PreRegistrationSHA256: strings.Repeat("c", 64), Record: q01.Tolerances{Schema: q01.TolerancesSchemaV1,
		Contract: q01.ContractV1, Status: q01.StatusPreregistered, PreregisteredBy: "Test Operator", PreregisteredAt: "2026-10-23T00:00:00Z",
		CampaignID: a.CampaignID, ClusterUID: a.Cohort.KubeSystemUID, BaselineReference: q01.BaselineReferenceEpisodeInternalV1,
		Telemetry: q01.TelemetryTolerances{MinSamples: 4, MaxGapSeconds: 15},
		Timing: q01.TimingTolerances{MinBaselineSeconds: 120, MinPreInjectionSeconds: 60, PreInjectionSeconds: 180, MinEffectSeconds: 20,
			MinRecoverySeconds: 20, MaxClockSkewSeconds: 1, MinGateAGapSeconds: 120},
		Baseline:     q01.BaselineTolerances{MaxNon2xxRatio: 0.05, MaxQueueDepth: 5, RequireTargetsUp: true, MinRequestsPerSec: 0.5},
		PreInjection: q01.Stationarity{Non2xxAbsDelta: 0.005, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5},
		PostRecovery: q01.Stationarity{Non2xxAbsDelta: 0.01, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5},
		Families: map[string]q01.FamilyThresholds{"F-SERVICE-LATENCY": {EffectWindow: q01.Window{From: q01.AnchorApplied, StartOffsetSeconds: 15, To: q01.AnchorCleared},
			Effect: []q01.Criterion{{Metric: q01.MetricTargetP95DeltaS, Op: q01.OpAtLeast, Value: 0.24}}}}}}
}

func fixedQ01(outcome string, seen *[]q01.Input) func(q01.Input) q01.Verdict {
	return func(in q01.Input) q01.Verdict {
		*seen = append(*seen, in)
		return q01.Verdict{Schema: q01.VerdictSchemaV1, Contract: q01.ContractV1, Outcome: outcome, EpisodeID: in.EpisodeID, ActuatorID: in.ActuatorID,
			Reasons: map[bool][]string{true: {}, false: {"Q01-EFFECT FAIL: synthetic"}}[outcome == q01.OutcomePass]}
	}
}

func TestC10Q01PassKeepsAGatedIncludeInclude(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	d.d9.QuiescenceTolerances = q01Record(d)
	d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }
	var seen []q01.Input
	d.d9.q01Evaluate = fixedQ01(q01.OutcomePass, &seen)
	if _, err := d.runD9(0, nil); err != nil && strings.Contains(err.Error(), "Q01") {
		t.Fatalf("a Q01 PASS stopped the production: %v", err)
	}
	c := d.closing(2)
	g := d.state().Gen(2)
	if c == nil || c.Outcome != OutcomeAccepted || c.OutcomeClass != ClassInclude {
		t.Fatalf("gated slot closing %+v", c)
	}
	if g.Quiescence == nil || !g.Quiescence.Established || g.Quiescence.Contract != q01.ContractV1 || g.Quiescence.Outcome != q01.OutcomePass ||
		g.Quiescence.TolerancesSHA256 != strings.Repeat("c", 64) {
		t.Fatalf("Q01 record %+v", g.Quiescence)
	}
	// Exactly the gated slot was judged, with its sealed identity.
	if len(seen) != 1 || seen[0].ActuatorID != "F-SERVICE-LATENCY" || seen[0].EpisodeID != g.Selected.EpisodeID || seen[0].Seed != g.Selected.Seed || seen[0].StageDir != d.layout().EpisodeDir(2) ||
		seen[0].CampaignID != d.pilot.Authority.CampaignID || seen[0].ClusterUID != d.pilot.Authority.Cohort.KubeSystemUID || seen[0].GateAEnd.IsZero() {
		t.Fatalf("Q01 inputs %+v", seen)
	}
	raw, err := os.ReadFile(Q01VerdictPath(d.layout().PrivateDir(2)))
	var v q01.Verdict
	if err != nil || json.Unmarshal(raw, &v) != nil || v.Outcome != q01.OutcomePass || sha256Hex(raw) != g.Quiescence.VerdictSHA256 {
		t.Fatalf("verdict file %s %v", raw, err)
	}
	// The healthy slot was never judged and stays INCLUDE.
	if h := d.closing(d.slotSeq(factory.EpisodeModeHealthy, "")); h == nil || h.OutcomeClass != ClassInclude || d.state().Gen(1).Quiescence != nil {
		t.Fatalf("healthy slot %+v", h)
	}
}

func TestC10Q01NonPassIsReviewNeverInclude(t *testing.T) {
	for _, outcome := range []string{q01.OutcomeInconclusive, q01.OutcomeReject} {
		t.Run(outcome, func(t *testing.T) {
			d := newD9Harness(t, []string{famLatency})
			d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
			d.d9.QuiescenceTolerances = q01Record(d)
			d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }
			var seen []q01.Input
			d.d9.q01Evaluate = fixedQ01(outcome, &seen)
			_, err := d.runD9(0, nil)
			s := d.assertStop(err, "Q01", 2)
			c := d.closing(2)
			g := d.state().Gen(2)
			if s.Class != ClassReview || c.OutcomeClass != ClassReviewContinue || g.Quiescence.Established || g.Quiescence.Outcome != outcome ||
				!strings.Contains(s.Detail, "Q01-EFFECT FAIL") {
				t.Fatalf("%s: stop %+v closing %+v record %+v", outcome, s, c, g.Quiescence)
			}
		})
	}
}

// The real evaluator over the harness's synthetic stage (no manifest, no
// export) can never PASS: the slot is REVIEW and the verdict is recorded.
func TestC10Q01RealEvaluatorFailsClosedOnTheSyntheticStage(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	d.d9.QuiescenceTolerances = q01Record(d)
	d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }
	_, err := d.runD9(0, nil)
	d.assertStop(err, "Q01", 2)
	g := d.state().Gen(2)
	if c := d.closing(2); c.OutcomeClass != ClassReviewContinue || g.Quiescence.Established || g.Quiescence.Contract != q01.ContractV1 {
		t.Fatalf("closing %+v record %+v", c, g.Quiescence)
	}
	if _, err := os.Stat(Q01VerdictPath(d.layout().PrivateDir(2))); err != nil {
		t.Fatalf("no verdict file: %v", err)
	}
}

// Without a pre-registered record the C9 behaviour holds: REVIEW, and the
// evaluator is never called.
func TestC10Q01WithoutARecordIsTheC9Behaviour(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	var seen []q01.Input
	d.d9.q01Evaluate = fixedQ01(q01.OutcomePass, &seen)
	_, err := d.runD9(0, nil)
	d.assertStop(err, "Q01", 2)
	if c := d.closing(2); c.OutcomeClass != ClassReviewContinue || len(seen) != 0 || d.state().Gen(2).Quiescence.Contract != "" {
		t.Fatalf("closing %+v evaluations %d", c, len(seen))
	}
}

// An unsigned, unbound or unpinned record refuses the run before any
// ledger record.
func TestC10Q01RecordRefusedBeforeTheRun(t *testing.T) {
	for name, edit := range map[string]func(*QuiescenceTolerances){
		"unsigned":       func(q *QuiescenceTolerances) { q.Record.Status = "UNSIGNED_PROPOSAL" },
		"other campaign": func(q *QuiescenceTolerances) { q.Record.CampaignID = "another-campaign" },
		"other cluster":  func(q *QuiescenceTolerances) { q.Record.ClusterUID = "other-uid" },
		"unpinned":       func(q *QuiescenceTolerances) { q.PreRegistrationSHA256 = "" },
		"empty record":   func(q *QuiescenceTolerances) { q.Record = q01.Tolerances{} },
	} {
		d := newD9Harness(t, []string{famLatency})
		d.d9.QuiescenceTolerances = q01Record(d)
		d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }
		edit(d.d9.QuiescenceTolerances)
		if _, err := d.runD9(0, nil); err == nil || !strings.Contains(err.Error(), "Q01 tolerances") {
			t.Fatalf("%s: %v", name, err)
		}
		if len(d.entries(KindGateAStarted)) != 0 {
			t.Fatalf("%s: a Gate-A started", name)
		}
	}
}

// Replay refuses a gated INCLUDE without an established Q01 v1 record, and
// an established record that is not a contract evaluation.
func TestC10Q01ReplayGuards(t *testing.T) {
	g := &GenState{GateAStarted: true, Phase: PhasePostflight}
	if err := legalClose(g, ClosedRecord{Outcome: OutcomeAccepted, OutcomeClass: ClassInclude}); err == nil {
		t.Fatal("a gated INCLUDE without Q01 was legal")
	}
	g.Quiescence = &QuiescenceRecord{Established: true, Contract: "arena.d9.q01.v0"}
	if err := legalClose(g, ClosedRecord{Outcome: OutcomeAccepted, OutcomeClass: ClassInclude}); err == nil {
		t.Fatal("a gated INCLUDE under another contract was legal")
	}
	g.Quiescence = &QuiescenceRecord{Established: true, Contract: q01.ContractV1, Outcome: q01.OutcomePass}
	if err := legalClose(g, ClosedRecord{Outcome: OutcomeAccepted, OutcomeClass: ClassInclude}); err != nil {
		t.Fatalf("an established Q01 INCLUDE was refused: %v", err)
	}
	h := &GenState{Phase: PhasePostflight}
	if err := legalClose(h, ClosedRecord{Outcome: OutcomeAccepted, OutcomeClass: ClassInclude}); err != nil {
		t.Fatalf("a healthy INCLUDE was refused: %v", err)
	}
}

// A sealed world that does not regenerate (here: the harness's synthetic
// bundle hash) is never judged: Q01 is not established, with a verdict.
func TestC10Q01UnverifiableWorldIsNotEstablished(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	d.d9.QuiescenceTolerances = q01Record(d)
	var seen []q01.Input
	d.d9.q01Evaluate = fixedQ01(q01.OutcomePass, &seen)
	_, err := d.runD9(0, nil)
	d.assertStop(err, "Q01", 2)
	g := d.state().Gen(2)
	if len(seen) != 0 || g.Quiescence.Established || !strings.Contains(strings.Join(g.Quiescence.Reasons, " "), "not the sealed world") {
		t.Fatalf("evaluations %d record %+v", len(seen), g.Quiescence)
	}
	if _, err := os.Stat(Q01VerdictPath(d.layout().PrivateDir(2))); err != nil {
		t.Fatalf("no verdict file: %v", err)
	}
}
