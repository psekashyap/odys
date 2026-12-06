package liveworld

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/tracesink"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// TestLD001WorldExplicitlyConfiguresTraceRetention: the materialized sink
// Deployment carries the world's explicit retention contract (bounds and
// the required evidence they must cover), a Go soft memory limit, the
// container memory limit through the Downward API and a memory request
// equal to that limit; the rendered contract passes the sink's own startup
// memory check; and cluster capacity counts the sink at the world's
// contract.
func TestLD001WorldExplicitlyConfiguresTraceRetention(t *testing.T) {
	t.Parallel()

	bundle, result := day5MaterializedWorld(t, true)
	text := string(result.Files["manifests/infra/trace-sink-deployment.yaml"])
	contract, err := worldgen.TraceSinkContractForWorld(bundle.World)
	if err != nil {
		t.Fatalf("trace sink contract: %v", err)
	}

	for _, want := range []string{
		"- name: " + tracesink.EnvMaxSpans + "\n          value: \"" + fmt.Sprint(contract.Retention.MaxSpans) + "\"",
		"- name: " + tracesink.EnvMaxBytes + "\n          value: \"" + fmt.Sprint(contract.Retention.MaxBytes) + "\"",
		"- name: " + tracesink.EnvRequiredSpans + "\n          value: \"" + fmt.Sprint(contract.Retention.RequiredSpans) + "\"",
		"- name: " + tracesink.EnvRequiredBytes + "\n          value: \"" + fmt.Sprint(contract.Retention.RequiredBytes) + "\"",
		"- name: GOMEMLIMIT\n          value: \"" + fmt.Sprint(contract.GoMemLimitMiB) + "MiB\"",
		"- name: " + tracesink.EnvMemoryLimitBytes + "\n          valueFrom:\n            resourceFieldRef:\n" +
			"              containerName: " + worldgen.TraceSinkName + "\n              resource: limits.memory",
		"requests:\n            cpu: \"" + fmt.Sprint(arenaNodeRequestCPUMilli) + "m\"\n            memory: \"" + fmt.Sprint(contract.MemoryMiB) + "Mi\"",
		"limits:\n            memory: \"" + fmt.Sprint(contract.MemoryMiB) + "Mi\"",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("sink manifest lacks %q:\n%s", want, text)
		}
	}

	retention := contract.Retention
	if err := tracesink.CheckMemoryFit(
		retention,
		int64(contract.MemoryMiB)<<20,
		int64(contract.GoMemLimitMiB)<<20,
	); err != nil {
		t.Fatalf("the rendered retention contract would be refused by the sink: %v", err)
	}
	if retention.MaxBytes <= tracesink.DefaultMaxBytes || retention.MaxSpans <= tracesink.DefaultMaxSpans {
		t.Error("the world renders a contract no larger than the in-process test default")
	}
	if retention.MaxSpans < worldgen.TraceSinkFloorMaxSpans || retention.MaxBytes < worldgen.TraceSinkFloorMaxBytes ||
		contract.MemoryMiB < worldgen.TraceSinkFloorMemoryMiB {
		t.Errorf("the world renders a contract below the D6-RC-05 floor: %+v", contract)
	}

	var withSink, withoutSink struct {
		Requested struct {
			MemoryMiB int `json:"memory_mib"`
			Pods      int `json:"pods"`
		} `json:"requested"`
		WorkloadCounts struct {
			TraceSink int `json:"trace_sink"`
		} `json:"workload_counts"`
	}
	if err := json.Unmarshal(result.Files["private/cluster_capacity.json"], &withSink); err != nil {
		t.Fatalf("capacity report: %v", err)
	}
	_, plain := day5MaterializedWorld(t, false)
	if err := json.Unmarshal(plain.Files["private/cluster_capacity.json"], &withoutSink); err != nil {
		t.Fatalf("capacity report: %v", err)
	}
	if withSink.WorkloadCounts.TraceSink != 1 || withoutSink.WorkloadCounts.TraceSink != 0 {
		t.Fatalf("trace sink counts=%d/%d want 1/0", withSink.WorkloadCounts.TraceSink, withoutSink.WorkloadCounts.TraceSink)
	}
	if got := withSink.Requested.MemoryMiB - withoutSink.Requested.MemoryMiB; got != contract.MemoryMiB {
		t.Errorf("the sink adds %d MiB to requested capacity, want %d", got, contract.MemoryMiB)
	}
	if withSink.Requested.Pods != withoutSink.Requested.Pods+1 {
		t.Error("the sink pod is not counted")
	}
}

