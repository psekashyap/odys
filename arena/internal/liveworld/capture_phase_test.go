package liveworld

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// DB5-002 / T2. One episode finalizes twice: the baseline readback before
// OBSERVING and the observation-window capture. In V6 both resolved to the
// same write-once artifact path, so the final capture hit "episode telemetry
// artifact identity collision" and the metric and log planes were reported
// MISSING although both had been collected. These tests drive the real
// production finalize backend over the real file recorders.

type v7PhaseQuerier struct{ value string }

func (q v7PhaseQuerier) QueryRange(_ context.Context, request prometheusRangeRequest) ([]episodeTelemetrySeries, error) {
	return []episodeTelemetrySeries{{
		Labels: map[string]string{"__name__": "http_requests_total", "service": "svc-001"},
		Samples: []episodeTelemetrySample{{
			Timestamp: "1000.000",
			Value:     q.value,
		}},
	}}, nil
}

type v7PhaseLogs struct{ line string }

func (c v7PhaseLogs) Collect(_ context.Context, _ episodeTelemetryIdentity, _, _ time.Time) (episodeLogCollection, error) {
	return episodeLogCollection{Lines: []string{d4Found020RawLine(c.line)}}, nil
}

func v7PhaseBackend(root string, value, line string) productionEpisodeFinalizeBackend {
	return productionEpisodeFinalizeBackend{
		finalizer: episodeFinalizer{
			querier:  v7PhaseQuerier{value: value},
			recorder: fileEpisodeTelemetryRecorder{root: root},
		},
		logFinalizer: episodeLogFinalizer{
			collector: v7PhaseLogs{line: line},
			recorder:  fileEpisodeLogRecorder{root: root},
		},
		proofRecorder: fileEpisodeProofRecorder{root: root},
	}
}

func v7PhaseArgs(phase EpisodeCapturePhase, start time.Time) []string {
	identity := d4Found019Identity()
	args := []string{
		"-episode-id", identity.EpisodeID,
		"-world-bundle-sha256", identity.WorldBundleSHA256,
		"-materialized-bundle-sha256", identity.MaterializedBundleSHA256,
		"-execution-bundle-sha256", identity.ExecutionBundleSHA256,
		"-namespace", identity.Namespace,
		"-kubectl-context", identity.KubectlContext,
		"-kubernetes-cluster", identity.KubernetesCluster,
		"-kube-system-uid", identity.KubeSystemUID,
		"-start", start.UTC().Format(time.RFC3339Nano),
		"-end", start.Add(2 * time.Minute).UTC().Format(time.RFC3339Nano),
		"-step", "15s",
	}
	if phase != "" {
		args = append(args, "-capture-phase", string(phase))
	}

	return args
}

