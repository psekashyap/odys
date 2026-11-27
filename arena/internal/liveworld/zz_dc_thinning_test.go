package liveworld

// DUAL-CADENCE CANDIDATE proof obligations E1 (thinning invariance) and the
// finalizer half of E2 (the Factory telemetry artifact of the dual-cadence
// read equals the 72427b7 Step read's), against a fake Prometheus that
// evaluates range queries the way Prometheus does: every step instant
// independently, the latest scraped sample at or before it within the 5 m
// lookback, on integer-millisecond instants, with Prometheus' timestamp
// encoding. It holds scrapes, not step results, so the 15 s and the 5 s
// query are two independent evaluations of the same data.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

type dcScrape struct {
	ms    int64
	value string
}

type dcSeries struct {
	labels  map[string]string
	scrapes []dcScrape // ascending ms
	// staleMS, when set, is the staleness marker: no value at or after it.
	staleMS int64
}

type dcPrometheus struct {
	t         *testing.T
	namespace string
	series    []dcSeries

	mu      sync.Mutex
	queries []string
	steps   []string
	// failStep fails every query at this step (e.g. "5") when set;
	// failQuery fails queries containing it.
	failStep  string
	failQuery string
}

var dcSelector = regexp.MustCompile(`^\{namespace="([^"]+)",__name__=~"([^"]+)"\}$`)

// dcMarshalTimestamp is Prometheus' util/jsonutil.MarshalTimestamp.
func dcMarshalTimestamp(ms int64) string {
	s := strconv.FormatInt(ms/1000, 10)
	f := ms % 1000
	if f == 0 {
		return s
	}
	pad := ""
	if f < 100 {
		pad += "0"
	}
	if f < 10 {
		pad += "0"
	}

	return s + "." + pad + strconv.FormatInt(f, 10)
}

// dcFromTime is Prometheus' timestamp.FromTime (millisecond truncation).
func dcFromTime(t time.Time) int64 {
	return t.Unix()*1000 + int64(t.Nanosecond())/int64(time.Millisecond)
}

func (p *dcPrometheus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query, stepRaw := q.Get("query"), q.Get("step")
	p.mu.Lock()
	p.queries = append(p.queries, query)
	p.steps = append(p.steps, stepRaw)
	failStep, failQuery := p.failStep, p.failQuery
	p.mu.Unlock()
	if (failStep != "" && stepRaw == failStep) || (failQuery != "" && strings.Contains(query, failQuery)) {
		http.Error(w, "injected failure", http.StatusInternalServerError)

		return
	}
	start, err1 := time.Parse(time.RFC3339Nano, q.Get("start"))
	end, err2 := time.Parse(time.RFC3339Nano, q.Get("end"))
	step, err3 := strconv.ParseFloat(stepRaw, 64)
	if err1 != nil || err2 != nil || err3 != nil || step <= 0 {
		p.t.Errorf("bad range request %v", q)
		http.Error(w, "bad", http.StatusBadRequest)

		return
	}
	startMS, endMS, stepMS := dcFromTime(start), dcFromTime(end), int64(step*1000+0.5)

	freshness := brainview.ScrapeTimestampQuery(p.namespace)
	var names *regexp.Regexp
	if query != freshness {
		m := dcSelector.FindStringSubmatch(query)
		if m == nil || m[1] != p.namespace {
			p.t.Errorf("unexpected query %q", query)
			http.Error(w, "bad", http.StatusBadRequest)

			return
		}
		names = regexp.MustCompile(`^(?:` + m[2] + `)$`)
	}

	var out bytes.Buffer
	out.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	first := true
	for _, s := range p.series {
		labels := s.labels
		if names == nil {
			if s.labels["__name__"] != "inflight_requests" {
				continue
			}
			labels = map[string]string{}
			for k, v := range s.labels {
				labels[k] = v
			}
			labels["__name__"] = "scrape_timestamp_seconds"
		} else if !names.MatchString(s.labels["__name__"]) {
			continue
		}
		var points []string
		for ts := startMS; ts <= endMS; ts += stepMS {
			i := sort.Search(len(s.scrapes), func(i int) bool { return s.scrapes[i].ms > ts }) - 1
			if i < 0 || ts-s.scrapes[i].ms > 5*60*1000 || (s.staleMS != 0 && ts >= s.staleMS) {
				continue
			}
			value := strconv.Quote(s.scrapes[i].value)
			if names == nil {
				value = strconv.Quote(dcMarshalTimestamp(s.scrapes[i].ms))
			}
			points = append(points, "["+dcMarshalTimestamp(ts)+","+value+"]")
		}
		if len(points) == 0 {
			continue
		}
		metric, _ := json.Marshal(labels)
		if !first {
			out.WriteByte(',')
		}
		first = false
		fmt.Fprintf(&out, `{"metric":%s,"values":[%s]}`, metric, strings.Join(points, ","))
	}
	out.WriteString(`]}}`)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out.Bytes())
}

