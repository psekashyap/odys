package episodeharness_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// E4 v11 (episodeharness.CausalChainVersion, release candidate v10): the
// deferred-recovery causal chain. Cause F-ERROR-RATE on svc-front, effect
// F-POD-CRASH on its direct callee svc-orders (the DC-2 shape), through the
// real runner and the real fault controller over the fake world.

// v4 E4 plan IDs and digests, computed from the unmodified release source
// (factory-v2-deployment-autonomy a68233d, arena/internal == c4328fd) before
// this change. They move only with episodeharness.Version: re-pinned for
// v12, the fixed Factory timing's 17 min window.
var e4V4Pins = []struct{ cause, effect, planID, digest string }{
	{f3, f1, "scenario-E4-v12-4616668ae95073b6", "sha256:4616668ae95073b6e3faeb4d0a11ae11421eb2cbd772167a6a395183ee8ed90a"},
	{f2, f1, "scenario-E4-v12-cebbce899f8473d8", "sha256:cebbce899f8473d8203a6e088fc634e5eb131cfa713dbb7d023d6f27e23d3270"},
	{f4, f2, "scenario-E4-v12-bfdbcf83c56eef05", "sha256:bfdbcf83c56eef057eb8d529aa41584ddb0bf99658b73ecb71df20b697d84602"},
}

func e4v11(t *testing.T, cause, effect string) episodeharness.Scenario {
	t.Helper()
	sc, err := episodeharness.NewE4DeferredEffectRecovery(harnesstest.Choice(cause), harnesstest.Choice(effect))

	return mustScenario(t, sc, err)
}

// The version-4 E4 plan ID and digest are byte-for-byte unchanged, and
// version 11 is a distinct identity over the same schedule.
func TestE4V11LeavesTheV4PlanIDAndDigestUnchanged(t *testing.T) {
	for _, p := range e4V4Pins {
		sc := e4(t, p.cause, p.effect)
		d, err := sc.Digest()
		if err != nil {
			t.Fatal(err)
		}
		if sc.Version != episodeharness.Version || sc.Plan.ID != p.planID || d != p.digest || sc.Timing != episodeharness.DefaultTiming {
			t.Fatalf("v4 E4 %s>%s moved: v%d %s %s %+v", p.cause, p.effect, sc.Version, sc.Plan.ID, d, sc.Timing)
		}
	}
	v4, v11 := e4(t, f3, f1), e4v11(t, f3, f1)
	d4, _ := v4.Digest()
	d11, _ := v11.Digest()
	if episodeharness.CausalChainVersion != 11 || v11.ID != episodeharness.E4 || v11.Version != episodeharness.CausalChainVersion ||
		!strings.HasPrefix(v11.Plan.ID, "scenario-E4-v11-") || v11.Plan.ID == v4.Plan.ID || d11 == d4 || v11.Timing != episodeharness.CompoundTiming {
		t.Fatalf("v11 identity %s v%d %s %s %+v", v11.ID, v11.Version, v11.Plan.ID, d11, v11.Timing)
	}
	for i := range v4.Plan.Faults {
		if v4.Plan.Faults[i] != v11.Plan.Faults[i] {
			t.Fatalf("v11 schedule %+v differs from v4 %+v", v11.Plan.Faults, v4.Plan.Faults)
		}
	}
	// Deterministic: the same bindings build the same v11 identity.
	if again := e4v11(t, f3, f1); again.Plan.ID != v11.Plan.ID {
		t.Fatalf("v11 plan id not deterministic: %s vs %s", again.Plan.ID, v11.Plan.ID)
	}
}

// The unreleased v9 candidate's version is retired: a scenario claiming it
// does not validate (it is not a known version).
func TestE4V11RetiresVersion9(t *testing.T) {
	if episodeharness.RetiredCausalChainVersion != 9 || episodeharness.RetiredCausalChainVersion == episodeharness.CausalChainVersion {
		t.Fatalf("retired %d, current %d", episodeharness.RetiredCausalChainVersion, episodeharness.CausalChainVersion)
	}
	sc := e4v11(t, f3, f1)
	sc.Version = episodeharness.RetiredCausalChainVersion
	if err := sc.Validate(); err == nil || !strings.Contains(err.Error(), "version 9") {
		t.Fatalf("a version-9 scenario validated: %v", err)
	}
	for _, v := range []int{9, 4, 13, 0, -1} {
		bad := e4(t, f3, f1)
		bad.Version = v
		if err := bad.Validate(); err == nil {
			t.Errorf("version %d validated", v)
		}
	}
}

