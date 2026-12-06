package liveworld

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type k6CLiveMetadata struct {
	Namespace string `json:"namespace"`

	AsyncExpectations []asyncExpectation `json:"async_expectations"`
}

func k6CLivePreparedDeployment(
	t *testing.T,
) PreparedDeployment {
	t.Helper()

	sourcePath := os.Getenv(
		"ARENA_K6C_SOURCE_BUNDLE",
	)
	if sourcePath == "" {
		t.Skip(
			"ARENA_K6C_SOURCE_BUNDLE is not set",
		)
	}

	metadataPath := os.Getenv(
		"ARENA_K6C_METADATA",
	)
	if metadataPath == "" {
		t.Skip(
			"ARENA_K6C_METADATA is not set",
		)
	}

	runtimeImage := os.Getenv(
		"ARENA_K6C_RUNTIME_IMAGE",
	)
	if runtimeImage == "" {
		t.Fatal(
			"ARENA_K6C_RUNTIME_IMAGE is required",
		)
	}

	sourceRaw, err := os.ReadFile(
		sourcePath,
	)
	if err != nil {
		t.Fatalf(
			"read K6-C source bundle: %v",
			err,
		)
	}

	var source worldgen.Bundle

	if err := json.Unmarshal(
		sourceRaw,
		&source,
	); err != nil {
		t.Fatalf(
			"decode K6-C source bundle: %v",
			err,
		)
	}

	metadataRaw, err := os.ReadFile(
		metadataPath,
	)
	if err != nil {
		t.Fatalf(
			"read K6-C metadata: %v",
			err,
		)
	}

	var metadata k6CLiveMetadata

	if err := json.Unmarshal(
		metadataRaw,
		&metadata,
	); err != nil {
		t.Fatalf(
			"decode K6-C metadata: %v",
			err,
		)
	}

	resources := defaultExecutionResourceProfile()
	kafkaResources := defaultKafkaResourceRequest()
	resources.Kafka = &kafkaResources

	profile := materialize.DeploymentProfile{
		Resources: resources,
		ClusterCapacity: materialize.ClusterCapacitySpec{
			CPUMilli:  6000,
			MemoryMiB: 7937,
			Pods:      110,
		},
		Name:               "day4b-k6c-local",
		ArenaNodeImage:     runtimeImage,
		TrafficImage:       runtimeImage,
		RedisImage:         currentRedisImage,
		PostgresImage:      currentPostgresImage,
		KafkaImage:         currentKafkaImage,
		OTelCollectorImage: currentOTelCollectorImage,
	}

	materialized, err := materialize.Materialize(
		source,
		"k6c-live-46001",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize live K6-C world: %v",
			err,
		)
	}

	plan, err := buildDeployPlan(
		source,
		materialized,
	)
	if err != nil {
		t.Fatalf(
			"build live K6-C deploy plan: %v",
			err,
		)
	}

	if plan.BaselineWorld.Namespace !=
		metadata.Namespace {
		t.Fatalf(
			"namespace=%q metadata=%q",
			plan.BaselineWorld.Namespace,
			metadata.Namespace,
		)
	}

	if len(plan.asyncExpectations) !=
		len(metadata.AsyncExpectations) {
		t.Fatalf(
			"async expectations=%d metadata=%d",
			len(plan.asyncExpectations),
			len(metadata.AsyncExpectations),
		)
	}

	return PreparedDeployment{
		BaselineWorld: cloneDeployedWorld(
			plan.BaselineWorld,
		),
		CompleteWorld: cloneDeployedWorld(
			plan.CompleteWorld,
		),
		trafficIngress: append(
			[]string(nil),
			plan.trafficIngress...,
		),
		asyncExpectations: append(
			[]asyncExpectation(nil),
			plan.asyncExpectations...,
		),
		trafficManifestBytes: append(
			[]byte(nil),
			plan.TrafficManifestBytes...,
		),
	}
}

const (
	k6CLiveAsyncExpectationTimeout = 45 * time.Second
	k6CLiveAsyncPollInterval       = 500 * time.Millisecond
	k6CLiveAsyncParentTimeout      = 4 * time.Minute

	k6CLiveKafkaExpectationCount = 4
)

func TestD4BLK8K6CLiveAsyncParentBudgetIsFeasible(
	t *testing.T,
) {
	serialEnvelope :=
		time.Duration(
			k6CLiveKafkaExpectationCount,
		) *
			k6CLiveAsyncExpectationTimeout

	if k6CLiveAsyncParentTimeout <=
		serialEnvelope {

		t.Fatalf(
			"parent timeout=%s must exceed serial expectation envelope=%s",
			k6CLiveAsyncParentTimeout,
			serialEnvelope,
		)
	}

	t.Logf(
		"D4BLK8_K6C_PARENT_BUDGET=PASS expectations=%d child=%s envelope=%s parent=%s margin=%s",
		k6CLiveKafkaExpectationCount,
		k6CLiveAsyncExpectationTimeout,
		serialEnvelope,
		k6CLiveAsyncParentTimeout,
		k6CLiveAsyncParentTimeout-serialEnvelope,
	)
}

func TestB09K6CLiveKafkaAsyncQualification(
	t *testing.T,
) {
	prepared := k6CLivePreparedDeployment(
		t,
	)

	deps := productionDependencies()

	verifier, ok :=
		deps.AsyncVerifier.(kubectlAsyncQualificationVerifier)

	if !ok {
		t.Fatalf(
			"AsyncVerifier=%T want kubectlAsyncQualificationVerifier",
			deps.AsyncVerifier,
		)
	}

	verifier.timeout =
		k6CLiveAsyncExpectationTimeout

	verifier.pollInterval =
		k6CLiveAsyncPollInterval

	ctx, cancel :=
		context.WithTimeout(
			context.Background(),
			k6CLiveAsyncParentTimeout,
		)
	defer cancel()

	if err := verifier.Verify(
		ctx,
		prepared,
	); err != nil {
		t.Fatalf(
			"live Kafka async qualification failed: %v",
			err,
		)
	}

	t.Logf(
		"K6C_LIVE_ASYNC=PASS namespace=%s queues=%d",
		prepared.BaselineWorld.Namespace,
		len(prepared.asyncExpectations),
	)
}

func TestB09K6CLiveKafkaTrafficQualification(
	t *testing.T,
) {
	prepared := k6CLivePreparedDeployment(
		t,
	)

	deps := productionDependencies()

	verifier, ok :=
		deps.TrafficVerifier.(kubectlTrafficQualificationVerifier)

	if !ok {
		t.Fatalf(
			"TrafficVerifier=%T want kubectlTrafficQualificationVerifier",
			deps.TrafficVerifier,
		)
	}

	verifier.pollInterval =
		500 * time.Millisecond

	ctx, cancel :=
		context.WithTimeout(
			context.Background(),
			8*time.Minute,
		)
	defer cancel()

	if err := verifier.Verify(
		ctx,
		prepared,
	); err != nil {
		t.Fatalf(
			"live Kafka traffic qualification failed: %v",
			err,
		)
	}

	t.Logf(
		"K6C_LIVE_TRAFFIC=PASS namespace=%s queues=%d",
		prepared.BaselineWorld.Namespace,
		len(prepared.asyncExpectations),
	)
}
