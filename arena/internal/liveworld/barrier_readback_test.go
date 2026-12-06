package liveworld

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/tracesink"
)

// F1-02: every slice of a sliced readback is asked at the same delivery
// barrier; a sink that answers one slice at another barrier, or reports an
// in-window span delivered after it, can only make the merged window less
// complete.
func TestF102SlicedReadbackKeepsOneBarrier(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	barrier := end.Add(time.Hour)
	for name, tamper := range map[string]func(call int, d *tracesink.Document){
		"slice at another barrier": func(call int, d *tracesink.Document) {
			if call == 2 {
				d.AsOf = barrier.Add(time.Second)
			}
		},
		"late in-window delivery": func(call int, d *tracesink.Document) {
			if call == 3 {
				d.LateInWindow = 1
			}
		},
	} {
		calls := 0
		var asked []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			asked = append(asked, r.URL.Query().Get("as_of"))
			doc := tracesink.Document{
				SchemaVersion: tracesink.SchemaVersion, Received: 100,
				CaptureStart: start.Add(-time.Hour), NewestStart: end.Add(time.Hour),
				AsOf: barrier, ReportedAt: barrier.Add(time.Minute),
			}
			tamper(calls, &doc)
			body, _ := tracesink.Marshal(doc)
			_, _ = w.Write(body)
		}))
		client := traceReadbackClient{starter: &day5RecordingForward{baseURL: server.URL}, client: server.Client()}
		got, err := client.Collect(context.Background(), "arena-ep-1", start, end, barrier)
		server.Close()
		if err != nil {
			t.Fatalf("%s: collect: %v", name, err)
		}
		for _, a := range asked {
			if a != barrier.Format(time.RFC3339Nano) {
				t.Fatalf("%s: a slice was asked as_of %q, want %s", name, a, barrier)
			}
		}
		if a := tracesink.Assess(got, start, end, tracesink.DefaultHorizonSettle); a.Complete {
			t.Fatalf("%s: merged window COMPLETE: %+v", name, got)
		}
	}
}
