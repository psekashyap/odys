package liveworld

import (
	"context"
	"strings"
	"testing"
)

type d6SplitBuildIdentitySource struct {
	revision string
}

func (s d6SplitBuildIdentitySource) Read(
	_ context.Context,
) (executableBuildIdentity, error) {
	return executableBuildIdentity{
		Revision: s.revision,
		Modified: false,
	}, nil
}

type d6SplitRuntimeImageInspector struct {
	revision string
	digest   string
}

func (s d6SplitRuntimeImageInspector) Inspect(
	_ context.Context,
	reference string,
) (inspectedRuntimeImage, error) {
	return inspectedRuntimeImage{
		RequestedReference: reference,
		ImageID:            s.digest,
		RepoDigests: []string{
			"example.invalid/arena-runtime@" + s.digest,
		},
		OCIRevision: s.revision,
		OCISource:   arenaRuntimeSourceRepository,
	}, nil
}

func TestD6ProvenanceSplitAllowsFrozenGeneratorWithCurrentExecution(
	t *testing.T,
) {
	worldGeneratorRevision := strings.Repeat("a", 40)
	executionSourceSHA := strings.Repeat("b", 40)
	digest := "sha256:" + strings.Repeat("c", 64)

	runtimeReference :=
		"example.invalid/arena-runtime@" + digest

	verifier := productionBuildProvenanceVerifier{
		buildIdentitySource: d6SplitBuildIdentitySource{
			revision: executionSourceSHA,
		},
		imageInspector: d6SplitRuntimeImageInspector{
			revision: executionSourceSHA,
			digest:   digest,
		},
	}

	request := buildProvenanceRequest{
		ClaimedGeneratorRevision: worldGeneratorRevision,
		RuntimeImageReference:    runtimeReference,
	}

	got, err := verifier.Verify(
		context.Background(),
		request,
	)
	if err != nil {
		t.Fatalf(
			"decoupled provenance verification failed: %v",
			err,
		)
	}

	if got.GeneratorRevision != executionSourceSHA {
		t.Fatalf(
			"execution source=%q want %q",
			got.GeneratorRevision,
			executionSourceSHA,
		)
	}

	if got.RuntimeRevision != executionSourceSHA {
		t.Fatalf(
			"runtime revision=%q want execution source %q",
			got.RuntimeRevision,
			executionSourceSHA,
		)
	}

	if err := validateVerifiedBuildProvenance(
		request,
		got,
	); err != nil {
		t.Fatalf(
			"split provenance rejected by shared validator: %v",
			err,
		)
	}
}

func TestD6ProvenanceSplitStillRejectsRuntimeExecutionMismatch(
	t *testing.T,
) {
	worldGeneratorRevision := strings.Repeat("a", 40)
	executionSourceSHA := strings.Repeat("b", 40)
	runtimeRevision := strings.Repeat("d", 40)
	digest := "sha256:" + strings.Repeat("c", 64)

	runtimeReference :=
		"example.invalid/arena-runtime@" + digest

	verifier := productionBuildProvenanceVerifier{
		buildIdentitySource: d6SplitBuildIdentitySource{
			revision: executionSourceSHA,
		},
		imageInspector: d6SplitRuntimeImageInspector{
			revision: runtimeRevision,
			digest:   digest,
		},
	}

	_, err := verifier.Verify(
		context.Background(),
		buildProvenanceRequest{
			ClaimedGeneratorRevision: worldGeneratorRevision,
			RuntimeImageReference:    runtimeReference,
		},
	)

	if err == nil {
		t.Fatal(
			"accepted runtime revision different from executable source",
		)
	}
}

func TestD6EpisodeArtifactCarriesBothProvenanceDimensions(
	t *testing.T,
) {
	worldGeneratorRevision := strings.Repeat("a", 40)
	executionSourceSHA := strings.Repeat("b", 40)

	provenance := &verifiedBuildProvenance{
		GeneratorRevision: executionSourceSHA,
	}

	artifact := controlPlaneWorldArtifact{
		WorldGeneratorRevision: worldGeneratorRevision,
		ExecutionSourceSHA: executionSourceSHAFromBuildProvenance(
			provenance,
		),
	}

	if artifact.WorldGeneratorRevision !=
		worldGeneratorRevision {

		t.Fatalf(
			"world generator revision=%q want %q",
			artifact.WorldGeneratorRevision,
			worldGeneratorRevision,
		)
	}

	if artifact.ExecutionSourceSHA !=
		executionSourceSHA {

		t.Fatalf(
			"execution source=%q want %q",
			artifact.ExecutionSourceSHA,
			executionSourceSHA,
		)
	}

	if artifact.WorldGeneratorRevision ==
		artifact.ExecutionSourceSHA {

		t.Fatal(
			"scientific generator identity collapsed into execution identity",
		)
	}
}
