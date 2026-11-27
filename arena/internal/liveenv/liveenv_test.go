package liveenv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/tracesink"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

var base = time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)

func hex(c byte, n int) string { return strings.Repeat(string(rune(c)), n) }

// fakeSession is the liveworld seam. It records the stages the environment
// drives and returns configurable collector material.
type fakeSession struct {
	mu    sync.Mutex
	calls []string

	identity liveworld.EpisodeWorldIdentity
	rps      int
	// planned and profile are the episode traffic the world was deployed
	// for; rps is what its generator effectively drives.
	planned int
	profile string
	entries []string
	// observedRPS, when set, is the arrival rate the synthesized counters
	// describe; it defaults to rps (a world carrying its traffic).
	observedRPS int
	// extraSeries, when set, adds window-aware request counters of other
	// services (a front door and its routed targets, internal callers), so
	// a test can model the real traffic distribution (FC-P3-01).
	extraSeries func(start, end time.Time) []liveworld.EpisodeMetricSeries
	// ingress, when non-nil, is the traffic ingress the generator sends to,
	// distinct from the readiness entry services (a generated world's front
	// door); it defaults to the entry services.
	ingress []string

	metrics liveworld.EpisodeMetrics
	logs    liveworld.EpisodeLogs
	spans   tracesink.Document
	objects []liveworld.EpisodeKubernetesObject

	telemetryErr error
	traceErr     error
	kubeErr      error
	destroy      liveworld.DestroyResult
	destroyErr   error
	stageErr     map[string]error

	// metricsEmpty makes a window-aware collector answer COMPLETE with no
	// series: a Prometheus that is reachable but scrapes nothing.
	metricsEmpty bool

	// telemetryPhases records the capture phase of every telemetry
	// collection, in order: the baseline readback and the
	// observation-window capture must be distinct artifacts (DB5-002).
	telemetryPhases []liveworld.EpisodeCapturePhase

	// now, when set, makes the collectors window-aware: they synthesize
	// records inside whatever window they are asked for, stamped on the
	// run's (scaled) clock, instead of returning the fixed material above.
	now func() time.Time

	// evictInWindowsLongerThan, when set, makes the window-aware trace
	// collector report a sink eviction inside every window longer than it
	// (LD-002): the baseline stays complete, the observation window does not.
	evictInWindowsLongerThan time.Duration
	// traceWindows records every trace readback window, in order.
	traceWindows [][2]time.Time

	// captureErr fails StartLogCapture; captures records every capture the
	// environment started (NEW-FS1-01).
	captureErr error
	captures   []*fakeLogCapture
	// finalReadIncomplete makes the observation window's current-pods log
	// read (the finalizer) incomplete, as it is after a pod turnover.
	finalReadIncomplete bool
}

// fakeLogCapture models the continuous log capture: it answers the log
// plane the fake world logged across the finished window (window-aware), or
// the fixed material, with every pod generation covered.
type fakeLogCapture struct {
	s                 *fakeSession
	finished, stopped int
}

func (c *fakeLogCapture) Finish(start, end time.Time) liveworld.EpisodeLogCaptureResult {
	c.finished++
	c.stopped++
	if c.finished > 1 {
		return liveworld.EpisodeLogCaptureResult{Reason: "finished twice"}
	}
	logs := c.s.logs
	if c.s.now != nil {
		_, logs = windowedTelemetry(start, end, c.s.rps)
	}

	return liveworld.EpisodeLogCaptureResult{Complete: logs.Complete, Lines: logs.Lines, Pods: logs.Pods}
}

func (c *fakeLogCapture) Stop() { c.stopped++ }

func (s *fakeSession) StartLogCapture(context.Context, func() time.Time) (liveworld.EpisodeLogCapturer, error) {
	_ = s.record("start-log-capture")
	if s.captureErr != nil {
		return nil, s.captureErr
	}
	c := &fakeLogCapture{s: s}
	s.mu.Lock()
	s.captures = append(s.captures, c)
	s.mu.Unlock()

	return c, nil
}

func (s *fakeSession) record(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, name)

	return s.stageErr[name]
}

func (s *fakeSession) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.calls...)
}

