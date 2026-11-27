package productionrun

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// E2 + A3 BuildPilotSlotPlan/BindGateA: a pilot fault slot has no runnable
// plan until BindGateA binds the admitted Gate-A receipt and a predeclared
// rung. Without an admitted Gate-A the controller never plans the slot, and
// BindGateA refuses anything but an exact rung with a sha256 receipt.
func TestDay9A1P3BindGateAIsTheOnlyPathToAFaultPlan(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	_, err := d.runD9(0, nil) // P1 HEALTHY runs; P2 Gate-A NotExecuted: G01
	d.assertStop(err, "G01", 2)
	if len(d.entries(KindPlanned)) != 1 || d.entries(KindPlanned)[0].Sequence != 1 {
		t.Fatal("the fault slot was planned without an admitted Gate-A")
	}
	if _, err := os.Stat(filepath.Join(d.layout().EpisodeDir(2), "plan")); !os.IsNotExist(err) {
		t.Fatal("plan files exist for a fault slot without an admitted Gate-A")
	}
	er := d.state().Epochs[1]
	pp, err := d.controller(d.cfg(nil)).pilotPlan(2, 1, er.ScheduleSHA256)
	if err != nil {
		t.Fatal(err)
	}
	if !pp.AwaitingGateA() || pp.Plan != nil || pp.Fault == nil {
		t.Fatalf("pilot fault plan is runnable before Gate-A: %+v", pp)
	}
	rung := pp.Fault.TargetEligibilityRung
	receipt := strings.Repeat("e", 64)
	notRung := map[string]int64{}
	for k, v := range rung {
		notRung[k] = v + 1
	}
	for name, g := range map[string]production.GateAParameters{
		"not-a-rung":     {ReceiptSHA256: receipt, Params: notRung},
		"empty-params":   {ReceiptSHA256: receipt, Params: map[string]int64{}},
		"no-receipt-sha": {ReceiptSHA256: "not-a-digest", Params: rung},
	} {
		if _, err := pp.BindGateA(g); err == nil {
			t.Fatalf("BindGateA accepted %s", name)
		}
	}
	plan, err := pp.BindGateA(production.GateAParameters{ReceiptSHA256: receipt, Params: rung})
	if err != nil {
		t.Fatal(err)
	}
	cf := plan.Context.ControlledFault
	if cf == nil || cf.SealedParametersSHA256 != receipt || !sameParams(cf.Params, rung) {
		t.Fatalf("bound plan does not carry the Gate-A receipt and rung: %+v", cf)
	}
}

// A5 STOP-CLEANUP-SPEC section 6 (A1P2-P1-c): a mid-episode stop waits for
// verified world teardown before the slot closes; a world that never goes
// away adds H09 (PAUSE) to the stop, and a clean teardown adds nothing.
func TestDay9A1P3MidEpisodeStopWaitsForVerifiedCleanup(t *testing.T) {
	for name, leak := range map[string]bool{"teardown-verified": false, "world-stuck": true} {
		t.Run(name, func(t *testing.T) {
			d := newD9Harness(t, nil)
			d.guard.live = errors.New("synthetic: guard heartbeat lost")
			d.sim.Outcomes[1] = SimOutcome{LeakWorld: leak}
			_, err := d.runD9(0, nil)
			want := RuleID("B04")
			if leak {
				want = "H09" // unverifiable teardown is the recorded stop
			}
			s := d.assertStop(err, want, 1)
			if leak && !strings.Contains(s.Detail, "episode stopped by B04") {
				t.Fatalf("H09 does not name the interrupting stop: %s", s.Detail)
			}
			stops := d.entries(KindStop)
			var rec StopRecord
			if err := stops[len(stops)-1].Decode(&rec); err != nil {
				t.Fatal(err)
			}
			rules := map[RuleID]bool{}
			for _, x := range rec.All {
				rules[x.Rule] = true
			}
			if leak && !rules["H09"] {
				t.Fatalf("stuck world after a B04 stop not reported: %+v", rec.All)
			}
			if !leak && (rules["H08"] || rules["H09"]) {
				t.Fatalf("verified teardown reported as a cleanup failure: %+v", rec.All)
			}
			if c := d.closing(1); c.Outcome != OutcomeStopped || s.Class != ClassPause {
				t.Fatalf("closing %+v stop %+v", c, s)
			}
		})
	}
}

