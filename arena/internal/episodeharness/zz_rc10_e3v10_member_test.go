package episodeharness_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Release candidate v10: the E3 F01-member compound (scenario version 10)
// and the byte-for-byte preservation of every released scenario identity.

// preservedPins renders the released scenario identities exactly as the pin
// generator did on the unmodified sources (factory-v2-deployment-autonomy
// a68233d, whose arena/internal is the pinned release c4328fd, and the E4 v9
// candidate 38ae10f gave identical bytes): version, plan ID, digest,
// schedule and timing of E2 v4/v5, E3 v4/v7, E4 v4 and DC-1 v6.
func preservedPins(t *testing.T) string {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 5000)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}
	c := harnesstest.Choice
	s := fmt.Sprintf("plan\t%+v\n", plan)
	add := func(name string, sc episodeharness.Scenario, err error) {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d, err := sc.Digest()
		if err != nil {
			t.Fatal(err)
		}
		s += fmt.Sprintf("%s\t%d\t%s\t%s\t%+v\t%+v\n", name, sc.Version, sc.Plan.ID, d, sc.Plan.Faults, sc.Timing)
	}
	for _, id := range []string{f1, f2, f3, f4, f5, f6} {
		sc, err := episodeharness.NewE2(c(id))
		add("E2/"+id, sc, err)
		v5, err := sc.WithFactoryLoadTraffic(plan)
		add("E2v5/"+id, v5, err)
	}
	for _, p := range [][2]string{{f3, f1}, {f3, f6}, {f5, f1}, {f2, f5}} {
		sc, err := episodeharness.NewE3(c(p[0]), c(p[1]))
		add("E3/"+p[0]+"+"+p[1], sc, err)
		if v7, err := sc.WithFactoryLoadTraffic(plan); err == nil {
			add("E3v7/"+p[0]+"+"+p[1], v7, err)
		}
	}
	for _, p := range [][2]string{{f3, f1}, {f2, f1}, {f4, f2}, {f5, f1}} {
		sc, err := episodeharness.NewE4(c(p[0]), c(p[1]))
		add("E4/"+p[0]+">"+p[1], sc, err)
	}
	dc1, err := episodeharness.NewDC1Factory(c(f2), c(f1), plan)
	add("DC1/"+f2+">"+f1, dc1, err)

	return s
}

// Requirement 3: E2 (v4, v5), E3 (v4, v7), E4 (v4) and DC-1 (v6) plan IDs,
// digests, schedules and timings are byte-for-byte the released ones.
func TestRC10PreservedScenarioPinsAreByteForByte(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "rc10_preserved_scenario_pins.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if got := preservedPins(t); got != string(want) {
		t.Fatalf("a released scenario identity moved:\n got:\n%s\nwant:\n%s", got, want)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(want)), "\n")[1:] {
		if f := strings.Split(l, "\t"); len(f) < 4 || (f[1] != "4" && f[1] != "5" && f[1] != "6" && f[1] != "7") {
			t.Fatalf("pin %q is not a released version", l)
		}
	}
}

func e3v10(t *testing.T, a, b string) episodeharness.Scenario {
	t.Helper()
	sc, err := episodeharness.NewE3IndependentF01Member(harnesstest.Choice(a), harnesstest.Choice(b))

	return mustScenario(t, sc, err)
}

// Version 10 is a distinct identity over NewE3's unchanged shape, schedule,
// traffic tier and timing.
func TestE3V10Identity(t *testing.T) {
	v4, v10 := e3(t, f5, f1), e3v10(t, f5, f1)
	d4, _ := v4.Digest()
	d10, _ := v10.Digest()
	if episodeharness.IndependentF01MemberVersion != 10 || v10.ID != episodeharness.E3 || v10.Version != episodeharness.IndependentF01MemberVersion ||
		!strings.HasPrefix(v10.Plan.ID, "scenario-E3-v10-") || v10.Plan.ID == v4.Plan.ID || d10 == d4 ||
		v10.Timing != episodeharness.DefaultTiming || v10.Plan.Traffic != v4.Plan.Traffic || v10.Plan.Relationship != episode.RelationshipIndependent {
		t.Fatalf("v10 identity %s v%d %s %s %+v %+v", v10.ID, v10.Version, v10.Plan.ID, d10, v10.Timing, v10.Plan.Traffic)
	}
	for i := range v4.Plan.Faults {
		if v4.Plan.Faults[i] != v10.Plan.Faults[i] {
			t.Fatalf("v10 schedule %+v differs from v4 %+v", v10.Plan.Faults, v4.Plan.Faults)
		}
	}
	for i := 0; i < 100; i++ {
		in := episodeharness.RunInput{EpisodeID: fmt.Sprintf("ep-e3v10-%016d", i), EpisodeSeed: int64(i*104729 + 1)}
		if a, b := episodeharness.OnsetShiftForTest(v4, in), episodeharness.OnsetShiftForTest(v10, in); a != b {
			t.Fatalf("run %d onset v4 %s v10 %s", i, a, b)
		}
	}
	if again := e3v10(t, f5, f1); again.Plan.ID != v10.Plan.ID {
		t.Fatal("v10 plan id not deterministic")
	}
}

