package liveworld

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// D6-PR-01: bounded, chunked Prometheus range reads.

var d6PR01Start = time.Date(2026, 9, 30, 17, 43, 25, 831_000_000, time.UTC)

const d6PR01Step = 15 * time.Second

// d6PR01Prometheus serves query_range over `series` synthetic series whose
// value at instant t is a deterministic function of (series, t), exactly
// as Prometheus would: every grid instant start + k*step <= end.
type d6PR01Prometheus struct {
	series int
	// fail, when set, is asked per request and may corrupt or refuse it.
	fail     func(start, end time.Time) (status int, body string, ok bool)
	mu       sync.Mutex
	requests []string
}

func d6PR01Seconds(t time.Time) string {
	return strconv.FormatFloat(float64(t.UnixMilli())/1000, 'f', -1, 64)
}

func (p *d6PR01Prometheus) handler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	start, _ := time.Parse(time.RFC3339Nano, q.Get("start"))
	end, _ := time.Parse(time.RFC3339Nano, q.Get("end"))
	stepS, _ := strconv.ParseFloat(q.Get("step"), 64)
	step := time.Duration(stepS * float64(time.Second))
	p.mu.Lock()
	p.requests = append(p.requests, d6PR01Seconds(start)+"-"+d6PR01Seconds(end))
	p.mu.Unlock()
	if p.fail != nil {
		if status, body, ok := p.fail(start, end); ok {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))

			return
		}
	}
	var b strings.Builder
	b.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	for i := 0; i < p.series; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"metric":{"__name__":"http_request_duration_seconds_bucket","namespace":"arena-ep-d6pr01","pod":"svc-%03d-7f465c4dd4-9rl65","le":"%d"},"values":[`, i/45, i%45)
		first := true
		for t := start; !t.After(end); t = t.Add(step) {
			if !first {
				b.WriteByte(',')
			}
			first = false
			fmt.Fprintf(&b, `[%s,"%d"]`, d6PR01Seconds(t), (i*7919+int(t.Unix()))%100003)
		}
		b.WriteString(`]}`)
	}
	b.WriteString(`]}}`)
	_, _ = w.Write([]byte(b.String()))
}

func d6PR01Client(t *testing.T, p *d6PR01Prometheus) prometheusRangeClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(p.handler))
	t.Cleanup(srv.Close)

	return prometheusRangeClient{baseURL: srv.URL, client: srv.Client()}
}

func d6PR01Request(window time.Duration) prometheusRangeRequest {
	return prometheusRangeRequest{
		Query: `{namespace="arena-ep-d6pr01",__name__=~"http_request_duration_seconds_bucket"}`,
		Start: d6PR01Start, End: d6PR01Start.Add(window), Step: d6PR01Step,
	}
}

// d6PR01Expected is the logical unchunked result, built independently of
// the client, in Prometheus order.
func d6PR01Expected(series int, window time.Duration) []episodeTelemetrySeries {
	out := make([]episodeTelemetrySeries, 0, series)
	for i := 0; i < series; i++ {
		s := episodeTelemetrySeries{Labels: map[string]string{
			"__name__": "http_request_duration_seconds_bucket", "namespace": "arena-ep-d6pr01",
			"pod": fmt.Sprintf("svc-%03d-7f465c4dd4-9rl65", i/45), "le": strconv.Itoa(i % 45),
		}}
		for t := d6PR01Start; !t.After(d6PR01Start.Add(window)); t = t.Add(d6PR01Step) {
			s.Samples = append(s.Samples, episodeTelemetrySample{Timestamp: d6PR01Seconds(t), Value: strconv.Itoa((i*7919 + int(t.Unix())) % 100003)})
		}
		out = append(out, s)
	}
	// Prometheus order: label pairs sorted by name, compared pairwise.
	merged := newPrometheusSeriesMerge()
	_ = merged.add(out, 1<<30, &prometheusRangeStats{})

	return merged.result()
}

// A window under the per-response bound is one request, as before.
func TestD6PR01SmallWindowIsOneChunk(t *testing.T) {
	t.Parallel()

	p := &d6PR01Prometheus{series: 200}
	series, stats, err := d6PR01Client(t, p).QueryRangeWithStats(context.Background(), d6PR01Request(12*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if stats.Chunks != 1 || stats.OversizeResponses != 0 || stats.Failure != "" || stats.LogicalBytes >= maxPrometheusRangeResponseBytes {
		t.Fatalf("stats %+v", stats)
	}
	if !reflect.DeepEqual(series, d6PR01Expected(200, 12*time.Minute)) {
		t.Fatal("small window differs from the logical result")
	}
}

// A 150-service-sized window (~6.7k series x 49 instants, >8 MiB) is read in
// bounded chunks, and the merge equals the logical unchunked result exactly.
func TestD6PR01LargeWindowIsReadInBoundedChunksAndMergesExactly(t *testing.T) {
	t.Parallel()

	const series = 6709
	p := &d6PR01Prometheus{series: series}
	got, stats, err := d6PR01Client(t, p).QueryRangeWithStats(context.Background(), d6PR01Request(12*time.Minute))
	if err != nil {
		t.Fatalf("large window: %v (stats %+v)", err, stats)
	}
	if stats.LogicalBytes <= maxPrometheusRangeResponseBytes || stats.Chunks < 2 || stats.OversizeResponses < 1 {
		t.Fatalf("the fixture did not exceed one response: %+v", stats)
	}
	if stats.LargestChunkBytes > maxPrometheusRangeResponseBytes {
		t.Fatalf("a chunk of %d bytes exceeded the %d-byte bound", stats.LargestChunkBytes, maxPrometheusRangeResponseBytes)
	}
	want := d6PR01Expected(series, 12*time.Minute)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merged result differs from the logical result (%d vs %d series)", len(got), len(want))
	}
	if stats.Series != series || stats.Samples != series*49 || stats.GridInstants != 49 || stats.DuplicateSamples != 0 {
		t.Fatalf("stats %+v", stats)
	}
	t.Logf("logical %d bytes in %d chunks (%d oversize responses split), largest %d", stats.LogicalBytes, stats.Chunks, stats.OversizeResponses, stats.LargestChunkBytes)
}

// A chunk that fails, is malformed, or carries a sample outside its range
// fails the whole read closed; so does the episode's telemetry artifact.
func TestD6PR01MissingOrCorruptChunkFailsClosed(t *testing.T) {
	t.Parallel()

	second := d6PR01Start.Add(6*time.Minute + 15*time.Second)
	for name, fail := range map[string]func(time.Time, time.Time) (int, string, bool){
		"missing chunk (HTTP 503)": func(s, _ time.Time) (int, string, bool) { return 503, "unavailable", !s.Before(second) },
		"truncated JSON chunk": func(s, _ time.Time) (int, string, bool) {
			return 200, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{}`, !s.Before(second)
		},
		"sample outside its chunk": func(s, _ time.Time) (int, string, bool) {
			return 200, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"a":"b"},"values":[[1.5,"1"]]}]}}`, !s.Before(second)
		},
		"non-success status": func(s, _ time.Time) (int, string, bool) {
			return 200, `{"status":"error","data":{"resultType":"matrix","result":[]}}`, !s.Before(second)
		},
	} {
		p := &d6PR01Prometheus{series: 6709, fail: fail}
		series, stats, err := d6PR01Client(t, p).QueryRangeWithStats(context.Background(), d6PR01Request(12*time.Minute))
		if err == nil || series != nil || stats.Failure == "" {
			t.Fatalf("%s: accepted (err=%v series=%d stats=%+v)", name, err, len(series), stats)
		}
	}

	// Through the finalizer: an incomplete artifact with no series and the
	// read's failure class, never a partial plane.
	p := &d6PR01Prometheus{series: 6709, fail: func(s, _ time.Time) (int, string, bool) { return 503, "x", !s.Before(second) }}
	rec := &d6PR01Recorder{}
	f := episodeFinalizer{querier: d6PR01Client(t, p), recorder: rec}
	_, err := f.Finalize(context.Background(), d6PR01FinalizeRequest())
	if !errors.Is(err, ErrTelemetryIncomplete) || len(rec.artifacts) != 1 {
		t.Fatalf("finalize err=%v records=%d", err, len(rec.artifacts))
	}
	a := rec.artifacts[0]
	if a.CaptureStatus != "telemetry_incomplete" || len(a.Series) != 0 || a.Read == nil || a.Read.Failure != "chunk_failed" {
		t.Fatalf("artifact %+v read %+v", a, a.Read)
	}
}

// Identical duplicate samples are merged once and counted; conflicting
// duplicates are refused, never silently resolved.
func TestD6PR01DuplicatesAreSafeAndConflictsRefused(t *testing.T) {
	t.Parallel()

	s := func(v string) []episodeTelemetrySeries {
		return []episodeTelemetrySeries{{Labels: map[string]string{"a": "1"}, Samples: []episodeTelemetrySample{{Timestamp: "100", Value: v}, {Timestamp: "115", Value: "2"}}}}
	}
	req := prometheusRangeRequest{Query: "q", Start: time.Unix(100, 0), End: time.Unix(115, 0), Step: 15 * time.Second}
	calls := 0
	// Two single-instant chunks that both (wrongly) return both instants.
	reader := func(value string) prometheusChunkReader {
		return func(_ context.Context, r prometheusRangeRequest) ([]episodeTelemetrySeries, int64, error) {
			calls++
			if calls == 1 {
				return nil, maxPrometheusRangeResponseBytes + 1, errPrometheusChunkTooLarge
			}
			if calls == 3 {
				return s(value), 10, nil
			}

			return s("1"), 10, nil
		}
	}
	got, stats, err := queryRangeChunked(context.Background(), req, prometheusRangeReadContract, reader("1"))
	if err != nil || stats.DuplicateSamples != 2 || len(got) != 1 || len(got[0].Samples) != 2 {
		t.Fatalf("identical duplicates: err=%v stats=%+v got=%+v", err, stats, got)
	}
	calls = 0
	if _, stats, err := queryRangeChunked(context.Background(), req, prometheusRangeReadContract, reader("9")); err == nil || stats.Failure != "merge_refused" {
		t.Fatalf("conflicting duplicate accepted: err=%v stats=%+v", err, stats)
	}
}

// Reads stay bounded: a body over the bound is detected (never truncated
// into a decode error), a single instant over the bound fails closed, and
// the chunk-count and sample bounds are enforced.
func TestD6PR01ReadsStayBoundedAndNothingIsSilentlyTruncated(t *testing.T) {
	t.Parallel()

	huge := &d6PR01Prometheus{series: 6709}
	client := d6PR01Client(t, huge)
	_, size, err := client.queryRangeOnce(context.Background(), d6PR01Request(12*time.Minute))
	if !errors.Is(err, errPrometheusChunkTooLarge) || size != maxPrometheusRangeResponseBytes+1 {
		t.Fatalf("oversize body: err=%v size=%d; want an explicit overflow at bound+1", err, size)
	}

	// One instant alone over the bound.
	wide := &d6PR01Prometheus{series: 70_000}
	if _, stats, err := d6PR01Client(t, wide).QueryRangeWithStats(context.Background(), d6PR01Request(30*time.Second)); err == nil || stats.Failure != "single_instant_over_bound" {
		t.Fatalf("single instant over bound: err=%v stats=%+v", err, stats)
	}

	small := &d6PR01Prometheus{series: 3000}
	req := d6PR01Request(12 * time.Minute)
	if _, stats, err := queryRangeChunked(context.Background(), req, prometheusReadContract{MaxChunks: 1024, MaxSamples: 1000}, d6PR01Client(t, small).queryRangeOnce); !errors.Is(err, errPrometheusReadContract) || stats.Failure != "merge_refused" {
		t.Fatalf("sample bound: err=%v stats=%+v", err, stats)
	}
	if _, stats, err := queryRangeChunked(context.Background(), req, prometheusReadContract{MaxChunks: 1, MaxSamples: 1 << 30}, d6PR01Client(t, huge).queryRangeOnce); !errors.Is(err, errPrometheusReadContract) || stats.Failure != "chunk_limit" {
		t.Fatalf("chunk bound: err=%v stats=%+v", err, stats)
	}
}

type d6PR01Recorder struct{ artifacts []episodeTelemetryArtifact }

func (r *d6PR01Recorder) Record(_ context.Context, a episodeTelemetryArtifact) error {
	r.artifacts = append(r.artifacts, a)

	return nil
}

func d6PR01FinalizeRequest() episodeFinalizeRequest {
	return episodeFinalizeRequest{
		Identity:     d4Found020Identity(),
		CapturePhase: EpisodeCaptureFinal,
		Query:        d6PR01Request(12 * time.Minute).Query,
		Start:        d6PR01Start,
		End:          d6PR01Start.Add(12 * time.Minute),
		Step:         d6PR01Step,
	}
}
