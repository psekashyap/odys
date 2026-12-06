package liveworld

import (
	"os"
	"strings"
	"testing"
)

func TestD4Found022ProductionDependenciesWireQualifiedBuildProvenanceChain(
	t *testing.T,
) {
	dependencies := productionDependencies()

	backend, ok :=
		dependencies.
			DeployBackend.(productionDeployBackend)
	if !ok {
		t.Fatalf(
			"DeployBackend=%T want productionDeployBackend",
			dependencies.DeployBackend,
		)
	}

	executor, ok :=
		backend.
			executor.(deployExecutor)
	if !ok {
		t.Fatalf(
			"deploy executor=%T want deployExecutor",
			backend.executor,
		)
	}

	if !executor.requireBuildProvenance {
		t.Fatal(
			"production deploy does not require build provenance",
		)
	}

	verifier, ok :=
		executor.
			buildProvenanceVerifier.(productionBuildProvenanceVerifier)
	if !ok {
		t.Fatalf(
			"build provenance verifier=%T want productionBuildProvenanceVerifier",
			executor.buildProvenanceVerifier,
		)
	}

	if verifier.buildIdentitySource == nil {
		t.Fatal(
			"production build identity source is nil",
		)
	}

	if _, ok :=
		verifier.
			buildIdentitySource.(debugExecutableBuildIdentitySource); !ok {
		t.Fatalf(
			"build identity source=%T want debugExecutableBuildIdentitySource",
			verifier.buildIdentitySource,
		)
	}

	if verifier.imageInspector == nil {
		t.Fatal(
			"production runtime image inspector is nil",
		)
	}

	inspector, ok :=
		verifier.
			imageInspector.(dockerRuntimeImageInspector)
	if !ok {
		t.Fatalf(
			"runtime image inspector=%T want dockerRuntimeImageInspector",
			verifier.imageInspector,
		)
	}

	if inspector.runner == nil {
		t.Fatal(
			"production docker image inspect runner is nil",
		)
	}

	if _, ok :=
		inspector.
			runner.(dockerCLIImageInspectRunner); !ok {
		t.Fatalf(
			"docker image inspect runner=%T want dockerCLIImageInspectRunner",
			inspector.runner,
		)
	}
}

func TestD4Found022ArenaDockerfileRequiresImmutableProvenanceMetadata(
	t *testing.T,
) {
	raw, err := os.ReadFile(
		"../../Dockerfile",
	)
	if err != nil {
		t.Fatalf(
			"read Arena Dockerfile: %v",
			err,
		)
	}

	text := string(raw)

	scratchIndex :=
		strings.Index(
			text,
			"FROM scratch",
		)

	if scratchIndex < 0 {
		t.Fatal(
			"Arena Dockerfile has no scratch final stage",
		)
	}

	buildStage :=
		text[:scratchIndex]

	finalStage :=
		text[scratchIndex:]

	const revisionArg = "ARG ARENA_REVISION"

	if strings.Count(
		buildStage,
		revisionArg,
	) != 1 {
		t.Fatalf(
			"build stage ARENA_REVISION declarations=%d want 1",
			strings.Count(
				buildStage,
				revisionArg,
			),
		)
	}

	const revisionValidation = `grep -Eq '^[0-9a-f]{40}$'`

	if !strings.Contains(
		buildStage,
		revisionValidation,
	) {
		t.Fatal(
			"build stage does not fail closed on malformed ARENA_REVISION",
		)
	}

	if strings.Count(
		finalStage,
		revisionArg,
	) != 1 {
		t.Fatalf(
			"final stage ARENA_REVISION declarations=%d want 1",
			strings.Count(
				finalStage,
				revisionArg,
			),
		)
	}

	const revisionLabel = `LABEL org.opencontainers.image.revision="${ARENA_REVISION}"`

	if strings.Count(
		finalStage,
		revisionLabel,
	) != 1 {
		t.Fatalf(
			"final revision label count=%d want 1",
			strings.Count(
				finalStage,
				revisionLabel,
			),
		)
	}

	const sourceLabel = `LABEL org.opencontainers.image.source="https://github.com/psekashyap/odys"`

	if strings.Count(
		finalStage,
		sourceLabel,
	) != 1 {
		t.Fatalf(
			"final source label count=%d want 1",
			strings.Count(
				finalStage,
				sourceLabel,
			),
		)
	}

	if strings.Contains(
		text,
		"ARG ARENA_SOURCE",
	) {
		t.Fatal(
			"canonical OCI source must not be caller-controlled",
		)
	}
}
