package liveenv

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// profileSession is a fake world deployed for a Factory-v4 load-profile
// episode: its generator runs traffic as reported.
type profileSession struct {
	*fakeSession
	traffic liveworld.EpisodeTraffic
}

func (p profileSession) Traffic() liveworld.EpisodeTraffic { return p.traffic }
func (p profileSession) EffectiveRequestsPerSecond() int   { return p.traffic.EffectiveRPS }
func (p profileSession) EffectiveMilliRPS() int64          { return p.traffic.EffectiveMilliRPS }

// burstTraffic is a session running HEALTHY_BURST as derived from a 40 rps
// safe peak: 12 rps, 30 rps in the burst window.
func burstTraffic() liveworld.EpisodeTraffic {
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyBurst, 40_000)
	if err != nil {
		panic(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		panic(err)
	}

	return liveworld.EpisodeTraffic{PlannedMilliRPS: req.TargetMilliRPS, EffectiveMilliRPS: req.TargetMilliRPS,
		EffectivePeakMilliRPS: req.TargetPeakMilliRPS, Profile: req.Shape,
		EffectiveBurstMultiplier: req.BurstMultiplier, LoadProfile: string(req.Profile), LoadPlan: plan,
		LoadTarget: liveworld.LoadProfileTraffic{Shape: req.Shape, TargetMilliRPS: req.TargetMilliRPS,
			TargetPeakMilliRPS: req.TargetPeakMilliRPS, BurstMultiplier: req.BurstMultiplier}}
}

// E (runtime part): a load-profile episode's warm and observation phases
// run the burst plan, and only a generator running exactly that profile
// realizes it; the steady-rate path still refuses any burst plan.
func TestFactoryV4LoadProfileEpisodeRealizesExactlyItsBurstPlan(t *testing.T) {
	burst, _, err := burstTraffic().LoadProfilePlan()
	if err != nil {
		t.Fatal(err)
	}
	if burst.Kind != trafficprofile.Burst || burst.BaseRPS != 12 || burst.PeakRPS != 30 {
		t.Fatalf("burst plan %+v", burst)
	}
	env := func(tr liveworld.EpisodeTraffic) *Environment {
		return &Environment{opts: Options{Session: profileSession{fakeSession: &fakeSession{}, traffic: tr}}}
	}

	if err := env(burstTraffic()).checkTraffic(burst); err != nil {
		t.Fatalf("the burst plan of a burst episode: %v", err)
	}
	if err := env(burstTraffic()).checkTraffic(trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 12}); !errors.Is(err, ErrTrafficUnrealizable) {
		t.Fatalf("a steady plan on a burst world: %v", err)
	}
	for name, mutate := range map[string]func(*liveworld.EpisodeTraffic){
		"clamped rate":    func(tr *liveworld.EpisodeTraffic) { tr.EffectiveMilliRPS = 7000 },
		"clamped peak":    func(tr *liveworld.EpisodeTraffic) { tr.EffectivePeakMilliRPS-- },
		"replanned rate":  func(tr *liveworld.EpisodeTraffic) { tr.PlannedMilliRPS++ },
		"integer copy":    func(tr *liveworld.EpisodeTraffic) { tr.EffectiveRPS = 12 },
		"no derived plan": func(tr *liveworld.EpisodeTraffic) { tr.LoadPlan = trafficprofile.Profile{} },
		"clamped burst":   func(tr *liveworld.EpisodeTraffic) { tr.EffectiveBurstMultiplier = 1.5 },
		"flattened shape": func(tr *liveworld.EpisodeTraffic) { tr.Profile = "steady" },
		"unknown profile": func(tr *liveworld.EpisodeTraffic) { tr.LoadProfile = "HEALTHY_EXTREME" },
	} {
		tr := burstTraffic()
		mutate(&tr)
		if err := env(tr).checkTraffic(burst); !errors.Is(err, ErrTrafficUnrealizable) {
			t.Errorf("%s realized the burst plan: %v", name, err)
		}
	}

	steady := liveworld.EpisodeTraffic{PlannedRPS: 12, EffectiveRPS: 12, Profile: liveworld.EpisodeTrafficSteadyProfile}
	if err := env(steady).checkTraffic(burst); !errors.Is(err, ErrTrafficUnrealizable) {
		t.Fatalf("the steady-rate path admitted a burst plan: %v", err)
	}

	// Sub-1-rps: HEALTHY_NORMAL at a 1.5 rps safe peak is exactly 0.75 rps,
	// and the generator must run exactly that, never a rounded 1 rps.
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyNormal, 1500)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil || plan.BaseRPS != 0.75 {
		t.Fatalf("0.75 rps plan %+v %v", plan, err)
	}
	frac := liveworld.EpisodeTraffic{PlannedMilliRPS: 750, EffectiveMilliRPS: 750, EffectivePeakMilliRPS: 750, Profile: "steady",
		EffectiveBurstMultiplier: 1, LoadProfile: string(req.Profile), LoadPlan: plan,
		LoadTarget: liveworld.LoadProfileTraffic{Shape: "steady", TargetMilliRPS: 750, TargetPeakMilliRPS: 750, BurstMultiplier: 1}}
	if err := env(frac).checkTraffic(plan); err != nil {
		t.Fatalf("an exact 0.75 rps episode: %v", err)
	}
	rounded := frac
	rounded.EffectiveMilliRPS, rounded.EffectivePeakMilliRPS = 1000, 1000
	if err := env(rounded).checkTraffic(plan); !errors.Is(err, ErrTrafficUnrealizable) {
		t.Fatalf("a generator rounded up to 1 rps realized a 0.75 rps profile: %v", err)
	}
}

func TestFactoryV4EnvironmentReportsEvaluatorEvidence(t *testing.T) {
	e := &Environment{opts: Options{Session: profileSession{fakeSession: &fakeSession{}, traffic: burstTraffic()}, MetricStep: 15 * time.Second}}
	if _, err := e.EvaluatorWorld(); !errors.Is(err, ErrEnvironment) {
		t.Fatalf("a session without a generated world reported one: %v", err)
	}
	if !reflect.DeepEqual(e.EpisodeTraffic(), burstTraffic()) || e.MetricStep() != 15*time.Second {
		t.Fatal("environment evidence differs from the session's")
	}
}
