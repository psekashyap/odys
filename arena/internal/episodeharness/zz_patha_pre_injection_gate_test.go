package episodeharness_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Release candidate Path A: the run-level pre-injection screen gate
// (episodeharness.PreInjectionGate) through the real runner and the real
// fault controller over the fake world.

// f02Gate is the F02-MTA-1 floor screen (A 6.43, stress 1.25, guard v4
// internal ceiling 300 rps).
func f02Gate() episodeharness.PreInjectionGate {
	return episodeharness.PreInjectionGate{Screen: episodeharness.ExperimentScreen{
		Metric: episodeharness.ScreenMetric, Amplification: 6.43, Stress: 1.25, CeilingRPS: 300}}
}

// countingActuator counts every mutating call (Prepare, Inject and the
// boundary injection) its inner actuator would receive.
type countingActuator struct {
	harnesstest.Inner
	n *atomic.Int64
}

func (c countingActuator) Prepare(ctx context.Context, spec fault.FaultSpec, ph provider.Handle) (fault.FaultHandle, error) {
	c.n.Add(1)

	return c.Inner.Prepare(ctx, spec, ph)
}

func (c countingActuator) Inject(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, error) {
	c.n.Add(1)

	return c.Inner.Inject(ctx, h)
}

func (c countingActuator) InjectAtBoundary(ctx context.Context, h fault.FaultHandle) (fault.InjectionResult, error) {
	c.n.Add(1)

	return c.Inner.InjectAtBoundary(ctx, h)
}

// countingRig registers F1-F6 QUALIFIED (test-only), each wrapped so every
// actuator call that could mutate the world is counted.
func countingRig(t *testing.T) (*rig, *atomic.Int64) {
	t.Helper()
	clock := harnesstest.NewScaledClock(scale)
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	n := &atomic.Int64{}
	for _, x := range actuator.Registrations() {
		d := x.Descriptor()
		d.Qualification = fault.Qualified
		if err := reg.Register(d, countingActuator{Inner: x.New(aenv).(harnesstest.Inner), n: n}); err != nil {
			t.Fatal(err)
		}
	}

	return newRigWith(t, clock, env, reg), n
}

func probeOf(b float64, ok bool, err error) episodeharness.ScreenProbe {
	return func(context.Context, time.Time, time.Time) (float64, bool, error) { return b, ok, err }
}

// TestScreenGateRefusesBeforeInjection: a nil probe, an unobserved, NaN,
// infinite, negative or erroring baseline rate, and B x A x stress >=
// ceiling each give ErrScreenRefused with zero actuator calls and no
// journal record, the refusal recorded in Result.Screen. For the E4 v11
// compound the projection is B x A x K x stress: a baseline the single-F02
// screen would admit is refused once K applies, still before the cause.
func TestScreenGateRefusesBeforeInjection(t *testing.T) {
	g := f02Gate()
	boundary := 300 / (6.43 * 1.25) // 37.325... rps
	for name, tc := range map[string]struct {
		sc    episodeharness.Scenario
		gate  episodeharness.PreInjectionGate
		probe episodeharness.ScreenProbe
		cause string
	}{
		"nil probe":       {e2(t, f2), g, nil, "no screen probe"},
		"unobserved":      {e2(t, f2), g, probeOf(10, false, nil), "unobserved"},
		"NaN":             {e2(t, f2), g, probeOf(math.NaN(), true, nil), "unobserved"},
		"Inf":             {e2(t, f2), g, probeOf(math.Inf(1), true, nil), "unobserved"},
		"negative":        {e2(t, f2), g, probeOf(-1, true, nil), "unobserved"},
		"probe error":     {e2(t, f2), g, probeOf(0, false, errors.New("prometheus down")), "prometheus down"},
		"at the ceiling":  {e2(t, f2), g, probeOf(boundary+1e-9, true, nil), ""},
		"above ceiling":   {e2(t, f2), g, probeOf(40, true, nil), ""},
		"E4v11 K applies": {e4v11(t, f2, f1), episodeharness.PreInjectionGate{Screen: g.Screen, RetryBound: 3}, probeOf(15, true, nil), ""},
		"E4v11 nil probe": {e4v11(t, f2, f1), episodeharness.PreInjectionGate{Screen: g.Screen, RetryBound: 2}, nil, "no screen probe"},
	} {
		t.Run(name, func(t *testing.T) {
			r, n := countingRig(t)
			rn := r.runner()
			gate := tc.gate
			rn.PreInjectionGate, rn.Screen = &gate, tc.probe
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			res, err := rn.Run(ctx, tc.sc, episodeharness.RunInput{EpisodeID: "ep-patha-refused", EpisodeSeed: episodeSeed})
			if !errors.Is(err, episodeharness.ErrScreenRefused) {
				t.Fatalf("err %v", err)
			}
			if c := n.Load(); c != 0 {
				t.Fatalf("%d actuator calls before a screen refusal", c)
			}
			if recs := r.journalRecords(); len(recs) != 0 || len(res.Faults) != 0 {
				t.Fatalf("journal %v faults %+v after a screen refusal", recs, res.Faults)
			}
			s := res.Screen
			if s == nil || s.Verdict != episodeharness.ScreenRefused || s.RetryBound != gate.RetryBound || s.Amplification != 6.43 || s.Stress != 1.25 {
				t.Fatalf("screen record %+v", s)
			}
			if tc.cause != "" && !strings.Contains(s.UnavailableCause, tc.cause) {
				t.Fatalf("cause %q, want %q", s.UnavailableCause, tc.cause)
			}
			if tc.cause == "" && !(s.ProjectedRPS >= s.CeilingRPS) {
				t.Fatalf("refused at %g < %g", s.ProjectedRPS, s.CeilingRPS)
			}
			if name == "E4v11 K applies" && (15*6.43*1.25 >= 300 || math.Abs(s.ProjectedRPS-15*6.43*3*1.25) > 1e-9) {
				t.Fatalf("K projection %g", s.ProjectedRPS)
			}
		})
	}
}

