package episodeharness_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// inflightTail wraps the fault's actuator: calls in flight across the
// removal are stamped at completion inside the tail, so any recovery read
// whose window starts before removal + tail sees them and reports
// RECOVERY_NOT_OBSERVED; a read over the anchored window is the inner one.
type inflightTail struct {
	fault.Actuator
	tail  time.Duration
	now   func() time.Time
	mu    sync.Mutex
	clean time.Time // removal + tail, set when the removal is observed
	dirty int       // tail-contaminated reads
	// brokenTail: every call a contaminated (tail) read exercises failed
	// (affected = exercised: a count a real actuator can report).
	brokenTail bool
	// preExercised > 0: the pre-removal read [removal - tail, removal)
	// exercised only this many calls (the fault held the rate down).
	preExercised int64
}

// ObserveActuation marks the removal the controller observes (the fault no
// longer applied, at its cleared instant): the tail starts there. A TTL /
// lease fault is removed without a Recover call, so this is the one place
// every recovery mode passes through.
func (a *inflightTail) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	st, ev, err := a.Actuator.ObserveActuation(ctx, h)
	if err == nil && st == episode.ActuationNotApplied {
		a.mu.Lock()
		if a.clean.IsZero() {
			at := ev.ClearedAt
			if at.IsZero() {
				at = a.now()
			}
			a.clean = at.Add(a.tail)
		}
		a.mu.Unlock()
	}

	return st, ev, err
}

func setObs(ev fault.Evidence, signal string, v int64) fault.Evidence {
	obs := []fault.Observation{}
	for _, o := range ev.Observations {
		if o.Signal != signal {
			obs = append(obs, o)
		}
	}
	ev.Observations = append(obs, fault.Observation{Signal: signal, Value: v, Unit: fault.UnitCount})

	return ev
}

func obsValue(ev fault.Evidence, signal string) int64 {
	for _, o := range ev.Observations {
		if o.Signal == signal {
			return o.Value
		}
	}

	return 0
}

func (a *inflightTail) VerifyRecovery(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error) {
	out, ev, err := a.Actuator.VerifyRecovery(ctx, h, w)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil || a.clean.IsZero() {
		return out, ev, err
	}
	removal := a.clean.Add(-a.tail)
	if !w.End.After(removal.Add(2 * time.Second)) {
		// the pre-removal read
		if a.preExercised > 0 {
			ev = setObs(ev, "exercised_ops", a.preExercised)
		}

		return out, ev, err
	}
	// A small allowance for the journal removal instant following the
	// observed clearance.
	if w.Start.Before(a.clean.Add(-2 * time.Second)) {
		a.dirty++
		if a.brokenTail {
			ev = setObs(ev, "delayed_ops", obsValue(ev, "exercised_ops"))
		}

		return episode.RecoveryNotObserved, ev, nil
	}

	return out, ev, err
}

func tailRig(t *testing.T, tail time.Duration) (*rig, *inflightTail) {
	t.Helper()
	clock := harnesstest.NewScaledClock(adaptiveScale)
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	var wrapped *inflightTail
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		a := r.New(aenv)
		if d.ID == f2 {
			d.Qualification = fault.Qualified
			wrapped = &inflightTail{Actuator: a, tail: tail, now: clock.Now}
			a = wrapped
		}
		if err := reg.Register(d, a); err != nil {
			t.Fatal(err)
		}
	}
	if err := actuator.RegisterUnverified(reg, aenv); err != nil {
		t.Fatal(err)
	}

	return newRigWith(t, clock, env, reg), wrapped
}

// review MAJOR-1: with in-flight calls stamped inside the tail, the
// controller's [removed, now) verdict is RECOVERY_NOT_OBSERVED; the label
// is decided over the anchored window the manifest records (RECOVERED, by
// a confirmation read over [removed + tail, now)), and the attribution read
// is exactly the tail and sees the contamination.
func TestB1TailAnchorLabelDecidedOverTheAnchoredWindow(t *testing.T) {
	defer episodeharness.EnableRecoveryAnchorForTest()()
	tail := 20 * time.Second
	sc := screenScenario(t, nil, &episodeharness.ExperimentRecoveryAnchor{Mode: episodeharness.RecoveryAnchorModeAfterRestoreTail, TailS: 20, MaxInflightS: 20, MaxInflightProvenance: "DECLARED"})
	p, _ := sc.ExperimentPhasePolicy()
	r, wrapped := tailRig(t, tail)
	r.phases = p
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := r.runner().Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-b1-tail-confirm", EpisodeSeed: episodeSeed})
	archived(t, r, sc, res, err)
	if len(res.Faults) != 1 || len(res.Phases.Faults) != 1 {
		t.Fatalf("faults %+v", res.Phases.Faults)
	}
	rep, fp := res.Faults[0], res.Phases.Faults[0]
	if wrapped.dirty == 0 || rep.Journal.Recovery != episode.RecoveryNotObserved {
		t.Fatalf("the controller's [removed, now) read was not contaminated: dirty %d journal %s", wrapped.dirty, rep.Journal.Recovery)
	}
	if fp.RecoveryAnchor != episodeharness.RecoveryAnchorAfterRestoreTail || !fp.Recovery.Start.Equal(fp.ClearedAt.Add(tail)) {
		t.Fatalf("anchor %s recovery %+v cleared %s", fp.RecoveryAnchor, fp.Recovery, fp.ClearedAt)
	}
	c := fp.RecoveryConfirmation
	if c == nil || !c.Confirmed || !c.WindowStart.Equal(fp.Recovery.Start) || c.Outcome != string(episode.RecoveryRecovered) {
		t.Fatalf("confirmation over the anchored window %+v", c)
	}
	if a := c.Attribution; a == nil || !a.WindowStart.Equal(rep.Journal.RemovedAt) || !a.WindowEnd.Equal(fp.Recovery.Start) || a.Outcome != string(episode.RecoveryNotObserved) {
		t.Fatalf("attribution (the tail) %+v", c.Attribution)
	}
	if fp.Recovery.Criterion != string(episode.RecoveryRecovered) || rep.Outcome.Recovery != episode.RecoveryRecovered {
		t.Fatalf("label %s / outcome %s: not decided over the anchored window", fp.Recovery.Criterion, rep.Outcome.Recovery)
	}
	if c.TailAffected == nil || c.InflightBound == nil || *c.TailAffected > *c.InflightBound || c.TailDecision == nil ||
		c.TailDecision.Verdict != episodeharness.TailInFlightOnly {
		t.Fatalf("in-flight bound %v / tail affected %v / decision %+v", c.InflightBound, c.TailAffected, c.TailDecision)
	}
}

