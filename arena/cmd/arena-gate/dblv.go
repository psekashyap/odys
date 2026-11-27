package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/psekashyap/odys/arena/internal/drainprobe"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/liveenv"
	"github.com/psekashyap/odys/arena/internal/materialize"
)

// EnvPrometheusURL is the operator-side Prometheus the run's telemetry is
// collected from; the recovery drain check (DBLV-003) reads it too.
const EnvPrometheusURL = "ARENA_PROMETHEUS_URL"

// drainCheck is the DBLV-003 world drain criterion for one episode. With no
// Prometheus configured the run has no telemetry plane to judge recovery by
// either, so no check is installed and the actuator criterion stands alone,
// as before; every live run configures it. Each evaluation is printed so the
// recovery verdict is auditable from the run log.
func drainCheck(prometheusURL, episodeID string, stdout io.Writer, worldHasQueues func() bool, policy ...drainprobe.Policy) episodeharness.DrainCheck {
	if prometheusURL == "" {
		return nil
	}
	ns, err := materialize.EpisodeNamespace(episodeID)
	if err != nil {
		return func(context.Context, time.Time, time.Time, time.Time) (bool, error) { return false, err }
	}
	probe := drainprobe.Probe{Namespace: ns, Query: drainprobe.HTTPQuerier{BaseURL: prometheusURL, Client: &http.Client{}}, WorldHasQueues: worldHasQueues}
	if len(policy) == 1 {
		// V2 experiment options drain_policy (zero: DefaultPolicy).
		probe.Policy = policy[0]
	}

	return func(ctx context.Context, baselineStart, baselineEnd, now time.Time) (bool, error) {
		ev, err := probe.Drained(ctx, baselineStart, baselineEnd, now)
		if err != nil {
			fmt.Fprintf(stdout, "%s\terror=%v\n", ev, err)

			return false, err
		}
		fmt.Fprintln(stdout, ev.String())

		return ev.Drained, nil
	}
}

// boundQueues remembers whether the bound episode world declares any queue
// (DRAIN-NOQ-1): the world is known only once it is materialized, and the
// drain check runs later, from the fault's own goroutine.
type boundQueues struct{ n atomic.Int64 }

func (q *boundQueues) record(world episodeharness.World) {
	names := map[string]bool{}
	for _, truth := range world.Slots {
		for name := range truth.Queues {
			names[name] = true
		}
	}
	q.n.Store(int64(len(names)))
}

func (q *boundQueues) any() bool { return q.n.Load() > 0 }

// operatorNotes are the run's own explicit diagnostics: a throttled traffic
// plan (DBLV-004: DIAG-02 asked for 10 rps and the world served 1, which was
// only in the log) and every trace window that was not COMPLETE, with the
// sink's reason and counts (DBLV-002).
func operatorNotes(result episodeharness.Result, traces []liveenv.TraceCaptureReport) []string {
	var notes []string
	t := result.Traffic
	switch {
	case t.PlannedRPS > 0 && t.EffectiveRPS < t.PlannedRPS:
		notes = append(notes, fmt.Sprintf("traffic_throttled\tplanned_rps=%d\teffective_rps=%d\tlimited_by=%s\treason=%s",
			t.PlannedRPS, t.EffectiveRPS, t.LimitingQueue, t.Reason))
	case t.PlannedRPS == 0 && t.PlannedMilliRPS > 0 && t.EffectiveMilliRPS < t.PlannedMilliRPS:
		notes = append(notes, fmt.Sprintf("traffic_throttled\tplanned_milli_rps=%d\teffective_milli_rps=%d\treason=%s",
			t.PlannedMilliRPS, t.EffectiveMilliRPS, t.Reason))
	}
	for _, tc := range traces {
		if !tc.Complete {
			notes = append(notes, tc.String())
		}
	}

	return notes
}

// screenProbe is the pre-injection screen's baseline reading (the median of
// the guard's own internal_http_rps over the baseline); nil without a
// Prometheus, so a scenario that declares a screen is refused (fail closed).
func screenProbe(prometheusURL, episodeID string, stdout io.Writer) episodeharness.ScreenProbe {
	if prometheusURL == "" {
		return nil
	}
	q := drainprobe.HTTPQuerier{BaseURL: prometheusURL, Client: &http.Client{}}

	return func(ctx context.Context, start, end time.Time) (float64, bool, error) {
		ns, err := materialize.EpisodeNamespace(episodeID)
		if err != nil {
			return 0, false, err
		}
		b, ok, err := drainprobe.BaselineMedianInternalRPS(ctx, q, ns, start, end)
		fmt.Fprintf(stdout, "pre_injection_screen\tbaseline_median_internal_rps=%.3f\tobserved=%t\terror=%v\n", b, ok, err)

		return b, ok, err
	}
}