func (p *dcPrometheus) issued() ([]string, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]string(nil), p.queries...), append([]string(nil), p.steps...)
}

func dcFinalizeArgs(ns string, start, end time.Time, dual bool) []string {
	args := []string{
		"-episode-id", "episode-dc",
		"-world-bundle-sha256", strings.Repeat("a", 64),
		"-materialized-bundle-sha256", strings.Repeat("b", 64),
		"-execution-bundle-sha256", strings.Repeat("c", 64),
		"-namespace", ns,
		"-kubectl-context", "kind-arena-test",
		"-kubernetes-cluster", "arena-test",
		"-kube-system-uid", "11111111-1111-1111-1111-111111111111",
		"-start", start.Format(time.RFC3339Nano),
		"-end", end.Format(time.RFC3339Nano),
		"-step", "15s",
		"-capture-phase", string(EpisodeCaptureFinal),
	}
	if dual {
		args = append(args, brainTelemetryArgs(5*time.Second, 15*time.Second)...)
	}

	return args
}

// dcFinalize runs the finalizer over the fake and returns the artifact and
// the exact bytes the recorder wrote.
func dcFinalize(t *testing.T, p *dcPrometheus, start, end time.Time, dual bool) (episodeTelemetryArtifact, []byte) {
	t.Helper()
	server := httptest.NewServer(p)
	defer server.Close()
	request, err := parseEpisodeFinalizeRequest(dcFinalizeArgs(p.namespace, start, end, dual))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	root := t.TempDir()
	f := episodeFinalizer{
		querier:  prometheusRangeClient{baseURL: server.URL, client: server.Client()},
		recorder: fileEpisodeTelemetryRecorder{root: root},
	}
	artifact, err := f.Finalize(context.Background(), request)
	if err != nil {
		t.Fatalf("finalize (dual=%v): %v", dual, err)
	}
	var recorded []byte
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".json") {
			if recorded != nil {
				t.Fatalf("more than one recorded artifact")
			}
			recorded, _ = os.ReadFile(path)
		}

		return nil
	})
	if recorded == nil {
		t.Fatal("no recorded artifact")
	}

	return artifact, recorded
}

// dcWithoutTransport is a recorded artifact with only the read record's
// transport fields (chunks, splits, bytes: how the window was read, not
// what) removed. Everything else must be byte-identical.
func dcWithoutTransport(t *testing.T, recorded []byte) []byte {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(recorded, &doc); err != nil {
		t.Fatal(err)
	}
	if raw, ok := doc["read"]; ok {
		var read map[string]json.RawMessage
		if err := json.Unmarshal(raw, &read); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"chunks", "splits", "oversize_responses", "logical_bytes", "largest_chunk_bytes"} {
			delete(read, k)
		}
		doc["read"], _ = json.Marshal(read)
	}
	b, _ := json.Marshal(doc)

	return b
}