func (s *fakeSession) Materialize(context.Context) error { return s.record("materialize") }
func (s *fakeSession) Deploy(context.Context) error      { return s.record("deploy") }
func (s *fakeSession) Namespace() string                 { return s.identity.Namespace }
func (s *fakeSession) EffectiveRequestsPerSecond() int   { return s.rps }
func (s *fakeSession) EffectiveMilliRPS() int64          { return int64(s.rps) * 1000 }

func (s *fakeSession) EntryServices() []string {
	if s.entries == nil {
		return []string{"svc-001"}
	}

	return append([]string(nil), s.entries...)
}

func (s *fakeSession) ingressServices() []string {
	if s.ingress != nil {
		return append([]string(nil), s.ingress...)
	}

	return s.EntryServices()
}

func (s *fakeSession) Traffic() liveworld.EpisodeTraffic {
	planned, profile := s.planned, s.profile
	if planned == 0 {
		planned = 10
	}
	if profile == "" {
		profile = liveworld.EpisodeTrafficSteadyProfile
	}

	// The fake world's generator sends to the services its counters are
	// synthesized for: its traffic ingress (FC-P3-01).
	return liveworld.EpisodeTraffic{
		PlannedRPS:      planned,
		EffectiveRPS:    s.rps,
		Profile:         profile,
		IngressServices: s.ingressServices(),
	}
}

func (s *fakeSession) World() (liveworld.EpisodeWorldIdentity, error) {
	return s.identity, nil
}

func (s *fakeSession) CollectTelemetry(_ context.Context, phase liveworld.EpisodeCapturePhase, start, end time.Time, _ time.Duration) (liveworld.EpisodeMetrics, liveworld.EpisodeLogs, error) {
	_ = s.record("collect-telemetry")
	s.telemetryPhases = append(s.telemetryPhases, phase)
	if s.now != nil && s.telemetryErr == nil {
		observed := s.observedRPS
		if observed == 0 {
			observed = s.rps
		}
		m, l := windowedTelemetry(start, end, observed)
		if s.extraSeries != nil {
			m.Series = append(m.Series, s.extraSeries(start, end)...)
		}
		if s.metricsEmpty {
			m.Series = nil
		}
		if s.finalReadIncomplete && phase == liveworld.EpisodeCaptureFinal {
			l = liveworld.EpisodeLogs{}
		}

		return m, l, nil
	}

	return s.metrics, s.logs, s.telemetryErr
}

// CollectTraces models a v3 sink: it answers on its own clock (the run's
// clock when window-aware; otherwise its horizon, as a sink that has just
// received its newest span) and echoes the delivery barrier it was asked
// to answer at.
func (s *fakeSession) CollectTraces(_ context.Context, start, end, asOf time.Time) (tracesink.Document, error) {
	_ = s.record("collect-traces")
	s.mu.Lock()
	s.traceWindows = append(s.traceWindows, [2]time.Time{start, end})
	s.mu.Unlock()
	if s.now != nil && s.traceErr == nil {
		doc := windowedSpans(start, end)
		if s.evictInWindowsLongerThan > 0 && end.Sub(start) > s.evictInWindowsLongerThan {
			// The sink overflowed inside this window.
			doc.Received, doc.Dropped = len(doc.Spans)+1, 1
			doc.EvictedThrough = start.Add(time.Second)
		}
		// A sink whose horizon passed has a clock at least that far.
		doc.ReportedAt, doc.AsOf = s.now(), asOf
		for _, at := range []time.Time{doc.NewestStart, asOf} {
			if at.After(doc.ReportedAt) {
				doc.ReportedAt = at
			}
		}

		return doc, nil
	}
	doc := s.spans
	if doc.ReportedAt.IsZero() {
		doc.ReportedAt = doc.NewestStart
		if asOf.After(doc.ReportedAt) {
			doc.ReportedAt = asOf
		}
	}
	doc.AsOf = asOf

	return doc, s.traceErr
}

func (s *fakeSession) CollectKubernetes(context.Context) ([]liveworld.EpisodeKubernetesObject, error) {
	_ = s.record("collect-kubernetes")
	if s.now != nil && s.kubeErr == nil {
		return windowedObjects(s.now()), nil
	}

	return s.objects, s.kubeErr
}

