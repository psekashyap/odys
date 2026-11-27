package episodeharness_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
)

func checkPhase(t *testing.T, name string, rec *episodeharness.PhaseRecord, reason episodeharness.PhaseStopReason) {
	t.Helper()
	if rec == nil {
		t.Fatalf("%s: no phase record", name)
	}
	if rec.StopReason != reason {
		t.Fatalf("%s: stop reason %s want %s (%+v)", name, rec.StopReason, reason, rec)
	}
	if rec.Start.IsZero() || rec.End.Before(rec.Start) || rec.DurationNS != int64(rec.End.Sub(rec.Start)) {
		t.Fatalf("%s: timestamps %+v", name, rec)
	}
}

// Required tests 1, 11, 12, 17 and 18: a healthy control's SCIENTIFIC
// observation closes once its minimum stable evidence is observed, while
// the Brain-visible capture window stays the predeclared full window
// (F1-01); its baseline and observation phases are persisted with
// timestamps and machine reasons; and no effect or recovery phase is
// fabricated.
func TestAdaptiveHealthyControlClosesOnMinimumStableEvidence(t *testing.T) {
	r := newRig(t)
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.run(sc, "ep-adaptive-e1")
	archived(t, r, sc, res, err)

	if got := res.Window.End.Sub(res.Window.Start); got != sc.Plan.ObservationWindow {
		t.Fatalf("capture window %s, want the predeclared %s", got, sc.Plan.ObservationWindow)
	}
	p := res.Phases
	if p.PolicyVersion != episodeharness.PhasePolicyVersion || p.PolicyDigest != episodeharness.DefaultPhasePolicy.Digest() {
		t.Fatalf("policy identity %s/%s", p.PolicyVersion, p.PolicyDigest)
	}
	checkPhase(t, "baseline", p.Baseline, episodeharness.StopMinimumEvidenceAndStable)
	checkPhase(t, "observation", p.Observation, episodeharness.StopMinimumEvidenceAndStable)
	if got, min := time.Duration(p.Observation.DurationNS), episodeharness.DefaultPhasePolicy.HealthyMinObservation; got != min {
		t.Fatalf("scientific observation lasted %s, want the minimum stable evidence %s", got, min)
	}
	if !p.Observation.Start.Equal(res.Window.Start) || !p.Baseline.End.Before(res.Window.Start.Add(time.Nanosecond)) {
		t.Fatalf("phase instants disagree with the window: %+v %+v %+v", p.Baseline, p.Observation, res.Window)
	}
	if len(p.Faults) != 0 {
		t.Fatalf("a control fabricated fault phases: %+v", p.Faults)
	}
}

// Required test 3 (runner): a baseline that is never admitted fails closed
// at its hard timeout after bounded retries; nothing is archived.
func TestAdaptiveBaselineTimeoutFailsClosed(t *testing.T) {
	r := newRig(t)
	r.env.Fail = map[harnesstest.Stage]error{
		harnesstest.StageBaseline: fmt.Errorf("fake: %w: traces INCOMPLETE", episodeharness.ErrBaselineNotAdmitted),
	}
	r.phases = episodeharness.DefaultPhasePolicy
	r.phases.BaselineTimeout = time.Minute
	r.phases.BaselinePoll = 15 * time.Second
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.run(sc, "ep-adaptive-baseline-timeout")
	if !errors.Is(err, episodeharness.ErrBaselineNotAdmitted) || res.State != episode.EpisodeFailed || res.Finalized() {
		t.Fatalf("err=%v state=%s finalized=%v", err, res.State, res.Finalized())
	}
	checkPhase(t, "baseline", res.Phases.Baseline, episodeharness.StopEvidenceIncomplete)
	checks := 0
	for _, s := range r.env.Calls() {
		if s == harnesstest.StageBaseline {
			checks++
		}
	}
	if checks < 2 || checks > 6 || res.Phases.Baseline.Samples != checks {
		t.Fatalf("baseline checks=%d samples=%d, want a bounded retry (2..6)", checks, res.Phases.Baseline.Samples)
	}
	if res.Phases.Observation != nil {
		t.Fatal("an observation phase was recorded for a run that never observed")
	}

	// A non-admission error is not retried.
	r2 := newRig(t)
	r2.env.Fail = map[harnesstest.Stage]error{harnesstest.StageBaseline: errors.New("environment broke")}
	if _, err := r2.run(sc, "ep-adaptive-baseline-broken"); err == nil {
		t.Fatal("a broken baseline passed")
	}
	if n := len(r2.env.Calls()); n == 0 || r2.env.Calls()[n-1] != harnesstest.StageBaseline {
		t.Fatalf("calls %v", r2.env.Calls())
	}
}

// Required tests 4, 7, 11 and 12: a single fault's effect closes early once
// its effect criterion held for the consecutive checks after minimum
// evidence (before the planned TTL), and its recovery closes after the
// consecutive clean checks, before the recovery hard timeout; all instants
// and reasons are recorded.
// adaptiveScale slows the virtual clock for the one adaptive test that
// asserts phase durations. awaitCriterion closes a phase at the instant it
// wakes; a real scheduler overshoot at the final deadline wake is multiplied
// by the scale (61 ms real = 15 s virtual at x250), so recovery read as
// 1m15s outside [20s, 1m0s] under full-suite load (D9-004). x50 keeps the same
// virtual schedule with 5x the real-time tolerance.
const adaptiveScale = 50