// TestScreenGateRunKeepsTheScenarioIdentity is the runner half of
// TestF02ScreenGateKeepsOrdinaryE2: an admitted gate on the ordinary E2
// v4 F02 runs to a verified archive with the same scenario digest, onset
// shift and phase policy as the ungated run, and records SCREEN_ADMITTED.
func TestScreenGateRunKeepsTheScenarioIdentity(t *testing.T) {
	sc := e2(t, f2)
	plain := newRig(t, f2)
	resPlain, err := plain.run(sc, "ep-patha-plain")
	archived(t, plain, sc, resPlain, err)

	gated := newRig(t, f2)
	rn := gated.runner()
	g := f02Gate()
	rn.PreInjectionGate, rn.Screen = &g, probeOf(10, true, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := rn.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-patha-gated", EpisodeSeed: episodeSeed})
	archived(t, gated, sc, res, err)
	if res.Screen == nil || res.Screen.Verdict != episodeharness.ScreenAdmitted || res.Screen.ProjectedRPS != 10*6.43*1.25 || res.Screen.RetryBound != 0 {
		t.Fatalf("admitted gate %+v", res.Screen)
	}
	if resPlain.Screen != nil {
		t.Fatalf("ungated run recorded a screen %+v", resPlain.Screen)
	}
	if res.ScenarioDigest != resPlain.ScenarioDigest || res.Phases.PolicyDigest != resPlain.Phases.PolicyDigest ||
		res.Phases.PolicyVersion != episodeharness.PhasePolicyVersion {
		t.Fatalf("gated digest %s policy %s/%s, plain %s policy %s", res.ScenarioDigest, res.Phases.PolicyVersion, res.Phases.PolicyDigest,
			resPlain.ScenarioDigest, resPlain.Phases.PolicyDigest)
	}
	for _, id := range []string{"ep-patha-gated", "ep-patha-plain", "ep-patha-x"} {
		in := episodeharness.RunInput{EpisodeID: id, EpisodeSeed: episodeSeed}
		if episodeharness.OnsetShiftForTest(sc, in) != episodeharness.OnsetShiftForTest(e2(t, f2), in) {
			t.Fatal("onset draw moved")
		}
	}
	if sc.Version != episodeharness.Version || sc.Experiment != nil {
		t.Fatalf("E2 v%d experiment %+v", sc.Version, sc.Experiment)
	}
}

// TestScreenGateBoundsInTheRunner: the gate's own bounds and shapes, each
// refused by Run before anything is admitted or touched (no environment
// stage, no actuator call).
func TestScreenGateBoundsInTheRunner(t *testing.T) {
	g := f02Gate()
	with := func(mut func(*episodeharness.PreInjectionGate)) episodeharness.PreInjectionGate {
		x := g
		mut(&x)

		return x
	}
	v8 := screenScenario(t, &episodeharness.ExperimentScreen{Metric: episodeharness.ScreenMetric, Amplification: 6.43, Stress: 1.25, CeilingRPS: 300}, nil)
	for name, tc := range map[string]struct {
		sc   episodeharness.Scenario
		gate episodeharness.PreInjectionGate
	}{
		"bad metric":           {e2(t, f2), with(func(x *episodeharness.PreInjectionGate) { x.Screen.Metric = "external_http_rps" })},
		"A below 1":            {e2(t, f2), with(func(x *episodeharness.PreInjectionGate) { x.Screen.Amplification = 0.5 })},
		"A below the floor":    {e2(t, f2), with(func(x *episodeharness.PreInjectionGate) { x.Screen.Amplification = 6.42 })},
		"A NaN":                {e2(t, f2), with(func(x *episodeharness.PreInjectionGate) { x.Screen.Amplification = math.NaN() })},
		"stress below 1":       {e2(t, f2), with(func(x *episodeharness.PreInjectionGate) { x.Screen.Stress = 0.9 })},
		"stress below floor":   {e2(t, f2), with(func(x *episodeharness.PreInjectionGate) { x.Screen.Stress = 1.2 })},
		"ceiling above 300":    {e2(t, f2), with(func(x *episodeharness.PreInjectionGate) { x.Screen.CeilingRPS = 300.5 })},
		"ceiling zero":         {e2(t, f2), with(func(x *episodeharness.PreInjectionGate) { x.Screen.CeilingRPS = 0 })},
		"E2 with K":            {e2(t, f2), with(func(x *episodeharness.PreInjectionGate) { x.RetryBound = 2 })},
		"E2 non-F02":           {e2(t, f1), g},
		"E1":                   {e1(t), g},
		"E3":                   {e3(t, f2, f1), g},
		"E3v10":                {e3v10(t, f2, f1), g},
		"E4 v4":                {e4(t, f2, f1), with(func(x *episodeharness.PreInjectionGate) { x.RetryBound = 2 })},
		"E4v11 non-F02 cause":  {e4v11(t, f3, f1), with(func(x *episodeharness.PreInjectionGate) { x.RetryBound = 2 })},
		"E4v11 without K":      {e4v11(t, f2, f1), g},
		"E5":                   {e5(t, f2), g},
		"gate plus v8 options": {v8, g},
	} {
		t.Run(name, func(t *testing.T) {
			r, n := countingRig(t)
			rn := r.runner()
			gate := tc.gate
			rn.PreInjectionGate, rn.Screen = &gate, probeOf(1, true, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			res, err := rn.Run(ctx, tc.sc, episodeharness.RunInput{EpisodeID: "ep-patha-bounds", EpisodeSeed: episodeSeed})
			if !errors.Is(err, episodeharness.ErrScreenRefused) || !strings.Contains(err.Error(), "pre-injection gate") {
				t.Fatalf("err %v", err)
			}
			if n.Load() != 0 || len(r.env.Calls()) != 0 || len(r.journalRecords()) != 0 || res.Screen != nil {
				t.Fatalf("touched: actuator %d stages %v screen %+v", n.Load(), r.env.Calls(), res.Screen)
			}
		})
	}
	// The two admitted shapes pass the shape check.
	for _, sc := range []episodeharness.Scenario{e2(t, f2), e4v11(t, f2, f1)} {
		if _, err := episodeharness.GateShape(sc); err != nil {
			t.Fatalf("%s v%d: %v", sc.ID, sc.Version, err)
		}
	}
	if episodeharness.PreInjectionGateSchema != "arena.factory.pre-injection-screen.v1" ||
		episodeharness.GateAmplificationFloor != 6.43 || episodeharness.GateStressFloor != 1.25 || episodeharness.InternalCeilingRPS != 300 {
		t.Fatal("gate identity or floors moved")
	}
}

// TestFailureRetryBoundOnTheGeneratedWorlds: K over real generated
// small_sparse worlds is a whole number >= 1 for every service, never
// below the bound for the front door, and deterministic.
func TestFailureRetryBoundOnTheGeneratedWorlds(t *testing.T) {
	for _, seed := range []int64{47001, 8980238664066100059, 12345} {
		b, err := worldgen.Generate(worldgen.GenerationInput{Seed: seed, Regime: "small_sparse", GeneratorSHA: "day5",
			WorldSchemaVersion: "v1", GenerationConfigVersion: "v4", LoadProfile: worldgen.LoadProfileHealthyNormal})
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		for _, s := range b.World.Services {
			k, err := worldgen.FailureRetryBound(b.World, s.Name)
			if err != nil || k < 1 {
				t.Fatalf("seed %d %s: K %d %v", seed, s.Name, k, err)
			}
			again, _ := worldgen.FailureRetryBound(b.World, s.Name)
			if again != k {
				t.Fatal("K not deterministic")
			}
		}
	}
}