func (s *fakeSession) DatastoreAddresses(_ context.Context, names []string) map[string]string {
	_ = s.record("datastore-addresses")
	out := map[string]string{}
	for _, n := range names {
		out[n] = "10.96.0.9"
	}

	return out
}

func (s *fakeSession) Destroy(context.Context) (liveworld.DestroyResult, error) {
	_ = s.record("destroy")

	return s.destroy, s.destroyErr
}

type stubResolver struct{}

func (stubResolver) Resolve(context.Context, provider.Ref) (provider.Handle, error) {
	return nil, errors.New("not used")
}

func healthySession() *fakeSession {
	return &fakeSession{
		identity: liveworld.EpisodeWorldIdentity{
			Seed:                     47001,
			GeneratorSHA:             "day5-liveenv",
			WorldBundleSHA256:        hex('a', 64),
			WorldTruthSHA256:         hex('b', 64),
			MaterializedBundleSHA256: hex('c', 64),
			Namespace:                "arena-ep-1",
			Slots: map[string]config.SlotGroundTruth{
				"svc-001": {Calls: map[string]string{"c0": "svc-002"}, Datastores: map[string]string{"d0": "orders-db"}},
			},
			ContentionReachable: map[string]bool{"orders-db": true},
		},
		rps: 10,
		metrics: liveworld.EpisodeMetrics{
			Complete: true,
			Series: []liveworld.EpisodeMetricSeries{{
				Labels: map[string]string{"__name__": "http_requests_total", "service": "svc-001", "endpoint": "/e0", "status": "200"},
				Samples: []liveworld.EpisodeMetricSample{
					{Timestamp: fmt.Sprintf("%d", base.Add(time.Minute).Unix()), Value: "7"},
					{Timestamp: fmt.Sprintf("%d.500", base.Add(2*time.Minute).Unix()), Value: "9"},
				},
			}},
		},
		logs: liveworld.EpisodeLogs{
			Complete: true,
			Pods:     []string{fakeRuntimePodUID},
			Lines: []string{
				fmt.Sprintf(`{"event":"request_complete","service":"svc-001","time":%q,"endpoint":"/e0","status":200,"outcome":"ok"}`,
					base.Add(time.Minute).Format(time.RFC3339Nano)),
			},
		},
		spans: tracesink.Document{
			SchemaVersion: tracesink.SchemaVersion,
			// A sink capturing since before every window the tests use,
			// with its horizon well past them and nothing evicted.
			CaptureStart: base.Add(-time.Hour),
			NewestStart:  base.Add(time.Hour),
			Spans: []tracesink.Span{{
				TraceID:    hex('1', 32),
				SpanID:     hex('2', 16),
				Name:       "http GET /e0",
				Kind:       "SPAN_KIND_SERVER",
				Start:      base.Add(time.Minute),
				End:        base.Add(time.Minute + 10*time.Millisecond),
				StatusCode: "STATUS_CODE_OK",
				Resource:   map[string]string{"service.name": "svc-001"},
			}},
		},
		objects: []liveworld.EpisodeKubernetesObject{{
			ObservedAt: base.Add(3 * time.Minute),
			JSON: []byte(`{"kind":"Pod","metadata":{"name":"svc-001-abc","uid":"` + fakeRuntimePodUID + `",` +
				`"labels":{"app.kubernetes.io/name":"svc-001","arena.aiops/owned":"true"}},` +
				`"spec":{"containers":[{"name":"arena-node"}]},` +
				`"status":{"phase":"Running","containerStatuses":[{"name":"arena-node","ready":true,"restartCount":0,"state":{"running":{}}}]}}`),
		}},
		destroy:  liveworld.DestroyResult{DeleteRequested: true, VerifiedGone: true},
		stageErr: map[string]error{},
	}
}

func newEnv(t *testing.T, s *fakeSession) *Environment {
	t.Helper()

	env, err := New(Options{Session: s, Resolver: stubResolver{}, Clock: fastClock{}, Warm: time.Millisecond, MetricStep: time.Second})
	if err != nil {
		t.Fatalf("new environment: %v", err)
	}
	// An observation window is only ever collected after an admitted
	// baseline, which starts the continuous log capture: model that state.
	capture, err := s.StartLogCapture(context.Background(), fastClock{}.Now)
	if err != nil {
		t.Fatalf("start log capture: %v", err)
	}
	env.logCapture = capture

	return env
}

