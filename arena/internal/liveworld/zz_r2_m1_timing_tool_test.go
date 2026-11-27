package liveworld

// R2 M1 evidence tool (env-gated, skipped unless R2_TIMING_SERIES is set):
// the client-side cost of one Brain-step selector read through the real
// chunked reader (whole-window request first, halving on oversize) against
// a synthetic Prometheus of R2_TIMING_SERIES series over a 12 m window from
// start - 15 s at 5 s. It times the arena reader only: Prometheus' own
// evaluation and the port-forward are not in it.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type r2TimingProm struct {
	series   int
	requests atomic.Int64
	bytes    atomic.Int64
}

func (p *r2TimingProm) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.requests.Add(1)
	q := r.URL.Query()
	st, _ := time.Parse(time.RFC3339Nano, q.Get("start"))
	en, _ := time.Parse(time.RFC3339Nano, q.Get("end"))
	stepS, _ := strconv.ParseFloat(q.Get("step"), 64)
	stepMS := int64(stepS * 1000)
	var b strings.Builder
	b.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	for i := 0; i < p.series; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"metric":{"__name__":"http_server_requests_total","namespace":"arena-ep-0123456789abcdef0123","service":"svc-%03d","pod":"svc-%03d-544d8476d-2mk7p","instance":"10.244.1.%d:8080","job":"arena-node","route":"r%d","status":"2xx"},"values":[`,
			i%150, i%150, i%250, i)
		for n, ms := 0, st.UnixMilli(); ms <= en.UnixMilli(); n, ms = n+1, ms+stepMS {
			if n > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `[%s,"%d"]`, strconv.FormatFloat(float64(ms)/1000, 'f', -1, 64), ms/1000%100000+int64(i))
		}
		b.WriteString("]}")
	}
	b.WriteString("]}}")
	p.bytes.Add(int64(b.Len()))
	_, _ = w.Write([]byte(b.String()))
}

func TestR2BrainReadTimingTool(t *testing.T) {
	n, err := strconv.Atoi(os.Getenv("R2_TIMING_SERIES"))
	if err != nil || n <= 0 {
		t.Skip("R2_TIMING_SERIES not set")
	}
	p := &r2TimingProm{series: n}
	srv := httptest.NewServer(p)
	defer srv.Close()
	c := prometheusRangeClient{baseURL: srv.URL, client: &http.Client{}}
	start := time.Date(2026, 11, 15, 1, 23, 17, 996363833, time.UTC)
	req := prometheusRangeRequest{Query: `{namespace="arena-ep-0123456789abcdef0123"}`, Start: start.Add(-15 * time.Second),
		End: start.Add(12 * time.Minute), Step: 5 * time.Second}
	t0 := time.Now()
	series, stats, err := c.QueryRangeWithStats(context.Background(), req)
	took := time.Since(t0)
	if err != nil {
		t.Fatalf("read: %v (stats %+v)", err, stats)
	}
	t.Logf("R2_TIMING series=%d samples=%d took=%v requests=%d served_bytes=%d chunks=%d splits=%d oversize=%d logical_bytes=%d",
		len(series), stats.Samples, took.Round(time.Millisecond), p.requests.Load(), p.bytes.Load(),
		stats.Chunks, stats.Splits, stats.OversizeResponses, stats.LogicalBytes)
}
