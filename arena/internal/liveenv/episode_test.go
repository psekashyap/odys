package liveenv

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/tracesink"
)

// liveClockScale is the simulated-to-real ratio of the liveenv test clock.
// The fake session stamps each Kubernetes read with the clock's current
// instant, and DriveTraffic reads only DefaultKubernetesSnapshotLead (30 s
// simulated) before the window closes. At ×4000 that lead was 7.5 ms of real
// time, so any scheduler stall past it stamped the read after window.End and
// BrainView dropped every object ("0 pod(s) and 0 deployment(s)";
// 14/240 failures under CPU load). ×400 gives the same production lead a
// 75 ms real-time margin. No production default or threshold changes.
const liveClockScale = 400

// liveRunner wires the real episode harness to a live environment over the
// fake liveworld session, on a scaled clock so a 12-minute window passes in
// about two seconds.
func liveRunner(t *testing.T, s *fakeSession) (episodeharness.Runner, *Environment) {
	t.Helper()

	clock := harnesstest.NewScaledClock(liveClockScale)
	if s.now == nil {
		s.now = clock.Now
	}
	env, err := New(Options{
		Session:    s,
		Resolver:   stubResolver{},
		Clock:      clock,
		Warm:       2 * 60 * 1e9,
		MetricStep: 1e9,
	})
	if err != nil {
		t.Fatalf("new environment: %v", err)
	}

	journal, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("journal: %v", err)
	}
	store, err := episodestore.NewLocalStore(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	return episodeharness.Runner{
		Registry: fault.NewRegistry(),
		Journal:  journal,
		Store:    store,
		Env:      env,
		Clock:    clock,
	}, env
}

// liveSessionForEpisode adapts the fake to the episode: the scaled clock's
// instants drive the window, so the collectors answer for any window with
// records inside it (liveRunner binds the clock). A healthy episode needs
// every required plane populated: an episode with empty planes is not a
// dataset (TestEmptyRequiredPlanesNeverArchive).
func liveSessionForEpisode() *fakeSession {
	return healthySession()
}

// windowedTelemetry synthesizes a steady metric series and request log
// lines across [start, end]. The request counter grows at rps, so the
// world's own counters describe a world that is serving the traffic its
// generator drives; baseline admission reads exactly this.
func windowedTelemetry(start, end time.Time, rps int) (liveworld.EpisodeMetrics, liveworld.EpisodeLogs) {
	series := liveworld.EpisodeMetricSeries{
		Labels: map[string]string{"__name__": "http_requests_total", "service": "svc-001", "endpoint": "/e0", "status": "200"},
	}
	logs := liveworld.EpisodeLogs{Complete: true, Pods: []string{fakeRuntimePodUID}}
	n := 0
	for at := start.Add(time.Second); !at.After(end); at = at.Add(15 * time.Second) {
		n++
		series.Samples = append(series.Samples, liveworld.EpisodeMetricSample{
			Timestamp: fmt.Sprintf("%d.%03d", at.Unix(), at.Nanosecond()/1e6),
			Value:     fmt.Sprintf("%d", int(at.Sub(start).Seconds())*rps),
		})
		logs.Lines = append(logs.Lines, fmt.Sprintf(
			`{"event":"request_complete","service":"svc-001","time":%q,"endpoint":"/e0","status":200,"outcome":"ok"}`,
			at.UTC().Format(time.RFC3339Nano)))
	}

	return liveworld.EpisodeMetrics{Complete: true, Series: []liveworld.EpisodeMetricSeries{series}}, logs
}

// windowedSpans synthesizes one server span every 15s across [start, end],
// with the retention report of a sink that has been capturing since well
// before the window, whose horizon has passed its end by the settle margin
// and which evicted nothing.
func windowedSpans(start, end time.Time) tracesink.Document {
	doc := tracesink.Document{
		SchemaVersion: tracesink.SchemaVersion,
		CaptureStart:  start.Add(-time.Hour),
		NewestStart:   end.Add(tracesink.DefaultHorizonSettle),
	}
	i := 0
	for at := start.Add(time.Second); !at.After(end); at = at.Add(15 * time.Second) {
		i++
		doc.Spans = append(doc.Spans, tracesink.Span{
			TraceID:    fmt.Sprintf("%032x", i),
			SpanID:     fmt.Sprintf("%016x", i),
			Name:       "http GET /e0",
			Kind:       "SPAN_KIND_SERVER",
			Start:      at,
			End:        at.Add(10 * time.Millisecond),
			StatusCode: "STATUS_CODE_OK",
			Resource:   map[string]string{"service.name": "svc-001"},
		})
	}

	return doc
}

// fakeRuntimePodUID is the one runtime pod of the fake world: its logs are
// read by every log capture and it appears in every snapshot.
const fakeRuntimePodUID = "0c1d2e3f-0000-4000-8000-00000000a001"

// windowedObjects is one pod and its deployment, observed at the read.
func windowedObjects(at time.Time) []liveworld.EpisodeKubernetesObject {
	labels := `"labels":{"app.kubernetes.io/name":"svc-001","arena.aiops/owned":"true"}`

	return []liveworld.EpisodeKubernetesObject{
		{ObservedAt: at, JSON: []byte(`{"kind":"Pod","metadata":{"name":"svc-001-abc","uid":"` + fakeRuntimePodUID + `",` + labels + `},` +
			`"spec":{"containers":[{"name":"arena-node"}]},` +
			`"status":{"phase":"Running","containerStatuses":[{"name":"arena-node","ready":true,"restartCount":0,"state":{"running":{}}}]}}`)},
		{ObservedAt: at, JSON: []byte(`{"kind":"Deployment","metadata":{"name":"svc-001",` + labels + `},` +
			`"spec":{"replicas":1},"status":{"readyReplicas":1,"availableReplicas":1,"updatedReplicas":1}}`)},
	}
}