// Only an F-POD-CRASH effect member gets version 11; any other effect, an
// F01 cause, and every override that would leave version 11's contract is
// refused.
func TestE4V11RefusesNonF01EffectAndForeignOverrides(t *testing.T) {
	for _, p := range [][2]string{{f3, f2}, {f1, f3}, {f4, f5}, {f1, f1}} {
		if _, err := episodeharness.NewE4DeferredEffectRecovery(harnesstest.Choice(p[0]), harnesstest.Choice(p[1])); err == nil {
			t.Errorf("v11 admitted %s>%s", p[0], p[1])
		}
	}
	sc := e4v11(t, f3, f1)
	if _, err := sc.WithExperimentOptions(episodeharness.ExperimentOptions{}); err == nil {
		t.Error("v11 took experiment options")
	}
	if _, err := sc.WithFactoryLoadTraffic(episodeharness.LoadTraffic); err == nil {
		t.Error("v11 took a Factory-v4 overlay")
	}
	bad := sc
	bad.Timing = episodeharness.DefaultTiming
	if err := bad.Validate(); err == nil {
		t.Error("v11 with the default timing validated")
	}
	bad = sc
	bad.Plan.Faults = append([]episode.FaultSchedule(nil), sc.Plan.Faults...)
	bad.Plan.Faults[1].TTL += time.Second
	if err := bad.Validate(); err == nil {
		t.Error("v11 with a moved effect schedule validated")
	}
	// The compound timing stays refused for a version-4 scenario.
	v4 := e4(t, f3, f1)
	v4.Timing = episodeharness.CompoundTiming
	if err := v4.Validate(); err == nil {
		t.Error("v4 E4 with the compound timing validated")
	}
}

// gatedCrash is the real F-POD-CRASH actuator over the fake provider whose
// recovery read answers from where its window lies relative to the cause's
// journal removal: pre for a window that starts while the cause is not yet
// removed, post for one that starts at or after that removal. Every
// harness/controller recovery window is recorded.
type gatedCrash struct {
	harnesstest.Inner
	causeRemoved func(context.Context) time.Time
	pre, post    verifyAnswer

	mu      sync.Mutex
	windows []fault.ObservationWindow
}

type verifyAnswer struct {
	outcome            episode.RecoveryOutcome
	exercised, crashed int64
}

func (g *gatedCrash) VerifyRecovery(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error) {
	_, ev, err := g.Inner.VerifyRecovery(ctx, h, w)
	if err != nil {
		return "", ev, err
	}
	g.mu.Lock()
	g.windows = append(g.windows, w)
	g.mu.Unlock()
	a := g.pre
	if r := g.causeRemoved(ctx); !r.IsZero() && !w.Start.Before(r) {
		a = g.post
	}
	ev.Observations = []fault.Observation{
		{Signal: "exercised_ops", Value: a.exercised, Unit: fault.UnitCount},
		{Signal: "crashed_path_ops", Value: a.crashed, Unit: fault.UnitCount},
		{Signal: "mutation_present", Value: 0, Unit: fault.UnitBool},
	}

	return a.outcome, ev, nil
}

func (g *gatedCrash) recorded() []fault.ObservationWindow {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]fault.ObservationWindow(nil), g.windows...)
}

var (
	recovered   = verifyAnswer{episode.RecoveryRecovered, 40, 0}
	noTraffic   = verifyAnswer{episode.RecoveryNotObserved, 0, 0}
	stillBroken = verifyAnswer{episode.RecoveryNotObserved, 40, 3}
)

// stuckCause is the cause whose target never reports its mutation expired:
// it is never removed, so its controller ends it RECOVERY_FAILED at its
// recovery deadline with no removal instant.
type stuckCause struct{ harnesstest.Inner }

