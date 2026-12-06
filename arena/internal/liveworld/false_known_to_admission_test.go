package liveworld

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/queue"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"github.com/twmb/franz-go/pkg/kgo"
)

// LIVE-P2-01 across components: Kafka reporter -> arena-node metric registry
// -> Prometheus range query (the one Gate-B selector) -> archived BrainView ->
// dataset admission. Admission trusts queue_depth_known by contract, so the
// reporter is the trust boundary: when the consumer cannot measure its
// backlog, what reaches admission must be an unknown signal, never a known
// zero, and the episode must not become TRAINABLE.

// p201PausedSession is a fetch-paused Kafka consumer: no records arrive, and
// after one caught-up measurement every broker read overruns its bound (the
// state of the live counterexample, whose broker lag reached 68).
type p201PausedSession struct {
	mu       sync.Mutex
	measured bool
}

func (*p201PausedSession) Poll(ctx context.Context) (*kgo.Record, error) {
	<-ctx.Done()

	return nil, ctx.Err()
}
func (*p201PausedSession) Commit(context.Context, *kgo.Record) error { return nil }
func (*p201PausedSession) AllowRebalance()                           {}
func (s *p201PausedSession) Backlog(ctx context.Context, _ string) (int64, error) {
	s.mu.Lock()
	first := !s.measured
	s.measured = true
	s.mu.Unlock()
	if first {
		return 0, nil
	}
	<-ctx.Done()

	return 0, ctx.Err()
}

// p201Scrape is what one Prometheus scrape of the consumer's registry saw.
type p201Scrape struct {
	depth        float64
	depthPresent bool
	known        float64
	knownPresent bool
}

func p201Gather(t *testing.T, m *telemetry.Metrics) p201Scrape {
	t.Helper()
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var s p201Scrape
	for _, f := range families {
		for _, metric := range f.GetMetric() {
			slot := ""
			for _, l := range metric.GetLabel() {
				if l.GetName() == "queue_slot" {
					slot = l.GetValue()
				}
			}
			if slot != "q0" {
				continue
			}
			switch f.GetName() {
			case "queue_depth":
				s.depth, s.depthPresent = metric.GetGauge().GetValue(), true
			case "queue_depth_known":
				s.known, s.knownPresent = metric.GetGauge().GetValue(), true
			}
		}
	}

	return s
}

// p201Series is one exported series whose value may be absent at a step.
type p201Series struct {
	labels map[string]string
	value  func(i int) (float64, bool)
}

var p201SelectorShape = regexp.MustCompile(`^\{namespace="([a-z0-9-]+)",__name__=~"([a-z_|]+)"\}$`)

