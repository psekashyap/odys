package brainview

// DUAL-CADENCE CANDIDATE: the two projection profiles. FACTORY_72427B7
// (Build) must stay exactly 72427b7 and refuse every BRAIN_5S addition;
// BRAIN_5S (BuildBrain5s) must be the release candidate's RC-1..RC-4b.

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

var dcT0 = time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)

func dcBrainInput() Input {
	t0 := dcT0
	raw := []RawSeries{
		{Labels: map[string]string{"__name__": "downstream_attempts_total", "service": "svc-001", "call_slot": "c0",
			"attempt": "retry", "pod": "svc-001-abc", "namespace": "arena-ep-x", "instance": "10.0.0.1:8080", "job": "arena-node"},
			Samples: []RawSample{{At: t0.Add(5 * time.Second), Value: "3"}}},
		{Labels: map[string]string{"job": WorldScrapeJob, "__name__": "downstream_attempts_total", "service": "svc-001", "call_slot": "c0",
			"attempt": "fault-injected"}, Samples: []RawSample{{At: t0.Add(5 * time.Second), Value: "1"}}},
		{Labels: map[string]string{"job": WorldScrapeJob, "__name__": "scrape_timestamp_seconds", "service": "svc-001", "pod": "svc-001-abc"},
			Samples: []RawSample{{At: t0.Add(10 * time.Second), Value: "1794650406.914"}}},
		{Labels: map[string]string{"job": WorldScrapeJob, "__name__": "downstream_calls_total", "service": "svc-000", "call_slot": "r0", "outcome": "ok"},
			Samples: []RawSample{{At: t0.Add(5 * time.Second), Value: "1"}}},
		{Labels: map[string]string{"job": WorldScrapeJob, "__name__": "downstream_calls_total", "service": "svc-000", "call_slot": "c12", "outcome": "ok"},
			Samples: []RawSample{{At: t0.Add(5 * time.Second), Value: "1"}}},
		{Labels: map[string]string{"job": WorldScrapeJob, "__name__": "http_requests_total", "service": "svc-001", "endpoint": "/w", "status": "200"},
			Samples: []RawSample{{At: t0.Add(-20 * time.Second), Value: "1"}, {At: t0.Add(-10 * time.Second), Value: "2"},
				{At: t0.Add(5 * time.Second), Value: "3"}}},
	}
	complete := Capture{Status: CaptureComplete}

	return Input{
		Window:     Window{Start: t0, End: t0.Add(time.Minute)},
		Metrics:    MetricInput{Capture: complete, Series: raw},
		Logs:       LogInput{Capture: complete},
		Traces:     TraceInput{Capture: complete},
		Kubernetes: KubernetesInput{Capture: complete},
	}
}

// FACTORY_72427B7 projects none of the BRAIN_5S additions: no attempts, no
// scrape timestamps, no r<n> slot, no pre-roll sample.
func TestDCFactoryProfileRefusesEveryBrain5sAddition(t *testing.T) {
	v, err := Build(dcBrainInput())
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Metrics) != 2 {
		t.Fatalf("factory view metrics %+v, want c12 and the in-window http sample only", v.Metrics)
	}
	for _, s := range v.Metrics {
		if s.CallSlot == "r0" || s.Name == "downstream_attempts_total" || s.Name == scrapeTimestampFamily {
			t.Fatalf("factory view carries %+v", s)
		}
		for _, smp := range s.Samples {
			if smp.At.Before(dcT0) {
				t.Fatalf("factory view carries a pre-roll sample %+v", smp)
			}
		}
	}
	// A hand-built FACTORY view holding any addition does not validate.
	bad := []func(*BrainView){
		func(v *BrainView) { v.Metrics[0].CallSlot = "r0" },
		func(v *BrainView) { v.Metrics[0].Name = "downstream_attempts_total" },
		func(v *BrainView) { v.Metrics[0].Name = scrapeTimestampFamily },
		func(v *BrainView) { v.Metrics[0].Samples[0].At = dcT0.Add(-5 * time.Second) },
	}
	for i, mutate := range bad {
		w := v
		w.Metrics = append([]MetricSeries{}, v.Metrics...)
		w.Metrics[0].Samples = append([]Sample{}, v.Metrics[0].Samples...)
		mutate(&w)
		if _, err := Marshal(w); !errors.Is(err, ErrInvalidView) {
			t.Fatalf("mutation %d marshalled: %v", i, err)
		}
	}
	// The 72427b7 selector is unchanged: no attempts, no derived family.
	for _, n := range MetricSeriesNames() {
		if n == "downstream_attempts_total" || n == scrapeTimestampFamily {
			t.Fatalf("%s is in the FACTORY selector", n)
		}
	}
	if got := Brain5sAddedSeriesNames(); !reflect.DeepEqual(got, []string{"downstream_attempts_total"}) {
		t.Fatalf("BRAIN_5S adds %v", got)
	}
}

