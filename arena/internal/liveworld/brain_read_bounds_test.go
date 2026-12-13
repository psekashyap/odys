package liveworld

// The Brain-step reads are bounded, each by its own deadline and all
// together by one overall budget, against a fake Prometheus that stalls the
// 5 s requests over real HTTP through the production client (no client
// timeout, exactly as production_dependencies.go builds it). A bound drops
// only the Brain plane (READ_TIMEOUT); the Factory artifact is recorded
// byte for byte as on the 72427b7 path and the capture context is still
// alive for the log finalizer. STOP during a 5 s read stops it at once
// (READ_FAILED, never READ_TIMEOUT).

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// r2StallProm answers the Factory Step read (step=15) from dcPrometheus and
// holds every Brain-step request (step=5) whose query matches stall until
// the request is cancelled; delay delays (then serves) the others.
type r2StallProm struct {
	p       *dcPrometheus
	stall   func(query string) bool
	delay   func(query string) time.Duration
	arrived chan string
	// delay15 delays the Factory Step read itself.
	delay15 time.Duration
	mu      sync.Mutex
	held    int
}

func (s *r2StallProm) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("step") == "5" {
		query := q.Get("query")
		if s.arrived != nil {
			select {
			case s.arrived <- query:
			default:
			}
		}
		if s.stall != nil && s.stall(query) {
			s.mu.Lock()
			s.held++
			s.mu.Unlock()
			<-r.Context().Done()

			return
		}
		if s.delay != nil {
			select {
			case <-time.After(s.delay(query)):
			case <-r.Context().Done():
				return
			}
		}
	}
	if q.Get("step") == "15" && s.delay15 > 0 {
		time.Sleep(s.delay15)
	}
	s.p.ServeHTTP(w, r)
}

func (s *r2StallProm) heldCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.held
}

func r2Request(t *testing.T, dual bool) episodeFinalizeRequest {
	t.Helper()
	start, end := dcExactWindow()
	request, err := parseEpisodeFinalizeRequest(dcFinalizeArgs(dcNamespace, start, end, dual))
	if err != nil {
		t.Fatal(err)
	}

	return request
}

// r2Recorded is the one recorded telemetry artifact under root.
func r2Recorded(t *testing.T, root string) []byte {
	t.Helper()
	var recorded []byte
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".json") {
			if recorded != nil {
				t.Fatal("more than one recorded artifact")
			}
			recorded, _ = os.ReadFile(path)
		}

		return nil
	})
	if recorded == nil {
		t.Fatal("no recorded artifact")
	}

	return recorded
}

// r2Legacy is the 72427b7 path's recorded artifact for the same data.
func r2Legacy(t *testing.T) []byte {
	start, end := dcExactWindow()
	_, rec := dcFinalize(t, &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)}, start, end, false)

	return rec
}

func r2Finalizer(t *testing.T, srv *httptest.Server, read, budget time.Duration) (episodeFinalizer, string) {
	root := t.TempDir()

	return episodeFinalizer{
		// The production client: &http.Client{} with no timeout.
		querier:   prometheusRangeClient{baseURL: srv.URL, client: &http.Client{}},
		recorder:  fileEpisodeTelemetryRecorder{root: root},
		brainRead: read, brainBudget: budget,
	}, root
}

func TestR2BrainReadBoundsDefaults(t *testing.T) {
	var f episodeFinalizer
	if f.brainReadTimeout() != 60*time.Second || f.brainPlaneBudget() != 75*time.Second {
		t.Fatalf("defaults %v %v", f.brainReadTimeout(), f.brainPlaneBudget())
	}
	if defaultBrainPlaneBudget < defaultBrainReadTimeout {
		t.Fatal("the overall budget must cover one full read")
	}
}

// A stalled selector read is cut at the per-read bound.
func TestR2StalledBrainReadIsCutAtItsOwnDeadline(t *testing.T) {
	start, _ := dcExactWindow()
	legacy := r2Legacy(t)
	s := &r2StallProm{p: &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)},
		stall: func(string) bool { return true }}
	srv := httptest.NewServer(s)
	defer srv.Close()
	const read = 300 * time.Millisecond
	f, root := r2Finalizer(t, srv, read, 10*time.Second)
	// The capture context stands in for the gate's run context: long.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	t0 := time.Now()
	art, err := f.Finalize(ctx, r2Request(t, true))
	took := time.Since(t0)
	if err != nil || art.CaptureStatus != "telemetry_complete" {
		t.Fatalf("the Factory plane must be complete: %v %s", err, art.CaptureStatus)
	}
	if art.brain != nil || art.brainStatus != brainview.Plane5sReadTimeout {
		t.Fatalf("brain %v status %q, want no plane and READ_TIMEOUT", art.brain != nil, art.brainStatus)
	}
	if took < read || took > read+3*time.Second {
		t.Fatalf("Finalize took %v, want about the %v per-read bound", took, read)
	}
	if ctx.Err() != nil {
		t.Fatalf("the capture context was consumed: %v", ctx.Err())
	}
	if !bytes.Equal(r2Recorded(t, root), legacy) {
		t.Fatal("the recorded Factory artifact is not the 72427b7 artifact")
	}
	if s.heldCount() != 1 {
		t.Fatalf("%d Brain reads were held; after the selector timed out none may follow", s.heldCount())
	}
}

