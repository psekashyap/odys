package liveworld

// DUAL-CADENCE CANDIDATE, E1/E2 on the real Prometheus engine (gated,
// RETROSPECTIVE). The candidate finalizer, unchanged, reads one sealed
// Factory V2 episode's final window twice through its own range client:
// once as the 72427b7 15 s read and once as the dual-cadence 5 s read from
// start - 15 s (thinned). DC_REAL_PROM_URL is a read-only localhost relay
// (live: GET-only forwarding through `kubectl get --raw` to the lab
// Prometheus' query API; replay: recorded responses only). The episode's
// identity, window and selector are taken from the SEALED artifact
// (DC_REAL_SEALED, read-only), so the 15 s read is exactly the read the
// Factory made at episode time, issued again after the episode.
//
// It asserts the E1/E2 seam (thinned 5 s == 15 s read, recorded artifacts
// equal except the five D3 transport integers) and writes, under
// DC_REAL_OUT, the two recorded artifacts and the Brain plane as BRAIN_5S
// raw input (the TestDCThinningOnDay9RealData DC_DAY9_BRAIN_OUT format,
// plus the queries). The comparison against the sealed bytes is reported,
// not asserted here (series churn after the episode would be a property of
// the data, not of the candidate); the caller compares the written files.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dcRealFinalize(t *testing.T, baseURL string, sealed episodeTelemetryArtifact, dual bool) (episodeTelemetryArtifact, []byte) {
	t.Helper()
	id := sealed.Identity
	args := []string{
		"-episode-id", id.EpisodeID,
		"-world-bundle-sha256", id.WorldBundleSHA256,
		"-materialized-bundle-sha256", id.MaterializedBundleSHA256,
		"-execution-bundle-sha256", id.ExecutionBundleSHA256,
		"-namespace", id.Namespace,
		"-kubectl-context", id.KubectlContext,
		"-kubernetes-cluster", id.KubernetesCluster,
		"-kube-system-uid", id.KubeSystemUID,
		"-start", sealed.WindowStart.Format(time.RFC3339Nano),
		"-end", sealed.WindowEnd.Format(time.RFC3339Nano),
		"-step", "15s",
		"-capture-phase", string(EpisodeCaptureFinal),
	}
	if dual {
		args = append(args, brainTelemetryArgs(5*time.Second, 15*time.Second)...)
	}
	request, err := parseEpisodeFinalizeRequest(args)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if request.Query != sealed.Query {
		t.Fatalf("the candidate's Factory selector differs from the sealed one:\n%s\n%s", request.Query, sealed.Query)
	}
	root := t.TempDir()
	f := episodeFinalizer{
		querier:  prometheusRangeClient{baseURL: baseURL, client: &http.Client{Timeout: 10 * time.Minute}},
		recorder: fileEpisodeTelemetryRecorder{root: root},
	}
	artifact, err := f.Finalize(context.Background(), request)
	if err != nil {
		t.Fatalf("finalize (dual=%v): %v", dual, err)
	}
	var recorded []byte
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".json") {
			if recorded != nil {
				t.Fatalf("more than one recorded artifact")
			}
			recorded, _ = os.ReadFile(path)
		}

		return nil
	})
	if recorded == nil {
		t.Fatal("no recorded artifact")
	}

	return artifact, recorded
}

func TestDCRealPrometheusSealedWindow(t *testing.T) {
	baseURL, sealedPath, out := os.Getenv("DC_REAL_PROM_URL"), os.Getenv("DC_REAL_SEALED"), os.Getenv("DC_REAL_OUT")
	if baseURL == "" || sealedPath == "" || out == "" {
		t.Skip("DC_REAL_PROM_URL, DC_REAL_SEALED and DC_REAL_OUT not set")
	}
	sealedRaw, err := os.ReadFile(sealedPath)
	if err != nil {
		t.Fatal(err)
	}
	var sealed episodeTelemetryArtifact
	if err := json.Unmarshal(sealedRaw, &sealed); err != nil {
		t.Fatal(err)
	}
	legacy, legacyRec := dcRealFinalize(t, baseURL, sealed, false)
	dual, dualRec := dcRealFinalize(t, baseURL, sealed, true)
	dcAssertFactoryEqual(t, legacy, dual, legacyRec, dualRec)
	if dual.brain == nil {
		t.Fatal("no Brain plane")
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(out, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("legacy-15s.recorded.json", legacyRec)
	write("dual-5s.recorded.json", dualRec)

	type sample = [2]string
	type series struct {
		Labels  map[string]string `json:"labels"`
		Samples []sample          `json:"samples"`
	}
	var d struct {
		Window struct {
			Start       time.Time `json:"start"`
			End         time.Time `json:"end"`
			MetricsFrom time.Time `json:"metrics_from"`
		} `json:"window"`
		Query          string   `json:"query"`
		AttemptsQuery  string   `json:"attempts_query"`
		FreshnessQuery string   `json:"freshness_query"`
		Series         []series `json:"series"`
	}
	m := dual.brain.brainMetrics()
	d.Window.Start, d.Window.End, d.Window.MetricsFrom = sealed.WindowStart, sealed.WindowEnd, m.MetricsFrom
	d.Query, d.AttemptsQuery, d.FreshnessQuery = m.Query, m.AttemptsQuery, m.FreshnessQuery
	for _, s := range m.MetricInput().Series {
		e := series{Labels: s.Labels}
		for _, smp := range s.Samples {
			e.Samples = append(e.Samples, sample{smp.At.Format(time.RFC3339Nano), smp.Value})
		}
		d.Series = append(d.Series, e)
	}
	b, _ := json.Marshal(d)
	write("brain-raw-5s.json", b)

	sameAsSealed := bytes.Equal(bytes.TrimRight(legacyRec, "\n"), bytes.TrimRight(sealedRaw, "\n"))
	dualContentAsSealed := bytes.Equal(dcWithoutTransport(t, dualRec), dcWithoutTransport(t, sealedRaw))
	t.Logf("%s: 15 s read %d series/%d samples (chunks %d, bytes %d); dual read chunks %d, bytes %d; Brain plane %d series/%d samples from %s; legacy re-read == sealed bytes: %v; dual content == sealed content: %v",
		sealed.Identity.EpisodeID, legacy.Read.Series, legacy.Read.Samples, legacy.Read.Chunks, legacy.Read.LogicalBytes,
		dual.Read.Chunks, dual.Read.LogicalBytes, len(dual.brain.series), dcTotalSamples(dual.brain.series),
		m.MetricsFrom.Format(time.RFC3339Nano), sameAsSealed, dualContentAsSealed)
}