// dcAssertFactoryEqual is E1/E2 at the finalizer: the dual-cadence Factory
// artifact equals the 72427b7 one.
func dcAssertFactoryEqual(t *testing.T, legacy, dual episodeTelemetryArtifact, legacyRec, dualRec []byte) {
	t.Helper()
	ls, _ := json.Marshal(legacy.Series)
	ds, _ := json.Marshal(dual.Series)
	if !bytes.Equal(ls, ds) {
		t.Fatalf("thinned series differ from the 15 s read:\nlegacy %d series\ndual   %d series", len(legacy.Series), len(dual.Series))
	}
	if a, b := dcWithoutTransport(t, legacyRec), dcWithoutTransport(t, dualRec); !bytes.Equal(a, b) {
		t.Fatalf("recorded Factory artifacts differ beyond the read transport fields:\n%s\n%s", a[:min(len(a), 400)], b[:min(len(b), 400)])
	}
	if legacy.Read == nil || dual.Read == nil || legacy.Read.Series != dual.Read.Series || legacy.Read.Samples != dual.Read.Samples ||
		legacy.Read.GridInstants != dual.Read.GridInstants || legacy.Read.DuplicateSamples != dual.Read.DuplicateSamples {
		t.Fatalf("read content fields differ: legacy %+v dual %+v", legacy.Read, dual.Read)
	}
}

const dcNamespace = "arena-ep-dc0123456789abcdef01"

// dcSynthetic is a world of scrape targets with their own phases and jitter,
// a series born mid-window, one that goes stale, one that exists only
// between two 15 s instants, histogram buckets, the attempts family and
// up.
func dcSynthetic(start time.Time) []dcSeries {
	base := dcFromTime(start) - 10*60*1000
	mk := func(name, svc, pod string, phaseMS int64, from, to int64, extra map[string]string, value func(i int) string) dcSeries {
		labels := map[string]string{"__name__": name, "namespace": dcNamespace, "service": svc, "pod": pod,
			"instance": "10.0.0." + pod[len(pod)-1:] + ":8080", "job": "arena-node"}
		for k, v := range extra {
			labels[k] = v
		}
		var scrapes []dcScrape
		for i := 0; ; i++ {
			jitter := int64((i*37)%11) - 5 // a few ms of scrape jitter
			ms := base + phaseMS + int64(i)*5000 + jitter
			if ms > base+from+40*60*1000 || ms > base+to {
				break
			}
			if ms < base+from {
				continue
			}
			scrapes = append(scrapes, dcScrape{ms: ms, value: value(i)})
		}

		return dcSeries{labels: labels, scrapes: scrapes}
	}
	counter := func(i int) string { return strconv.Itoa(i * 7) }
	gauge := func(i int) string { return strconv.FormatFloat(float64(i%9)*0.25, 'f', -1, 64) }
	never := int64(1 << 40)
	out := []dcSeries{
		mk("http_requests_total", "svc-000", "svc-000-a", 1234, 0, never, map[string]string{"endpoint": "/work", "status": "200"}, counter),
		mk("http_requests_total", "svc-001", "svc-001-b", 3777, 0, never, map[string]string{"endpoint": "/work", "status": "500"}, counter),
		mk("inflight_requests", "svc-000", "svc-000-a", 1234, 0, never, nil, gauge),
		mk("inflight_requests", "svc-001", "svc-001-b", 3777, 0, never, nil, gauge),
		mk("downstream_calls_total", "svc-000", "svc-000-a", 1234, 0, never, map[string]string{"call_slot": "c0", "outcome": "ok"}, counter),
		mk("downstream_calls_total", "svc-000", "svc-000-a", 1234, 0, never, map[string]string{"call_slot": "r0", "outcome": "ok"}, counter),
		mk("downstream_attempts_total", "svc-000", "svc-000-a", 1234, 0, never, map[string]string{"call_slot": "c0", "attempt": "retry"}, counter),
		mk("http_request_duration_seconds_bucket", "svc-001", "svc-001-b", 3777, 0, never, map[string]string{"endpoint": "/work", "le": "+Inf"}, counter),
		mk("queue_depth", "svc-001", "svc-001-b", 3777, 0, never, map[string]string{"queue_slot": "q0"}, gauge),
		// born mid-window
		mk("http_requests_total", "svc-002", "svc-002-c", 2500, 10*60*1000+97*1000, never, map[string]string{"endpoint": "/work", "status": "200"}, counter),
		mk("up", "svc-000", "svc-000-a", 1234, 0, never, nil, func(int) string { return "1" }),
	}
	// goes stale part-way through the window
	stale := mk("inflight_requests", "svc-003", "svc-003-d", 4100, 0, never, nil, gauge)
	stale.staleMS = dcFromTime(start) + 5*60*1000 + 7000
	out = append(out, stale)
	// one scrape, stale 6 s later: visible at exactly one 5 s instant that
	// is not a 15 s instant, so a 15 s query never returns this series.
	s0 := dcFromTime(start) + 3*60*1000 + 4000 // 1 s before start+185 s (a 5 s instant, not a 15 s one)
	out = append(out, dcSeries{labels: map[string]string{"__name__": "queue_depth", "namespace": dcNamespace, "service": "svc-004",
		"pod": "svc-004-e", "queue_slot": "q1"}, scrapes: []dcScrape{{ms: s0, value: "3"}}, staleMS: s0 + 3000})

	return out
}

