package liveworld

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
)

// FC-P2-01: dataset admission requires queue_depth's known-state companion
// (queue_depth_known) and a histogram family's _bucket/_count/_sum
// components, but the Gate-B selector named neither, so every queue-backed
// and histogram-backed required signal was unadmittable live while the
// query tests and the admission tests each passed on their own. These tests
// drive the real chain end to end:
//
//	the real Gate-B selector (parseEpisodeFinalizeRequest)
//	-> a Prometheus that evaluates that selector like PromQL
//	-> the real range client and episode finalizer
//	-> the real capture -> EpisodeMetrics -> metric-plane mapping
//	-> brainview.Build / brainview.Marshal (the archived bytes)
//	-> dataset.InspectBrainView and dataset.Decide.
//
// Nothing is added after collection: a series reaches admission only if the
// selector selected it.

// fcp201Series is one exported arena-node series: its labels and its value
// at the i-th step of the window.
type fcp201Series struct {
	labels map[string]string
	value  func(i int) float64
}

// fcp201Prometheus serves /api/v1/query_range for exactly the Gate-B
// selector shape and evaluates it the way PromQL does: exact namespace, and
// a __name__ regular expression anchored to the whole name. Any other query
// shape is refused, so the test cannot pass on a query production does not
// send.
type fcp201Prometheus struct {
	t      *testing.T
	series []fcp201Series

	mu      sync.Mutex
	queries []string
}

var fcp201Selector = regexp.MustCompile(`^\{namespace="([a-z0-9-]+)",__name__=~"([a-z_|]+)"\}$`)

func (p *fcp201Prometheus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v1/query_range" {
		http.NotFound(w, r)

		return
	}
	q := r.URL.Query()
	p.mu.Lock()
	p.queries = append(p.queries, q.Get("query"))
	p.mu.Unlock()

	m := fcp201Selector.FindStringSubmatch(q.Get("query"))
	if m == nil {
		http.Error(w, "unsupported query shape", http.StatusBadRequest)

		return
	}
	names := regexp.MustCompile(`^(?:` + m[2] + `)$`)
	start, err1 := time.Parse(time.RFC3339Nano, q.Get("start"))
	end, err2 := time.Parse(time.RFC3339Nano, q.Get("end"))
	step, err3 := strconv.ParseFloat(q.Get("step"), 64)
	if err1 != nil || err2 != nil || err3 != nil || step <= 0 {
		http.Error(w, "bad range", http.StatusBadRequest)

		return
	}

	type result struct {
		Metric map[string]string `json:"metric"`
		Values [][]any           `json:"values"`
	}
	var results []result
	for _, s := range p.series {
		if s.labels["namespace"] != m[1] || !names.MatchString(s.labels["__name__"]) {
			continue
		}
		res := result{Metric: s.labels}
		i := 0
		for at := start; !at.After(end); at = at.Add(time.Duration(step * float64(time.Second))) {
			res.Values = append(res.Values, []any{
				json.Number(strconv.FormatInt(at.Unix(), 10)),
				strconv.FormatFloat(s.value(i), 'f', -1, 64),
			})
			i++
		}
		results = append(results, res)
	}
	body := map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": results}}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		p.t.Errorf("encode: %v", err)
	}
}

const fcp201Namespace = "arena-episode-201"

func fcp201Labels(name string, kv ...string) map[string]string {
	l := map[string]string{
		"__name__": name, "namespace": fcp201Namespace,
		"job": "arena-node", "instance": "10.244.0.9:8080",
	}
	for i := 0; i+1 < len(kv); i += 2 {
		l[kv[i]] = kv[i+1]
	}

	return l
}

// backlog is the natural shape observed live: idle, growth while the
// consumer is slowed, drain after recovery (Rabbit 0 -> 40 -> 0, Kafka 0 ->
// 78 -> 0 on the Final Candidate).
func backlog(peak float64) func(int) float64 {
	return func(i int) float64 {
		switch {
		case i < 12:
			return 0
		case i < 28:
			return peak * float64(i-11) / 16
		default:
			return 0
		}
	}
}

func constant(v float64) func(int) float64 { return func(int) float64 { return v } }

