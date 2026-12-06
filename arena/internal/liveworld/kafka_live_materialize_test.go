package liveworld

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type k6CLivePlanMetadata struct {
	Namespace         string             `json:"namespace"`
	ExpectedWorkloads []string           `json:"expected_workloads"`
	EntryServices     []string           `json:"entry_services"`
	TrafficIngress    []string           `json:"traffic_ingress"`
	AsyncExpectations []asyncExpectation `json:"async_expectations"`
}

func TestB09K6CMaterializeQualificationOnlyKafkaWorld(
	t *testing.T,
) {
	sourcePath := os.Getenv(
		"ARENA_K6C_SOURCE_BUNDLE",
	)
	if sourcePath == "" {
		t.Skip(
			"ARENA_K6C_SOURCE_BUNDLE is not set",
		)
	}

	outDir := os.Getenv(
		"ARENA_K6C_DEPLOY_DIR",
	)
	if outDir == "" {
		t.Skip(
			"ARENA_K6C_DEPLOY_DIR is not set",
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

	raw, err := os.ReadFile(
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
		raw,
		&source,
	); err != nil {
		t.Fatalf(
			"decode K6-C source bundle: %v",
			err,
		)
	}

	if source.World.AsyncTransport == nil {
		t.Fatal(
			"K6-C source has no async realization",
		)
	}

	if source.World.AsyncTransport.Provider != "kafka" {
		t.Fatalf(
			"provider=%q want kafka",
			source.World.AsyncTransport.Provider,
		)
	}

	if source.World.AsyncTransport.ResourceName !=
		"mq-kafka-001" {
		t.Fatalf(
			"resource=%q want mq-kafka-001",
			source.World.AsyncTransport.ResourceName,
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
			"materialize K6-C Kafka world: %v",
			err,
		)
	}

	plan, err := buildDeployPlan(
		source,
		materialized,
	)
	if err != nil {
		t.Fatalf(
			"build K6-C deploy plan: %v",
			err,
		)
	}

	if plan.BaselineWorld.Namespace == "" {
		t.Fatal(
			"K6-C deploy plan has empty namespace",
		)
	}

	if plan.BaselineWorld.Namespace !=
		plan.CompleteWorld.Namespace {
		t.Fatalf(
			"namespace changed baseline=%q complete=%q",
			plan.BaselineWorld.Namespace,
			plan.CompleteWorld.Namespace,
		)
	}

	if len(plan.BaselineManifestBytes) == 0 {
		t.Fatal(
			"K6-C baseline manifest is empty",
		)
	}

	if len(plan.TrafficManifestBytes) == 0 {
		t.Fatal(
			"K6-C traffic manifest is empty",
		)
	}

	if len(plan.asyncExpectations) == 0 {
		t.Fatal(
			"K6-C deploy plan has no async expectations",
		)
	}

	for _, expectation := range plan.asyncExpectations {
		if expectation.Provider != "kafka" {
			t.Fatalf(
				"async provider=%q want kafka",
				expectation.Provider,
			)
		}

		if expectation.BackingResource !=
			"mq-kafka-001" {
			t.Fatalf(
				"queue=%s backing=%q want mq-kafka-001",
				expectation.Queue,
				expectation.BackingResource,
			)
		}
	}

	if len(plan.trafficIngress) == 0 {
		t.Fatal(
			"K6-C deploy plan has no traffic ingress",
		)
	}

	if err := os.MkdirAll(
		outDir,
		0o700,
	); err != nil {
		t.Fatalf(
			"create deploy output directory: %v",
			err,
		)
	}

	baselinePath := filepath.Join(
		outDir,
		"baseline.yaml",
	)

	trafficPath := filepath.Join(
		outDir,
		"traffic.yaml",
	)

	metadataPath := filepath.Join(
		outDir,
		"metadata.json",
	)

	if err := os.WriteFile(
		baselinePath,
		plan.BaselineManifestBytes,
		0o600,
	); err != nil {
		t.Fatalf(
			"write baseline manifest: %v",
			err,
		)
	}

	if err := os.WriteFile(
		trafficPath,
		plan.TrafficManifestBytes,
		0o600,
	); err != nil {
		t.Fatalf(
			"write traffic manifest: %v",
			err,
		)
	}

	metadata := k6CLivePlanMetadata{
		Namespace: plan.BaselineWorld.Namespace,
		ExpectedWorkloads: append(
			[]string(nil),
			plan.BaselineWorld.ExpectedWorkloads...,
		),
		EntryServices: append(
			[]string(nil),
			plan.BaselineWorld.EntryServices...,
		),
		TrafficIngress: append(
			[]string(nil),
			plan.trafficIngress...,
		),
		AsyncExpectations: append(
			[]asyncExpectation(nil),
			plan.asyncExpectations...,
		),
	}

	metadataRaw, err := json.MarshalIndent(
		metadata,
		"",
		"  ",
	)
	if err != nil {
		t.Fatalf(
			"encode K6-C metadata: %v",
			err,
		)
	}

	metadataRaw = append(
		metadataRaw,
		'\n',
	)

	if err := os.WriteFile(
		metadataPath,
		metadataRaw,
		0o600,
	); err != nil {
		t.Fatalf(
			"write K6-C metadata: %v",
			err,
		)
	}

	t.Logf(
		"K6C_MATERIALIZATION=PASS namespace=%s workloads=%d entries=%d queues=%d baseline_bytes=%d traffic_bytes=%d",
		plan.BaselineWorld.Namespace,
		len(plan.BaselineWorld.ExpectedWorkloads),
		len(plan.BaselineWorld.EntryServices),
		len(plan.asyncExpectations),
		len(plan.BaselineManifestBytes),
		len(plan.TrafficManifestBytes),
	)
}