func (s stuckCause) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	_, ev, err := s.Inner.ObserveActuation(ctx, h)
	ev.ClearedAt = time.Time{}

	return episode.ActuationApplied, ev, err
}

// unappliedCause is the cause whose target refuses the mutation: it ends
// ACTUATION_FAILED, never removed, never dated.
type unappliedCause struct{ harnesstest.Inner }

func (unappliedCause) Inject(context.Context, fault.FaultHandle) (episode.ActuationStatus, error) {
	return episode.ActuationNotApplied, nil
}

func (unappliedCause) InjectAtBoundary(context.Context, fault.FaultHandle) (fault.InjectionResult, error) {
	return fault.InjectionResult{Status: episode.ActuationNotApplied}, nil
}

func (u unappliedCause) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	_, ev, err := u.Inner.ObserveActuation(ctx, h)

	return episode.ActuationNotApplied, ev, err
}

// causalRig registers f3 (the cause, optionally wrapped) and f1 (the effect,
// wrapped) QUALIFIED (test-only) over the fake world.
func causalRig(t *testing.T, wrapCause func(harnesstest.Inner) fault.Actuator,
	wrapEffect func(harnesstest.Inner, *rig) fault.Actuator) *rig {
	t.Helper()
	clock := steppedClock(t)
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	r := newRigWith(t, clock, env, reg)
	for _, x := range actuator.Registrations() {
		d := x.Descriptor()
		a := x.New(aenv)
		switch d.ID {
		case f1:
			d.Qualification = fault.Qualified
			a = wrapEffect(a.(harnesstest.Inner), r)
		case f3:
			d.Qualification = fault.Qualified
			if wrapCause != nil {
				a = wrapCause(a.(harnesstest.Inner))
			}
		}
		if err := reg.Register(d, a); err != nil {
			t.Fatal(err)
		}
	}

	return r
}

// journalInstant reads one journal instant of fault id in the episode.
func journalInstant(r *rig, episodeID, id string, removed bool) func(context.Context) time.Time {
	return func(ctx context.Context) time.Time {
		rec, err := r.journal.Get(ctx, controlstate.Key{EpisodeID: episodeID, FaultID: id})
		if err != nil {
			return time.Time{}
		}
		if removed {
			return rec.RemovedAt
		}

		return rec.AppliedAt
	}
}

// runGated runs sc (cause f3, effect f1) with the effect actuator gated.
func runGated(t *testing.T, sc episodeharness.Scenario, episodeID string, pre, post verifyAnswer) (*rig, *gatedCrash, episodeharness.Result, error) {
	t.Helper()

	return runGatedWith(t, sc, episodeID, pre, post, nil)
}

func runGatedWith(t *testing.T, sc episodeharness.Scenario, episodeID string, pre, post verifyAnswer,
	wrapCause func(harnesstest.Inner) fault.Actuator) (*rig, *gatedCrash, episodeharness.Result, error) {
	t.Helper()
	var g *gatedCrash
	r := causalRig(t, wrapCause, func(in harnesstest.Inner, r *rig) fault.Actuator {
		g = &gatedCrash{Inner: in, pre: pre, post: post, causeRemoved: journalInstant(r, episodeID, f3, true)}

		return g
	})
	res, err := r.run(sc, episodeID)

	return r, g, res, err
}

func causeAndEffect(t *testing.T, res episodeharness.Result) (episodeharness.FaultPhases, episodeharness.FaultPhases, episodeharness.FaultReport) {
	t.Helper()
	if len(res.Phases.Faults) != 2 || res.Phases.Faults[0].FaultID != f3 || res.Phases.Faults[1].FaultID != f1 || len(res.Faults) != 2 {
		t.Fatalf("phases %+v faults %+v", res.Phases.Faults, res.Faults)
	}

	return res.Phases.Faults[0], res.Phases.Faults[1], res.Faults[1]
}