func TestAdaptiveFaultEffectAndRecoveryCloseOnTheirCriteria(t *testing.T) {
	r := newRigAtScale(t, adaptiveScale, f2)
	sc := e2(t, f2)
	res, err := r.run(sc, "ep-adaptive-e2")
	archived(t, r, sc, res, err)

	if len(res.Phases.Faults) != 1 {
		t.Fatalf("fault phases %+v", res.Phases.Faults)
	}
	fp, policy := res.Phases.Faults[0], episodeharness.DefaultPhasePolicy
	checkPhase(t, "effect", fp.Effect, episodeharness.StopEffectEstablished)
	if fp.Effect.Criterion != string(episode.EffectObserved) || fp.Effect.Consecutive < policy.EffectConsecutive {
		t.Fatalf("effect %+v", fp.Effect)
	}
	ttl := sc.Plan.Faults[0].TTL
	if d := time.Duration(fp.Effect.DurationNS); d < policy.EffectMinEvidence || d >= ttl {
		t.Fatalf("effect lasted %s, want >= %s and < the planned TTL %s", d, policy.EffectMinEvidence, ttl)
	}
	checkPhase(t, "recovery", fp.Recovery, episodeharness.StopRecoveryEstablished)
	if fp.Recovery.Consecutive < policy.RecoveryConsecutive || fp.Recovery.Criterion != string(episode.RecoveryRecovered) {
		t.Fatalf("recovery %+v", fp.Recovery)
	}
	if d := time.Duration(fp.Recovery.DurationNS); d < policy.RecoveryMinEvidence || d > sc.Timing.RecoveryObservation {
		t.Fatalf("recovery lasted %s outside [%s, %s]", d, policy.RecoveryMinEvidence, sc.Timing.RecoveryObservation)
	}
	if fp.AppliedAt.IsZero() || !fp.ClearedAt.Equal(fp.Recovery.Start) || !fp.Effect.Start.Equal(fp.AppliedAt) {
		t.Fatalf("applied %s cleared %s effect %+v recovery %+v", fp.AppliedAt, fp.ClearedAt, fp.Effect, fp.Recovery)
	}
	checkPhase(t, "observation", res.Phases.Observation, episodeharness.StopFaultPhasesComplete)
	if !res.Phases.Observation.End.Before(res.Window.End) {
		t.Fatal("the scientific observation did not close before the plan's hard maximum")
	}
	if got := res.Window.End.Sub(res.Window.Start); got != sc.Plan.ObservationWindow {
		t.Fatalf("capture window %s, want the predeclared %s", got, sc.Plan.ObservationWindow)
	}
}

// Required test 9: a recovery that never meets its criterion ends at its
// hard timeout and keeps the existing RECOVERY_NOT_OBSERVED semantics.
func TestAdaptiveRecoveryTimeoutKeepsRecoveryIncompleteSemantics(t *testing.T) {
	r := newRig(t, f2)
	sc := e5(t, f2)
	res, err := r.run(sc, "ep-adaptive-e5")
	archived(t, r, sc, res, err)
	fp := res.Phases.Faults[0]
	checkPhase(t, "recovery", fp.Recovery, episodeharness.StopPhaseTimeout)
	if fp.Recovery.Criterion != string(episode.RecoveryNotObserved) {
		t.Fatalf("recovery criterion %s want %s", fp.Recovery.Criterion, episode.RecoveryNotObserved)
	}
	// A timing-edge scenario keeps its planned effect interval: no early
	// effect evaluation, and the phase ends at the planned deadline (here
	// the target's own clearing at it).
	if fp.Effect == nil || fp.Effect.Samples != 0 ||
		(fp.Effect.StopReason != episodeharness.StopPhaseTimeout && fp.Effect.StopReason != episodeharness.StopTargetCleared) {
		t.Fatalf("edge-scenario effect %+v", fp.Effect)
	}
}

// Required test 15: the archived BrainView carries none of the adaptive
// phase metadata (policy identity, stop reasons, phase verdicts).
func TestAdaptivePhaseMetadataNeverReachesTheBrainView(t *testing.T) {
	r := newRig(t, f2)
	sc := e2(t, f2)
	res, err := r.run(sc, "ep-adaptive-leak")
	archived(t, r, sc, res, err)
	brain, err := r.store.OpenBrain(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := brainview.Marshal(brain.BrainView())
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, forbidden := range []string{
		res.Phases.PolicyDigest, episodeharness.PhasePolicyVersion, "stop_reason", "policy_digest",
		string(episodeharness.StopEffectEstablished), string(episodeharness.StopRecoveryEstablished),
		string(episodeharness.StopFaultPhasesComplete), string(episodeharness.StopMinimumEvidenceAndStable),
		"EFFECT_ESTABLISHED", "RECOVERED", "applied_at", "cleared_at",
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("BrainView carries %q", forbidden)
		}
	}
}