func TestDCThinningEqualsTheFifteenSecondReadSynthetic(t *testing.T) {
	start := time.Date(2026, 11, 14, 23, 27, 49, 652623812, time.UTC)
	for _, length := range []time.Duration{12 * time.Minute, 12*time.Minute + 7*time.Second + 300*time.Millisecond} {
		end := start.Add(length)
		p := &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)}
		legacy, legacyRec := dcFinalize(t, p, start, end, false)
		lq, _ := p.issued()
		if len(lq) != 1 {
			t.Fatalf("72427b7 read issued %d queries, want 1", len(lq))
		}
		p2 := &dcPrometheus{t: t, namespace: dcNamespace, series: p.series}
		dual, dualRec := dcFinalize(t, p2, start, end, true)
		dcAssertFactoryEqual(t, legacy, dual, legacyRec, dualRec)

		// The 5 s read really is a finer capture, and the series visible
		// only between two 15 s instants is in it but not in the Factory
		// plane (a 15 s query never returns it).
		if dcTotalSamples(dual.brain.series) <= 2*legacy.Read.Samples {
			t.Fatalf("the Brain-step read holds %d samples, the Factory plane %d", dcTotalSamples(dual.brain.series), legacy.Read.Samples)
		}
		if !dcHasService(dual.brain.series, "svc-004") || dcHasService(dual.Series, "svc-004") || dcHasService(legacy.Series, "svc-004") {
			t.Fatal("the between-instants series must be in the Brain plane only")
		}
		q, steps := p2.issued()
		// EXACT-STAGE: the 72427b7 Factory Step read first, then the three
		// Brain-step reads.
		if len(q) != 4 || q[0] != legacy.Query || steps[0] != "15" || q[1] != legacy.Query ||
			q[2] != boundedBrainAttemptsQuery(dcNamespace) ||
			q[3] != brainview.ScrapeTimestampQuery(dcNamespace) || steps[1] != "5" || steps[2] != "5" || steps[3] != "5" {
			t.Fatalf("dual-cadence queries %q at steps %q", q, steps)
		}
		if strings.Contains(legacy.Query, "downstream_attempts_total") {
			t.Fatal("the Factory selector must stay the 72427b7 one (no attempts family)")
		}
		brain := dual.brain.brainMetrics()
		if brain == nil || !brain.MetricsFrom.Equal(start.Add(-15*time.Second)) || brain.FreshnessQuery == "" {
			t.Fatalf("brain plane %+v", brain)
		}
		names := map[string]bool{}
		preroll := 0
		for _, s := range brain.Series {
			names[s.Labels["__name__"]] = true
			for _, smp := range s.Samples {
				if ms, _ := prometheusTimestampMillis(smp.Timestamp); ms < start.UnixMilli() {
					preroll++
				}
			}
		}
		if !names["downstream_attempts_total"] || !names["scrape_timestamp_seconds"] || !names["http_requests_total"] || preroll == 0 {
			t.Fatalf("brain plane families %v, pre-roll samples %d", names, preroll)
		}
		for _, s := range dual.Series {
			if n := s.Labels["__name__"]; n == "downstream_attempts_total" || n == "scrape_timestamp_seconds" {
				t.Fatalf("a Brain-only family reached the Factory plane: %s", n)
			}
		}
		// Thinning of the Brain plane's own Factory-selector part is the
		// Factory plane (the two planes are one capture).
		if again := thinEpisodeTelemetrySeries(dual.brain.series[:dcFactoryPart(dual.brain.series, legacy.Query)], start, 15*time.Second); !dcSameSeries(again, dual.Series) {
			t.Fatal("the Factory plane is not the thinned Brain capture")
		}
	}
}

