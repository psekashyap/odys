package episodeharness_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func v2RunnerScenario(t *testing.T, load []worldgen.TargetedStream) episodeharness.Scenario {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 5000)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := e2(t, f2).WithFactoryLoadTraffic(plan)
	if err != nil {
		t.Fatal(err)
	}
	sc, err = sc.WithExperimentOptions(episodeharness.ExperimentOptions{Schema: episodeharness.ExperimentOptionsSchema,
		Timing: &episodeharness.ExperimentTiming{ObservationWindowS: 900, BaselineS: 240, OnsetJitterS: 20,
			Faults: []episodeharness.ExperimentFaultTiming{{OnsetS: 300, TTLS: 300}}, RecoveryObservationS: 60, RecoveryGraceS: 180},
		TargetedLoad: load})
	if err != nil {
		t.Fatal(err)
	}

	return sc
}

// A v8 E2 runs end to end under its own window and onset range, with the
// targeted load the world drives equal to the scenario's.
func TestV2ExperimentRunsUnderItsTiming(t *testing.T) {
	load := []worldgen.TargetedStream{{Service: harnesstest.Choice(f2).Target.Service, MilliRPS: 900}}
	r := newRigAtScale(t, adaptiveScale, f2)
	r.env.Targeted = load
	sc := v2RunnerScenario(t, load)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// B5: the environment reports the realized front door (1.25 rps).
	rn := r.runner()
	rn.Env = realizedEnv{Environment: r.env, observed: 1.25}
	res, err := rn.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-v2-exp-e2", EpisodeSeed: episodeSeed})
	archived(t, r, sc, res, err)
	if res.OnsetShift < 0 || res.OnsetShift > 20*time.Second {
		t.Fatalf("onset shift %s outside [0,20s]", res.OnsetShift)
	}
	if w := res.Window; w.End.Sub(w.Start) != 900*time.Second {
		t.Fatalf("window %s", w.End.Sub(w.Start))
	}
}

// The deployed world must drive exactly the recorded targeted load.
func TestV2ExperimentTargetedLoadMustMatchTheWorld(t *testing.T) {
	svc := harnesstest.Choice(f2).Target.Service
	for name, tc := range map[string]struct{ world, plan []worldgen.TargetedStream }{
		"world drives unrecorded load": {[]worldgen.TargetedStream{{Service: svc, MilliRPS: 900}}, nil},
		"world drives another rate":    {[]worldgen.TargetedStream{{Service: svc, MilliRPS: 901}}, []worldgen.TargetedStream{{Service: svc, MilliRPS: 900}}},
		"world drives none":            {nil, []worldgen.TargetedStream{{Service: svc, MilliRPS: 900}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRigAtScale(t, adaptiveScale, f2)
			r.env.Targeted = tc.world
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			_, err := r.runner().Run(ctx, v2RunnerScenario(t, tc.plan), episodeharness.RunInput{EpisodeID: "ep-v2-exp-mismatch", EpisodeSeed: episodeSeed})
			if !errors.Is(err, episodeharness.ErrRunner) {
				t.Fatalf("err %v", err)
			}
		})
	}
}
