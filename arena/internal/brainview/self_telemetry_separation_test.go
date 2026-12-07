package brainview_test

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// ODYS's own telemetry (factory/self_observability.py, docs/OBSERVABILITY.md)
// is scraped by its own Prometheus job `odys-self` and its spans carry the
// resource service.name "odys.self". These tests feed that telemetry to the
// projector that builds the Brain's input view, next to one world series and
// one world span, and prove none of it reaches the view, under both the
// FACTORY_72427B7 view (Build) and the BRAIN_5S view (BuildBrain5s).

// odysSelfFamilies are factory/self_metrics.py FAMILIES with their kinds, plus
// the existing model metrics ODYS also exposes (odys-models windows.py).
var odysSelfFamilies = map[string]string{
	"odys_stage_duration_seconds": "histogram", "odys_incidents_total": "counter", "odys_decisions_total": "counter",
	"odys_investigation_rounds": "histogram", "odys_investigation_queries": "histogram",
	"odys_investigation_end_total": "counter", "odys_governance_verdicts_total": "counter",
	"odys_approvals_pending": "gauge", "odys_approval_wait_seconds": "histogram",
	"odys_approval_expires_in_seconds": "gauge", "odys_approvals_total": "counter", "odys_token_bucket_tokens": "gauge",
	"odys_cooldown_active": "gauge", "odys_actions_total": "counter", "odys_recovery_seconds": "histogram",
	"odys_model_inference_seconds": "histogram", "odys_model_input_completeness_ratio": "gauge",
	"odys_model_scored_total": "counter", "odys_model_abstained_total": "counter", "odys_model_authority_level": "gauge",
	"odys_model_score": "summary", "odys_model_score_drift": "gauge", "odys_reports_total": "counter",
	"odys_llm_request_seconds": "histogram", "odys_llm_tokens_total": "counter", "odys_llm_cost_estimate": "gauge",
	"odys_guard_events_total": "counter", "odys_conformance_violations_total": "counter",
	"odys_conformance_status": "gauge", "odys_self_telemetry_errors_total": "counter",
	"odys_anomaly_score": "gauge", "odys_model_abstain": "gauge", "odys_model_window_end_seconds": "gauge",
}

const (
	worldService = "frontend"
	worldTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	worldSpanID  = "00f067aa0ba902b7"
)

// odysSelfInput is one window of raw input: every ODYS self series (scraped by
// job odys-self, carrying the labels a scrape and the families add, including
// world-looking ones such as service and endpoint), ODYS self spans, and one
// world series and span as the control.
func odysSelfInput(t *testing.T) brainview.Input {
	t.Helper()
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	at := start.Add(30 * time.Second)
	sample := []brainview.RawSample{{At: at, Value: "1"}}
	scrape := map[string]string{"job": "odys-self", "instance": "127.0.0.1:9469", "service": worldService,
		"endpoint": "/api", "status": "200", "stage": "decision", "stream": "M1", "le": "+Inf", "quantile": "0.5"}
	var series []brainview.RawSeries
	for name, kind := range odysSelfFamilies {
		names := []string{name}
		switch kind {
		case "histogram":
			names = []string{name + "_bucket", name + "_sum", name + "_count"}
		case "summary":
			names = []string{name, name + "_sum", name + "_count"}
		}
		for _, n := range names {
			labels := map[string]string{"__name__": n}
			for k, v := range scrape {
				labels[k] = v
			}
			series = append(series, brainview.RawSeries{Labels: labels, Samples: sample})
		}
	}
	world := brainview.RawSeries{
		Labels: map[string]string{"__name__": "http_requests_total", "job": "arena-node", "service": worldService,
			"endpoint": "/api", "status": "200"},
		Samples: sample,
	}
	series = append(series, world)

	odysRes := map[string]string{"service.name": "odys.self"}
	spans := []brainview.RawSpan{
		{TraceID: "a1b2c3d4e5f60718293a4b5c6d7e8f90", SpanID: "1111111111111111", Name: "odys.incident", Kind: "SPAN_KIND_INTERNAL",
			Start: at, End: at.Add(time.Second), Resource: odysRes,
			Attributes: map[string]any{"incident_id": "inc-0001", "policy_sha256": strings.Repeat("3", 64)}},
		{TraceID: "a1b2c3d4e5f60718293a4b5c6d7e8f90", SpanID: "2222222222222222", ParentSpanID: "1111111111111111",
			Name: "odys.stage.governance", Kind: "SPAN_KIND_INTERNAL", Start: at, End: at, Resource: odysRes,
			Attributes: map[string]any{"stage": "governance", "verdict": "REFUSED", "approval_id": strings.Repeat("4", 64)}},
		// an ODYS span that also claims world-looking attributes
		{TraceID: "a1b2c3d4e5f60718293a4b5c6d7e8f90", SpanID: "3333333333333333", ParentSpanID: "1111111111111111",
			Name: "http GET /api", Kind: "SPAN_KIND_SERVER", Start: at, End: at, Resource: odysRes,
			Attributes: map[string]any{"http.route": "/api", "http.request.method": "GET"}},
		{TraceID: worldTraceID, SpanID: worldSpanID, Name: "http GET /api", Kind: "SPAN_KIND_SERVER", Start: at,
			End: at.Add(time.Millisecond), StatusCode: "STATUS_CODE_OK", Resource: map[string]string{"service.name": worldService},
			Attributes: map[string]any{"http.route": "/api", "http.request.method": "GET"}},
	}
	complete := brainview.Capture{Status: brainview.CaptureComplete}

	return brainview.Input{
		Window:     brainview.Window{Start: start, End: start.Add(time.Minute)},
		Logs:       brainview.LogInput{Capture: complete},
		Metrics:    brainview.MetricInput{Capture: complete, Series: series},
		Traces:     brainview.TraceInput{Capture: complete, Spans: spans},
		Kubernetes: brainview.KubernetesInput{Capture: complete},
	}
}

