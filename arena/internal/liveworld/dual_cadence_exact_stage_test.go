package liveworld

// DUAL-CADENCE EXACT-STAGE variant: the dual-cadence final capture records
// the 72427b7 Factory artifact byte for byte (read record included), issues
// the Factory Step read first, and keeps the Brain plane only when the
// Brain-step read thins to exactly that Factory plane.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dcExactWindow() (time.Time, time.Time) {
	start := time.Date(2026, 11, 14, 23, 27, 49, 652623812, time.UTC)

	return start, start.Add(12 * time.Minute)
}

func TestDCExactStageArtifactIsThe72427b7ArtifactByteForByte(t *testing.T) {
	start, end := dcExactWindow()
	series := dcSynthetic(start)
	legacy, legacyRec := dcFinalize(t, &dcPrometheus{t: t, namespace: dcNamespace, series: series}, start, end, false)
	p := &dcPrometheus{t: t, namespace: dcNamespace, series: series}
	dual, dualRec := dcFinalize(t, p, start, end, true)
	if !bytes.Equal(legacyRec, dualRec) {
		t.Fatal("the dual-cadence Factory artifact is not the 72427b7 artifact byte for byte")
	}
	if legacy.brain != nil || dual.brain == nil {
		t.Fatalf("brain planes: legacy %v dual %v", legacy.brain != nil, dual.brain != nil)
	}
	queries, steps := p.issued()
	if len(steps) != 4 || steps[0] != "15" || steps[1] != "5" || queries[0] != queries[1] {
		t.Fatalf("issued %v %v: the Factory Step read must come first, then the Brain reads", steps, queries)
	}
	b := dual.brain.brainMetrics()
	if b.FreshnessQuery == "" || !b.MetricsFrom.Equal(start.Add(-15*time.Second)) {
		t.Fatalf("brain plane %+v", b)
	}
}

// A Brain-step read that does not thin to the recorded Factory plane (here:
// one scrape value differs between the two reads) drops only the Brain
// plane.
func TestDCExactStageMismatchDropsTheBrainPlane(t *testing.T) {
	start, end := dcExactWindow()
	series := dcSynthetic(start)
	legacy, legacyRec := dcFinalize(t, &dcPrometheus{t: t, namespace: dcNamespace, series: series}, start, end, false)

	changed := make([]dcSeries, len(series))
	copy(changed, series)
	for i := range changed {
		if len(changed[i].scrapes) > 40 {
			sc := append([]dcScrape(nil), changed[i].scrapes...)
			for j := range sc {
				sc[j].value = sc[j].value + "1"
			}
			changed[i].scrapes = sc

			break
		}
	}
	p15 := &dcPrometheus{t: t, namespace: dcNamespace, series: series}
	p5 := &dcPrometheus{t: t, namespace: dcNamespace, series: changed}
	route := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("step") == "5" {
			p5.ServeHTTP(w, r)

			return
		}
		p15.ServeHTTP(w, r)
	})
	server := httptest.NewServer(route)
	defer server.Close()
	request, err := parseEpisodeFinalizeRequest(dcFinalizeArgs(dcNamespace, start, end, true))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	f := episodeFinalizer{
		querier:  prometheusRangeClient{baseURL: server.URL, client: server.Client()},
		recorder: fileEpisodeTelemetryRecorder{root: root},
	}
	dual, err := f.Finalize(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if dual.brain != nil {
		t.Fatal("a Brain plane that does not thin to the Factory plane must be dropped")
	}
	if _, steps := p5.issued(); len(steps) != 1 {
		t.Fatalf("after the mismatch no further Brain read may run, got %v", steps)
	}
	var recorded []byte
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".json") {
			recorded, _ = os.ReadFile(path)
		}

		return nil
	})
	if !bytes.Equal(recorded, legacyRec) || len(legacy.Series) == 0 {
		t.Fatal("the Factory artifact must be the 72427b7 artifact whatever the Brain read returns")
	}
}