// Only a second F-POD-CRASH member on its own service gets version 10;
// every override leaving the contract is refused.
func TestE3V10RefusesNonF01MemberAndOverrides(t *testing.T) {
	for _, p := range [][2]string{{f1, f3}, {f3, f2}, {f1, f1}, {f5, f6}} {
		if _, err := episodeharness.NewE3IndependentF01Member(harnesstest.Choice(p[0]), harnesstest.Choice(p[1])); err == nil {
			t.Errorf("v10 admitted %s+%s", p[0], p[1])
		}
	}
	same := harnesstest.Choice(f3)
	same.Target = evaluator.FaultTarget{Service: harnesstest.Choice(f1).Target.Service, ProviderKind: same.Target.ProviderKind, ProviderRef: same.Target.ProviderRef}
	if _, err := episodeharness.NewE3IndependentF01Member(same, harnesstest.Choice(f1)); err == nil {
		t.Error("v10 admitted two members on one service")
	}
	sc := e3v10(t, f5, f1)
	if _, err := sc.WithExperimentOptions(episodeharness.ExperimentOptions{}); err == nil {
		t.Error("v10 took experiment options")
	}
	if _, err := sc.WithFactoryLoadTraffic(episodeharness.LoadTraffic); err == nil {
		t.Error("v10 took a Factory-v4 overlay")
	}
	for name, mut := range map[string]func(*episodeharness.Scenario){
		"compound timing": func(s *episodeharness.Scenario) { s.Timing = episodeharness.CompoundTiming },
		"moved schedule": func(s *episodeharness.Scenario) {
			s.Plan.Faults = append([]episode.FaultSchedule(nil), s.Plan.Faults...)
			s.Plan.Faults[1].Offset += time.Second
		},
		"E4 shape": func(s *episodeharness.Scenario) { s.ID = episodeharness.E4 },
	} {
		bad := sc
		mut(&bad)
		if err := bad.Validate(); err == nil {
			t.Errorf("v10 with %s validated", name)
		}
	}
}

// e3ReplayRig registers F-POD-CRASH QUALIFIED (test-only) as a
// PodCrashReplay of tl over the real actuator and F-REDIS-LATENCY QUALIFIED,
// everything else as production registers it.
func e3ReplayRig(t *testing.T, tl harnesstest.PodCrashTimeline) (*rig, *harnesstest.PodCrashReplay) {
	t.Helper()
	clock := harnesstest.NewScaledClock(scale)
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	var replay *harnesstest.PodCrashReplay
	for _, x := range actuator.Registrations() {
		d := x.Descriptor()
		a := x.New(aenv)
		switch d.ID {
		case f1:
			d.Qualification = fault.Qualified
			replay = &harnesstest.PodCrashReplay{Inner: a.(harnesstest.Inner), Timeline: tl, Now: clock.Now}
			a = replay
		case f5:
			d.Qualification = fault.Qualified
		}
		if err := reg.Register(d, a); err != nil {
			t.Fatal(err)
		}
	}

	return newRigWith(t, clock, env, reg), replay
}

func memberAB(t *testing.T, res episodeharness.Result) (episodeharness.FaultPhases, episodeharness.FaultPhases, episodeharness.FaultReport, episodeharness.FaultReport) {
	t.Helper()
	if len(res.Phases.Faults) != 2 || res.Phases.Faults[0].FaultID != f5 || res.Phases.Faults[1].FaultID != f1 || len(res.Faults) != 2 {
		t.Fatalf("phases %+v faults %+v", res.Phases.Faults, res.Faults)
	}

	return res.Phases.Faults[0], res.Phases.Faults[1], res.Faults[0], res.Faults[1]
}