// withinTimeline: every phase of every fault ended inside the scenario's
// declared timeline (window + recovery grace + recovery observation from
// the observation start), the bound factory-run checks against max-run.
func withinTimeline(t *testing.T, sc episodeharness.Scenario, res episodeharness.Result) {
	t.Helper()
	end := res.Window.Start.Add(sc.Plan.ObservationWindow + sc.Timing.RecoveryGrace + sc.Timing.RecoveryObservation)
	for _, f := range res.Phases.Faults {
		for _, p := range []*episodeharness.PhaseRecord{f.Effect, f.Recovery} {
			if p != nil && p.End.After(end) {
				t.Fatalf("%s %s ends %s, after the timeline bound %s", f.FaultID, p.Phase, p.End, end)
			}
		}
	}
	for _, rep := range res.Faults {
		if !rep.Journal.LastProgressAt.IsZero() && rep.Journal.LastProgressAt.After(end) {
			t.Fatalf("%s journal progress %s after the timeline bound %s", rep.FaultID, rep.Journal.LastProgressAt, end)
		}
	}
}

// (a) The DC-2 failure mode: while the cause is active the effect's only
// caller exercises nothing on the crashed path (exercised_ops == 0); after
// the cause, the path is clean. Under v4 the F01 recovery read lies inside
// the cause: RECOVERY_NOT_OBSERVED (ep-5e0000b55e5e5e5e5e5e reproduced).
// Under v11 the read is deferred until the cause is removed and then runs
// on post-cause traffic only: RECOVERED, with the controller's own
// [removed, now) verdict unchanged (NOT_OBSERVED) and confirmed only by
// the anchored read over the post-cause window.
func TestE4V11DefersTheF01RecoveryReadUntilTheCauseIsRemoved(t *testing.T) {
	_, _, res4, err := runGated(t, e4(t, f3, f1), "ep-e4v11-defer-v4-0001", noTraffic, recovered)
	if err != nil {
		t.Fatalf("v4: %v", err)
	}
	if _, _, rep := causeAndEffect(t, res4); rep.Outcome.Recovery != episode.RecoveryNotObserved {
		t.Fatalf("v4 F01 outcome %+v: the defect is not reproduced", rep.Outcome)
	}

	sc := e4v11(t, f3, f1)
	r, g, res, err := runGated(t, sc, "ep-e4v11-defer-v11-0001", noTraffic, recovered)
	archived(t, r, sc, res, err)
	withinTimeline(t, sc, res)
	cause, eff, rep := causeAndEffect(t, res)
	if cause.ClearedAt.IsZero() || eff.Recovery == nil || eff.RecoveryDeferral != "" || cause.RecoveryDeferral != "" {
		t.Fatalf("cause %+v effect %+v", cause, eff)
	}
	// The member rule: the C13 adaptive EFFECT phase.
	if eff.Effect == nil || eff.Effect.StopReason != episodeharness.StopEffectEstablished {
		t.Fatalf("effect phase %+v", eff.Effect)
	}
	// The deferral: recovery starts exactly 20 s after the cause removal and
	// gets its full observation after it.
	if eff.RecoveryAnchor != episodeharness.RecoveryAnchorAfterCauseRemoval || eff.RecoveryMode != fault.ControllerReconcile ||
		!eff.Recovery.Start.Equal(cause.ClearedAt.Add(episodeharness.CausalChainPostCauseOffset).UTC()) {
		t.Fatalf("anchor %q mode %q recovery %+v cause cleared %s", eff.RecoveryAnchor, eff.RecoveryMode, eff.Recovery, cause.ClearedAt)
	}
	if !eff.ClearedAt.Before(cause.ClearedAt) || eff.Recovery.StopReason != episodeharness.StopRecoveryEstablished ||
		eff.Recovery.Criterion != string(episode.RecoveryRecovered) {
		t.Fatalf("effect cleared %s (cause %s) recovery %+v", eff.ClearedAt, cause.ClearedAt, eff.Recovery)
	}
	// Controller verdict untouched; the scientific recovery rests on the
	// anchored post-cause confirmation with its attribution read.
	c := eff.RecoveryConfirmation
	if rep.Journal.Recovery != episode.RecoveryNotObserved || rep.Outcome.Recovery != episode.RecoveryRecovered ||
		c == nil || !c.Confirmed || !c.WindowStart.Equal(eff.Recovery.Start) || c.Attribution == nil ||
		!c.Attribution.WindowStart.Equal(eff.ClearedAt.UTC()) || !c.Attribution.WindowEnd.Equal(eff.Recovery.Start) {
		t.Fatalf("journal %s outcome %+v confirmation %+v", rep.Journal.Recovery, rep.Outcome, c)
	}
	// No harness criterion read of the effect opened while the cause was
	// active: every read starting before the cause removal is the
	// controller's own [removed, now) or the attribution read.
	for _, w := range g.recorded() {
		if w.Start.Before(cause.ClearedAt) && !w.Start.Equal(eff.ClearedAt) {
			t.Fatalf("recovery read %+v opened while the cause was active (cause removed %s)", w, cause.ClearedAt)
		}
	}
	// Non-effect member unaffected: the cause keeps its plain path.
	if cause.RecoveryAnchor != "" || cause.Effect == nil || cause.Effect.StopReason == episodeharness.StopEffectEstablished ||
		res.Faults[0].Outcome.Recovery != episode.RecoveryRecovered {
		t.Fatalf("cause phases %+v outcome %+v", cause, res.Faults[0].Outcome)
	}
}