func dcTotalSamples(xs []episodeTelemetrySeries) int {
	n := 0
	for _, s := range xs {
		n += len(s.Samples)
	}

	return n
}

func dcHasService(xs []episodeTelemetrySeries, svc string) bool {
	for _, s := range xs {
		if s.Labels["service"] == svc {
			return true
		}
	}

	return false
}

// dcFactoryPart is how many leading Brain-plane series are the Factory
// selector's read (it is appended first, then attempts, then freshness).
func dcFactoryPart(xs []episodeTelemetrySeries, _ string) int {
	n := 0
	for _, s := range xs {
		if name := s.Labels["__name__"]; name == "downstream_attempts_total" || name == "scrape_timestamp_seconds" {
			break
		}
		n++
	}

	return n
}

func dcSameSeries(a, b []episodeTelemetrySeries) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)

	return bytes.Equal(x, y)
}

// A Brain-step read that fails falls back to the 72427b7 Step read: the
// Factory artifact is then the 72427b7 one byte for byte (read record
// included) and there is no Brain plane.
func TestDCBrainReadFailureFallsBackToTheFactoryRead(t *testing.T) {
	start := time.Date(2026, 11, 14, 23, 27, 49, 652623812, time.UTC)
	end := start.Add(12 * time.Minute)
	p := &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)}
	legacy, legacyRec := dcFinalize(t, p, start, end, false)
	p2 := &dcPrometheus{t: t, namespace: dcNamespace, series: p.series, failStep: "5"}
	dual, dualRec := dcFinalize(t, p2, start, end, true)
	if !bytes.Equal(legacyRec, dualRec) || dual.brain != nil {
		t.Fatalf("fallback artifact differs from the 72427b7 read (brain %v)", dual.brain != nil)
	}
	_ = legacy
}

// An attempts read that fails drops only the Brain plane; a freshness read
// that fails leaves a Brain plane without freshness (RC-2).
func TestDCBrainOnlyReadFailuresNeverTouchTheFactoryPlane(t *testing.T) {
	start := time.Date(2026, 11, 14, 23, 27, 49, 652623812, time.UTC)
	end := start.Add(12 * time.Minute)
	series := dcSynthetic(start)
	legacy, legacyRec := dcFinalize(t, &dcPrometheus{t: t, namespace: dcNamespace, series: series}, start, end, false)

	noAttempts, rec := dcFinalize(t, &dcPrometheus{t: t, namespace: dcNamespace, series: series, failQuery: "downstream_attempts_total"}, start, end, true)
	dcAssertFactoryEqual(t, legacy, noAttempts, legacyRec, rec)
	if noAttempts.brain != nil {
		t.Fatal("a Brain plane without its attempts family must not exist")
	}

	noFresh, rec := dcFinalize(t, &dcPrometheus{t: t, namespace: dcNamespace, series: series, failQuery: "label_replace"}, start, end, true)
	dcAssertFactoryEqual(t, legacy, noFresh, legacyRec, rec)
	b := noFresh.brain.brainMetrics()
	if b == nil || b.FreshnessQuery != "" {
		t.Fatalf("freshness failure: brain %+v", b)
	}
	for _, s := range b.Series {
		if s.Labels["__name__"] == "scrape_timestamp_seconds" {
			t.Fatal("no freshness series may be fabricated")
		}
	}
}