// Reads that each stay inside the per-read bound are still cut by the
// overall budget, which is what limits the delay to the episode.
func TestR2BrainPlaneOverallBudgetBindsAcrossReads(t *testing.T) {
	start, _ := dcExactWindow()
	legacy := r2Legacy(t)
	s := &r2StallProm{p: &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)},
		delay: func(string) time.Duration { return time.Second }}
	srv := httptest.NewServer(s)
	defer srv.Close()
	const read, budget = 8 * time.Second, 1500 * time.Millisecond
	f, root := r2Finalizer(t, srv, read, budget)
	t0 := time.Now()
	art, err := f.Finalize(context.Background(), r2Request(t, true))
	took := time.Since(t0)
	if err != nil || art.CaptureStatus != "telemetry_complete" {
		t.Fatalf("%v %s", err, art.CaptureStatus)
	}
	if art.brain != nil || art.brainStatus != brainview.Plane5sReadTimeout {
		t.Fatalf("brain %v status %q", art.brain != nil, art.brainStatus)
	}
	// The selector (1 s) fits, the attempts read (1 s more) is cut by the
	// 1.5 s budget: well before the 8 s per-read bound.
	if took < budget || took >= read {
		t.Fatalf("Finalize took %v: the %v budget must bind before the %v per-read bound", took, budget, read)
	}
	if !bytes.Equal(r2Recorded(t, root), legacy) {
		t.Fatal("the recorded Factory artifact is not the 72427b7 artifact")
	}
}

// A freshness read cut by a bound keeps the freshness rule: the plane is kept without
// freshness (and without its query), it never fails the capture.
func TestR2FreshnessTimeoutKeepsThePlaneWithoutFreshness(t *testing.T) {
	start, _ := dcExactWindow()
	s := &r2StallProm{p: &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)},
		stall: func(q string) bool { return strings.Contains(q, "scrape_timestamp_seconds") }}
	srv := httptest.NewServer(s)
	defer srv.Close()
	// Generous per-read bound: the selector and attempts reads must fit it
	// even on a starved host; only the stalled freshness read reaches it.
	f, _ := r2Finalizer(t, srv, 2*time.Second, 20*time.Second)
	art, err := f.Finalize(context.Background(), r2Request(t, true))
	if err != nil || art.brain == nil || art.brainStatus != "" {
		t.Fatalf("err %v brain %v status %q", err, art.brain != nil, art.brainStatus)
	}
	if b := art.brain.brainMetrics(); b.FreshnessQuery != "" {
		t.Fatalf("a timed-out freshness read left FreshnessQuery %q", b.FreshnessQuery)
	}
}

// STOP (the capture context cancelled) during a stalled 5 s read stops it at
// once with the default bounds, and is READ_FAILED, not READ_TIMEOUT.
func TestR2StopDuringABrainReadReturnsAtOnce(t *testing.T) {
	start, _ := dcExactWindow()
	s := &r2StallProm{p: &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)},
		stall: func(string) bool { return true }, arrived: make(chan string, 1)}
	srv := httptest.NewServer(s)
	defer srv.Close()
	f, root := r2Finalizer(t, srv, 0, 0) // the production bounds: 45 s / 60 s
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan time.Time, 1)
	go func() {
		<-s.arrived
		time.Sleep(100 * time.Millisecond)
		stopped <- time.Now()
		cancel()
	}()
	art, err := f.Finalize(ctx, r2Request(t, true))
	back := time.Since(<-stopped)
	if err != nil || art.CaptureStatus != "telemetry_complete" || len(r2Recorded(t, root)) == 0 {
		t.Fatalf("the Factory artifact recorded before STOP must stand: %v %s", err, art.CaptureStatus)
	}
	if art.brain != nil || art.brainStatus != brainview.Plane5sReadFailed {
		t.Fatalf("brain %v status %q, want READ_FAILED", art.brain != nil, art.brainStatus)
	}
	if back > 2*time.Second {
		t.Fatalf("Finalize returned %v after STOP", back)
	}
}

type r2LogCollector struct {
	ctxErr error
	at     time.Time
	called bool
}