func v7Files(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "episodes"))
	if err != nil {
		t.Fatalf("read episodes dir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)

	return names
}

func v7ArtifactName(t *testing.T, episodeID string, phase EpisodeCapturePhase, suffix string) string {
	t.Helper()
	name, err := episodeArtifactName(episodeID, phase, suffix)
	if err != nil {
		t.Fatal(err)
	}

	return name
}

func TestV7BaselineAndFinalCapturesCoexistAsDistinctArtifacts(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	baselineStart := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	finalStart := baselineStart.Add(10 * time.Minute)

	backend := v7PhaseBackend(root, "11", "baseline_event")
	if _, _, err := backend.FinalizeEpisode(ctx, v7PhaseArgs(EpisodeCaptureBaseline, baselineStart)); err != nil {
		t.Fatalf("baseline capture: %v", err)
	}

	// A different capture of the same episode: different window, different
	// telemetry and different log content. In V6 this is the collision.
	backend = v7PhaseBackend(root, "22", "final_event")
	telemetry, logs, err := backend.FinalizeEpisode(ctx, v7PhaseArgs(EpisodeCaptureFinal, finalStart))
	if err != nil {
		t.Fatalf("final capture after baseline (V6: artifact identity collision): %v", err)
	}
	if telemetry.CaptureStatus != "telemetry_complete" || logs.CaptureStatus != "logs_complete" {
		t.Fatalf("statuses = %q/%q, want complete/complete", telemetry.CaptureStatus, logs.CaptureStatus)
	}
	if telemetry.CapturePhase != EpisodeCaptureFinal || logs.CapturePhase != EpisodeCaptureFinal {
		t.Fatalf("returned phases = %q/%q", telemetry.CapturePhase, logs.CapturePhase)
	}

	want := []string{}
	for _, phase := range []EpisodeCapturePhase{EpisodeCaptureBaseline, EpisodeCaptureFinal} {
		for _, suffix := range []string{"logs", "proof", "telemetry"} {
			want = append(want, v7ArtifactName(t, "episode-001", phase, suffix))
		}
	}
	sort.Strings(want)
	got := v7Files(t, root)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("artifacts =\n%v\nwant\n%v", got, want)
	}

	// Each file is the capture it claims to be: a reader selects a phase by
	// path and is told the phase by the content.
	for _, c := range []struct {
		file, phase, window, sample, line string
	}{
		{v7ArtifactName(t, "episode-001", EpisodeCaptureBaseline, "telemetry"), "baseline", baselineStart.Format(time.RFC3339), "11", ""},
		{v7ArtifactName(t, "episode-001", EpisodeCaptureFinal, "telemetry"), "final", finalStart.Format(time.RFC3339), "22", ""},
		{v7ArtifactName(t, "episode-001", EpisodeCaptureBaseline, "logs"), "baseline", baselineStart.Format(time.RFC3339), "", "baseline_event"},
		{v7ArtifactName(t, "episode-001", EpisodeCaptureFinal, "logs"), "final", finalStart.Format(time.RFC3339), "", "final_event"},
		{v7ArtifactName(t, "episode-001", EpisodeCaptureBaseline, "proof"), "baseline", baselineStart.Format(time.RFC3339), "", ""},
		{v7ArtifactName(t, "episode-001", EpisodeCaptureFinal, "proof"), "final", finalStart.Format(time.RFC3339), "", ""},
	} {
		raw, err := os.ReadFile(filepath.Join(root, "episodes", c.file))
		if err != nil {
			t.Fatalf("read %s: %v", c.file, err)
		}
		var doc struct {
			SchemaVersion string `json:"schema_version"`
			CapturePhase  string `json:"capture_phase"`
			WindowStart   string `json:"window_start"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("decode %s: %v", c.file, err)
		}
		if doc.CapturePhase != c.phase {
			t.Errorf("%s capture_phase=%q want %q", c.file, doc.CapturePhase, c.phase)
		}
		// Phase-carrying artifacts: telemetry v3 (v2 plus the read record,
		// D6-PR-01), logs v2 and proof v2.
		if doc.SchemaVersion != episodeTelemetrySchemaVersion && doc.SchemaVersion != episodeLogSchemaVersion && doc.SchemaVersion != "arena.episode.proof.v2" {
			t.Errorf("%s schema_version=%q, want the current phase-carrying schema", c.file, doc.SchemaVersion)
		}
		if !strings.HasPrefix(doc.WindowStart, c.window[:len(c.window)-1]) {
			t.Errorf("%s window_start=%q want the %s window", c.file, doc.WindowStart, c.phase)
		}
		if c.sample != "" && !strings.Contains(string(raw), `"value":"`+c.sample+`"`) {
			t.Errorf("%s does not carry its own capture's samples", c.file)
		}
		if c.line != "" && !strings.Contains(string(raw), c.line) {
			t.Errorf("%s does not carry its own capture's log lines", c.file)
		}
	}
}

// TestV7RepeatingOneCapturePhaseStillRefusesToOverwrite pins that the phase
// separates the two captures of an episode and nothing more: a second,
// different capture under the SAME phase is still the write-once collision
// the recorders were built to refuse. This is also the V6 behaviour the
// coexistence test above would otherwise be unable to distinguish.
func TestV7RepeatingOneCapturePhaseStillRefusesToOverwrite(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)

	if _, _, err := v7PhaseBackend(root, "11", "one").FinalizeEpisode(ctx, v7PhaseArgs(EpisodeCaptureFinal, start)); err != nil {
		t.Fatalf("first final capture: %v", err)
	}
	_, _, err := v7PhaseBackend(root, "22", "two").FinalizeEpisode(ctx, v7PhaseArgs(EpisodeCaptureFinal, start))
	if err == nil {
		t.Fatal("a second, different capture under the same phase overwrote the first")
	}
	// The recorder boundary collapses its diagnostics, so the collision is
	// visible as a recording failure of every lane, never as a success.
	if !strings.Contains(err.Error(), "record complete episode telemetry failed") {
		t.Fatalf("error = %v, want the write-once recorder to refuse", err)
	}

	// The first capture's bytes are intact.
	raw, readErr := os.ReadFile(filepath.Join(root, "episodes", v7ArtifactName(t, "episode-001", EpisodeCaptureFinal, "telemetry")))
	if readErr != nil {
		t.Fatalf("read: %v", readErr)
	}
	if !strings.Contains(string(raw), `"value":"11"`) {
		t.Fatal("the recorded artifact was overwritten")
	}
}

// TestV7CaptureReplayOfTheSamePhaseIsIdempotent keeps the DAY4_FINAL replay
// property: re-recording byte-identical content under the same phase is not
// a collision.
func TestV7CaptureReplayOfTheSamePhaseIsIdempotent(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)

	for attempt := 0; attempt < 2; attempt++ {
		if _, _, err := v7PhaseBackend(root, "11", "one").FinalizeEpisode(ctx, v7PhaseArgs(EpisodeCaptureBaseline, start)); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
}

// TestV7FinalizeDefaultsToTheFinalPhase keeps arena-ctl's contract: the CLI
// records the observation-window capture at the DAY4_FINAL path when no
// phase is given.
func TestV7FinalizeDefaultsToTheFinalPhase(t *testing.T) {
	root := t.TempDir()
	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)

	if _, _, err := v7PhaseBackend(root, "11", "one").FinalizeEpisode(context.Background(), v7PhaseArgs("", start)); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	want := []string{
		v7ArtifactName(t, "episode-001", EpisodeCaptureFinal, "logs"),
		v7ArtifactName(t, "episode-001", EpisodeCaptureFinal, "proof"),
		v7ArtifactName(t, "episode-001", EpisodeCaptureFinal, "telemetry"),
	}
	sort.Strings(want)
	if got := v7Files(t, root); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("default-phase artifacts = %v", got)
	}
}

func TestV7FinalizeRejectsAnUnknownCapturePhase(t *testing.T) {
	root := t.TempDir()
	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)

	_, _, err := v7PhaseBackend(root, "11", "one").
		FinalizeEpisode(context.Background(), v7PhaseArgs("warmup", start))
	if err == nil {
		t.Fatal("an unknown capture phase was accepted")
	}
	if _, statErr := os.Stat(filepath.Join(root, "episodes")); statErr == nil {
		t.Fatal("an unknown capture phase still wrote artifacts")
	}
}

func TestV7CaptureIdentityCannotCollideAcrossEpisodeAndPhase(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	start := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	ids := []string{
		"episode-001",
		"episode-001-baseline",
		"episode-001-final",
		"baseline-final-phase",
		"phase-final-baseline",
	}

	seen := map[string]bool{}
	for _, id := range ids {
		for _, phase := range []EpisodeCapturePhase{EpisodeCaptureBaseline, EpisodeCaptureFinal} {
			args := v7PhaseArgs(phase, start)
			for i := range args {
				if args[i] == "-episode-id" {
					args[i+1] = id
				}
			}
			if _, _, err := v7PhaseBackend(root, "11", "event").FinalizeEpisode(ctx, args); err != nil {
				t.Fatalf("episode=%q phase=%q: %v", id, phase, err)
			}
			for _, suffix := range []string{"telemetry", "logs", "proof"} {
				name := v7ArtifactName(t, id, phase, suffix)
				if seen[name] {
					t.Fatalf("artifact identity collision at %q", name)
				}
				seen[name] = true
				if _, err := os.Stat(filepath.Join(root, "episodes", name)); err != nil {
					t.Fatalf("missing %s: %v", name, err)
				}
			}
		}
	}
	if got, want := len(v7Files(t, root)), len(ids)*2*3; got != want {
		t.Fatalf("artifact count=%d want %d", got, want)
	}
	if _, err := episodeArtifactName("../episode", EpisodeCaptureFinal, "proof"); err == nil {
		t.Fatal("path-traversing episode id was accepted")
	}
}