// The baseline capture and a request without the dual-cadence flags are
// the 72427b7 read: one query, at the Factory step.
func TestDCBaselineAndUnflaggedRequestsAreThe72427b7Read(t *testing.T) {
	start := time.Date(2026, 11, 14, 23, 27, 49, 652623812, time.UTC)
	args := dcFinalizeArgs(dcNamespace, start, start.Add(2*time.Minute), true)
	for i, a := range args {
		if a == string(EpisodeCaptureFinal) {
			args[i] = string(EpisodeCaptureBaseline)
		}
	}
	request, err := parseEpisodeFinalizeRequest(args)
	if err != nil {
		t.Fatal(err)
	}
	if request.brainCaptureRequested() {
		t.Fatal("the baseline must never take the dual-cadence read")
	}
	plain, err := parseEpisodeFinalizeRequest(dcFinalizeArgs(dcNamespace, start, start.Add(2*time.Minute), false))
	if err != nil || plain.BrainStep != 0 || plain.FreshnessQuery != "" || plain.BrainAttemptsQuery != "" {
		t.Fatalf("an unflagged request %+v %v", plain, err)
	}
	for _, bad := range [][2]time.Duration{{4 * time.Second, 15 * time.Second}, {5 * time.Second, 20 * time.Second}, {5 * time.Second, 7 * time.Second}} {
		r := episodeFinalizeRequest{CapturePhase: EpisodeCaptureFinal, Step: 15 * time.Second, BrainStep: bad[0], BrainPreroll: bad[1]}
		if r.brainCaptureRequested() {
			t.Fatalf("grid %v/%v does not admit exact thinning", bad[0], bad[1])
		}
	}
}

// E1 through the chunked reader: chunks cut and split on each request's own
// grid still give a union that thins to the 15 s read.
func TestDCThinningSurvivesChunkSplits(t *testing.T) {
	start := time.Date(2026, 11, 14, 23, 27, 49, 652623812, time.UTC)
	end := start.Add(12 * time.Minute)
	p := &dcPrometheus{t: t, namespace: dcNamespace, series: dcSynthetic(start)}
	server := httptest.NewServer(p)
	defer server.Close()
	client := prometheusRangeClient{baseURL: server.URL, client: server.Client()}
	// A reader that refuses any chunk of more than 7 instants forces splits.
	read := func(ctx context.Context, r prometheusRangeRequest) ([]episodeTelemetrySeries, int64, error) {
		if r.End.Sub(r.Start)/r.Step > 6 {
			return nil, 0, errPrometheusChunkTooLarge
		}
		s, err := client.QueryRange(ctx, r)

		return s, 1, err
	}
	query := boundedEpisodeTelemetryQuery(dcNamespace)
	f15, s15, err := queryRangeChunked(context.Background(), prometheusRangeRequest{Query: query, Start: start, End: end, Step: 15 * time.Second}, prometheusRangeReadContract, read)
	if err != nil {
		t.Fatal(err)
	}
	r5, s5, err := queryRangeChunked(context.Background(), prometheusRangeRequest{Query: query, Start: start.Add(-15 * time.Second), End: end, Step: 5 * time.Second}, prometheusRangeReadContract, read)
	if err != nil {
		t.Fatal(err)
	}
	if s15.Splits == 0 || s5.Splits == 0 {
		t.Fatal("the reader was meant to split chunks")
	}
	if !dcSameSeries(thinEpisodeTelemetrySeries(r5, start, 15*time.Second), f15) {
		t.Fatal("thinned chunked 5 s read differs from the chunked 15 s read")
	}
	if got := thinnedRangeStats(s5, f15, start, end, 15*time.Second); got.Samples != s15.Samples || got.Series != s15.Series || got.GridInstants != s15.GridInstants {
		t.Fatalf("thinned read content %+v, 15 s read %+v", got, s15)
	}
}

