package drainprobe

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fake struct {
	vals map[string]float64 // query substring -> value; absent = empty result
	err  error
}

func (f fake) Scalar(_ context.Context, q string, _ time.Time) (float64, bool, error) {
	if f.err != nil {
		return 0, false, f.err
	}
	for k, v := range f.vals {
		if strings.Contains(q, k) {
			return v, true, nil
		}
	}

	return 0, false, nil
}

var (
	b0  = time.Date(2026, 10, 12, 11, 26, 5, 0, time.UTC)
	b1  = b0.Add(2 * time.Minute)
	now = b1.Add(11 * time.Minute)
)

func vals(baseDepth, curDepth, known, baseRPS, curRPS float64) map[string]float64 {
	return map[string]float64{
		"queue_depth{namespace=\"ns\"}[120s]":                  baseDepth,
		"queue_depth{namespace=\"ns\"}[30s]":                   curDepth,
		"queue_depth_known":                                    known,
		"increase(http_requests_total{namespace=\"ns\"}[120s]": baseRPS,
		"rate(http_requests_total{namespace=\"ns\"}[30s]":      curRPS,
	}
}

func TestDBLV003Drain(t *testing.T) {
	for _, c := range []struct {
		name    string
		q       fake
		drained bool
		reason  string
	}{
		// DIAG-02 at the moment Gate-B said RECOVERED: baseline max 1, 6544 queued, ~4x rate.
		{"diag02_backlog", fake{vals: vals(1, 6544, 1, 58.6, 249.5)}, false, "queue_backlog"},
		{"drained", fake{vals: vals(1, 1, 1, 58.6, 60)}, true, "drained"},
		{"rate_still_elevated", fake{vals: vals(1, 0, 1, 58.6, 209.9)}, false, "request_rate_elevated"},
		{"depth_unknown", fake{vals: vals(1, 0, 0, 58.6, 58)}, false, "queue_depth_unknown"},
		{"baseline_queues_unobserved", fake{vals: map[string]float64{"queue_depth{namespace=\"ns\"}[30s]": 0, "rate(": 50, "increase(": 50}}, false, "baseline_queue_depth_unobserved"},
		{"no_queues_world", fake{vals: map[string]float64{"rate(": 50, "increase(": 50}}, true, "drained"},
		{"rate_unobserved", fake{vals: map[string]float64{"queue_depth{namespace=\"ns\"}[120s]": 1, "queue_depth{namespace=\"ns\"}[30s]": 1, "queue_depth_known": 1}}, false, "request_rate_unobserved"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ev, err := Probe{Namespace: "ns", Query: c.q}.Drained(context.Background(), b0, b1, now)
			if err != nil {
				t.Fatal(err)
			}
			if ev.Drained != c.drained || ev.Reason != c.reason {
				t.Fatalf("drained=%t reason=%s, want %t %s (%s)", ev.Drained, ev.Reason, c.drained, c.reason, ev)
			}
		})
	}
	if _, err := (Probe{Namespace: "ns", Query: fake{err: errors.New("down")}}).Drained(context.Background(), b0, b1, now); err == nil {
		t.Fatal("a failed query was not an error")
	}
	if _, err := (Probe{Namespace: "ns", Query: fake{}}).Drained(context.Background(), b1, b0, now); err == nil {
		t.Fatal("an inverted baseline window was accepted")
	}
}

func TestDBLV003HTTPQuerierBoundsAndAggregation(t *testing.T) {
	body := `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"7771"]}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") == "" || r.URL.Query().Get("time") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Query().Get("query") {
		case "two":
			_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"value":[1,"1"]},{"value":[1,"2"]}]}}`))
		case "empty":
			_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
		default:
			_, _ = w.Write([]byte(body))
		}
	}))
	defer srv.Close()
	q := HTTPQuerier{BaseURL: srv.URL, Client: srv.Client()}
	if v, ok, err := q.Scalar(context.Background(), "max(queue_depth)", now); err != nil || !ok || v != 7771 {
		t.Fatalf("v=%v ok=%v err=%v", v, ok, err)
	}
	if _, ok, err := q.Scalar(context.Background(), "empty", now); err != nil || ok {
		t.Fatalf("empty: ok=%v err=%v", ok, err)
	}
	if _, _, err := q.Scalar(context.Background(), "two", now); err == nil {
		t.Fatal("a non-aggregated answer was accepted")
	}
}