// Premature recovery evidence: every window that starts while the cause is
// active reads RECOVERED (so the controller's [removed, now) verdict is
// RECOVERED), but post-cause traffic shows nothing. It cannot produce
// RECOVERED: the scientific outcome is RECOVERY_NOT_OBSERVED.
func TestE4V11PrematureRecoveryEvidenceCannotRecover(t *testing.T) {
	_, _, res, err := runGated(t, e4v11(t, f3, f1), "ep-e4v11-premature-0001", recovered, noTraffic)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	cause, eff, rep := causeAndEffect(t, res)
	if rep.Journal.Recovery != episode.RecoveryRecovered {
		t.Fatalf("controller verdict %s: the premature evidence did not reach it", rep.Journal.Recovery)
	}
	if rep.Outcome.Recovery == episode.RecoveryRecovered || eff.Recovery == nil || eff.Recovery.StopReason == episodeharness.StopRecoveryEstablished ||
		eff.Recovery.Start.Before(cause.ClearedAt) {
		t.Fatalf("premature evidence recovered: outcome %+v recovery %+v (cause removed %s)", rep.Outcome, eff.Recovery, cause.ClearedAt)
	}
	if res.State != episode.EpisodeArchived {
		t.Fatalf("state %s", res.State)
	}
}

// Incomplete recovery after the cause (no exercised ops, or crashed-path
// failures) stays RECOVERY_NOT_OBSERVED.
func TestE4V11IncompletePostCauseRecoveryIsNotObserved(t *testing.T) {
	for name, post := range map[string]verifyAnswer{"exercised_ops==0": noTraffic, "crashed_path_ops>0": stillBroken} {
		t.Run(name, func(t *testing.T) {
			_, _, res, err := runGated(t, e4v11(t, f3, f1), "ep-e4v11-incomplete-"+strings.ReplaceAll(strings.ReplaceAll(name, "=", "e"), ">", "g"), noTraffic, post)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			_, eff, rep := causeAndEffect(t, res)
			if rep.Outcome.Recovery != episode.RecoveryNotObserved || eff.Recovery == nil || eff.Recovery.StopReason != episodeharness.StopPhaseTimeout ||
				eff.RecoveryAnchor != episodeharness.RecoveryAnchorAfterCauseRemoval || eff.Recovery.Criterion == string(episode.RecoveryRecovered) {
				t.Fatalf("outcome %+v recovery %+v anchor %q", rep.Outcome, eff.Recovery, eff.RecoveryAnchor)
			}
			if c := eff.RecoveryConfirmation; c != nil && c.Confirmed {
				t.Fatalf("confirmed %+v", c)
			}
		})
	}
}

