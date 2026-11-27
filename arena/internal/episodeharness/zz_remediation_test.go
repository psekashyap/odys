package episodeharness_test

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

type remCall struct {
	action     remediation.Action
	ns, deploy string
	at         time.Time
}

// remExec is a fake remediation.Executor that records each call and the
// virtual instant it ran.
type remExec struct {
	mu    sync.Mutex
	now   func() time.Time
	calls []remCall
}

func (f *remExec) Run(_ context.Context, a remediation.Action, ns, d string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, remCall{a, ns, d, f.now()})

	return nil
}

func (f *remExec) all() []remCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]remCall(nil), f.calls...)
}

func runWithRemediation(t *testing.T, id string, mode *remediation.Mode, episodeID string) (episodeharness.Result, *remExec) {
	t.Helper()
	r := newRigAtScale(t, adaptiveScale, id)
	exec := &remExec{now: r.clock.Now}
	runner := r.runner()
	if mode != nil {
		c, err := remediation.NewController(*mode, exec)
		if err != nil {
			t.Fatal(err)
		}
		runner.Remediation = c
	}
	sc := e2(t, id)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := runner.Run(ctx, sc, episodeharness.RunInput{EpisodeID: episodeID, EpisodeSeed: episodeSeed})
	archived(t, r, sc, res, err)
	if len(res.Faults) != 1 || !reflect.DeepEqual(res.Faults[0].Lifecycle, fullPath) {
		t.Fatalf("restoration did not run to RECOVERY_VERIFIED: %+v", res.Faults)
	}

	return res, exec
}

func modePtr(m remediation.Mode) *remediation.Mode { return &m }

// Mode true: exactly the catalogue action runs, once, after the EFFECT
// phase closed on its full minimum-evidence + consecutive window and before
// the removal request; restoration still removes and verifies the fault.
func TestRemediationModeTrueRunsAfterEffectCloseBeforeRecovery(t *testing.T) {
	for _, tc := range []struct {
		id     string
		action remediation.Action
	}{
		{f2, remediation.ActionRestartWorkload},
		{f3, remediation.ActionRestartWorkload},
	} {
		t.Run(tc.id, func(t *testing.T) {
			res, exec := runWithRemediation(t, tc.id, modePtr(true), "ep-rem-true-"+map[string]string{f2: "f2", f3: "f3"}[tc.id])
			rep, policy := res.Faults[0], episodeharness.DefaultPhasePolicy
			calls := exec.all()
			want := harnessChoiceService(tc.id)
			if len(calls) != 1 || calls[0].action != tc.action || calls[0].ns != "arena-harnesstest" || calls[0].deploy != want {
				t.Fatalf("calls %+v", calls)
			}
			eff := rep.Effect
			if eff == nil || eff.StopReason != episodeharness.StopEffectEstablished || eff.Consecutive < policy.EffectConsecutive {
				t.Fatalf("effect %+v", eff)
			}
			minWindow := eff.Start.Add(policy.EffectMinEvidence + time.Duration(policy.EffectConsecutive-1)*policy.EffectPoll)
			at := calls[0].at
			if at.Before(eff.End) || at.Before(minWindow) {
				t.Fatalf("remediation at %s before the effect window closed (end %s, min %s)", at, eff.End, minWindow)
			}
			if rep.RecoveryRequestedAt.Before(at) {
				t.Fatalf("recovery requested %s before remediation %s", rep.RecoveryRequestedAt, at)
			}
			fr := rep.Remediation
			if fr == nil || fr.Outcome != remediation.OutcomeSucceeded || fr.Record == nil || fr.Record.RC != 0 ||
				fr.Decision.Reason != remediation.ReasonSelected || fr.Decision.Action != tc.action {
				t.Fatalf("remediation record %+v", fr)
			}
			var names []string
			for i, ev := range fr.Events {
				names = append(names, ev.Name)
				if i > 0 && ev.At.Before(fr.Events[i-1].At) {
					t.Fatalf("events out of order %+v", fr.Events)
				}
			}
			if !reflect.DeepEqual(names, []string{remediation.EventStarted, remediation.EventFinished, remediation.EventRecoveryRequested}) {
				t.Fatalf("events %v", names)
			}
			s := steps(rep)
			idx := map[string]int{}
			for i, n := range s {
				if _, ok := idx[n]; !ok {
					idx[n] = i
				}
			}
			if !(idx[actuator.StepObserveEffect] < idx[episodeharness.StepRemediationStarted] &&
				idx[episodeharness.StepRemediationStarted] < idx[episodeharness.StepRemediationFinished] &&
				idx[episodeharness.StepRemediationFinished] < idx[actuator.StepRecover]) {
				t.Fatalf("step order %v", s)
			}
			if r := res.Remediation; r == nil || r.Mode != true || r.CatalogueDigest != remediation.CatalogueDigest() ||
				r.CatalogueVersion != remediation.CatalogueVersion || len(r.Faults) != 1 {
				t.Fatalf("result report %+v", r)
			}
		})
	}
}

func harnessChoiceService(id string) string {
	return map[string]string{f2: "svc-cart", f3: "svc-front"}[id]
}