func failedCalls(tl harnesstest.PodCrashTimeline) int64 {
	var n int64
	for _, c := range tl.Calls {
		if c.Failed {
			n++
		}
	}

	return n
}

// The IC-2 mechanism (sealed ep-5e0001865e5e5e5e5e5e) on the sealed DEF-033
// pod-crash timeline: the replacement is Ready +1.874 s after the kill, the
// callers keep failing until +3.760 s. Under E3 v4 the overlapping F01
// member's recovery read starts at the clearance and counts those failures:
// RECOVERY_NOT_OBSERVED by construction. Under E3 v10 the member runs the
// C13 adaptive EFFECT phase, its EFFECT evidence keeps every failed call of
// the crash, its RECOVERY starts at the established effect's end (EFFECT_END)
// and the controller's RECOVERY_NOT_OBSERVED is upgraded only by the anchored
// confirmation; member a keeps its planned interval.
func TestE3V10F01MemberRecoversAfterItsEffect(t *testing.T) {
	tl := harnesstest.E3PodCrashTimeline()
	r4, _ := e3ReplayRig(t, tl)
	sc4 := e3(t, f5, f1)
	res4, err := r4.run(sc4, "ep-e3v10-ic2-v4-0001")
	if err != nil {
		t.Fatalf("v4: %v", err)
	}
	_, b4, _, rep4 := memberAB(t, res4)
	if rep4.Outcome.Recovery != episode.RecoveryNotObserved || b4.RecoveryAnchor != "" || b4.Effect.StopReason == episodeharness.StopEffectEstablished {
		t.Fatalf("v4 F01 member %+v %+v: the IC-2 defect is not reproduced", rep4.Outcome, b4)
	}

	r, _ := e3ReplayRig(t, tl)
	sc := e3v10(t, f5, f1)
	res, err := r.run(sc, "ep-e3v10-ic2-v10-0001")
	archived(t, r, sc, res, err)
	withinTimeline(t, sc, res)
	a, b, repA, repB := memberAB(t, res)
	policy := episodeharness.DefaultPhasePolicy
	checkPhase(t, "b effect", b.Effect, episodeharness.StopEffectEstablished)
	if b.Effect.Criterion != string(episode.EffectObserved) || time.Duration(b.Effect.DurationNS) < policy.EffectMinEvidence || !b.ClearedAt.Before(b.Effect.End) {
		t.Fatalf("b effect %+v cleared %s", b.Effect, b.ClearedAt)
	}
	// The crash's transient failed calls stay in b's EFFECT evidence.
	if st := effectStep(repB); st == nil || observation(st.Evidence, "crashed_path_ops") != failedCalls(tl) || repB.Outcome.Effect != episode.EffectObserved {
		t.Fatalf("b effect evidence %+v (want all %d failed calls), outcome %+v", st, failedCalls(tl), repB.Outcome)
	}
	if b.RecoveryAnchor != episodeharness.RecoveryAnchorEffectEnd || b.RecoveryMode != fault.ControllerReconcile || b.RecoveryDeferral != "" {
		t.Fatalf("b anchor %q mode %q deferral %q", b.RecoveryAnchor, b.RecoveryMode, b.RecoveryDeferral)
	}
	checkPhase(t, "b recovery", b.Recovery, episodeharness.StopRecoveryEstablished)
	if !b.Recovery.Start.Equal(b.Effect.End) || b.Recovery.Criterion != string(episode.RecoveryRecovered) ||
		time.Duration(b.Recovery.DurationNS) > sc.Timing.RecoveryObservation {
		t.Fatalf("b recovery %+v (effect end %s)", b.Recovery, b.Effect.End)
	}
	c := b.RecoveryConfirmation
	if repB.Journal.State != episode.FaultRecoveryVerified || repB.Journal.Recovery != episode.RecoveryNotObserved || repB.Outcome.Recovery != episode.RecoveryRecovered ||
		c == nil || !c.Confirmed || !c.WindowStart.Equal(b.Recovery.Start) || c.Attribution == nil ||
		!c.Attribution.WindowStart.Equal(b.ClearedAt.UTC()) || !c.Attribution.WindowEnd.Equal(b.Recovery.Start) || c.Attribution.Observations["crashed_path_ops"] == 0 {
		t.Fatalf("journal %s/%s outcome %+v confirmation %+v", repB.Journal.State, repB.Journal.Recovery, repB.Outcome, c)
	}
	// Member a: unchanged, planned interval, clearance anchor.
	if a.RecoveryAnchor != "" || a.Effect == nil || a.Effect.StopReason == episodeharness.StopEffectEstablished || a.RecoveryDeferral != "" ||
		repA.Outcome.Recovery != episode.RecoveryRecovered {
		t.Fatalf("member a %+v outcome %+v", a, repA.Outcome)
	}
	if res.Verdict.Validity != episode.Valid {
		t.Fatalf("verdict %+v", res.Verdict)
	}
}

