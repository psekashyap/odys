package liveenv

import (
	"context"
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// NEW-FS1-01-G: every episode's observation-window log plane is the one
// continuous capture, started once the baseline is admitted (before the
// window opens) and finished by the window's collection. Here the read of
// the pods that exist at collection time is incomplete (as after a pod
// turnover); the archived log plane is COMPLETE because it is the capture's.
func TestNEWFS101ObservationLogsComeFromTheContinuousCapture(t *testing.T) {
	s := liveSessionForEpisode()
	s.finalReadIncomplete = true
	runner, env := liveRunner(t, s)
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	res, err := runner.Run(context.Background(), sc, episodeharness.RunInput{EpisodeID: "ep-newfs101-capture", EpisodeSeed: 11})
	if err != nil || res.State != episode.EpisodeArchived {
		t.Fatalf("run: %v (%s)", err, res.State)
	}
	if len(s.captures) != 1 || s.captures[0].finished != 1 {
		t.Fatalf("captures %d, finished %v", len(s.captures), s.captures)
	}
	calls := s.Calls()
	started, collectedFinal := -1, -1
	for i, c := range calls {
		if c == "start-log-capture" && started < 0 {
			started = i
		}
		if c == "collect-telemetry" {
			collectedFinal = i
		}
	}
	if started < 0 || started > collectedFinal {
		t.Fatalf("the capture did not start before the observation window: %v", calls)
	}
	brain, err := runner.Store.OpenBrain(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	v := brain.BrainView()
	if v.Completeness.Logs.Status != brainview.PlaneComplete || len(v.Logs) == 0 {
		t.Fatalf("observation logs %s (%d records): not the capture's plane", v.Completeness.Logs.Status, len(v.Logs))
	}
	if err := env.Destroy(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Without a running capture nothing can prove the observation window's
// logs: the plane is never COMPLETE, whatever a current-pods read says.
func TestNEWFS101NoCaptureMeansNoCompleteLogs(t *testing.T) {
	s := healthySession()
	env, err := New(Options{Session: s, Resolver: stubResolver{}, Clock: fastClock{}, Warm: 1, MetricStep: 1e9})
	if err != nil {
		t.Fatal(err)
	}
	in, err := env.Collect(context.Background(), window())
	if err != nil {
		t.Fatal(err)
	}
	if in.Logs.Capture.Status == brainview.CaptureComplete {
		t.Fatal("observation logs COMPLETE without a continuous capture")
	}
}

// NEW-FS1-01-I at the environment: a capture ends with the episode's
// Destroy (every path: success, failure, cancellation, rejected dataset)
// and a re-admitted baseline replaces, never duplicates, the capture; a
// capture that cannot start leaves the baseline not admitted.
func TestNEWFS101CaptureIsEpisodeOwnedAndStopped(t *testing.T) {
	s := healthySession()
	env := newEnv(t, s)
	if err := env.Destroy(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.captures[0].stopped == 0 {
		t.Fatal("Destroy left the capture running")
	}
	if _, err := env.Collect(context.Background(), window()); err != nil {
		t.Fatal(err)
	}
	if s.captures[0].finished != 0 {
		t.Fatal("a stopped capture was reused")
	}

	s2 := v7Session(t)
	env2 := v7BaselineEnv(t, s2)
	policy := episodeharness.GateBTelemetry()
	for i := 0; i < 2; i++ {
		if err := env2.CaptureBaseline(context.Background(), policy); err != nil {
			t.Fatalf("baseline %d: %v", i, err)
		}
	}
	if len(s2.captures) != 2 || s2.captures[0].stopped == 0 || s2.captures[1].stopped != 0 {
		t.Fatalf("baseline re-admission did not replace the capture: %+v", s2.captures)
	}
	env2.stopLogCapture()
	if s2.captures[1].stopped == 0 {
		t.Fatal("stop left the capture running")
	}

	s3 := v7Session(t)
	s3.captureErr = errors.New("no watch")
	if err := v7BaselineEnv(t, s3).CaptureBaseline(context.Background(), policy); !errors.Is(err, ErrBaselineAdmission) {
		t.Fatalf("a baseline whose capture cannot start was admitted: %v", err)
	}
}