// review E4V9 MINOR-1 / MINOR-2: awaitCauseRemoval returns ok=false, through
// the real runner and controller, for both of its fail-closed paths:
//
//   - "bound passed": the cause's target never reports its mutation
//     expired, so it is still not removed at the effect's bound (it ends
//     RECOVERY_FAILED later, at its own recovery deadline);
//   - "zero RemovedAt": the cause was never applied (ACTUATION_FAILED), so
//     its removal is not dated.
//
// Every recovery read would answer RECOVERED (pre = post = recovered). The
// effect's RECOVERY phase closes PHASE_TIMEOUT with no harness read, the
// reason DEFERRED_CAUSE_NOT_REMOVED survives into the record, and the
// scientific outcome is never RECOVERED.
func TestE4V11CauseNotRemovedIsPhaseTimeoutNeverRecovered(t *testing.T) {
	for name, wrap := range map[string]func(harnesstest.Inner) fault.Actuator{
		"bound passed":   func(in harnesstest.Inner) fault.Actuator { return stuckCause{in} },
		"zero RemovedAt": func(in harnesstest.Inner) fault.Actuator { return unappliedCause{in} },
	} {
		t.Run(name, func(t *testing.T) {
			sc := e4v11(t, f3, f1)
			_, g, res, err := runGatedWith(t, sc, "ep-e4v11-failclosed-"+strings.ReplaceAll(name, " ", "-"), recovered, recovered, wrap)
			if err != nil && !errors.Is(err, episodeharness.ErrRunner) {
				t.Logf("run: %v (state %s)", err, res.State)
			}
			cause, eff, rep := causeAndEffect(t, res)
			if !cause.ClearedAt.IsZero() {
				t.Fatalf("the cause was removed at %s", cause.ClearedAt)
			}
			r := eff.Recovery
			if r == nil || r.StopReason != episodeharness.StopPhaseTimeout || r.Samples != 0 || r.Criterion == string(episode.RecoveryRecovered) {
				t.Fatalf("effect recovery %+v", r)
			}
			if eff.RecoveryDeferral != episodeharness.CriterionCauseNotRemoved || cause.RecoveryDeferral != "" {
				t.Fatalf("deferral reason lost: effect %q cause %q", eff.RecoveryDeferral, cause.RecoveryDeferral)
			}
			if rep.Outcome.Recovery == episode.RecoveryRecovered || eff.RecoveryAnchor == episodeharness.RecoveryAnchorAfterCauseRemoval || eff.RecoveryConfirmation != nil {
				t.Fatalf("outcome %+v anchor %q confirmation %+v", rep.Outcome, eff.RecoveryAnchor, eff.RecoveryConfirmation)
			}
			// No harness read: the only recovery reads are the controller's
			// own [removed, now).
			for _, w := range g.recorded() {
				if !w.Start.Equal(eff.ClearedAt) {
					t.Fatalf("a recovery read %+v was taken (effect cleared %s)", w, eff.ClearedAt)
				}
			}
			if name == "bound passed" {
				// The wait lasted to the bound: the cause's planned end plus
				// the recovery observation.
				bound := res.Window.Start.Add(sc.Plan.Faults[0].Offset + sc.Plan.Faults[0].TTL + sc.Timing.RecoveryObservation)
				if r.End.Before(bound.Add(-5 * time.Second)) {
					t.Fatalf("the deferral closed at %s, before its bound %s", r.End, bound)
				}
			}
		})
	}
}

// Schedule, deadlines and budget: the v11 onset range is v4's, the shifted
// schedule is deterministic per run identity, the post-cause read always
// ends inside the observation window, every journal deadline is bounded by
// the compound grace, and the run stays inside its declared timeline.
func TestE4V11ScheduleIsDeterministicAndBounded(t *testing.T) {
	v4, v11 := e4(t, f3, f1), e4v11(t, f3, f1)
	for i := 0; i < 300; i++ {
		in := episodeharness.RunInput{EpisodeID: fmt.Sprintf("ep-e4v11-%016d", i), EpisodeSeed: int64(i*7919 + 3)}
		s4, s11 := episodeharness.OnsetShiftForTest(v4, in), episodeharness.OnsetShiftForTest(v11, in)
		if s4 != s11 || s11 < 0 || s11 > time.Minute || s11 != episodeharness.OnsetShiftForTest(v11, in) {
			t.Fatalf("run %d shift v4 %s v11 %s", i, s4, s11)
		}
		causeEnd := v11.Plan.Faults[0].Offset + v11.Plan.Faults[0].TTL + s11
		if end := causeEnd + episodeharness.CausalChainPostCauseOffset + v11.Timing.RecoveryObservation; end > v11.Plan.ObservationWindow {
			t.Fatalf("run %d post-cause read ends %s after the window", i, end)
		}
	}
	rg, _, res, err := runGated(t, v11, "ep-e4v11-bounds-0001", noTraffic, recovered)
	if err != nil {
		t.Fatal(err)
	}
	withinTimeline(t, v11, res)
	for _, rep := range res.Faults {
		if g := rep.Journal.RecoveryDeadline.Sub(rep.Journal.Deadline); g != episodeharness.CompoundTiming.RecoveryGrace {
			t.Fatalf("%s journal grace %s", rep.FaultID, g)
		}
		if rep.Journal.LastProgressAt.After(rep.Journal.RecoveryDeadline) {
			t.Fatalf("%s verified at %s after its recovery deadline %s", rep.FaultID, rep.Journal.LastProgressAt, rep.Journal.RecoveryDeadline)
		}
	}
	// The episode's environment stages are exactly a faulted episode's: the
	// deferral adds none, and cleanup stays the separate RunEnvelope (it is
	// not part of the episode, runner_test.go).
	want := []harnesstest.Stage{harnesstest.StageMaterialize, harnesstest.StageDeploy, harnesstest.StageWarm,
		harnesstest.StageBaseline, harnesstest.StageTraffic, harnesstest.StageCollect}
	if got := rg.env.Calls(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("environment stages %v, want %v", got, want)
	}
}