// BRAIN_5S is RC-1 (attempts, closed set), RC-2 (scrape timestamps,
// service only), RC-3 (r<n>), RC-4 (bounded pre-roll) and RC-4b
// (metrics_from on the metric coverage only).
func TestDCBrain5sIsTheReleaseCandidateRules(t *testing.T) {
	from := dcT0.Add(-15 * time.Second)
	v, err := BuildBrain5s(dcBrainInput(), &from)
	if err != nil {
		t.Fatal(err)
	}
	attempts, slots := map[string]bool{}, map[string]bool{}
	var http, scrape *MetricSeries5s
	for i, s := range v.Metrics {
		switch s.Name {
		case "downstream_attempts_total":
			attempts[s.Attempt] = true
		case "downstream_calls_total":
			slots[s.CallSlot] = true
		case "http_requests_total":
			http = &v.Metrics[i]
		case scrapeTimestampFamily:
			scrape = &v.Metrics[i]
		}
	}
	if !attempts["retry"] || !attempts[otherValue] || len(attempts) != 2 {
		t.Fatalf("RC-1 attempt closed set: %v", attempts)
	}
	if scrape == nil || scrape.Service != "svc-001" || scrape.Samples[0].Value != 1794650406.914 {
		t.Fatalf("RC-2 scrape timestamps: %+v", scrape)
	}
	if !slots["r0"] || !slots["c12"] {
		t.Fatalf("RC-3 call slots: %v", slots)
	}
	if http == nil || len(http.Samples) != 2 || !http.Samples[0].At.Equal(dcT0.Add(-10*time.Second)) {
		t.Fatalf("RC-4 pre-roll: %+v", http)
	}
	if c := v.Completeness.Metrics.Covered; c == nil || c.MetricsFrom == nil || !c.MetricsFrom.Equal(from) {
		t.Fatalf("RC-4b metric coverage %+v", c)
	}
	for name, c := range map[string]PlaneCompleteness5s{"logs": v.Completeness.Logs, "traces": v.Completeness.Traces, "kubernetes": v.Completeness.Kubernetes} {
		if c.Covered == nil || c.Covered.MetricsFrom != nil {
			t.Fatalf("RC-4b: %s coverage %+v", name, c.Covered)
		}
	}
	b, err := MarshalBrain5s(v)
	if err != nil {
		t.Fatal(err)
	}
	again, err := DecodeBrain5s(b)
	if err != nil || !reflect.DeepEqual(again.Window, v.Window) {
		t.Fatalf("round trip: %v", err)
	}
	// A 5 s view is never a FACTORY view: its keys do not decode as one.
	var f BrainView
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err == nil {
		t.Fatal("a BRAIN_5S view decoded strictly as a FACTORY view")
	}
	// The pre-roll is bounded and never after the start.
	for _, bad := range []time.Time{dcT0.Add(-16 * time.Second), dcT0.Add(time.Second)} {
		if _, err := BuildBrain5s(dcBrainInput(), &bad); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("pre-roll from %v: %v", bad, err)
		}
	}
	// Validate refuses a pre-roll sample earlier than metrics_from, and
	// metrics_from on another plane's coverage.
	w := v
	w.Metrics = append([]MetricSeries5s{}, v.Metrics...)
	w.Metrics[0].Samples = []Sample{{At: from.Add(-time.Second), Value: 1}}
	if _, err := MarshalBrain5s(w); !errors.Is(err, ErrInvalidView) {
		t.Fatalf("a sample before metrics_from marshalled: %v", err)
	}
	w = v
	logs := *v.Completeness.Logs.Covered
	logs.MetricsFrom = &from
	w.Completeness.Logs.Covered = &logs
	if _, err := MarshalBrain5s(w); !errors.Is(err, ErrInvalidView) {
		t.Fatalf("metrics_from on the log coverage marshalled: %v", err)
	}
}