// fcp201World is the metric material of one world: a queue consumer's
// backlog (with or without its known-state companion), a MinIO client
// histogram, the front door's request counter, and series the Gate-B
// selector must never select.
func fcp201World(service, slot string, peak float64, withKnown bool) []fcp201Series {
	s := []fcp201Series{
		{fcp201Labels("queue_depth", "service", service, "queue_slot", slot, "pod", service+"-abc"), backlog(peak)},
		{fcp201Labels("http_requests_total", "service", "svc-000", "endpoint", "/work", "status", "200"), func(i int) float64 { return float64(15 * i) }},
		{fcp201Labels("datastore_duration_seconds_bucket", "service", "svc-006", "datastore_slot", "d0", "kind", "minio", "op", "get", "le", "0.1"), func(i int) float64 { return float64(i) }},
		{fcp201Labels("datastore_duration_seconds_bucket", "service", "svc-006", "datastore_slot", "d0", "kind", "minio", "op", "get", "le", "+Inf"), func(i int) float64 { return float64(i) }},
		{fcp201Labels("datastore_duration_seconds_count", "service", "svc-006", "datastore_slot", "d0", "kind", "minio", "op", "get"), func(i int) float64 { return float64(i) }},
		{fcp201Labels("datastore_duration_seconds_sum", "service", "svc-006", "datastore_slot", "d0", "kind", "minio", "op", "get"), func(i int) float64 { return float64(i) * 0.006 }},
		// Not metric-plane series: the selector must leave them out.
		{fcp201Labels("scrape_duration_seconds", "service", service), constant(0.01)},
		{map[string]string{"__name__": "queue_depth", "namespace": "arena-episode-999", "service": service, "queue_slot": slot}, constant(999)},
	}
	if withKnown {
		s = append(s, fcp201Series{fcp201Labels("queue_depth_known", "service", service, "queue_slot", slot, "pod", service+"-abc"), constant(1)})
	}

	return s
}

var (
	fcp201Start = time.Date(2026, 9, 24, 15, 0, 0, 0, time.UTC)
	fcp201End   = fcp201Start.Add(12 * time.Minute)
)

// fcp201Admit runs the whole chain for one world and returns the admission
// facts for the required signal, the decision's signal reasons and the
// queries the Prometheus answered.
func fcp201Admit(t *testing.T, world []fcp201Series, required []dataset.RequiredSignal) (dataset.BrainViewFacts, []dataset.Reason, []string, brainview.BrainView) {
	t.Helper()

	prom := &fcp201Prometheus{t: t, series: world}
	server := httptest.NewServer(prom)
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
		t.Fatalf("parse the Gate-B finalize request: %v", err)
	}

	finalizer := episodeFinalizer{
		querier:  prometheusRangeClient{baseURL: server.URL, client: server.Client()},
		recorder: fileEpisodeTelemetryRecorder{root: t.TempDir()},
	}
	artifact, err := finalizer.Finalize(context.Background(), request)
	if err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if artifact.CaptureStatus != "telemetry_complete" {
		t.Fatalf("capture status %q (%s), want telemetry_complete", artifact.CaptureStatus, artifact.IncompleteReason)
	}

	metrics := episodeMetricsFromTelemetry(artifact)
	view, err := brainview.Build(brainview.Input{
		Window:     brainview.Window{Start: fcp201Start, End: fcp201End},
		Metrics:    metrics.MetricInput(),
		Logs:       brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
		Traces:     brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
		Kubernetes: brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
	})
	if err != nil {
		t.Fatalf("build the BrainView: %v", err)
	}
	archived, err := brainview.Marshal(view)
	if err != nil {
		t.Fatalf("marshal the BrainView: %v", err)
	}

	facts := dataset.InspectBrainView(archived, dataset.PlanePolicy{Required: []string{"metrics"}, SignalMaxGap: time.Minute}, required)
	decision := dataset.Decide(dataset.Evidence{
		ArchiveReadable:        true,
		BrainViewValid:         facts.Valid,
		RequiredPlanesComplete: facts.PlanesComplete,
		TruthPresent:           true,
		RequiredSignals:        facts.Signals,
	})
	var signalReasons []dataset.Reason
	for _, r := range decision.Reasons {
		if r == dataset.ReasonRequiredSignalUnknown || r == dataset.ReasonMissingRequiredTelemetry {
			signalReasons = append(signalReasons, r)
		}
	}

	prom.mu.Lock()
	defer prom.mu.Unlock()

	return facts, signalReasons, append([]string(nil), prom.queries...), view
}

func TestFCP201GateBQueryToAdmissionAcceptsKnownQueueBacklog(t *testing.T) {
	for _, c := range []struct {
		name, service, slot string
		peak                float64
	}{
		{"rabbitmq", "svc-013", "q0", 40},
		{"kafka", "svc-007", "q0", 78},
	} {
		t.Run(c.name, func(t *testing.T) {
			facts, reasons, queries, view := fcp201Admit(t, fcp201World(c.service, c.slot, c.peak, true),
				[]dataset.RequiredSignal{{Name: "queue_depth", Service: c.service, Slot: c.slot}})

			if len(queries) != 1 || !fcp201Selector.MatchString(queries[0]) {
				t.Fatalf("Prometheus answered %q, want the one Gate-B selector", queries)
			}
			if !facts.Valid || !facts.PlanesComplete || len(facts.Signals) != 1 {
				t.Fatalf("facts %+v", facts)
			}
			if s := facts.Signals[0]; !s.Present || !s.Known {
				t.Fatalf("queue_depth facts %+v, want present and known", s)
			}
			if len(reasons) != 0 {
				t.Fatalf("signal reasons %v, want none", reasons)
			}

			// The companion reached the archived plane with the signal's own
			// scope and the backlog shape intact.
			var depth, known []brainview.MetricSeries
			for _, s := range view.Metrics {
				if s.Service != c.service || s.QueueSlot != c.slot {
					continue
				}
				switch s.Name {
				case "queue_depth":
					depth = append(depth, s)
				case "queue_depth_known":
					known = append(known, s)
				}
			}
			if len(depth) != 1 || len(known) != 1 {
				t.Fatalf("archived queue_depth %d / queue_depth_known %d series, want 1/1", len(depth), len(known))
			}
			if len(depth[0].Samples) != len(known[0].Samples) {
				t.Fatalf("companion samples %d, signal samples %d", len(known[0].Samples), len(depth[0].Samples))
			}
			peak := 0.0
			for i, smp := range depth[0].Samples {
				if !smp.At.Equal(known[0].Samples[i].At) {
					t.Fatalf("sample %d: signal at %s, companion at %s", i, smp.At, known[0].Samples[i].At)
				}
				if smp.Value > peak {
					peak = smp.Value
				}
			}
			first, last := depth[0].Samples[0].Value, depth[0].Samples[len(depth[0].Samples)-1].Value
			if first != 0 || last != 0 || peak != c.peak {
				t.Fatalf("archived backlog %v .. %v .. %v, want 0 .. %v .. 0", first, peak, last, c.peak)
			}
		})
	}
}

