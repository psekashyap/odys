package liveworld

import (
	"testing"
)

func TestD4Found019ProductionDependenciesWireEpisodeFinalization(
	t *testing.T,
) {
	const prometheusURL = "http://127.0.0.1:19090"

	telemetryRoot :=
		t.TempDir()

	t.Setenv(
		"ARENA_KUBECTL_CONTEXT",
		"kind-arena-test",
	)

	t.Setenv(
		"ARENA_WORLD_ARTIFACT_ROOT",
		t.TempDir(),
	)

	t.Setenv(
		"ARENA_PROMETHEUS_URL",
		prometheusURL,
	)

	t.Setenv(
		"ARENA_EPISODE_TELEMETRY_ROOT",
		telemetryRoot,
	)

	dependencies :=
		productionDependencies()

	if dependencies.EpisodeFinalizeBackend == nil {
		t.Fatal(
			"production EpisodeFinalizeBackend is nil",
		)
	}

	backend, ok :=
		dependencies.
			EpisodeFinalizeBackend.(productionEpisodeFinalizeBackend)

	if !ok {
		t.Fatalf(
			"EpisodeFinalizeBackend type=%T want productionEpisodeFinalizeBackend",
			dependencies.EpisodeFinalizeBackend,
		)
	}

	querier, ok :=
		backend.
			finalizer.
			querier.(prometheusRangeClient)

	if !ok {
		t.Fatalf(
			"production querier type=%T want prometheusRangeClient",
			backend.finalizer.querier,
		)
	}

	if querier.baseURL != prometheusURL {
		t.Fatalf(
			"Prometheus base URL=%q want %q",
			querier.baseURL,
			prometheusURL,
		)
	}

	if querier.client !=
		dependencies.HTTPClient {

		t.Fatal(
			"Prometheus range client does not reuse production HTTP client",
		)
	}

	recorder, ok :=
		backend.
			finalizer.
			recorder.(fileEpisodeTelemetryRecorder)

	if !ok {
		t.Fatalf(
			"production recorder type=%T want fileEpisodeTelemetryRecorder",
			backend.finalizer.recorder,
		)
	}

	if recorder.root !=
		telemetryRoot {

		t.Fatalf(
			"telemetry root=%q want %q",
			recorder.root,
			telemetryRoot,
		)
	}

	if dependencies.DestroyBackend == nil {
		t.Fatal(
			"destroy backend unexpectedly removed while wiring episode finalization",
		)
	}
}
