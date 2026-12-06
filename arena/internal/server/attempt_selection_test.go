package server

import (
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/intervention"
	"go.opentelemetry.io/otel/trace"
)

func tracedGet(srv *Server, tid trace.TraceID, n uint64) int {
	var sid trace.SpanID
	binary.BigEndian.PutUint64(sid[:], n+1)
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled, Remote: true})
	req := httptest.NewRequest(http.MethodGet, "/work", nil)
	req = req.WithContext(trace.ContextWithRemoteSpanContext(req.Context(), sc))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	return rec.Code
}

// DBLV-001: F-ERROR-RATE selected by trace ID made every attempt of a
// selected trace fail, so retries of one trace were all-or-nothing and the
// configured 5% realized as ~93% of svc-001's requests in DIAG-02. The
// decision is per attempt: 2000 attempts of ONE trace fail at the
// configured rate, and one attempt's decision is reproducible.
func TestDBLV001ErrorRateIsPerAttemptNotPerTrace(t *testing.T) {
	m := &manual{t: time.Date(2026, 10, 12, 11, 33, 13, 0, time.UTC)}
	reg := intervention.NewRegistry(m.now)
	srv := interventionServer(t, reg, nil)
	if _, _, err := reg.Apply(intervention.Spec{Key: "k1", Operation: intervention.ServiceErrorRate,
		Params: map[string]int64{"error_ppm": 50000}, ExpiresAt: m.now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	tid := trace.TraceID{0x90, 0x82, 0x78, 0xa7, 0xee, 0xee, 0x5d, 0x44, 0x71, 0x3f, 0x42, 0x46, 0x92, 0x39, 0x3b, 0xe0}
	fails := 0
	for i := uint64(0); i < 2000; i++ {
		if tracedGet(srv, tid, i) == http.StatusInternalServerError {
			fails++
		}
	}
	if fails < 60 || fails > 140 {
		t.Fatalf("%d of 2000 attempts of one trace failed at 5%% (trace-keyed selection gives 0 or 2000)", fails)
	}
	for i := uint64(0); i < 50; i++ {
		if a, b := tracedGet(srv, tid, i), tracedGet(srv, tid, i); a != b {
			t.Fatalf("attempt %d decided %d then %d", i, a, b)
		}
	}
}