// arena-gate re-admits exactly the admitted slot Gate-A envelope: the
// controller writes it once with the admitted digest.
func TestDay9A1P3AdmittedEnvelopeIsWrittenForArenaGate(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	_, err := d.runD9(0, nil)
	d.assertStop(err, "Q01", 2)
	g := d.state().Gen(2)
	raw, err := os.ReadFile(GateAEnvelopePath(g.Planned.RunDir))
	if err != nil || hx2(raw) != g.GateA.ReceiptSHA256 {
		t.Fatalf("envelope: %v", err)
	}
	ctxRaw, err := os.ReadFile(filepath.Join(filepath.Dir(g.Planned.RunDir), "plan", "context.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ctx factory.CampaignContext
	if err := json.Unmarshal(ctxRaw, &ctx); err != nil || ctx.ControlledFault == nil || ctx.ControlledFault.SealedParametersSHA256 != g.GateA.ReceiptSHA256 {
		t.Fatalf("plan context does not pin the admitted envelope: %v %+v", err, ctx.ControlledFault)
	}
}

// A7-P2-F2: a clock jump past the slot bound between two polls, followed by
// the runner returning, is still B01: the budget is re-checked after the
// runner returned and before the close (never ACCEPTED/INCLUDE).
func TestDay9A1P3BudgetIsRecheckedAfterTheRunnerReturns(t *testing.T) {
	d := newD9Harness(t, nil)
	tight := preregisteredPilot(t, 1500, 1800, 300, 28800)
	d.d9.Pilot, d.s = tight, PilotView(tight)
	d.sim = NewSim(d.s, testRuntime, testCanary)
	d.sim.Pilot = &tight.Authority
	d.auth.ProductionAuthoritySHA256 = tight.SHA256
	d.raw, _ = json.Marshal(d.auth)
	d.sha = hx2(d.raw)
	clock := d.sim.Clock
	d.sim.Outcomes[1] = SimOutcome{OnRun: func() { <-clock.After(2000 * time.Second) }}
	_, err := d.runD9(0, nil)
	d.assertStop(err, "B01", 1)
	if c := d.closing(1); c.Outcome != OutcomeStopped || c.StopRule != "B01" {
		t.Fatalf("slot over its bound closed %+v", c)
	}
}

// A7-P2-F3: the evaluator-private tree is uploaded under a root disjoint
// from the training root (explicit, or the default
// "evaluator-private/<UploadPrefix>"); no object of a private tree is
// visible under a string-prefix listing of the training root. C10
// TRAIN-ROOT-LEAK-1: the sealed episode stage (archive with evaluator
// truth, plan, dataset manifest, Gate-A evidence) is evaluator-class too,
// so the training root receives no object at all.
func TestDay9A1P3PrivateUploadRootIsDisjoint(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		t.Run(map[bool]string{true: "explicit", false: "default"}[explicit], func(t *testing.T) { privateRootDisjoint(t, explicit) })
	}
}

func privateRootDisjoint(t *testing.T, explicit bool) {
	d := newD9Harness(t, []string{famLatency})
	if !explicit {
		d.d9.EvaluatorPrivatePrefix = ""
	}
	if _, err := d.runD9(0, nil); !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	trees := map[string]int{}
	for key := range d.store.objects {
		switch {
		case strings.HasPrefix(key, d.d9.UploadPrefix):
			t.Fatalf("object %s under the training root (no slot tree is model-facing)", key)
		case strings.HasPrefix(key, privatePrefix(d.d9)):
			rest := strings.TrimPrefix(key, privatePrefix(d.d9)+"/")
			// C12: campaign / [case /] P###### / episode id / tree / object.
			parts := strings.SplitN(rest, "/", 5)
			if len(parts) != 5 || (parts[3] != "episode" && parts[3] != "private") || !regexp.MustCompile(`^P[0-9]{6}$`).MatchString(parts[1]) ||
				!strings.HasPrefix(parts[2], "ep-") {
				t.Fatalf("private object %s is not <campaign>/<slot>/<episode>/{episode,private}/...", key)
			}
			parts = append(parts[:2:2], parts[3:]...)
			trees[parts[2]]++
			if parts[2] == "episode" && (strings.Contains(key, "experiment-truth") || strings.Contains(key, "external-dq")) {
				t.Fatalf("evaluator-private tree object %s under the episode tree", key)
			}
		default:
			t.Fatalf("object %s outside both roots", key)
		}
	}
	if trees["episode"] == 0 || trees["private"] == 0 {
		t.Fatalf("uploads: %v", trees)
	}
}