// fastClock is real wall time with instant sleeps, so stage-order tests do
// not wait out a warm interval.
type fastClock struct{}

func (fastClock) Now() time.Time                                    { return base }
func (fastClock) SleepUntil(ctx context.Context, _ time.Time) error { return ctx.Err() }

func window() brainview.Window {
	return brainview.Window{Start: base, End: base.Add(12 * time.Minute)}
}

// TestMaterializeReturnsTheEvaluatorClassWorldIdentity.
func TestMaterializeReturnsTheEvaluatorClassWorldIdentity(t *testing.T) {
	t.Parallel()

	s := healthySession()
	world, err := newEnv(t, s).Materialize(context.Background())
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if world.Seed != 47001 {
		t.Errorf("seed=%d", world.Seed)
	}
	if world.Identity.WorldBundleSHA256 != hex('a', 64) || world.Identity.WorldTruthSHA256 != hex('b', 64) {
		t.Errorf("identity=%+v", world.Identity)
	}
	if len(world.Slots) == 0 {
		t.Error("the private slot mapping is missing from the truth input")
	}
}

// TestMaterializeRefusesAnIncompleteIdentity: sealing a truth over a
// half-known world would produce an archive whose provenance cannot be
// checked.
func TestMaterializeRefusesAnIncompleteIdentity(t *testing.T) {
	t.Parallel()

	s := healthySession()
	s.identity.WorldTruthSHA256 = ""

	if _, err := newEnv(t, s).Materialize(context.Background()); !errors.Is(err, ErrEnvironment) {
		t.Fatalf("err=%v want ErrEnvironment", err)
	}
}

// TestTrafficProfileFailsClosedWhenTheWorldDoesNotDriveIt. The live world's
// traffic is an in-cluster generator fixed at generation time, so the
// environment verifies the plan's profile and refuses to run an episode
// whose real traffic differs from what its plan declares.
func TestTrafficProfileFailsClosedWhenTheWorldDoesNotDriveIt(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		rps     int
		profile trafficprofile.Profile
	}{
		"rate mismatch": {rps: 17, profile: trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10}},
		"unrealizable shape": {rps: 10, profile: trafficprofile.Profile{
			Kind: trafficprofile.Burst, BaseRPS: 10, PeakRPS: 80,
			BurstDuration: 5 * time.Second, BurstPeriod: 30 * time.Second,
		}},
		"invalid profile": {rps: 10, profile: trafficprofile.Profile{Kind: trafficprofile.Normal}},
	} {
		t.Run(name, func(t *testing.T) {
			s := healthySession()
			s.rps = tc.rps
			env := newEnv(t, s)

			if err := env.Warm(context.Background(), tc.profile); !errors.Is(err, ErrTrafficUnrealizable) {
				t.Errorf("warm err=%v want ErrTrafficUnrealizable", err)
			}
			if err := env.DriveTraffic(context.Background(), tc.profile, fault.ObservationWindow{Start: base, End: base.Add(12 * time.Minute)}); !errors.Is(err, ErrTrafficUnrealizable) {
				t.Errorf("drive err=%v want ErrTrafficUnrealizable", err)
			}
		})
	}
}