// STOP: a cancelled run while the effect waits for the cause ends promptly
// with the context error. (TestAwaitCauseRemovalReturnsCtxErrPromptly
// proves the wait itself returns ctx.Err() from inside it.)
func TestE4V11DeferralHonoursCancellation(t *testing.T) {
	r := causalRig(t, func(in harnesstest.Inner) fault.Actuator { return stuckCause{in} },
		func(in harnesstest.Inner, _ *rig) fault.Actuator { return in })
	// 8.5 virtual minutes: the effect is deferred (its recovery waits for a
	// cause that is never removed, up to its 9 min bound).
	ctx, cancel := r.cancelAt(8*time.Minute + 30*time.Second)
	defer cancel()
	start := time.Now()
	_, err := r.runner().Run(ctx, e4v11(t, f3, f1), episodeharness.RunInput{EpisodeID: "ep-e4v11-stop-0001", EpisodeSeed: episodeSeed})
	if err == nil {
		t.Fatal("a cancelled run succeeded")
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Fatalf("cancelled run took %s", d)
	}
}

// suppressedCrash is the real F-POD-CRASH actuator whose callers are
// modelled explicitly: the crash's own failed calls at failuresAt after its
// application, no call at all while the cause is active (the cause
// suppresses the effect's only caller), and one clean call per second after
// the cause's removal. Effect and recovery reads count exactly those calls.
type suppressedCrash struct {
	harnesstest.Inner
	applied, causeRemoved func(context.Context) time.Time
	failuresAt            []time.Duration
}

func (s *suppressedCrash) sample(ctx context.Context, w fault.ObservationWindow) (exercised, affected int64) {
	if a := s.applied(ctx); !a.IsZero() {
		for _, d := range s.failuresAt {
			if at := a.Add(d); !at.Before(w.Start) && at.Before(w.End) {
				exercised++
				affected++
			}
		}
	}
	if r := s.causeRemoved(ctx); !r.IsZero() {
		from := w.Start
		if r.After(from) {
			from = r
		}
		if w.End.After(from) {
			exercised += int64(w.End.Sub(from) / time.Second)
		}
	}

	return exercised, affected
}

func (s *suppressedCrash) ObserveEffect(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.EffectStatus, fault.Evidence, error) {
	_, ev, err := s.Inner.ObserveEffect(ctx, h, w)
	if err != nil {
		return "", ev, err
	}
	ex, af := s.sample(ctx, w)
	ev.Observations = []fault.Observation{{Signal: "exercised_ops", Value: ex, Unit: fault.UnitCount}, {Signal: "crashed_path_ops", Value: af, Unit: fault.UnitCount}}
	if af > 0 {
		return episode.EffectObserved, ev, nil
	}

	return episode.EffectNotObserved, ev, nil
}

