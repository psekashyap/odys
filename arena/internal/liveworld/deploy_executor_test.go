package liveworld

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const gate07ArenaDigest = "sha256:e05c828414f266582b3f25eafcf2854f6372a5d586d2b3dcf912050532da7f7d"

type fakeManifestApplier struct {
	calls int
	raw   []byte
	err   error
}

func (f *fakeManifestApplier) Apply(
	_ context.Context,
	raw []byte,
) error {
	f.calls++

	f.raw = append(
		[]byte(nil),
		raw...,
	)

	return f.err
}

type gate07WorldArtifactRecorder struct {
	calls int
}

func (r *gate07WorldArtifactRecorder) Record(
	_ context.Context,
	_ controlPlaneWorldArtifact,
) error {
	r.calls++
	return nil
}

func gate07DeployRequest() deployRequest {
	return deployRequest{
		GenerationInput: worldgen.GenerationInput{
			Seed:                    47001,
			Regime:                  "small_sparse",
			GeneratorSHA:            "day4-test-generator",
			WorldSchemaVersion:      "v1",
			GenerationConfigVersion: "v4",
			LoadProfile:             worldgen.LoadProfileHealthyNormal,
		},

		EpisodeID: "gate07-local",

		Profile: materialize.DeploymentProfile{
			Resources: materialize.ExecutionResourceProfile{
				ArenaNode: materialize.PodResourceRequest{
					CPUMilli:  50,
					MemoryMiB: 64,
				},
				ArenaNodeLimit: &materialize.PodResourceRequest{
					CPUMilli:  1000,
					MemoryMiB: 256,
				},
				Traffic: materialize.PodResourceRequest{
					CPUMilli:  50,
					MemoryMiB: 64,
				},
				Redis: materialize.PodResourceRequest{
					CPUMilli:  100,
					MemoryMiB: 128,
				},
				Postgres: materialize.PodResourceRequest{
					CPUMilli:  200,
					MemoryMiB: 256,
				},
				OTelCollector: materialize.PodResourceRequest{
					CPUMilli:  100,
					MemoryMiB: 128,
				},
			},
			ClusterCapacity: materialize.ClusterCapacitySpec{
				CPUMilli:  10000,
				MemoryMiB: 20000,
				Pods:      100,
			},
			Name: "kind-local",

			ArenaNodeImage: "docker.io/library/arena-runtime@" +
				gate07ArenaDigest,

			TrafficImage: "docker.io/library/arena-runtime@" +
				gate07ArenaDigest,

			RedisImage: currentRedisImage,

			PostgresImage: currentPostgresImage,

			OTelCollectorImage: currentOTelCollectorImage,
		},
	}
}
func TestGate07DeployExecutorRunsGenerateMaterializePlanApply(
	t *testing.T,
) {
	applier := &fakeManifestApplier{}

	executor := deployExecutor{
		credentialProvisioner: d4Found001NoopCredentialProvisioner{},

		applier:          applier,
		capacityVerifier: &fakeClusterCapacityVerifier{},
		artifactRecorder: &gate07WorldArtifactRecorder{},
	}

	request := gate07DeployRequest()

	world, err := executor.Execute(
		context.Background(),
		request,
	)
	if err != nil {
		t.Fatalf(
			"Execute: %v",
			err,
		)
	}

	if applier.calls != 1 {
		t.Fatalf(
			"apply calls=%d want 1",
			applier.calls,
		)
	}

	if world.Namespace != "arena-gate07-local" {
		t.Fatalf(
			"namespace=%q want arena-gate07-local",
			world.Namespace,
		)
	}

	if len(world.EntryServices) == 0 {
		t.Fatal(
			"generated component entries were not returned",
		)
	}

	if len(world.ExpectedWorkloads) == 0 {
		t.Fatal(
			"generated workload denominator was not returned",
		)
	}

	for _, entry := range world.EntryServices {
		found := false

		for _, workload := range world.ExpectedWorkloads {
			if workload == entry {
				found = true
				break
			}
		}

		if !found {
			t.Fatalf(
				"entry %q absent from expected workload set",
				entry,
			)
		}
	}

	exactImage :=
		"docker.io/library/arena-runtime@" +
			gate07ArenaDigest

	if !bytes.Contains(
		applier.raw,
		[]byte("image: "+exactImage),
	) {
		t.Fatalf(
			"apply stream lacks exact immutable Arena image %q",
			exactImage,
		)
	}

	if bytes.Contains(
		applier.raw,
		[]byte("__ARENA_NAMESPACE__"),
	) {
		t.Fatal(
			"apply stream retained namespace placeholder",
		)
	}

	if bytes.Contains(
		applier.raw,
		[]byte("image: arena-runtime@"),
	) {
		t.Fatal(
			"apply stream retained logical Arena image repository",
		)
	}
}