func TestFCP201QueueDepthWithoutKnownCompanionFailsClosed(t *testing.T) {
	facts, reasons, _, view := fcp201Admit(t, fcp201World("svc-013", "q0", 40, false),
		[]dataset.RequiredSignal{{Name: "queue_depth", Service: "svc-013", Slot: "q0"}})

	if s := facts.Signals[0]; !s.Present || s.Known {
		t.Fatalf("queue_depth facts %+v, want present and NOT known", s)
	}
	if len(reasons) != 1 || reasons[0] != dataset.ReasonRequiredSignalUnknown {
		t.Fatalf("signal reasons %v, want [%s]", reasons, dataset.ReasonRequiredSignalUnknown)
	}
	for _, s := range view.Metrics {
		if s.Name == "queue_depth_known" {
			t.Fatalf("a queue_depth_known series appeared that the world never exported: %+v", s)
		}
	}
}

func TestFCP201GateBQueryCarriesHistogramComponentsToAdmission(t *testing.T) {
	facts, reasons, _, view := fcp201Admit(t, fcp201World("svc-013", "q0", 40, true),
		[]dataset.RequiredSignal{{Name: "datastore_duration_seconds", Service: "svc-006", Slot: "d0"}})

	if s := facts.Signals[0]; !s.Present || !s.Known {
		t.Fatalf("datastore_duration_seconds facts %+v, want present and known", s)
	}
	if len(reasons) != 0 {
		t.Fatalf("signal reasons %v, want none", reasons)
	}
	got := map[string]bool{}
	for _, s := range view.Metrics {
		got[s.Name] = true
	}
	for _, name := range []string{"datastore_duration_seconds_bucket", "datastore_duration_seconds_count", "datastore_duration_seconds_sum", "http_requests_total", "queue_depth", "queue_depth_known"} {
		if !got[name] {
			t.Fatalf("archived plane lacks %s (has %v)", name, got)
		}
	}
	if got["scrape_duration_seconds"] {
		t.Fatalf("a non-plane series was selected")
	}
	for _, s := range view.Metrics {
		if s.Name == "queue_depth" && s.Samples[0].Value == 999 {
			t.Fatalf("another namespace's series was selected")
		}
	}
}

// The selector and the BrainView metric catalogue can never drift apart
// again: every projected series name is selected, by its exact anchored name.
func TestFCP201SelectorCoversEveryProjectedSeries(t *testing.T) {
	m := fcp201Selector.FindStringSubmatch(boundedEpisodeTelemetryQuery(fcp201Namespace))
	if m == nil {
		t.Fatalf("selector shape changed: %s", boundedEpisodeTelemetryQuery(fcp201Namespace))
	}
	selected := regexp.MustCompile(`^(?:` + m[2] + `)$`)
	names := brainview.MetricSeriesNames()
	if len(names) == 0 {
		t.Fatal("no projected series names")
	}
	for _, name := range names {
		if !selected.MatchString(name) {
			t.Errorf("projected series %s is not selected", name)
		}
	}
	for _, name := range []string{"queue_depth_known", "http_request_duration_seconds_bucket", "queue_consume_duration_seconds_count", "datastore_object_size_bytes_sum", "up"} {
		if !selected.MatchString(name) {
			t.Errorf("%s is not selected", name)
		}
	}
	// A histogram base name is never a series of its own.
	for _, base := range []string{"http_request_duration_seconds", "datastore_duration_seconds"} {
		for _, name := range names {
			if name == base {
				t.Errorf("histogram base name %s listed as a series", base)
			}
		}
	}
	if !strings.HasPrefix(m[0], fmt.Sprintf(`{namespace=%q`, fcp201Namespace)) {
		t.Fatalf("namespace scope lost: %s", m[0])
	}
}
