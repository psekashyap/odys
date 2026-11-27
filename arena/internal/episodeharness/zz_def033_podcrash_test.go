package episodeharness_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// DEF-033 (DIAGNOSTIC/UNQUALIFIED): self-clearing CONTROLLER_RECONCILE
// faults. The sealed E3-attempt-1 timeline (small_sparse/91000001,
// F-POD-CRASH svc-003) is replayed through the real runner and the real
// fault controller over the fake world.

// replayRig registers F-POD-CRASH QUALIFIED (test-only) as a PodCrashReplay
// of the given timeline over the real actuator, everything else as
// production registers it.
func replayRig(t *testing.T, tl harnesstest.PodCrashTimeline) (*rig, *harnesstest.PodCrashReplay) {
	t.Helper()
	clock := harnesstest.NewScaledClock(scale)
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	var replay *harnesstest.PodCrashReplay
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		a := r.New(aenv)
		if d.ID == f1 {
			d.Qualification = fault.Qualified
			inner, ok := a.(harnesstest.Inner)
			if !ok {
				t.Fatalf("%s is not a boundary actuator", f1)
			}
			replay = &harnesstest.PodCrashReplay{Inner: inner, Timeline: tl, Now: clock.Now}
			a = replay
		}
		if err := reg.Register(d, a); err != nil {
			t.Fatal(err)
		}
	}

	return newRigWith(t, clock, env, reg), replay
}

func onlyFault(t *testing.T, res episodeharness.Result) (episodeharness.FaultReport, episodeharness.FaultPhases) {
	t.Helper()
	if len(res.Faults) != 1 || len(res.Phases.Faults) != 1 {
		t.Fatalf("faults %+v phases %+v", res.Faults, res.Phases.Faults)
	}

	return res.Faults[0], res.Phases.Faults[0]
}

// The sealed E3 timeline: the controller clears the crash 1.874 s after
// application, callers keep failing until +3.760 s (16 failures after the
// clearance), then the workload is clean. The EFFECT phase is the observed
// impact window and closes on its unchanged criterion (>= 60 s minimum
// evidence, 2 consecutive OBSERVED); RECOVERY starts where it ended and gets
// its full RecoveryObservation; the controller clearance stays the fault's
// ground-truth ClearedAt; the reconcile is real (journal REMOVED then
// RECOVERY_VERIFIED); the scientific recovery is RECOVERED.
func TestDEF033SealedE3TimelineSeparatesEffectFromRecovery(t *testing.T) {
	tl := harnesstest.E3PodCrashTimeline()
	if tl.ClearedAfter != 1873769*time.Microsecond || len(tl.Calls) != 2171 {
		t.Fatalf("replay fixture drifted: cleared after %s, %d calls", tl.ClearedAfter, len(tl.Calls))
	}
	r, _ := replayRig(t, tl)
	sc := e2(t, f1)
	res, err := r.run(sc, "ep-def033-e3-replay")
	archived(t, r, sc, res, err)
	rep, fp := onlyFault(t, res)
	policy := episodeharness.DefaultPhasePolicy

	checkPhase(t, "effect", fp.Effect, episodeharness.StopEffectEstablished)
	if fp.Effect.Criterion != string(episode.EffectObserved) || fp.Effect.Consecutive < policy.EffectConsecutive ||
		time.Duration(fp.Effect.DurationNS) < policy.EffectMinEvidence || !fp.Effect.Start.Equal(fp.AppliedAt) {
		t.Fatalf("effect %+v (applied %s)", fp.Effect, fp.AppliedAt)
	}
	// Ground truth: the controller clearance, inside the effect phase.
	if fp.ClearedAt.IsZero() || !fp.ClearedAt.After(fp.AppliedAt) || !fp.ClearedAt.Before(fp.Effect.End) ||
		!fp.ClearedAt.Equal(rep.RemovedAt) || !fp.ClearedAt.Equal(rep.Journal.RemovedAt) {
		t.Fatalf("cleared %s applied %s removed %s/%s effect %+v", fp.ClearedAt, fp.AppliedAt, rep.RemovedAt, rep.Journal.RemovedAt, fp.Effect)
	}
	// The replay's zero is the runner's first actuation read, which comes
	// after its application instant: the clearance is the sealed offset
	// plus that (scaled-clock) gap.
	if d := fp.ClearedAt.Sub(fp.AppliedAt); d < tl.ClearedAfter || d > tl.ClearedAfter+time.Second {
		t.Fatalf("controller clearance %s after application, sealed %s", d, tl.ClearedAfter)
	}
	// The phase boundary: recovery starts where the effect ended.
	if fp.RecoveryAnchor != episodeharness.RecoveryAnchorEffectEnd || fp.RecoveryMode != fault.ControllerReconcile {
		t.Fatalf("anchor %q mode %q", fp.RecoveryAnchor, fp.RecoveryMode)
	}
	checkPhase(t, "recovery", fp.Recovery, episodeharness.StopRecoveryEstablished)
	if !fp.Recovery.Start.Equal(fp.Effect.End) || fp.Effect.End.After(fp.Recovery.Start) {
		t.Fatalf("recovery %+v does not start at the effect end %s", fp.Recovery, fp.Effect.End)
	}
	if fp.Recovery.Consecutive < policy.RecoveryConsecutive || fp.Recovery.Criterion != string(episode.RecoveryRecovered) ||
		time.Duration(fp.Recovery.DurationNS) < policy.RecoveryMinEvidence ||
		time.Duration(fp.Recovery.DurationNS) > sc.Timing.RecoveryObservation {
		t.Fatalf("recovery %+v", fp.Recovery)
	}
	// The reconcile is real and its operational verdict is untouched: the
	// controller verifies over [clearance, now), which still holds the 16
	// failures callers saw behind the Ready replacement, so it journals
	// RECOVERY_NOT_OBSERVED, as it did live.
	if rep.Journal.State != episode.FaultRecoveryVerified || rep.Journal.Recovery != episode.RecoveryNotObserved {
		t.Fatalf("journal %s/%s", rep.Journal.State, rep.Journal.Recovery)
	}
	if rep.Outcome.Effect != episode.EffectObserved || rep.Outcome.Recovery != episode.RecoveryRecovered ||
		rep.Outcome.Actuation != episode.ActuationApplied {
		t.Fatalf("scientific outcome %+v", rep.Outcome)
	}
	if res.Verdict.Validity != episode.Valid {
		t.Fatalf("verdict %+v", res.Verdict)
	}
	if !reflect.DeepEqual(rep.Lifecycle, fullPath) {
		t.Fatalf("lifecycle %v want %v", rep.Lifecycle, fullPath)
	}
	// The anchor is label-side only: it never reaches the BrainView.
	brain, err := r.store.OpenBrain(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := brainview.Marshal(brain.BrainView())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"recovery_anchor", episodeharness.RecoveryAnchorEffectEnd, "recovery_mode", "cleared_at"} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("BrainView carries %q", forbidden)
		}
	}
}