func (s *suppressedCrash) VerifyRecovery(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error) {
	_, ev, err := s.Inner.VerifyRecovery(ctx, h, w)
	if err != nil {
		return "", ev, err
	}
	var present int64
	for _, o := range ev.Observations {
		if o.Signal == "mutation_present" {
			present = o.Value
		}
	}
	ex, af := s.sample(ctx, w)
	ev.Observations = []fault.Observation{{Signal: "exercised_ops", Value: ex, Unit: fault.UnitCount},
		{Signal: "crashed_path_ops", Value: af, Unit: fault.UnitCount}, {Signal: "mutation_present", Value: present, Unit: fault.UnitBool}}
	if present == 0 && ex > 0 && af == 0 {
		return episode.RecoveryRecovered, ev, nil
	}

	return episode.RecoveryNotObserved, ev, nil
}

func observation(ev *fault.Evidence, signal string) int64 {
	if ev == nil {
		return -1
	}
	for _, o := range ev.Observations {
		if o.Signal == signal {
			return o.Value
		}
	}

	return -1
}

func effectStep(rep episodeharness.FaultReport) *episodeharness.Step {
	for i := range rep.Steps {
		if rep.Steps[i].Name == actuator.StepObserveEffect {
			return &rep.Steps[i]
		}
	}

	return nil
}

// review E4V9 MINOR-6, decided: v11 keeps the C13 adaptive EFFECT phase for
// its effect member, and a cause that suppresses the effect's only caller
// never makes the effect UNVERIFIABLE:
//
//   - partial suppression (the IC-2 shape: three failed calls in +3..13 s of
//     the crash, then nothing while the cause is active): the effect is
//     established, OBSERVED, and the three failed calls are in its EFFECT
//     evidence; the recovery is read post-cause and RECOVERED;
//   - full suppression (no call at all while the cause is active): the
//     effect is honestly NOT_OBSERVED, not UNVERIFIABLE; the recovery is
//     still deferred and read post-cause.
func TestE4V11CauseSuppressedCallerKeepsAnHonestEffect(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failures []time.Duration
		effect   episode.EffectStatus
		affected int64
	}{
		{"partial", []time.Duration{3 * time.Second, 6 * time.Second, 13 * time.Second}, episode.EffectObserved, 3},
		{"full", nil, episode.EffectNotObserved, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "ep-e4v11-suppressed-" + tc.name
			r := causalRig(t, nil, func(in harnesstest.Inner, r *rig) fault.Actuator {
				return &suppressedCrash{Inner: in, applied: journalInstant(r, id, f1, false), causeRemoved: journalInstant(r, id, f3, true), failuresAt: tc.failures}
			})
			sc := e4v11(t, f3, f1)
			res, err := r.run(sc, id)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			cause, eff, rep := causeAndEffect(t, res)
			if rep.Outcome.Effect != tc.effect || rep.Outcome.Effect == episode.EffectUnverifiable {
				t.Fatalf("effect outcome %+v, want %s", rep.Outcome, tc.effect)
			}
			st := effectStep(rep)
			if st == nil || observation(st.Evidence, "crashed_path_ops") != tc.affected {
				t.Fatalf("effect evidence %+v %+v, want %d affected calls", st, st.Evidence, tc.affected)
			}
			if tc.effect == episode.EffectObserved && (eff.Effect.StopReason != episodeharness.StopEffectEstablished || eff.Effect.Criterion != string(episode.EffectObserved)) {
				t.Fatalf("effect phase %+v", eff.Effect)
			}
			if tc.effect == episode.EffectNotObserved && eff.Effect.StopReason == episodeharness.StopEffectEstablished {
				t.Fatalf("an unobserved effect was established: %+v", eff.Effect)
			}
			if eff.RecoveryAnchor != episodeharness.RecoveryAnchorAfterCauseRemoval || eff.Recovery == nil ||
				!eff.Recovery.Start.Equal(cause.ClearedAt.Add(episodeharness.CausalChainPostCauseOffset).UTC()) {
				t.Fatalf("recovery %+v anchor %q cause cleared %s", eff.Recovery, eff.RecoveryAnchor, cause.ClearedAt)
			}
			if rep.Outcome.Recovery != episode.RecoveryRecovered {
				t.Fatalf("post-cause recovery outcome %+v", rep.Outcome)
			}
		})
	}
}