// p201Prometheus evaluates exactly the Gate-B selector like PromQL (exact
// namespace, anchored name regexp) and leaves a step out where the series
// had no sample, as Prometheus does for a deleted gauge.
func p201Prometheus(t *testing.T, series []p201Series) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		m := p201SelectorShape.FindStringSubmatch(q.Get("query"))
		if r.URL.Path != "/api/v1/query_range" || m == nil {
			http.Error(w, "unsupported query", http.StatusBadRequest)

			return
		}
		names := regexp.MustCompile(`^(?:` + m[2] + `)$`)
		start, _ := time.Parse(time.RFC3339Nano, q.Get("start"))
		end, _ := time.Parse(time.RFC3339Nano, q.Get("end"))
		step, _ := strconv.ParseFloat(q.Get("step"), 64)
		type result struct {
			Metric map[string]string `json:"metric"`
			Values [][]any           `json:"values"`
		}
		results := []result{}
		for _, s := range series {
			if s.labels["namespace"] != m[1] || !names.MatchString(s.labels["__name__"]) {
				continue
			}
			res := result{Metric: s.labels}
			i := 0
			for at := start; !at.After(end); at = at.Add(time.Duration(step * float64(time.Second))) {
				if v, ok := s.value(i); ok {
					res.Values = append(res.Values, []any{json.Number(strconv.FormatInt(at.Unix(), 10)), strconv.FormatFloat(v, 'f', -1, 64)})
				}
				i++
			}
			if len(res.Values) > 0 {
				results = append(results, res)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": results}}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
}

// p201Decide runs one exported timeline through the production Gate-B chain.
func p201Decide(t *testing.T, series []p201Series) (dataset.SignalFacts, dataset.Decision) {
	t.Helper()
	server := httptest.NewServer(p201Prometheus(t, series))
	defer server.Close()
	request, err := parseEpisodeFinalizeRequest([]string{
		"-episode-id", "episode-201",
		"-world-bundle-sha256", strings.Repeat("a", 64),
		"-materialized-bundle-sha256", strings.Repeat("b", 64),
		"-execution-bundle-sha256", strings.Repeat("c", 64),
		"-namespace", fcp201Namespace,
		"-kubectl-context", "kind-arena-test",
		"-kubernetes-cluster", "arena-test",
		"-kube-system-uid", "11111111-1111-1111-1111-111111111111",
		"-start", fcp201Start.Format(time.RFC3339Nano),
		"-end", fcp201End.Format(time.RFC3339Nano),
		"-step", "15s",
		"-capture-phase", string(EpisodeCaptureFinal),
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	artifact, err := episodeFinalizer{
		querier:  prometheusRangeClient{baseURL: server.URL, client: server.Client()},
		recorder: fileEpisodeTelemetryRecorder{root: t.TempDir()},
	}.Finalize(context.Background(), request)
	if err != nil {
		t.Fatalf("finalize: %v", err)
	}
	view, err := brainview.Build(brainview.Input{
		Window:     brainview.Window{Start: fcp201Start, End: fcp201End},
		Metrics:    episodeMetricsFromTelemetry(artifact).MetricInput(),
		Logs:       brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
		Traces:     brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
		Kubernetes: brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	archived, err := brainview.Marshal(view)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	facts := dataset.InspectBrainView(archived, dataset.PlanePolicy{Required: []string{"metrics"}, SignalMaxGap: time.Minute},
		[]dataset.RequiredSignal{{Name: "queue_depth", Service: "svc-010", Slot: "q0"}})
	decision := dataset.Decide(dataset.Evidence{
		EpisodeState: dataset.StateArchived, Validity: dataset.ValidityValid,
		EffectiveRPS: 1, BaselineObservedRPS: 1,
		ObservationStart: fcp201Start.UnixNano(), ObservationEnd: fcp201End.UnixNano(),
		Faults: []dataset.FaultFacts{{
			Actuation: dataset.ActuationApplied, Effect: dataset.EffectObserved, Recovery: dataset.RecoveryRecovered,
			AppliedAt: fcp201Start.Add(3 * time.Minute).UnixNano(), RemovedAt: fcp201Start.Add(4 * time.Minute).UnixNano(),
		}},
		ArchiveFinalized: true, ArchiveReadable: true, BrainViewValid: facts.Valid,
		RequiredPlanesComplete: facts.PlanesComplete, TruthPresent: true,
		RequiredSignals: facts.Signals, CleanupState: dataset.CleanupStateComplete,
	})
	if len(facts.Signals) != 1 {
		t.Fatalf("signals %+v", facts.Signals)
	}

	return facts.Signals[0], decision
}

func p201Timeline(scrapes []p201Scrape) []p201Series {
	const steps = 49 // 12 min at 15 s, both ends inclusive
	at := func(i int) p201Scrape { return scrapes[i*len(scrapes)/steps] }
	labels := func(name string) map[string]string {
		return fcp201Labels(name, "service", "svc-010", "queue_slot", "q0", "pod", "svc-010-abc")
	}

	return []p201Series{
		{labels("queue_depth"), func(i int) (float64, bool) { s := at(i); return s.depth, s.depthPresent }},
		{labels("queue_depth_known"), func(i int) (float64, bool) { s := at(i); return s.known, s.knownPresent }},
	}
}

func TestLiveP201FalseKnownZeroCannotBecomeTrainable(t *testing.T) {
	metrics, err := telemetry.NewMetrics("svc-010")
	if err != nil {
		t.Fatal(err)
	}
	runner := queue.NewKafkaConsumerRunner(&p201PausedSession{}, nil, "svc-010")
	runner.SetMetrics(metrics, config.AssignSlots(config.Config{Consumers: []config.ConsumerConfig{{Queue: "queue-001", Concurrency: 1}}}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runner.Run(ctx, config.ConsumerConfig{Queue: "queue-001", Concurrency: 1}, func(context.Context, queue.Message) error { return nil })
	}()

	// Scrape the real registry like Prometheus while the paused consumer
	// cannot measure its backlog.
	var scrapes []p201Scrape
	for i := 0; i < 50; i++ {
		scrapes = append(scrapes, p201Gather(t, metrics))
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	<-done

	sawMeasuredZero := false
	for i, s := range scrapes {
		if s.knownPresent && s.known == 1 && s.depthPresent && s.depth == 0 {
			sawMeasuredZero = true
			// A caught-up zero may be advertised only while it is fresh.
			if time.Duration(i)*100*time.Millisecond > 3*time.Second {
				t.Fatalf("scrape %d (%.1fs): queue_depth=0 still known long after the last measurement", i, float64(i)/10)
			}
		}
	}
	if !sawMeasuredZero {
		t.Fatal("the one successful caught-up measurement was never exported")
	}
	last := scrapes[len(scrapes)-1]
	if last.knownPresent && last.known == 1 {
		t.Fatalf("final scrape still advertises a known depth: %+v", last)
	}

	facts, decision := p201Decide(t, p201Timeline(scrapes))
	if facts.Known {
		t.Fatalf("admission read the unmeasured backlog as known: %+v", facts)
	}
	if decision.Disposition == dataset.Trainable {
		t.Fatalf("an episode whose backlog was never measured became TRAINABLE: %+v", decision)
	}
	unknown := false
	for _, r := range decision.Reasons {
		if r == dataset.ReasonRequiredSignalUnknown || r == dataset.ReasonMissingRequiredTelemetry {
			unknown = true
		}
	}
	if !unknown {
		t.Fatalf("reasons %v, want the required signal refused", decision.Reasons)
	}

	// The same chain fed the pre-repair export (a frozen known zero) admits
	// it: admission trusts the known flag by contract, which is why the
	// reporter above must never produce one it cannot back.
	frozen := make([]p201Scrape, len(scrapes))
	for i := range frozen {
		frozen[i] = p201Scrape{depth: 0, depthPresent: true, known: 1, knownPresent: true}
	}
	if facts, decision := p201Decide(t, p201Timeline(frozen)); !facts.Known || decision.Disposition != dataset.Trainable {
		t.Fatalf("control: frozen known zero facts %+v decision %+v; the chain no longer shows the trust boundary", facts, decision)
	}
}

// p201LiveTimeline replays the live counterexample: records flow while the
// consumer is caught up, one early broker read overruns its bound (start-up
// contention), then fetching is paused while the producer keeps publishing,
// so the true backlog grows and every later broker read succeeds with it.
type p201LiveTimeline struct {
	start    time.Time
	pauseAt  time.Duration
	reads    int
	readsMu  sync.Mutex
	perTenth float64
}

func (s *p201LiveTimeline) trueLag(at time.Time) float64 {
	if d := at.Sub(s.start); d > s.pauseAt {
		return float64(int((d - s.pauseAt) / (100 * time.Millisecond)))
	}

	return 0
}

func (s *p201LiveTimeline) Poll(ctx context.Context) (*kgo.Record, error) {
	if time.Since(s.start) > s.pauseAt {
		<-ctx.Done() // fetch paused: no record reaches the consumer

		return nil, ctx.Err()
	}
	time.Sleep(50 * time.Millisecond)

	return &kgo.Record{Topic: "queue-001", Headers: []kgo.RecordHeader{{Key: "event_id", Value: []byte("event-p201")}}, Value: []byte("x")}, nil
}
func (*p201LiveTimeline) Commit(context.Context, *kgo.Record) error { return nil }
func (*p201LiveTimeline) AllowRebalance()                           {}
func (s *p201LiveTimeline) Backlog(ctx context.Context, _ string) (int64, error) {
	s.readsMu.Lock()
	s.reads++
	first := s.reads == 1
	s.readsMu.Unlock()
	if first {
		<-ctx.Done() // one slow broker read at start-up

		return 0, ctx.Err()
	}

	return int64(s.trueLag(time.Now())), nil
}

func TestLiveP201PausedBacklogIsReportedNotFrozen(t *testing.T) {
	metrics, err := telemetry.NewMetrics("svc-010")
	if err != nil {
		t.Fatal(err)
	}
	session := &p201LiveTimeline{start: time.Now(), pauseAt: 2 * time.Second}
	runner := queue.NewKafkaConsumerRunner(session, nil, "svc-010")
	runner.SetMetrics(metrics, config.AssignSlots(config.Config{Consumers: []config.ConsumerConfig{{Queue: "queue-001", Concurrency: 1}}}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runner.Run(ctx, config.ConsumerConfig{Queue: "queue-001", Concurrency: 1}, func(context.Context, queue.Message) error { return nil })
	}()

	var scrapes []p201Scrape
	for i := 0; i < 60; i++ {
		s := p201Gather(t, metrics)
		lag := session.trueLag(time.Now())
		// Reporter honesty against the independent truth: a known value is
		// never a zero standing in for a real backlog.
		if s.knownPresent && s.known == 1 && s.depthPresent && s.depth == 0 && lag >= 15 {
			cancel()
			<-done
			t.Fatalf("scrape %d: queue_depth=0 known=1 while the true backlog is %.0f (LIVE-P2-01)", i, lag)
		}
		scrapes = append(scrapes, s)
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	<-done

	peak := 0.0
	for _, s := range scrapes {
		if s.knownPresent && s.known == 1 && s.depth > peak {
			peak = s.depth
		}
	}
	if peak < 20 {
		t.Fatalf("paused backlog peaked at %.0f known; the reporter did not follow the real growth", peak)
	}
	// The Brain-visible window opens after the baseline, i.e. after the
	// consumer's first measurement; start-up before it is not in the window.
	first := 0
	for first < len(scrapes) && !(scrapes[first].knownPresent && scrapes[first].known == 1) {
		first++
	}
	facts, decision := p201Decide(t, p201Timeline(scrapes[first:]))
	if !facts.Present || !facts.Known || decision.Disposition != dataset.Trainable {
		t.Fatalf("an honestly measured, growing backlog: facts %+v decision %+v", facts, decision)
	}
}