// A self-clearing pod crash the callers never noticed shows NO effect: the
// effect is not established, the recovery is not re-anchored (nothing
// overlaps: the effect ends at the clearance), and the outcome is
// NOT_OBSERVED, which admission refuses (EFFECT_NOT_OBSERVED).
func TestDEF033SelfClearingFaultWithoutEffectIsNotAnchored(t *testing.T) {
	r, _ := replayRig(t, harnesstest.E3PodCrashTimeline().WithoutFailures())
	sc := e2(t, f1)
	res, _ := r.run(sc, "ep-def033-no-effect")
	rep, fp := onlyFault(t, res)
	if fp.Effect == nil || fp.Effect.StopReason == episodeharness.StopEffectEstablished {
		t.Fatalf("an unaffected workload established an effect: %+v", fp.Effect)
	}
	if rep.Outcome.Effect == episode.EffectObserved {
		t.Fatalf("effect %s", rep.Outcome.Effect)
	}
	if fp.RecoveryAnchor != "" || fp.RecoveryMode != "" {
		t.Fatalf("recovery re-anchored without an established effect: %q %q", fp.RecoveryAnchor, fp.RecoveryMode)
	}
	if fp.Recovery != nil && (!fp.Recovery.Start.Equal(fp.ClearedAt) || fp.Effect.End.After(fp.Recovery.Start)) {
		t.Fatalf("effect %+v recovery %+v cleared %s", fp.Effect, fp.Recovery, fp.ClearedAt)
	}
	if rep.Outcome.Recovery == episode.RecoveryRecovered {
		t.Fatalf("recovery %s without an effect phase anchor", rep.Outcome.Recovery)
	}
}