// Without any BRAIN_5S content, the two profiles project the same metric
// plane: BRAIN_5S widens the vocabulary, it never changes a FACTORY series.
func TestDCProfilesAgreeOnFactoryContent(t *testing.T) {
	in := dcBrainInput()
	var plain []RawSeries
	for _, s := range in.Metrics.Series {
		if s.Labels["__name__"] == "downstream_calls_total" && s.Labels["call_slot"] == "c12" || s.Labels["__name__"] == "http_requests_total" {
			plain = append(plain, s)
		}
	}
	in.Metrics.Series = plain
	f, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildBrain5s(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	conv := make([]MetricSeries, 0, len(b.Metrics))
	for _, s := range b.Metrics {
		conv = append(conv, s.factory())
	}
	if !reflect.DeepEqual(conv, f.Metrics) {
		t.Fatalf("profiles disagree on factory content:\n%+v\n%+v", conv, f.Metrics)
	}
}

// The BRAIN_5S field set is pinned: the FACTORY field set plus exactly the
// two candidate fields (the release candidate's own pin).
func TestDCBrain5sFieldSetIsPinned(t *testing.T) {
	fields := func(root string, typ reflect.Type) []string {
		var out []string
		seen := map[reflect.Type]bool{}
		var walk func(path string, typ reflect.Type)
		walk = func(path string, typ reflect.Type) {
			if seen[typ] {
				return
			}
			seen[typ] = true
			switch typ.Kind() {
			case reflect.Map, reflect.Interface:
				t.Fatalf("%s: generic container %s", path, typ)
			case reflect.Pointer, reflect.Slice, reflect.Array:
				walk(path+"[]", typ.Elem())
			case reflect.Struct:
				if typ == reflect.TypeOf(time.Time{}) {
					return
				}
				for i := 0; i < typ.NumField(); i++ {
					f := typ.Field(i)
					out = append(out, path+"."+f.Name+" "+strings.Split(f.Tag.Get("json"), ",")[0])
					walk(path+"."+f.Name, f.Type)
				}
			}
		}
		walk(root, typ)
		sort.Strings(out)

		return out
	}
	factory := fields("BrainView", reflect.TypeOf(BrainView{}))
	want := append(append([]string{}, factory...), "BrainView.Metrics[].Attempt attempt", "BrainView.Window.MetricsFrom metrics_from")
	sort.Strings(want)
	if got := fields("BrainView", reflect.TypeOf(BrainView5s{})); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("BRAIN_5S field set:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestDCFixtureExportMetrics is a gated tool, not a check: the release
// candidate's TestRCFixtureExportMetrics (same input and output format)
// through the BRAIN_5S profile, so the two can be compared byte for byte
// (DC_FIXTURE_IN / DC_FIXTURE_OUT). With DC_VIEW_OUT it also writes the full
// canonical BRAIN_5S view (metric plane only; the other planes MISSING).
func TestDCFixtureExportMetrics(t *testing.T) {
	in, out := os.Getenv("DC_FIXTURE_IN"), os.Getenv("DC_FIXTURE_OUT")
	if in == "" || out == "" {
		t.Skip("DC_FIXTURE_IN / DC_FIXTURE_OUT not set")
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Window Window5s `json:"window"`
		Series []struct {
			Labels  map[string]string `json:"labels"`
			Samples [][2]string       `json:"samples"`
		} `json:"series"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if !doc.Window.valid() {
		t.Fatal("invalid window")
	}
	series := make([]RawSeries, 0, len(doc.Series))
	for _, s := range doc.Series {
		rs := RawSeries{Labels: s.Labels}
		for _, p := range s.Samples {
			at, err := time.Parse(time.RFC3339Nano, p[0])
			if err != nil {
				t.Fatal(err)
			}
			rs.Samples = append(rs.Samples, RawSample{At: at, Value: p[1]})
		}
		series = append(series, rs)
	}
	b, err := json.Marshal(map[string]any{"window": doc.Window, "metrics": projectMetrics5s(series, doc.Window.metricWindow())})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if viewOut := os.Getenv("DC_VIEW_OUT"); viewOut != "" {
		v, err := BuildBrain5s(Input{Window: doc.Window.plain(), Metrics: MetricInput{Capture: Capture{Status: CaptureComplete}, Series: series}},
			doc.Window.MetricsFrom)
		if err != nil {
			t.Fatal(err)
		}
		vb, err := MarshalBrain5s(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(viewOut, vb, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestDCRCFixtureViewIsBrain5s is a gated check (DC_RC_VIEW=<a release-
// candidate-shaped Day 9 fixture view>): the view is a canonical, valid
// BRAIN_5S view byte for byte, and re-projecting its own metric plane as raw
// input through BuildBrain5s reproduces that plane byte for byte. With
// DC_RC_VIEW_OUT the re-projected view is written for telemetry_acceptance.
func TestDCRCFixtureViewIsBrain5s(t *testing.T) {
	path := os.Getenv("DC_RC_VIEW")
	if path == "" {
		t.Skip("DC_RC_VIEW not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := DecodeBrain5s([]byte(strings.TrimRight(string(raw), "\n")))
	if err != nil {
		t.Fatalf("the fixture is not a canonical BRAIN_5S view: %v", err)
	}
	series := make([]RawSeries, 0, len(v.Metrics))
	for _, s := range v.Metrics {
		labels := map[string]string{"__name__": s.Name, "pod": "replayed-pod", "instance": "10.0.0.1:8080", "job": WorldScrapeJob}
		for k, val := range s.labelValues() {
			if val != "" {
				labels[k] = val
			}
		}
		rs := RawSeries{Labels: labels}
		for _, smp := range s.Samples {
			rs.Samples = append(rs.Samples, RawSample{At: smp.At, Value: strconv.FormatFloat(smp.Value, 'g', -1, 64)})
		}
		series = append(series, rs)
	}
	again, err := BuildBrain5s(Input{Window: v.Window.plain(), Metrics: MetricInput{Capture: Capture{Status: CaptureComplete}, Series: series}},
		v.Window.MetricsFrom)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(v.Metrics)
	b, _ := json.Marshal(again.Metrics)
	if string(a) != string(b) {
		t.Fatal("re-projecting the fixture's metric plane through BRAIN_5S changed it")
	}
	t.Logf("%s: canonical BRAIN_5S view (%d bytes), %d metric series re-projected byte-identical", path, len(raw), len(v.Metrics))
	if out := os.Getenv("DC_RC_VIEW_OUT"); out != "" {
		vb, err := MarshalBrain5s(again)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, vb, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
