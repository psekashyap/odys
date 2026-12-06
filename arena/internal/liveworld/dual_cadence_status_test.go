package liveworld

// DUAL-CADENCE EXACT-STAGE: every way the finalizer leaves the Brain plane
// out carries an explicit reason (brainview.Plane5sStatus), handed back
// in-process only, including THIN_MISMATCH. The recorded Factory artifact
// (always the 72427b7 Step read) never carries it.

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

	"github.com/psekashyap/odys/arena/internal/brainview"
)

func dcFinalizeArgsWith(t *testing.T, p *dcPrometheus, args []string) (episodeTelemetryArtifact, []byte) {
	t.Helper()
	server := httptest.NewServer(p)
	defer server.Close()
	request, err := parseEpisodeFinalizeRequest(args)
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
		t.Fatalf("finalize: %v", err)
	}
	var recorded []byte
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".json") {
			recorded, _ = os.ReadFile(path)
		}

		return nil
	})

	return artifact, recorded
}

func TestDCFinalizerBrainPlaneStatus(t *testing.T) {
	start := time.Date(2026, 11, 14, 23, 27, 49, 652623812, time.UTC)
	end := start.Add(12 * time.Minute)
	series := dcSynthetic(start)
	fake := func() *dcPrometheus { return &dcPrometheus{t: t, namespace: dcNamespace, series: series} }

	legacy, legacyRec := dcFinalize(t, fake(), start, end, false)
	if legacy.brainStatus != "" || brainPlaneOf(legacy) != nil {
		t.Fatalf("a 72427b7 request has Brain-plane status %q", legacy.brainStatus)
	}

	read, _ := dcFinalize(t, fake(), start, end, true)
	if read.brain == nil || read.brainStatus != "" || brainPlaneOf(read).Status != "" || len(brainPlaneOf(read).Series) == 0 {
		t.Fatalf("a read Brain plane: brain %v status %q", read.brain != nil, read.brainStatus)
	}

	cases := []struct {
		name string
		p    *dcPrometheus
		args []string
		want brainview.Plane5sStatus
	}{
		{"brain-step read failed", &dcPrometheus{t: t, namespace: dcNamespace, series: series, failStep: "5"},
			dcFinalizeArgs(dcNamespace, start, end, true), brainview.Plane5sReadFailed},
		{"attempts read failed", &dcPrometheus{t: t, namespace: dcNamespace, series: series, failQuery: "downstream_attempts_total"},
			dcFinalizeArgs(dcNamespace, start, end, true), brainview.Plane5sReadFailed},
		{"grid does not admit exact thinning", fake(),
			append(dcFinalizeArgs(dcNamespace, start, end, false), brainTelemetryArgs(7*time.Second, 14*time.Second)...),
			brainview.Plane5sNotRead},
	}
	for _, c := range cases {
		got, rec := dcFinalizeArgsWith(t, c.p, c.args)
		if got.brain != nil || got.brainStatus != c.want {
			t.Fatalf("%s: brain %v status %q, want %q", c.name, got.brain != nil, got.brainStatus, c.want)
		}
		if b := brainPlaneOf(got); b == nil || b.Status != c.want || len(b.Series) != 0 {
			t.Fatalf("%s: handed-back plane %+v", c.name, b)
		}
		if bytes.Contains(rec, []byte(c.want)) || bytes.Contains(rec, []byte("brain")) {
			t.Fatalf("%s: the recorded Factory artifact names the Brain plane", c.name)
		}
		if c.name == "grid does not admit exact thinning" && !bytes.Equal(rec, legacyRec) {
			t.Fatal("an unread Brain plane changed the recorded Factory artifact")
		}
	}
}

func TestDCExactStageMismatchStatus(t *testing.T) {
	start, end := dcExactWindow()
	series := dcSynthetic(start)
	_, legacyRec := dcFinalize(t, &dcPrometheus{t: t, namespace: dcNamespace, series: series}, start, end, false)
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("step") == "5" {
			p5.ServeHTTP(w, r)

			return
		}
		p15.ServeHTTP(w, r)
	}))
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
	if dual.brain != nil || dual.brainStatus != brainview.Plane5sThinMismatch {
		t.Fatalf("mismatch: brain %v status %q", dual.brain != nil, dual.brainStatus)
	}
	if b := brainPlaneOf(dual); b == nil || b.Status != brainview.Plane5sThinMismatch || len(b.Series) != 0 {
		t.Fatalf("handed-back plane %+v", b)
	}
	var recorded []byte
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".json") {
			recorded, _ = os.ReadFile(path)
		}

		return nil
	})
	if !bytes.Equal(recorded, legacyRec) {
		t.Fatal("a mismatch changed the recorded Factory artifact")
	}
}
