package main

// R2 side of the cross-version differential: the harness environment that
// also answers the Brain-plane interfaces exactly as an OFF
// liveenv.Environment does (BrainPlane5s: no plane; BrainPlane5sStatus: "";
// pinned by liveenv TestR2BrainPlaneIsOffByDefault), so the R2 runner, store
// and admission hooks all run.

import (
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
)

type r2xvOffEnv struct{ *harnesstest.Environment }

func (r2xvOffEnv) BrainPlane5s(brainview.Window) (brainview.MetricInput, time.Time, bool) {
	return brainview.MetricInput{}, time.Time{}, false
}

func (r2xvOffEnv) BrainPlane5sStatus(brainview.Window) brainview.Plane5sStatus { return "" }

var (
	_ episodeharness.BrainPlaneSource       = r2xvOffEnv{}
	_ episodeharness.BrainPlaneStatusSource = r2xvOffEnv{}
)

func r2xvEnvironment(env *harnesstest.Environment) episodeharness.Environment { return r2xvOffEnv{env} }