// TestCollectProducesTheFourPlanesAndBrainviewAcceptsThem.
func TestCollectProducesTheFourPlanesAndBrainviewAcceptsThem(t *testing.T) {
	t.Parallel()

	s := healthySession()
	in, err := newEnv(t, s).Collect(context.Background(), window())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	in.Window = window()

	view, err := brainview.Build(in)
	if err != nil {
		t.Fatalf("brainview build: %v", err)
	}

	if view.Completeness.Metrics.Status != brainview.PlaneComplete {
		t.Errorf("metrics=%s", view.Completeness.Metrics.Status)
	}
	if view.Completeness.Logs.Status != brainview.PlaneComplete {
		t.Errorf("logs=%s", view.Completeness.Logs.Status)
	}
	if view.Completeness.Traces.Status != brainview.PlaneComplete {
		t.Errorf("traces=%s", view.Completeness.Traces.Status)
	}
	if view.Completeness.Kubernetes.Status != brainview.PlaneIncomplete {
		t.Errorf("kubernetes=%s; a single read covers an instant, not the window", view.Completeness.Kubernetes.Status)
	}

	if len(view.Metrics) == 0 {
		t.Error("no metric series survived projection")
	}
	if len(view.Logs) == 0 {
		t.Error("no log record survived projection")
	}
	if len(view.Traces) != 1 {
		t.Fatalf("traces=%d want 1", len(view.Traces))
	}
	if view.Traces[0].Service != "svc-001" {
		t.Errorf("span service=%q; traces are the topology plane", view.Traces[0].Service)
	}
	if len(view.Kubernetes.Pods) != 1 {
		t.Errorf("kubernetes pods=%d", len(view.Kubernetes.Pods))
	}

	if _, err := brainview.Marshal(view); err != nil {
		t.Fatalf("marshal: %v", err)
	}
}

// TestMetricSamplesKeepPrometheusInstants.
func TestMetricSamplesKeepPrometheusInstants(t *testing.T) {
	t.Parallel()

	s := healthySession()
	in, err := newEnv(t, s).Collect(context.Background(), window())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	samples := in.Metrics.Series[0].Samples
	if len(samples) != 2 {
		t.Fatalf("samples=%d want 2", len(samples))
	}
	if !samples[0].At.Equal(base.Add(time.Minute)) {
		t.Errorf("sample 0 at=%s want %s", samples[0].At, base.Add(time.Minute))
	}
	if !samples[1].At.Equal(base.Add(2*time.Minute + 500*time.Millisecond)) {
		t.Errorf("sample 1 at=%s; a fractional Prometheus instant was lost", samples[1].At)
	}
	if samples[0].Value != "7" {
		t.Errorf("value=%q; Prometheus lexical values must not be rounded", samples[0].Value)
	}
}

// TestAnUnavailablePlaneIsNeverReportedAsAnEmptyCompletePlane is the
// completeness invariant: "not observed" must be distinguishable from
// "observed, and nothing happened".
func TestAnUnavailablePlaneIsNeverReportedAsAnEmptyCompletePlane(t *testing.T) {
	t.Parallel()

	for name, mutate := range map[string]func(*fakeSession){
		"telemetry source down": func(s *fakeSession) {
			s.telemetryErr = errors.New("prometheus unreachable")
			s.metrics, s.logs = liveworld.EpisodeMetrics{}, liveworld.EpisodeLogs{}
		},
		"trace sink down": func(s *fakeSession) {
			s.traceErr = errors.New("sink unreachable")
			s.spans = tracesink.Document{}
		},
		"kubernetes read failed": func(s *fakeSession) {
			s.kubeErr = errors.New("kubectl failed")
			s.objects = nil
		},
		"kubernetes returned nothing": func(s *fakeSession) { s.objects = nil },
	} {
		t.Run(name, func(t *testing.T) {
			s := healthySession()
			mutate(s)

			in, err := newEnv(t, s).Collect(context.Background(), window())
			if err != nil {
				t.Fatalf("collect must not fail for an unavailable plane: %v", err)
			}
			in.Window = window()
			view, err := brainview.Build(in)
			if err != nil {
				t.Fatalf("brainview build: %v", err)
			}

			statuses := []brainview.PlaneStatus{
				view.Completeness.Logs.Status,
				view.Completeness.Metrics.Status,
				view.Completeness.Traces.Status,
				view.Completeness.Kubernetes.Status,
			}
			missing := 0
			for _, s := range statuses {
				if s == brainview.PlaneMissing {
					missing++
				}
			}
			if missing == 0 {
				t.Fatalf("an unavailable source produced no MISSING plane: %v", statuses)
			}
		})
	}
}

