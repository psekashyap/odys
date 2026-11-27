package brainplane_test

import (
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
)

// walk follows next_cursor from base until the plane is exhausted and
// returns every record served and the number of requests made.
func walk[T any](t *testing.T, h http.Handler, base string, records func(any) ([]T, string), limit int) ([]T, int) {
	t.Helper()
	var all []T
	cursor := ""
	for n := 1; ; n++ {
		if n > limit {
			t.Fatalf("%s: no end after %d requests", base, limit)
		}
		p := base
		if cursor != "" {
			p += "&cursor=" + cursor
		}
		var recs []T
		var next string
		if strings.Contains(base, "/logs?") {
			recs, next = records(get[brainplane.LogPage](t, h, p))
		} else {
			recs, next = records(get[brainplane.SpanPage](t, h, p))
		}
		all = append(all, recs...)
		if next == "" {
			return all, n
		}
		cursor = next
	}
}

func ceilDiv(a, b int) int { return (a + b - 1) / b }

// TestFilteredPagingIsCompleteAndTerminates proves the production scan
// budget (MaxScan) loses and repeats nothing and always ends. On the
// LABELLED SYNTHETIC stress fixture (about 100k logs and 50k spans per
// episode), rare and empty filters are paged forward and backward with
// pages of 400; each walk must return exactly the matching records, in
// order, within ceil(total/MaxScan) + ceil(matches/400) + 1 requests (a
// request ends at 400 matches, at MaxScan examined records or at the end).
func TestFilteredPagingIsCompleteAndTerminates(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "stress")
	if _, err := synth.WriteStressBundle(dir, synth.StressOptions); err != nil {
		t.Fatal(err)
	}
	s, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	h := mux(t, s)
	id := get[brainplane.EpisodeList](t, h, "/api/v1/brain/episodes").Episodes[0].EpisodeID
	base := "/api/v1/brain/episodes/" + id

	logs, _ := walk(t, h, base+"/logs?limit=1000", logRecs, 1000)
	spans, _ := walk(t, h, base+"/spans?limit=2000", spanRecs, 1000)
	if len(logs) < 50_000 || len(spans) < 25_000 || len(logs) <= brainplane.MaxScan {
		t.Fatalf("fixture too small to exercise the scan budget: %d logs, %d spans", len(logs), len(spans))
	}
	svc := logs[len(logs)/2].Service

	logCases := map[string]func(brainplane.LogRecord) bool{
		"service=" + svc:          func(r brainplane.LogRecord) bool { return r.Service == svc },
		"event=queue_consume":     func(r brainplane.LogRecord) bool { return r.Event == "queue_consume" },
		"q=zz-no-record-holds-it": func(brainplane.LogRecord) bool { return false },
	}
	for q, match := range logCases {
		var want []brainplane.LogRecord
		for _, r := range logs {
			if match(r) {
				want = append(want, r)
			}
		}
		bound := ceilDiv(len(logs), brainplane.MaxScan) + ceilDiv(len(want), 400) + 1
		for _, order := range []string{"", "&order=desc"} {
			got, n := walk(t, h, base+"/logs?limit=400&"+q+order, logRecs, bound)
			exp := want
			if order != "" {
				exp = reversed(want)
			}
			if len(got) != len(exp) || (len(exp) > 0 && !reflect.DeepEqual(got, exp)) {
				t.Fatalf("logs %s%s: %d records served, %d match", q, order, len(got), len(exp))
			}
			t.Logf("logs %s%s: %d of %d records in %d requests (bound %d)", q, order, len(got), len(logs), n, bound)
		}
	}
	spanCases := map[string]func(brainplane.Span) bool{
		"status=ERROR":   func(s brainplane.Span) bool { return s.Status == "ERROR" },
		"service=" + svc: func(s brainplane.Span) bool { return s.Service == svc },
	}
	for q, match := range spanCases {
		var want []brainplane.Span
		for _, r := range spans {
			if match(r) {
				want = append(want, r)
			}
		}
		bound := ceilDiv(len(spans), brainplane.MaxScan) + ceilDiv(len(want), 400) + 1
		for _, order := range []string{"", "&order=desc"} {
			got, n := walk(t, h, base+"/spans?limit=400&"+q+order, spanRecs, bound)
			exp := want
			if order != "" {
				exp = reversed(want)
			}
			if len(got) != len(exp) || (len(exp) > 0 && !reflect.DeepEqual(got, exp)) {
				t.Fatalf("spans %s%s: %d records served, %d match", q, order, len(got), len(exp))
			}
			t.Logf("spans %s%s: %d of %d spans in %d requests (bound %d)", q, order, len(got), len(spans), n, bound)
		}
	}
}