// timeline returns the sealed timeline with every call at or after from
// rewritten: dropped (exercised_ops == 0) or failed (crashed_path_ops > 0).
func timeline(from time.Duration, drop bool) harnesstest.PodCrashTimeline {
	tl := harnesstest.E3PodCrashTimeline()
	var calls []harnesstest.ReplayCall
	for _, c := range tl.Calls {
		switch {
		case c.Offset < from:
			calls = append(calls, c)
		case !drop:
			calls = append(calls, harnesstest.ReplayCall{Offset: c.Offset, Failed: true})
		}
	}
	tl.Calls = calls

	return tl
}

// Negative: an incomplete recovery after the member's effect (no exercised
// call, or crashed-path failures through the recovery read) is never
// RECOVERED; neither is a crash the controller never reconciles; and
// premature recovery evidence (a clean stretch between the last transient
// failure and the effect end, before the path breaks again) cannot credit a
// recovery: the harness reads only from the established effect's end.
func TestE3V10IncompleteOrPrematureRecoveryIsNotRecovered(t *testing.T) {
	for name, tc := range map[string]struct {
		tl   harnesstest.PodCrashTimeline
		want episode.RecoveryOutcome
	}{
		"exercised_ops==0":              {timeline(4*time.Second, true), episode.RecoveryNotObserved},
		"crashed_path_ops>0":            {timeline(4*time.Second, false), episode.RecoveryNotObserved},
		"premature evidence before 60s": {timeline(60*time.Second, false), episode.RecoveryNotObserved},
		"never reconciled":              {harnesstest.E3PodCrashTimeline().Unreconciled(), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := e3ReplayRig(t, tc.tl)
			sc := e3v10(t, f5, f1)
			res, err := r.run(sc, "ep-e3v10-neg-"+strings.NewReplacer(" ", "-", "=", "e", ">", "g").Replace(name))
			if err != nil {
				t.Logf("run: %v (state %s)", err, res.State)
			}
			_, b, _, repB := memberAB(t, res)
			if repB.Outcome.Recovery == episode.RecoveryRecovered || (tc.want != "" && repB.Outcome.Recovery != tc.want) {
				t.Fatalf("outcome %+v, want %s (recovery %+v)", repB.Outcome, tc.want, b.Recovery)
			}
			if b.Recovery != nil && (b.Recovery.StopReason == episodeharness.StopRecoveryEstablished || b.Recovery.Criterion == string(episode.RecoveryRecovered)) {
				t.Fatalf("recovery %+v", b.Recovery)
			}
			if c := b.RecoveryConfirmation; c != nil && c.Confirmed {
				t.Fatalf("confirmed %+v", c)
			}
			if b.Recovery != nil && b.Effect != nil && b.Effect.StopReason == episodeharness.StopEffectEstablished &&
				(b.Recovery.Start.Before(b.Effect.End) || b.Recovery.Start.Sub(b.AppliedAt) < episodeharness.DefaultPhasePolicy.EffectMinEvidence) {
				t.Fatalf("recovery %+v opened before the effect end %s", b.Recovery, b.Effect.End)
			}
		})
	}
}

// STOP: a cancelled v10 run ends promptly with an error; nothing hangs.
func TestE3V10CancellationIsBounded(t *testing.T) {
	r, _ := e3ReplayRig(t, harnesstest.E3PodCrashTimeline())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute/scale)
	defer cancel()
	start := time.Now()
	if _, err := r.runner().Run(ctx, e3v10(t, f5, f1), episodeharness.RunInput{EpisodeID: "ep-e3v10-stop-0001", EpisodeSeed: episodeSeed}); err == nil {
		t.Fatal("a cancelled run succeeded")
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Fatalf("cancelled run took %s", d)
	}
}