func TestOdysSelfTelemetryNeverReachesTheBrainView(t *testing.T) {
	in := odysSelfInput(t)
	// 33 families: 7 histograms and 1 summary as their component series, plus the world series
	if n := len(in.Metrics.Series); n != 33+7*2+2+1 {
		t.Fatalf("fed %d series; expected every ODYS family", n)
	}
	v, err := brainview.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	// the control: the world series and span are projected, so the input was not refused wholesale
	if len(v.Metrics) != 1 || v.Metrics[0].Name != "http_requests_total" || v.Metrics[0].Service != worldService {
		t.Fatalf("metric plane = %+v; want only the world series", v.Metrics)
	}
	if len(v.Traces) != 1 || v.Traces[0].SpanID != worldSpanID || v.Traces[0].Service != worldService {
		t.Fatalf("trace plane = %+v; want only the world span", v.Traces)
	}
	raw, err := brainview.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	assertNoOdysSelf(t, string(raw))
}

func TestOdysSelfTelemetryNeverReachesTheBrain5sView(t *testing.T) {
	v, err := brainview.BuildBrain5s(odysSelfInput(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Metrics) != 1 || v.Metrics[0].Name != "http_requests_total" {
		t.Fatalf("metric plane = %+v; want only the world series", v.Metrics)
	}
	if len(v.Traces) != 1 || v.Traces[0].SpanID != worldSpanID {
		t.Fatalf("trace plane = %+v; want only the world span", v.Traces)
	}
	raw, err := brainview.MarshalBrain5s(v)
	if err != nil {
		t.Fatal(err)
	}
	assertNoOdysSelf(t, string(raw))
}

func assertNoOdysSelf(t *testing.T, view string) {
	t.Helper()
	for _, s := range []string{"odys_", "odys-self", "odys.self", "odys.incident", "odys.stage", "inc-0001", "9469",
		"a1b2c3d4e5f60718293a4b5c6d7e8f90", "1111111111111111", "2222222222222222", "3333333333333333"} {
		if strings.Contains(view, s) {
			t.Errorf("the Brain's input view contains %q", s)
		}
	}
}

// TestOnlyTheWorldScrapeJobReachesTheBrainView: separation does not rest on
// naming. A series that copies a world family name and labels exactly is still
// refused when another job scraped it; an odys_* series is refused even under
// the world's job. A series no scrape produced (no job label) stays projected.
// Both profiles.
func TestOnlyTheWorldScrapeJobReachesTheBrainView(t *testing.T) {
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	sample := []brainview.RawSample{{At: start.Add(30 * time.Second), Value: "1"}}
	series := func(name, job, endpoint string) brainview.RawSeries {
		labels := map[string]string{"__name__": name, "service": worldService, "endpoint": endpoint, "status": "200"}
		if job != "" {
			labels["job"] = job
		}
		return brainview.RawSeries{Labels: labels, Samples: sample}
	}
	in := odysSelfInput(t)
	in.Metrics.Series = []brainview.RawSeries{
		series("http_requests_total", brainview.WorldScrapeJob, "/api"), // the control: projected
		series("http_requests_total", "odys-self", "/odys-job"),         // a world name and labels, ODYS's job
		series("http_requests_total", "", "/no-job"),                    // no scrape produced it: projected
		series("odys_http_requests_total", brainview.WorldScrapeJob, "/odys-name"),
		series("odys_http_requests_total", "", "/odys-name-no-job"),
	}
	v, err := brainview.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if eps := endpoints(v.Metrics); eps != "/api,/no-job" {
		t.Fatalf("metric plane endpoints = %s; want the world job's series and the unscraped one only", eps)
	}
	from := start
	v5, err := brainview.BuildBrain5s(in, &from)
	if err != nil {
		t.Fatal(err)
	}
	eps := []string{}
	for _, m := range v5.Metrics {
		eps = append(eps, m.Endpoint)
	}
	sort.Strings(eps)
	if got := strings.Join(eps, ","); got != "/api,/no-job" {
		t.Fatalf("BRAIN_5S metric plane endpoints = %s; want the world job's series and the unscraped one only", got)
	}
}

func endpoints(ms []brainview.MetricSeries) string {
	eps := []string{}
	for _, m := range ms {
		eps = append(eps, m.Endpoint)
	}
	sort.Strings(eps)

	return strings.Join(eps, ",")
}
