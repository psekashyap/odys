package episodeharness_test

// DUAL-CADENCE CANDIDATE: the run result says what became of the Brain
// plane (Result.BrainPlane5s), and says nothing on an environment without
// one.

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
)

// dcUnreadEnv read no Brain plane; with a status it also says why.
type dcUnreadEnv struct {
	*harnesstest.Environment
}

func (dcUnreadEnv) BrainPlane5s(brainview.Window) (brainview.MetricInput, time.Time, bool) {
	return brainview.MetricInput{}, time.Time{}, false
}

type dcStatusEnv struct {
	dcUnreadEnv
	status brainview.Plane5sStatus
}

func (e dcStatusEnv) BrainPlane5sStatus(brainview.Window) brainview.Plane5sStatus { return e.status }

func dcRunOn(t *testing.T, wrap func(*harnesstest.Environment) episodeharness.Environment) episodeharness.Result {
	t.Helper()
	clock := harnesstest.NewSteppedClock()
	t.Cleanup(clock.Stop)
	r, _ := recordingRigOn(t, clock)
	runner := episodeharness.Runner{Registry: r.reg, Journal: r.journal, Store: r.store, Env: wrap(r.env), Clock: r.clock, Phases: r.phases}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	sc := e1(t)
	res, err := runner.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-0dc1", EpisodeSeed: episodeSeed})
	clock.Stop()
	archived(t, r, sc, res, err)

	return res
}

func TestDCRunnerBrainPlaneStatus(t *testing.T) {
	if _, res := dcRun(t, false, false); res.BrainPlane5s != "" {
		t.Fatalf("an environment without a Brain plane: status %q (must record nothing)", res.BrainPlane5s)
	}
	if _, res := dcRun(t, true, false); res.BrainPlane5s != brainview.Plane5sArchived {
		t.Fatalf("an archived Brain plane: status %q", res.BrainPlane5s)
	}
	if _, res := dcRun(t, true, true); res.BrainPlane5s != brainview.Plane5sBuildRefused {
		t.Fatalf("an unbuildable Brain plane: status %q", res.BrainPlane5s)
	}
	if res := dcRunOn(t, func(e *harnesstest.Environment) episodeharness.Environment { return dcUnreadEnv{e} }); res.BrainPlane5s != brainview.Plane5sNotRead {
		t.Fatalf("a source without a status: status %q", res.BrainPlane5s)
	}
	res := dcRunOn(t, func(e *harnesstest.Environment) episodeharness.Environment {
		return dcStatusEnv{dcUnreadEnv{e}, brainview.Plane5sReadFailed}
	})
	if res.BrainPlane5s != brainview.Plane5sReadFailed {
		t.Fatalf("the source's status: %q", res.BrainPlane5s)
	}
}