// Mode false never executes, records MODE_DISABLED_BRAIN_VALIDATION, and
// leaves the harness steps exactly as a run without a controller; no
// controller at all leaves the result without a remediation record.
func TestRemediationModeFalseAndAbsentAreInert(t *testing.T) {
	off, exec := runWithRemediation(t, f2, modePtr(false), "ep-rem-false")
	if calls := exec.all(); len(calls) != 0 {
		t.Fatalf("mode=false executed %+v", calls)
	}
	fr := off.Faults[0].Remediation
	if fr == nil || fr.Decision.Reason != remediation.ReasonModeDisabled || fr.Record != nil || len(fr.Events) != 0 ||
		fr.Outcome != remediation.OutcomeNoAction {
		t.Fatalf("mode=false record %+v", fr)
	}
	if off.Remediation == nil || off.Remediation.Mode != false {
		t.Fatalf("mode=false report %+v", off.Remediation)
	}
	none, _ := runWithRemediation(t, f2, nil, "ep-rem-none")
	if none.Remediation != nil || none.Faults[0].Remediation != nil {
		t.Fatalf("no controller recorded remediation: %+v", none.Remediation)
	}
	if a, b := steps(off.Faults[0]), steps(none.Faults[0]); !reflect.DeepEqual(a, b) {
		t.Fatalf("mode=false changed the steps: %v vs %v", a, b)
	}
}

// Actuators without a supported application remediation record
// NOT_SUPPORTED under mode true and execute nothing.
func TestRemediationUnsupportedActuatorRecordsNotSupported(t *testing.T) {
	for _, id := range []string{f4, f5} {
		res, exec := runWithRemediation(t, id, modePtr(true), "ep-rem-unsupported-"+map[string]string{f4: "f4", f5: "f5"}[id])
		if calls := exec.all(); len(calls) != 0 {
			t.Fatalf("%s executed %+v", id, calls)
		}
		fr := res.Faults[0].Remediation
		if fr == nil || fr.Decision.Reason != remediation.ReasonNotSupported || fr.Outcome != remediation.OutcomeNoAction {
			t.Fatalf("%s record %+v", id, fr)
		}
	}
}

// F-BAD-DEPLOY under mode true: rollout_undo on the bad-deployed workload,
// in the materialized world namespace, after the effect closed and before
// the removal request; the pinned-good-digest restoration still runs.
func TestRemediationBadDeployRunsRolloutUndo(t *testing.T) {
	res, exec := runWithRemediation(t, f6, modePtr(true), "ep-rem-baddeploy")
	rep := res.Faults[0]
	calls := exec.all()
	if len(calls) != 1 || calls[0] != (remCall{remediation.ActionRolloutUndo, "arena-harnesstest", "svc-front", calls[0].at}) {
		t.Fatalf("calls %+v (effect %+v)", calls, rep.Effect)
	}
	if calls[0].at.Before(rep.Effect.End) || rep.RecoveryRequestedAt.Before(calls[0].at) {
		t.Fatalf("rollout_undo at %s outside (effect end %s, recovery requested %s)", calls[0].at, rep.Effect.End, rep.RecoveryRequestedAt)
	}
	if fr := rep.Remediation; fr == nil || fr.Outcome != remediation.OutcomeSucceeded || fr.Decision.Action != remediation.ActionRolloutUndo || len(fr.Events) != 3 {
		t.Fatalf("record %+v", fr)
	}
}

// F-POD-CRASH under mode true: platform_self_heal is recorded and nothing
// is executed; Kubernetes' own restart and the restoration path stand.
func TestRemediationPodCrashRecordsPlatformSelfHeal(t *testing.T) {
	res, exec := runWithRemediation(t, f1, modePtr(true), "ep-rem-podcrash")
	if calls := exec.all(); len(calls) != 0 {
		t.Fatalf("pod crash executed %+v", calls)
	}
	fr := res.Faults[0].Remediation
	if fr == nil || fr.Decision.Action != remediation.ActionPlatformSelfHeal || fr.Decision.Reason != remediation.ReasonPlatformSelfHeal ||
		fr.Outcome != remediation.OutcomeNoAction || fr.Record != nil || len(fr.Events) != 0 {
		t.Fatalf("record %+v (effect %s)", fr, res.Faults[0].Outcome.Effect)
	}
}

// The remediation record reaches the archive's evaluator-side outcome only:
// the BrainView carries nothing of it, and without a controller the
// outcome has no remediation key at all.
func TestRemediationRecordIsEvaluatorSideOnly(t *testing.T) {
	for _, withController := range []bool{true, false} {
		r := newRigAtScale(t, adaptiveScale, f6)
		runner := r.runner()
		if withController {
			c, err := remediation.NewController(true, &remExec{now: r.clock.Now})
			if err != nil {
				t.Fatal(err)
			}
			runner.Remediation = c
		}
		sc := e2(t, f6)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		res, err := runner.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-rem-archive", EpisodeSeed: episodeSeed})
		cancel()
		archived(t, r, sc, res, err)
		ev, err := r.store.OpenEvaluator(res.EpisodeID)
		if err != nil {
			t.Fatal(err)
		}
		outcome := string(ev.OutcomeJSON())
		if has := strings.Contains(outcome, `"remediation":`) && strings.Contains(outcome, remediation.CatalogueDigest()) &&
			strings.Contains(outcome, string(remediation.ActionRolloutUndo)); has != withController {
			t.Fatalf("controller=%v: outcome %s", withController, outcome)
		}
		brain, err := r.store.OpenBrain(res.EpisodeID)
		if err != nil {
			t.Fatal(err)
		}
		bv := strings.ToLower(string(brain.BrainViewJSON()))
		for _, tok := range []string{"remediation", string(remediation.ActionRolloutUndo), strings.ToLower(remediation.EventStarted), remediation.CatalogueDigest()} {
			if strings.Contains(bv, tok) {
				t.Fatalf("BrainView carries %q", tok)
			}
		}
	}
}