// delta-2 R-1, a check that fires: the fault held the request rate down
// before the removal (1 call in the 20 s before it), and every call in the
// tail failed. More calls failed in the tail than could have been in flight
// at the removal (pre-removal rate x max_inflight_s = 1), so the label must
// stay RECOVERY_NOT_OBSERVED. Every count is one a real actuator reports
// (affected <= exercised).
func TestB1TailAnchorMoreFailuresThanInflightIsNotRecovered(t *testing.T) {
	defer episodeharness.EnableRecoveryAnchorForTest()()
	sc := screenScenario(t, nil, &episodeharness.ExperimentRecoveryAnchor{Mode: episodeharness.RecoveryAnchorModeAfterRestoreTail, TailS: 20, MaxInflightS: 20, MaxInflightProvenance: "DECLARED"})
	p, _ := sc.ExperimentPhasePolicy()
	r, wrapped := tailRig(t, 20*time.Second)
	wrapped.brokenTail, wrapped.preExercised = true, 1
	r.phases = p
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := r.runner().Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-b1-tail-broken", EpisodeSeed: episodeSeed})
	// (archived() requires RECOVERED; this case must not be.)
	if err != nil || !res.Finalized() || len(res.Faults) != 1 || len(res.Phases.Faults) != 1 {
		t.Fatalf("run: %v finalized %t", err, res.Finalized())
	}
	rep, fp := res.Faults[0], res.Phases.Faults[0]
	c := fp.RecoveryConfirmation
	if c == nil || c.TailAffected == nil || c.TailDecision == nil || c.PreRemoval == nil || *c.TailAffected <= 1 || c.TailDecision.Verdict == episodeharness.TailInFlightOnly {
		t.Fatalf("tail decision %+v", c)
	}
	if c.TailAffected != nil && c.Attribution != nil && *c.TailAffected > c.Attribution.Observations["exercised_ops"] {
		t.Fatal("the test injected an affected count no actuator can report")
	}
	if c.Confirmed || fp.Recovery.Criterion == string(episode.RecoveryRecovered) || rep.Outcome.Recovery == episode.RecoveryRecovered {
		t.Fatalf("more tail failures than calls in flight were labelled RECOVERED: confirmed %t criterion %s outcome %s",
			c.Confirmed, fp.Recovery.Criterion, rep.Outcome.Recovery)
	}
}

// Probe G3 (delta-2 R-1), closed by the delta-3 N-5 rule: at a steady
// request rate a target failing every call through the tail is NOT
// separable from "broken through the tail", so the tail is not excluded and
// the label stays RECOVERY_NOT_OBSERVED.
func TestB1TailAnchorBrokenTailAtSteadyRateIsNotRecovered(t *testing.T) {
	defer episodeharness.EnableRecoveryAnchorForTest()()
	sc := screenScenario(t, nil, &episodeharness.ExperimentRecoveryAnchor{Mode: episodeharness.RecoveryAnchorModeAfterRestoreTail, TailS: 10, MaxInflightS: 20, MaxInflightProvenance: "DECLARED"})
	p, _ := sc.ExperimentPhasePolicy()
	r, wrapped := tailRig(t, 10*time.Second)
	wrapped.brokenTail = true
	r.phases = p
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := r.runner().Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-b1-tail-steady", EpisodeSeed: episodeSeed})
	if err != nil || !res.Finalized() {
		t.Fatalf("run: %v", err)
	}
	fp := res.Phases.Faults[0]
	c := fp.RecoveryConfirmation
	if c == nil || c.TailDecision == nil || c.TailDecision.Verdict != episodeharness.TailNotSeparable || c.Confirmed ||
		fp.Recovery.Criterion == string(episode.RecoveryRecovered) {
		t.Fatalf("broken tail at a steady rate: %+v / %+v criterion %s", c, c.TailDecision, fp.Recovery.Criterion)
	}
}
