package liveworld

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// odys-live-v1: the live BRAIN_5S read is the final capture's dual-cadence
// read (same requests, same exact-thinning check, same Brain plane) and
// records nothing; a Brain plane that cannot be read is handed back with its
// status and never changes the Factory Step plane.
func TestLiveDualCadenceReadIsTheFinalBrainReadAndRecordsNothing(t *testing.T) {
	start, end := dcExactWindow()
	series := dcSynthetic(start)
	read := func(p *dcPrometheus, dual bool) (episodeTelemetryArtifact, string) {
		server := httptest.NewServer(p)
		defer server.Close()
		request, err := parseEpisodeFinalizeRequest(dcFinalizeArgs(p.namespace, start, end, dual))
		if err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		f := episodeFinalizer{querier: prometheusRangeClient{baseURL: server.URL, client: server.Client()},
			recorder: fileEpisodeTelemetryRecorder{root: root}}
		a, err := f.readLiveDual(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				n++
			}

			return nil
		})
		if n != 0 {
			t.Fatalf("a live read recorded %d files", n)
		}

		return a, root
	}
	live, _ := read(&dcPrometheus{t: t, namespace: dcNamespace, series: series}, true)
	final, _ := dcFinalize(t, &dcPrometheus{t: t, namespace: dcNamespace, series: series}, start, end, true)
	lb, fb := brainPlaneOf(live), brainPlaneOf(final)
	if lb == nil || fb == nil || lb.Status != "" || len(lb.Series) == 0 {
		t.Fatalf("live Brain plane %+v", lb)
	}
	lj, _ := json.Marshal(lb)
	fj, _ := json.Marshal(fb)
	if string(lj) != string(fj) {
		t.Fatal("the live Brain plane is not the final capture's Brain plane for the same window")
	}
	lf, _ := json.Marshal(live.Series)
	ff, _ := json.Marshal(final.Series)
	if string(lf) != string(ff) {
		t.Fatal("the live Factory Step plane is not the final capture's")
	}
	// without the Brain-step flags: no Brain plane and no status (the 15 s live read)
	plain, _ := read(&dcPrometheus{t: t, namespace: dcNamespace, series: series}, false)
	if plain.brain != nil || plain.brainStatus != "" {
		t.Fatalf("a Step-only live read has a Brain plane: %q", plain.brainStatus)
	}
	// a failed 5 s read: explicit status, the Factory Step plane unchanged
	failed, _ := read(&dcPrometheus{t: t, namespace: dcNamespace, series: series, failStep: "5"}, true)
	if b := brainPlaneOf(failed); b == nil || b.Status != brainview.Plane5sReadFailed || len(b.Series) != 0 {
		t.Fatalf("failed Brain read %+v", b)
	}
	if fs, _ := json.Marshal(failed.Series); string(fs) != string(ff) {
		t.Fatal("a failed Brain read changed the Factory Step plane")
	}
}

// A live window's views wait for its Brain-step reads, so they are bounded
// tighter than the final capture's: 10 s per read, 15 s in all.
func TestLiveBrainPlaneBoundsAreTighterThanTheFinalCapture(t *testing.T) {
	lf := episodeFinalizer{}.liveBounds()
	var final episodeFinalizer
	if lf.brainReadTimeout() != 10*time.Second || lf.brainPlaneBudget() != 15*time.Second ||
		final.brainPlaneBudget() != defaultBrainPlaneBudget {
		t.Fatalf("live bounds %s / %s", lf.brainReadTimeout(), lf.brainPlaneBudget())
	}
	if f := (episodeFinalizer{brainRead: time.Second}).liveBounds(); f.brainReadTimeout() != time.Second {
		t.Fatal("a tighter bound was widened")
	}
}