func TestDCPrometheusTimestampMillis(t *testing.T) {
	for in, want := range map[string]int64{"1794698869.652": 1794698869652, "1793627759": 1793627759000, "1794698869.05": 1794698869050, "1794698869.500": 1794698869500} {
		if got, ok := prometheusTimestampMillis(in); !ok || got != want {
			t.Fatalf("%s -> %d %v", in, got, ok)
		}
	}
	for _, in := range []string{"1794698869.6525", "1.7e9", "x", ""} {
		if _, ok := prometheusTimestampMillis(in); ok {
			t.Fatalf("%q must not parse as an exact millisecond", in)
		}
	}
}

// E1 on real Day 9 5 s data (gated: DC_DAY9_EXPORT=<episode prometheus-export
// dir>). The scrapes are reconstructed from the export's own 5 s step points
// and its SCRAPE-TIMESTAMPS (timestamp(up) per target at each step), then a
// 15 s and a 5 s query are evaluated independently over them and the 5 s
// one is thinned. Not a Factory V2 capture: historical Day 9 data.
func TestDCThinningOnDay9RealData(t *testing.T) {
	dir := os.Getenv("DC_DAY9_EXPORT")
	if dir == "" {
		t.Skip("DC_DAY9_EXPORT not set")
	}
	series, ns, first, last := dcLoadDay9(t, dir)
	start := time.UnixMilli(first + 15000 + 652).UTC().Add(623812 * time.Nanosecond)
	end := time.UnixMilli(last).UTC()
	// DC_DAY9_START / DC_DAY9_END (RFC3339) select a sub-window, e.g. the
	// pre-registered window of the matching RC-shaped fixture.
	if v := os.Getenv("DC_DAY9_START"); v != "" {
		var err error
		if start, err = time.Parse(time.RFC3339Nano, v); err != nil {
			t.Fatal(err)
		}
	}
	if v := os.Getenv("DC_DAY9_END"); v != "" {
		var err error
		if end, err = time.Parse(time.RFC3339Nano, v); err != nil {
			t.Fatal(err)
		}
	}
	p := &dcPrometheus{t: t, namespace: ns, series: series}
	legacy, legacyRec := dcFinalize(t, p, start, end, false)
	dual, dualRec := dcFinalize(t, &dcPrometheus{t: t, namespace: ns, series: series}, start, end, true)
	dcAssertFactoryEqual(t, legacy, dual, legacyRec, dualRec)
	if dual.brain == nil {
		t.Fatal("no Brain plane on the Day 9 data")
	}
	t.Logf("Day 9 %s: %d scrape series; Factory plane %d series / %d samples (15 s, %d instants) equal to the thinned 5 s read; Brain plane %d series / %d samples",
		filepath.Base(filepath.Dir(dir)), len(series), legacy.Read.Series, legacy.Read.Samples, legacy.Read.GridInstants,
		len(dual.brain.series), dcTotalSamples(dual.brain.series))
	if out := os.Getenv("DC_DAY9_BRAIN_OUT"); out != "" {
		// The Brain plane as BRAIN_5S raw input, for the projector parity
		// check (brainview TestDCFixtureExportMetrics).
		type doc struct {
			Window struct {
				Start       time.Time `json:"start"`
				End         time.Time `json:"end"`
				MetricsFrom time.Time `json:"metrics_from"`
			} `json:"window"`
			Series []struct {
				Labels  map[string]string `json:"labels"`
				Samples [][2]string       `json:"samples"`
			} `json:"series"`
		}
		var d doc
		d.Window.Start, d.Window.End, d.Window.MetricsFrom = start, end, start.Add(-15*time.Second)
		for _, s := range dual.brain.brainMetrics().MetricInput().Series {
			e := struct {
				Labels  map[string]string `json:"labels"`
				Samples [][2]string       `json:"samples"`
			}{Labels: s.Labels}
			for _, smp := range s.Samples {
				e.Samples = append(e.Samples, [2]string{smp.At.Format(time.RFC3339Nano), smp.Value})
			}
			d.Series = append(d.Series, e)
		}
		b, _ := json.Marshal(d)
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func dcLoadDay9(t *testing.T, dir string) (out []dcSeries, ns string, firstMS, lastMS int64) {
	t.Helper()
	type matrix struct {
		Data struct {
			Result []struct {
				Metric map[string]string    `json:"metric"`
				Values [][2]json.RawMessage `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	read := func(name string) matrix {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var m matrix
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}

		return m
	}
	millis := func(raw json.RawMessage) int64 {
		ms, ok := prometheusTimestampMillis(strings.Trim(string(raw), `"`))
		if !ok {
			t.Fatalf("timestamp %s", raw)
		}

		return ms
	}
	// scrape time behind each step instant, per target instance
	scrape := map[string]map[int64]int64{}
	for _, r := range read("SCRAPE-TIMESTAMPS.json").Data.Result {
		m := map[int64]int64{}
		for _, v := range r.Values {
			m[millis(v[0])] = millis(v[1])
		}
		scrape[r.Metric["instance"]] = m
	}
	families := map[string]bool{"up": true, "downstream_attempts_total": true}
	for _, n := range brainview.MetricSeriesNames() {
		families[n] = true
	}
	firstMS, lastMS = 1<<62, 0
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		if !families[name] {
			continue
		}
		for _, r := range read(e.Name()).Data.Result {
			s := dcSeries{labels: r.Metric}
			ns = r.Metric["namespace"]
			seen := map[int64]string{}
			for _, v := range r.Values {
				at := millis(v[0])
				firstMS, lastMS = min(firstMS, at), max(lastMS, at)
				var value string
				if err := json.Unmarshal(v[1], &value); err != nil {
					t.Fatal(err)
				}
				at2, ok := scrape[r.Metric["instance"]][at]
				if !ok {
					at2 = at
				}
				if prev, dup := seen[at2]; dup {
					if prev != value {
						t.Fatalf("one scrape, two values: %v at %d", r.Metric, at2)
					}

					continue
				}
				seen[at2] = value
				s.scrapes = append(s.scrapes, dcScrape{ms: at2, value: value})
			}
			sort.Slice(s.scrapes, func(i, j int) bool { return s.scrapes[i].ms < s.scrapes[j].ms })
			// The export's last step point for the series: a series that
			// ends before the export does was marked stale by the real
			// Prometheus (its target went away), so it ends one step later
			// here too instead of lingering for the 5 m lookback.
			if n := len(r.Values); n > 0 {
				s.staleMS = millis(r.Values[n-1][0]) + 5000
			}
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		t.Fatal("no Day 9 series")
	}
	for i := range out {
		if out[i].staleMS > lastMS {
			out[i].staleMS = 0 // still live at the end of the export
		}
	}

	return out, ns, firstMS, lastMS
}

// TestDCThinningIsIdentityOnASealedFactoryCapture is gated
// (DC_SEALED_TELEMETRY=<a sealed run/telemetry/episodes/*-final-telemetry.json,
// read-only>): thinning a real 72427b7 Factory capture to its own 15 s
// instants returns it unchanged, so a Factory evaluator fed the thinned plane
// sees the same bytes (the trivially exact half of E3).
func TestDCThinningIsIdentityOnASealedFactoryCapture(t *testing.T) {
	path := os.Getenv("DC_SEALED_TELEMETRY")
	if path == "" {
		t.Skip("DC_SEALED_TELEMETRY not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var a episodeTelemetryArtifact
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	thinned := thinEpisodeTelemetrySeries(a.Series, a.WindowStart, 15*time.Second)
	if !dcSameSeries(thinned, a.Series) {
		t.Fatal("thinning a sealed 15 s capture changed it")
	}
	b := a
	b.Series = thinned
	if a.Read != nil {
		b.Read = thinnedRangeStats(a.Read, thinned, a.WindowStart, a.WindowEnd, 15*time.Second)
	}
	again, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, bytes.TrimRight(raw, "\n")) {
		t.Fatal("the re-encoded thinned artifact is not the sealed bytes")
	}
	t.Logf("%s: %d series, %d samples: thinned artifact byte-identical (%d bytes)", filepath.Base(path), len(a.Series), dcTotalSamples(a.Series), len(again))
}