func TestGate07DeployExecutorReturnsExactDeterministicWorld(
	t *testing.T,
) {
	request := gate07DeployRequest()

	firstApplier := &fakeManifestApplier{}

	first, err := (deployExecutor{
		credentialProvisioner: d4Found001NoopCredentialProvisioner{},

		applier:          firstApplier,
		capacityVerifier: &fakeClusterCapacityVerifier{},
		artifactRecorder: &gate07WorldArtifactRecorder{},
	}).Execute(
		context.Background(),
		request,
	)
	if err != nil {
		t.Fatalf(
			"first Execute: %v",
			err,
		)
	}

	secondApplier := &fakeManifestApplier{}

	second, err := (deployExecutor{
		credentialProvisioner: d4Found001NoopCredentialProvisioner{},

		applier:          secondApplier,
		capacityVerifier: &fakeClusterCapacityVerifier{},
		artifactRecorder: &gate07WorldArtifactRecorder{},
	}).Execute(
		context.Background(),
		request,
	)
	if err != nil {
		t.Fatalf(
			"second Execute: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		first,
		second,
	) {
		t.Fatalf(
			"DeployedWorld differs across identical execution:\nfirst=%+v\nsecond=%+v",
			first,
			second,
		)
	}

	if !bytes.Equal(
		firstApplier.raw,
		secondApplier.raw,
	) {
		t.Fatal(
			"apply stream differs across identical execution",
		)
	}
}

func TestGate07DeployExecutorApplyFailureDoesNotReturnQualifiedWorld(
	t *testing.T,
) {
	secret := "APPLY-SECRET-MUST-NOT-LEAK"

	applier := &fakeManifestApplier{
		err: errors.New(
			"apply failed " + secret,
		),
	}

	world, err := (deployExecutor{
		credentialProvisioner: d4Found001NoopCredentialProvisioner{},

		applier:          applier,
		capacityVerifier: &fakeClusterCapacityVerifier{},
		artifactRecorder: &gate07WorldArtifactRecorder{},
	}).Execute(
		context.Background(),
		gate07DeployRequest(),
	)

	if err == nil {
		t.Fatal(
			"apply failure unexpectedly accepted",
		)
	}

	if world.Namespace != "" ||
		len(world.EntryServices) != 0 ||
		len(world.ExpectedWorkloads) != 0 {
		t.Fatalf(
			"apply failure returned deploy truth: %+v",
			world,
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatal(
			"applier error detail leaked through deploy executor",
		)
	}
}

func TestGate07DeployExecutorRejectsCanceledContextBeforeApply(
	t *testing.T,
) {
	applier := &fakeManifestApplier{}

	ctx, cancel := context.WithCancel(
		context.Background(),
	)

	cancel()

	_, err := (deployExecutor{
		credentialProvisioner: d4Found001NoopCredentialProvisioner{},

		applier:          applier,
		capacityVerifier: &fakeClusterCapacityVerifier{},
		artifactRecorder: &gate07WorldArtifactRecorder{},
	}).Execute(
		ctx,
		gate07DeployRequest(),
	)

	if err == nil {
		t.Fatal(
			"canceled deployment unexpectedly accepted",
		)
	}

	if applier.calls != 0 {
		t.Fatalf(
			"canceled deployment reached apply calls=%d",
			applier.calls,
		)
	}
}