func (c *r2LogCollector) Collect(ctx context.Context, _ episodeTelemetryIdentity, _, _ time.Time) (episodeLogCollection, error) {
	c.called, c.ctxErr, c.at = true, ctx.Err(), time.Now()

	return episodeLogCollection{}, errors.New("r2: no logs in this test")
}

type r2ProofRecorder struct{ ctxErr error }

func (p *r2ProofRecorder) Record(ctx context.Context, _ episodeProofArtifact) error {
	p.ctxErr = ctx.Err()

	return nil
}

// Through FinalizeEpisode (what EpisodeSession.CollectTelemetryDualCadence
// and so liveenv's observation-window collect call): a Prometheus stalling
// every 5 s read holds the finalization for at most the overall budget, and
// the log finalizer and the terminal proof then run on a live capture
// context. Previously they ran only when the run context had expired.
func TestR2FinalizeEpisodeIsNotHeldPastTheBrainBudget(t *testing.T) {
	start, _ := dcExactWindow()
	s := &r2StallProm{p: &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)},
		stall: func(string) bool { return true }}
	srv := httptest.NewServer(s)
	defer srv.Close()
	const budget = 700 * time.Millisecond
	f, _ := r2Finalizer(t, srv, 10*time.Second, budget)
	logs := &r2LogCollector{}
	proof := &r2ProofRecorder{}
	b := productionEpisodeFinalizeBackend{
		finalizer:     f,
		logFinalizer:  episodeLogFinalizer{collector: logs, recorder: fileEpisodeLogRecorder{root: t.TempDir()}},
		proofRecorder: proof,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	t0 := time.Now()
	tel, _, _ := b.FinalizeEpisode(ctx, dcFinalizeArgs(dcNamespace, start, start.Add(12*time.Minute), true))
	took := time.Since(t0)
	if tel.CaptureStatus != "telemetry_complete" || tel.brainStatus != brainview.Plane5sReadTimeout {
		t.Fatalf("telemetry %s brain status %q", tel.CaptureStatus, tel.brainStatus)
	}
	if !logs.called || logs.ctxErr != nil || proof.ctxErr != nil {
		t.Fatalf("log finalizer called=%v ctx=%v proof ctx=%v: they must run on a live capture context", logs.called, logs.ctxErr, proof.ctxErr)
	}
	if d := logs.at.Sub(t0); d > budget+3*time.Second {
		t.Fatalf("the log finalizer started %v after the capture began (budget %v)", d, budget)
	}
	if took > budget+3*time.Second {
		t.Fatalf("FinalizeEpisode took %v, budget %v", took, budget)
	}
}

// The disabled request (no -brain-step) issues only the Factory Step read:
// no Brain read, no bound, no status, the 72427b7 artifact.
func TestR2DisabledRequestIssuesOnlyTheFactoryRead(t *testing.T) {
	start, _ := dcExactWindow()
	legacy := r2Legacy(t)
	s := &r2StallProm{p: &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)},
		stall: func(string) bool { return true }}
	srv := httptest.NewServer(s)
	defer srv.Close()
	f, root := r2Finalizer(t, srv, time.Millisecond, time.Millisecond)
	art, err := f.Finalize(context.Background(), r2Request(t, false))
	if err != nil || art.brain != nil || art.brainStatus != "" || s.heldCount() != 0 {
		t.Fatalf("err %v brain %v status %q held %d", err, art.brain != nil, art.brainStatus, s.heldCount())
	}
	if _, steps := s.p.issued(); len(steps) != 1 || steps[0] != "15" {
		t.Fatalf("issued %v", steps)
	}
	if !bytes.Equal(r2Recorded(t, root), legacy) {
		t.Fatal("the disabled artifact is not the 72427b7 artifact")
	}
}

// The bounds never touch the Factory Step read: one slower than both Brain
// bounds still completes and is recorded as the 72427b7 artifact.
func TestR2FactoryReadHasNoNewBound(t *testing.T) {
	start, _ := dcExactWindow()
	legacy := r2Legacy(t)
	s := &r2StallProm{p: &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)}, delay15: 500 * time.Millisecond}
	srv := httptest.NewServer(s)
	defer srv.Close()
	f, root := r2Finalizer(t, srv, 50*time.Millisecond, 100*time.Millisecond)
	art, err := f.Finalize(context.Background(), r2Request(t, true))
	if err != nil || art.CaptureStatus != "telemetry_complete" {
		t.Fatalf("a slow Factory read must still complete: %v %s", err, art.CaptureStatus)
	}
	if !bytes.Equal(r2Recorded(t, root), legacy) {
		t.Fatal("the recorded Factory artifact is not the 72427b7 artifact")
	}
}