// A pod crash whose controller never brings the replacement back must fail
// recovery: no removal, no recovery phase, no anchor, RECOVERY_FAILED by the
// controller's own recovery deadline.
func TestDEF033UnreconciledPodCrashFailsRecovery(t *testing.T) {
	r, _ := replayRig(t, harnesstest.E3PodCrashTimeline().Unreconciled())
	sc := e2(t, f1)
	res, _ := r.run(sc, "ep-def033-unreconciled")
	rep, fp := onlyFault(t, res)
	if rep.Journal.State != episode.FaultRecoveryFailed || !rep.Journal.RemovedAt.IsZero() {
		t.Fatalf("journal %s removed %s", rep.Journal.State, rep.Journal.RemovedAt)
	}
	if rep.Outcome.Recovery == episode.RecoveryRecovered || rep.Outcome.Recovery == episode.RecoveryNotObserved {
		t.Fatalf("an unreconciled crash recorded recovery %s", rep.Outcome.Recovery)
	}
	if fp.Recovery != nil || fp.RecoveryAnchor != "" || !fp.ClearedAt.IsZero() {
		t.Fatalf("recovery %+v anchor %q cleared %s", fp.Recovery, fp.RecoveryAnchor, fp.ClearedAt)
	}
	if res.Verdict.Validity == episode.Valid && res.Finalized() && rep.Outcome.Recovery == episode.RecoveryRecovered {
		t.Fatal("an unreconciled crash produced a recovered archive")
	}
}

// Every other actuator keeps the clearance anchor: a TTL fault's recovery
// starts exactly at its clearance and records no anchor or mode (F1-03 and
// the manifest invariants are unchanged for it).
func TestDEF033NonSelfClearingActuatorKeepsTheClearanceAnchor(t *testing.T) {
	for _, id := range []string{f2, f5} {
		r := newRig(t, id)
		sc := e2(t, id)
		res, err := r.run(sc, "ep-def033-ttl-"+id)
		archived(t, r, sc, res, err)
		rep, fp := onlyFault(t, res)
		if fp.RecoveryAnchor != "" || fp.RecoveryMode != "" || rep.RecoveryAnchor != "" {
			t.Fatalf("%s: anchor %q mode %q", id, fp.RecoveryAnchor, fp.RecoveryMode)
		}
		if fp.Recovery == nil || !fp.Recovery.Start.Equal(fp.ClearedAt) || fp.Effect.End.After(fp.Recovery.Start) {
			t.Fatalf("%s: effect %+v recovery %+v cleared %s", id, fp.Effect, fp.Recovery, fp.ClearedAt)
		}
		if rep.Outcome.Recovery != episode.RecoveryRecovered || rep.Journal.Recovery != episode.RecoveryRecovered {
			t.Fatalf("%s: outcome %+v journal %s", id, rep.Outcome, rep.Journal.Recovery)
		}
	}
}

// F1-03 is not relaxed by the anchor: when callers keep failing after the
// effect phase, the anchored recovery criterion never holds, the phase
// times out after its full RecoveryObservation, and the controller's
// RECOVERY_NOT_OBSERVED stands as the scientific outcome.
func TestDEF033AnchoredRecoveryIsNotUpgradedWithoutItsCriterion(t *testing.T) {
	tl := harnesstest.E3PodCrashTimeline()
	for i, c := range tl.Calls {
		if c.Offset >= tl.ClearedAfter && c.Offset < 150*time.Second {
			tl.Calls[i].Failed = true
		}
	}
	r, _ := replayRig(t, tl)
	sc := e2(t, f1)
	res, _ := r.run(sc, "ep-def033-lingering")
	rep, fp := onlyFault(t, res)
	checkPhase(t, "effect", fp.Effect, episodeharness.StopEffectEstablished)
	if fp.RecoveryAnchor != episodeharness.RecoveryAnchorEffectEnd || !fp.Recovery.Start.Equal(fp.Effect.End) {
		t.Fatalf("anchor %q recovery %+v effect %+v", fp.RecoveryAnchor, fp.Recovery, fp.Effect)
	}
	checkPhase(t, "recovery", fp.Recovery, episodeharness.StopPhaseTimeout)
	if d := time.Duration(fp.Recovery.DurationNS); d < sc.Timing.RecoveryObservation {
		t.Fatalf("anchored recovery observed %s, less than its full %s", d, sc.Timing.RecoveryObservation)
	}
	if rep.Outcome.Recovery != episode.RecoveryNotObserved || fp.Recovery.Criterion != string(episode.RecoveryNotObserved) {
		t.Fatalf("ADAPTIVE_TIMEOUT_UPGRADE_TO_SUCCESS: outcome %s criterion %s journal %s",
			rep.Outcome.Recovery, fp.Recovery.Criterion, rep.Journal.Recovery)
	}
}
