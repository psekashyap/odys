package liveworld

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/tracesink"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type day5RecordingForward struct {
	baseURL   string
	namespace string
	service   string
	port      int
	err       error
}

func (f *day5RecordingForward) Start(_ context.Context, namespace, service string, port int) (string, func(), error) {
	f.namespace, f.service, f.port = namespace, service, port
	if f.err != nil {
		return "", nil, f.err
	}

	return f.baseURL, func() {}, nil
}

// TestTraceReadbackReachesTheEpisodeSinkThroughTheSharedPortForward pins the
// whole query path: the same kubectl port-forward starter the readiness
// prober uses, the sink's own Service and query port, and a bounded window
// passed through as RFC3339.
func TestTraceReadbackReachesTheEpisodeSinkThroughTheSharedPortForward(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	end := start.Add(12 * time.Minute)

	store := tracesink.NewStore(0)
	store.Add(tracesink.Span{
		TraceID: strings.Repeat("a", 32),
		SpanID:  strings.Repeat("b", 16),
		Name:    "http GET /orders",
		Kind:    "SPAN_KIND_SERVER",
		Start:   start.Add(time.Minute),
		End:     start.Add(time.Minute + 10*time.Millisecond),
	})

	var gotPath, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		tracesink.Handler(store).ServeHTTP(w, r)
	}))
	defer server.Close()

	forward := &day5RecordingForward{baseURL: server.URL}
	client := traceReadbackClient{starter: forward, client: server.Client()}

	document, err := client.Collect(context.Background(), "arena-ep-1", start, end, time.Time{})
	if err != nil {
		t.Fatalf("collect: %v", err)
	}

	if forward.namespace != "arena-ep-1" {
		t.Errorf("port-forward namespace=%q", forward.namespace)
	}
	if forward.service != worldgen.TraceSinkName {
		t.Errorf("port-forward service=%q want %q", forward.service, worldgen.TraceSinkName)
	}
	if forward.port != worldgen.TraceSinkQueryPort {
		t.Errorf("port-forward port=%d want %d", forward.port, worldgen.TraceSinkQueryPort)
	}
	if gotPath != tracesink.QueryPath {
		t.Errorf("path=%q want %q", gotPath, tracesink.QueryPath)
	}
	if !strings.Contains(gotQuery, "start=") || !strings.Contains(gotQuery, "end=") {
		t.Errorf("query=%q must bound the window", gotQuery)
	}
	if len(document.Spans) != 1 || document.Spans[0].TraceID != strings.Repeat("a", 32) {
		t.Fatalf("document=%+v", document)
	}
	if document.SchemaVersion != tracesink.SchemaVersion {
		t.Errorf("schema=%q", document.SchemaVersion)
	}
}

// TestTraceReadbackFailsClosed: every failure mode must be an error, never
// an empty document that would be indistinguishable from a quiet world.
func TestTraceReadbackFailsClosed(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)

	t.Run("unreachable sink", func(t *testing.T) {
		client := traceReadbackClient{
			starter: &day5RecordingForward{err: context.DeadlineExceeded},
			client:  http.DefaultClient,
		}
		if _, err := client.Collect(context.Background(), "arena-ep-1", start, end, time.Time{}); err == nil {
			t.Fatal("an unreachable sink returned no error")
		}
	})

	t.Run("wrong schema", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"schema_version":"something.else","spans":[]}`))
		}))
		defer server.Close()

		client := traceReadbackClient{
			starter: &day5RecordingForward{baseURL: server.URL},
			client:  server.Client(),
		}
		if _, err := client.Collect(context.Background(), "arena-ep-1", start, end, time.Time{}); err == nil {
			t.Fatal("a foreign schema was accepted")
		}
	})

	t.Run("http error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()

		client := traceReadbackClient{
			starter: &day5RecordingForward{baseURL: server.URL},
			client:  server.Client(),
		}
		if _, err := client.Collect(context.Background(), "arena-ep-1", start, end, time.Time{}); err == nil {
			t.Fatal("a 500 response was accepted")
		}
	})

	t.Run("bad window", func(t *testing.T) {
		client := traceReadbackClient{
			starter: &day5RecordingForward{baseURL: "http://127.0.0.1:1"},
			client:  http.DefaultClient,
		}
		if _, err := client.Collect(context.Background(), "arena-ep-1", end, start, time.Time{}); err == nil {
			t.Fatal("an inverted window was accepted")
		}
		if _, err := client.Collect(context.Background(), "", start, end, time.Time{}); err == nil {
			t.Fatal("an empty namespace was accepted")
		}
	})
}