// TestDroppedSpansAreReportedIncompleteNotComplete: spans evicted from
// inside the window make it INCOMPLETE, covering only what follows the
// eviction watermark.
func TestDroppedSpansAreReportedIncompleteNotComplete(t *testing.T) {
	t.Parallel()

	s := healthySession()
	s.spans.Received = 40
	s.spans.Dropped = 12
	s.spans.EvictedThrough = base.Add(4 * time.Minute)
	s.spans.Oldest = base.Add(4 * time.Minute)

	in, err := newEnv(t, s).Collect(context.Background(), window())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	in.Window = window()
	view, err := brainview.Build(in)
	if err != nil {
		t.Fatalf("brainview build: %v", err)
	}

	if view.Completeness.Traces.Status != brainview.PlaneIncomplete {
		t.Fatalf("traces=%s want INCOMPLETE when the sink dropped spans", view.Completeness.Traces.Status)
	}
	covered := view.Completeness.Traces.Covered
	if covered == nil || !covered.Start.Equal(base.Add(4*time.Minute+time.Nanosecond)) {
		t.Fatalf("covered=%+v want to start just after the eviction watermark", covered)
	}
}

// TestDestroyRequiresVerifiedRemoval: a delete that was requested but never
// verified must not be reported as a completed cleanup.
func TestDestroyRequiresVerifiedRemoval(t *testing.T) {
	t.Parallel()

	s := healthySession()
	s.destroy = liveworld.DestroyResult{DeleteRequested: true}

	if err := newEnv(t, s).Destroy(context.Background()); err == nil {
		t.Fatal("an unverified destroy was accepted")
	}

	absent := healthySession()
	absent.destroy = liveworld.DestroyResult{AlreadyAbsent: true}
	if err := newEnv(t, absent).Destroy(context.Background()); err != nil {
		t.Fatalf("an already-absent namespace must be a clean destroy: %v", err)
	}
}

// TestBaselineCaptureFailsWhenAPlaneCannotBeReadAtAll is deliberate: the
// baseline is where an unreachable collector must stop the episode, rather
// than the archive quietly recording a MISSING plane for the whole run.
func TestBaselineCaptureProvesEveryPlaneAnswers(t *testing.T) {
	t.Parallel()

	s := healthySession()
	env := newEnv(t, s)
	if err := env.CaptureBaseline(context.Background(), episodeharness.TelemetryPolicy{}); err != nil {
		t.Fatalf("baseline: %v", err)
	}

	got := s.Calls()
	want := map[string]bool{"collect-telemetry": true, "collect-traces": true, "collect-kubernetes": true}
	for _, call := range got {
		delete(want, call)
	}
	if len(want) != 0 {
		t.Fatalf("baseline did not read every plane; missing %v (calls %v)", want, got)
	}
}

// TestKubernetesObjectsAreNeverProjectedByTheEnvironment: the environment
// must hand raw objects over untouched so that brainview.Build remains the
// single allowlist. A projection here would be a second, unreviewed one.
func TestKubernetesObjectsAreNeverProjectedByTheEnvironment(t *testing.T) {
	t.Parallel()

	raw := []byte(`{"kind":"Pod","metadata":{"name":"svc-001-abc","labels":{"app.kubernetes.io/name":"svc-001","arena.aiops/owned":"true"}},` +
		`"spec":{"containers":[{"image":"secret-registry/private@sha256:deadbeef","env":[{"name":"PGPASSWORD","value":"hunter2"}]}]},` +
		`"status":{"phase":"Running"}}`)

	s := healthySession()
	s.objects = []liveworld.EpisodeKubernetesObject{{ObservedAt: base.Add(time.Minute), JSON: raw}}

	in, err := newEnv(t, s).Collect(context.Background(), window())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(in.Kubernetes.Objects) != 1 || string(in.Kubernetes.Objects[0].JSON) != string(raw) {
		t.Fatal("the environment altered the raw Kubernetes object")
	}

	in.Window = window()
	view, err := brainview.Build(in)
	if err != nil {
		t.Fatalf("brainview build: %v", err)
	}
	encoded, err := brainview.Marshal(view)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, forbidden := range []string{"hunter2", "PGPASSWORD", "secret-registry", "deadbeef"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Errorf("the Brain-visible view leaked %q", forbidden)
		}
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode view: %v", err)
	}
}

var _ episodeharness.Environment = (*Environment)(nil)