// TestLiveEnvironmentDrivesAHealthyEpisodeToAFinalizedArchive is the Gate-B
// wiring end to end, offline: the real Runner, the real episode state machine, the
// real truth seal, the real BrainView projection and the real episode-store archive,
// over the production Environment.
func TestLiveEnvironmentDrivesAHealthyEpisodeToAFinalizedArchive(t *testing.T) {
	s := liveSessionForEpisode()
	runner, env := liveRunner(t, s)

	scenario, err := episodeharness.NewE1()
	if err != nil {
		t.Fatalf("E1: %v", err)
	}

	result, err := runner.Run(context.Background(), scenario, episodeharness.RunInput{
		EpisodeID: "ep-liveenv-e1", EpisodeSeed: 4242,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.State != episode.EpisodeArchived {
		t.Fatalf("state=%s want ARCHIVED", result.State)
	}
	if !result.Finalized() {
		t.Fatal("the episode is ARCHIVED but the archive was not finalized")
	}

	calls := s.Calls()
	want := []string{"materialize", "deploy", "collect-telemetry"}
	for _, stage := range want {
		found := false
		for _, call := range calls {
			if call == stage {
				found = true
			}
		}
		if !found {
			t.Errorf("stage %q was never driven (calls %v)", stage, calls)
		}
	}
	if calls[0] != "materialize" || calls[1] != "deploy" {
		t.Errorf("stage order=%v; materialize must precede deploy", calls[:2])
	}

	// Destroy is the RunEnvelope's job, not the episode's.
	for _, call := range calls {
		if call == "destroy" {
			t.Fatal("the episode destroyed its world; cleanup is a separate RunEnvelope concern")
		}
	}

	record, err := episodeharness.Cleanup(context.Background(), runner.Store, result.Sealed, env.Destroy)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if record.State != episode.EnvelopeComplete {
		t.Fatalf("envelope=%s want COMPLETE", record.State)
	}
}

// TestAFailureBeforeArchiveNeverFinalizesAnEpisode.
func TestAFailureBeforeArchiveNeverFinalizesAnEpisode(t *testing.T) {
	for name, mutate := range map[string]func(*fakeSession){
		"materialize fails": func(s *fakeSession) { s.stageErr["materialize"] = errors.New("apply failed") },
		"deploy fails":      func(s *fakeSession) { s.stageErr["deploy"] = errors.New("readiness timed out") },
		"traffic mismatch":  func(s *fakeSession) { s.rps = 23 },
	} {
		t.Run(name, func(t *testing.T) {
			s := liveSessionForEpisode()
			mutate(s)
			runner, _ := liveRunner(t, s)

			scenario, err := episodeharness.NewE1()
			if err != nil {
				t.Fatalf("E1: %v", err)
			}
			result, err := runner.Run(context.Background(), scenario, episodeharness.RunInput{
				EpisodeID: "ep-liveenv-fail", EpisodeSeed: 7,
			})
			if err == nil {
				t.Fatal("a failed stage produced no error")
			}
			if result.Finalized() {
				t.Fatal("a failed episode produced a finalized archive")
			}
			if result.State == episode.EpisodeArchived {
				t.Fatalf("state=%s; a failed episode must not reach ARCHIVED", result.State)
			}
			if result.Sealed.ID() != "" {
				t.Fatal("a failed episode was sealed")
			}
		})
	}
}

// TestCleanupFailureStaysARunEnvelopeConcern: a world that cannot be
// destroyed must not change the archived episode's validity.
func TestCleanupFailureStaysARunEnvelopeConcern(t *testing.T) {
	s := liveSessionForEpisode()
	runner, env := liveRunner(t, s)

	scenario, err := episodeharness.NewE1()
	if err != nil {
		t.Fatalf("E1: %v", err)
	}
	result, err := runner.Run(context.Background(), scenario, episodeharness.RunInput{
		EpisodeID: "ep-liveenv-cleanup", EpisodeSeed: 11,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	archiveSHA := result.Archive.ArchiveSHA256
	if archiveSHA == "" {
		t.Fatal("no archive to protect")
	}

	s.destroyErr = errors.New("namespace stuck terminating")

	record, cleanupErr := episodeharness.Cleanup(context.Background(), runner.Store, result.Sealed, env.Destroy)
	if cleanupErr == nil {
		t.Fatal("a failed destroy reported a clean cleanup")
	}
	if record.State != episode.EnvelopeFailedCleanup {
		t.Fatalf("envelope=%s want FAILED_CLEANUP", record.State)
	}

	// The archive is untouched: it still verifies and still opens.
	if _, err := runner.Store.OpenBrain(result.Sealed.ID()); err != nil {
		t.Fatalf("a failed cleanup broke the finalized archive: %v", err)
	}
	if _, err := runner.Store.OpenEvaluator(result.Sealed.ID()); err != nil {
		t.Fatalf("a failed cleanup broke the evaluator archive: %v", err)
	}
	if result.Archive.ArchiveSHA256 != archiveSHA {
		t.Fatal("a failed cleanup changed the finalized archive digest")
	}
}
