package liveenv

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// countCalls counts one recorded stage.
func countCalls(s *fakeSession, name string) int {
	n := 0
	for _, c := range s.Calls() {
		if c == name {
			n++
		}
	}

	return n
}

// TestLD002TracePlaneIsAssessedForTheRequestedWindow: an old overflow
// (every evicted span predates the window) leaves the window COMPLETE,
// whatever the sink's lifetime drop count.
func TestLD002TracePlaneIsAssessedForTheRequestedWindow(t *testing.T) {
	t.Parallel()

	s := healthySession()
	s.spans.Received = 900_000
	s.spans.Dropped = 600_000
	s.spans.EvictedThrough = base.Add(-time.Nanosecond)

	in, err := newEnv(t, s).Collect(context.Background(), window())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	view, err := brainview.Build(in)
	if err != nil {
		t.Fatalf("brainview build: %v", err)
	}
	if got := view.Completeness.Traces.Status; got != brainview.PlaneComplete {
		t.Fatalf("traces=%s want COMPLETE: every eviction predates the window", got)
	}
}

// TestLD002UnobservedHorizonIsIncompleteAndTheWaitIsBounded: a sink whose
// horizon never passes window end + settle yields an INCOMPLETE plane after
// a bounded number of probes; a sink whose horizon has passed is read after
// one probe.
func TestLD002UnobservedHorizonIsIncompleteAndTheWaitIsBounded(t *testing.T) {
	t.Parallel()

	s := healthySession()
	s.spans.NewestStart = window().End.Add(DefaultTraceSettle - time.Nanosecond)
	in, err := newEnv(t, s).Collect(context.Background(), window())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if in.Traces.Capture.Status != brainview.CaptureIncomplete {
		t.Fatalf("traces=%s want INCOMPLETE: the horizon never passed end+settle", in.Traces.Capture.Status)
	}
	maxProbes := int(DefaultTraceHorizonTimeout/traceHorizonProbeStep) + 1
	if got := countCalls(s, "collect-traces"); got != maxProbes+1 {
		t.Fatalf("trace readbacks=%d want %d bounded probes and one read", got, maxProbes+1)
	}

	ready := healthySession()
	if _, err := newEnv(t, ready).Collect(context.Background(), window()); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if got := countCalls(ready, "collect-traces"); got != 2 {
		t.Fatalf("trace readbacks=%d want one probe and one read", got)
	}
}

// TestLD002BaselineWithInWindowEvictionIsRefused: a baseline whose trace
// window lost spans to retention is not admitted.
func TestLD002BaselineWithInWindowEvictionIsRefused(t *testing.T) {
	t.Parallel()

	s := healthySession()
	s.spans.Received, s.spans.Dropped = 50, 10
	s.spans.EvictedThrough = base.Add(-time.Second) // inside [base-warm, base]
	err := newEnv(t, s).CaptureBaseline(context.Background(), episodeharness.GateBTelemetry())
	if !errors.Is(err, ErrBaselineAdmission) || !strings.Contains(err.Error(), "traces") {
		t.Fatalf("err=%v want baseline admission refusing the traces plane", err)
	}
}

// TestLD002EpisodeWhoseObservationWindowLostSpansNeverArchives: required
// test 8. The baseline window is complete; the observation window's sink
// overflowed inside it. The episode fails required telemetry and nothing is
// sealed or finalized, so no dataset can be admitted from it.
func TestLD002EpisodeWhoseObservationWindowLostSpansNeverArchives(t *testing.T) {
	s := liveSessionForEpisode()
	s.evictInWindowsLongerThan = 5 * time.Minute
	runner, _ := liveRunner(t, s)
	// A control observes longer than its baseline window here, so only the
	// observation window overflows.
	runner.Phases = episodeharness.DefaultPhasePolicy
	runner.Phases.HealthyMinObservation = 6 * time.Minute

	scenario, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	result, err := runner.Run(context.Background(), scenario, episodeharness.RunInput{EpisodeID: "ep-ld002-evicted", EpisodeSeed: 5})
	if !errors.Is(err, episodeharness.ErrRequiredTelemetry) || !strings.Contains(err.Error(), "traces:") {
		t.Fatalf("err %v; want ErrRequiredTelemetry naming traces", err)
	}
	if errors.Is(err, ErrBaselineAdmission) {
		t.Fatalf("err %v; the baseline window was complete, the observation window must fail", err)
	}
	if result.State != episode.EpisodeFailed || result.Finalized() || result.Sealed.ID() != "" {
		t.Fatalf("state %s finalized %v", result.State, result.Finalized())
	}
}

// Required test 16, as amended by F1-01: the trace plane is read for the
// episode's Brain-visible capture window, which is the predeclared full
// window whatever the adaptive phases did (a control's scientific
// observation closes on its minimum stable evidence, label-side only), and
// that window is what the archive's BrainView covers.
func TestAdaptiveTraceCaptureUsesTheCaptureWindow(t *testing.T) {
	s := liveSessionForEpisode()
	runner, _ := liveRunner(t, s)
	scenario, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	result, err := runner.Run(context.Background(), scenario, episodeharness.RunInput{EpisodeID: "ep-adaptive-traces", EpisodeSeed: 9})
	if err != nil || !result.Finalized() {
		t.Fatalf("run: %v", err)
	}
	if got := result.Window.End.Sub(result.Window.Start); got != scenario.Plan.ObservationWindow {
		t.Fatalf("capture window %s, want the predeclared %s", got, scenario.Plan.ObservationWindow)
	}
	if !result.Phases.Observation.End.Before(result.Window.End) {
		t.Fatalf("the control's scientific observation %+v did not close adaptively", result.Phases.Observation)
	}
	var last [2]time.Time
	for _, w := range s.traceWindows {
		if !w[0].Equal(w[1]) { // skip single-instant horizon probes
			last = w
		}
	}
	if !last[0].Equal(result.Window.Start) || !last[1].Equal(result.Window.End) {
		t.Fatalf("final trace readback [%s,%s] want the capture window [%s,%s]",
			last[0], last[1], result.Window.Start, result.Window.End)
	}
}