// TestLD001SlicedReadbackReturnsTheWholeWindow: a window holding more spans
// than one sink response may carry is read in slices, narrowed on 413, and
// comes back identical to a single unbounded query, with the retention
// report intact.
func TestLD001SlicedReadbackReturnsTheWholeWindow(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	store, err := tracesink.NewBoundedStore(
		tracesink.Retention{MaxSpans: 100_000, MaxBytes: 1 << 30},
		start.Add(-time.Hour),
	)
	if err != nil {
		t.Fatal(err)
	}
	// 40k spans inside 10 s (more than one response) plus a sparse tail and
	// the horizon; exact slice boundaries carry spans too.
	batch := make([]tracesink.Span, 0, 40_100)
	for i := 0; i < 40_000; i++ {
		batch = append(batch, readbackSpan(start.Add(time.Duration(i)*250*time.Microsecond), i))
	}
	for i := 0; i < 60; i++ {
		batch = append(batch, readbackSpan(start.Add(time.Duration(i)*time.Second), 100_000+i))
	}
	batch = append(batch, readbackSpan(start.Add(2*time.Minute), 200_000))
	store.Add(batch...)

	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		tracesink.Handler(store).ServeHTTP(w, r)
	}))
	defer server.Close()

	end := start.Add(90 * time.Second)
	client := traceReadbackClient{starter: &day5RecordingForward{baseURL: server.URL}, client: server.Client()}
	// Every span is in; the window is read as of a barrier taken now.
	barrier := time.Now().UTC()
	got, err := client.Collect(context.Background(), "arena-ep-1", start, end, barrier)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	want, err := store.QueryBounded(start, end, 0, barrier)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AsOf.Equal(barrier) || got.LateInWindow != 0 {
		t.Fatalf("slices were not all answered at the barrier: as_of=%s late=%d", got.AsOf, got.LateInWindow)
	}
	if len(got.Spans) != len(want.Spans) {
		t.Fatalf("spans=%d want %d", len(got.Spans), len(want.Spans))
	}
	for i := range want.Spans {
		if got.Spans[i].SpanID != want.Spans[i].SpanID || !got.Spans[i].Start.Equal(want.Spans[i].Start) {
			t.Fatalf("span %d differs: %s@%s want %s@%s", i,
				got.Spans[i].SpanID, got.Spans[i].Start, want.Spans[i].SpanID, want.Spans[i].Start)
		}
	}
	if requests <= 5 {
		t.Errorf("requests=%d; the window was not sliced/narrowed", requests)
	}
	if !got.CaptureStart.Equal(want.CaptureStart) || !got.NewestStart.Equal(want.NewestStart) ||
		got.Received != want.Received || got.Dropped != 0 {
		t.Fatalf("retention report not carried: %+v", got)
	}
	if a := tracesink.Assess(got, start, end, tracesink.DefaultHorizonSettle); !a.Complete {
		t.Fatalf("fully retained sliced window: %+v want COMPLETE", a)
	}
}

func readbackSpan(at time.Time, i int) tracesink.Span {
	return tracesink.Span{
		TraceID: fmt.Sprintf("%032x", i+1), SpanID: fmt.Sprintf("%016x", i+1),
		Name: "http GET /e0", Kind: "SPAN_KIND_SERVER", Start: at, End: at.Add(time.Millisecond),
	}
}

// TestLD002SlicedReadbackMergesTheReportConservatively: if the sink's report
// changes between slices (a restart, a new eviction) the merged report can
// only look less complete, never more.
func TestLD002SlicedReadbackMergesTheReportConservatively(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	// Three 20 s slices, then the inclusive end instant on its own.
	end := start.Add(time.Minute)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		doc := tracesink.Document{
			SchemaVersion: tracesink.SchemaVersion,
			Received:      100,
			CaptureStart:  start.Add(-time.Hour),
			NewestStart:   end.Add(time.Hour),
		}
		if calls == 3 {
			// The sink restarted after the first slices were read.
			doc.CaptureStart = start.Add(30 * time.Second)
			doc.Received = 5
		}
		body, _ := tracesink.Marshal(doc)
		_, _ = w.Write(body)
	}))
	defer server.Close()

	client := traceReadbackClient{starter: &day5RecordingForward{baseURL: server.URL}, client: server.Client()}
	got, err := client.Collect(context.Background(), "arena-ep-1", start, end, time.Time{})
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if calls != 4 {
		t.Fatalf("slices=%d want 4", calls)
	}
	if !got.CaptureStart.Equal(start.Add(30 * time.Second)) {
		t.Fatalf("capture start=%s; a restart between slices must surface", got.CaptureStart)
	}
	if a := tracesink.Assess(got, start, end, tracesink.DefaultHorizonSettle); a.Complete {
		t.Fatal("a window read across a sink restart was COMPLETE")
	}
}

// D6-RC-05: the collector never sends the sink more concurrent exports
// than the sink admits.
func TestD6RC05CollectorConsumersMatchSinkAdmission(t *testing.T) {
	if worldgen.TraceSinkExporterConsumers != tracesink.MaxConcurrentExports {
		t.Fatalf("collector sends %d concurrent exports, sink admits %d",
			worldgen.TraceSinkExporterConsumers, tracesink.MaxConcurrentExports)
	}
}
