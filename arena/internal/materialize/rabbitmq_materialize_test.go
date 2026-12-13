package materialize

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const (
	r6B2RabbitImage = "rabbitmq:4.3.5-alpine@sha256:" +
		"3486d98205df3d6395ed70e7924baa13b561cbac54116c0ddae5b0b7382bbabd"

	r6B2RabbitDeploymentPath = "manifests/infra/mq-rabbit-001-deployment.yaml"

	r6B2RabbitServicePath = "manifests/infra/mq-rabbit-001-service.yaml"

	r6B2ClusterCapacityPath = "private/cluster_capacity.json"
)

const r6B2MinIOImage = "minio/minio@sha256:14cea493d9a34af32f524e538b8346cf79f3321eff8e708c1e2960462bd8936e"

type r6B2WorkloadCounts struct {
	ArenaNode     int `json:"arena_node"`
	Traffic       int `json:"traffic"`
	Redis         int `json:"redis"`
	Postgres      int `json:"postgres"`
	RabbitMQ      int `json:"rabbitmq,omitempty"`
	OTelCollector int `json:"otel_collector"`
}

type r6B2CapacityReport struct {
	Requested      a09bCapacityValues `json:"requested"`
	WorkloadCounts r6B2WorkloadCounts `json:"workload_counts"`
	RequestedPVCs  int                `json:"requested_pvcs"`
	WithinCapacity bool               `json:"within_capacity"`
}

func r6B2RabbitSource(
	t *testing.T,
) worldgen.Bundle {
	t.Helper()

	input := gate02Input()
	input.Seed = 46001
	input.Regime = "medium_mixed"

	source, err := worldgen.Generate(input)
	if err != nil {
		t.Fatalf(
			"generate R6B2 source: %v",
			err,
		)
	}

	if len(source.World.Queues) == 0 {
		t.Fatal(
			"R6B2 source has no queues",
		)
	}

	queueNames := make(
		[]string,
		0,
		len(source.World.Queues),
	)

	for i := range source.World.Queues {
		queueNames = append(
			queueNames,
			source.World.Queues[i].Name,
		)

		// Synthetic Rabbit realization owns
		// the async physical backing.
		source.World.Queues[i].BackingResource = ""
	}

	capacity := worldgen.RabbitMQCapacitySpec{
		MaxConnections: 64,
		MaxChannels:    256,
		MaxConcurrency: 128,
		Headroom:       0.20,
	}

	source.World.AsyncTransport =
		&worldgen.AsyncTransportRealization{
			Provider:         "rabbitmq",
			ResourceName:     "mq-rabbit-001",
			Queues:           queueNames,
			RabbitMQCapacity: &capacity,
		}

	// R6B1 owns renderer qualification.
	// R6B2 supplies that manifest contract directly
	// so this suite isolates materialization/accounting.
	source.Files[r6B2RabbitDeploymentPath] = []byte(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: mq-rabbit-001
  namespace: __ARENA_NAMESPACE__
spec:
  template:
    spec:
      containers:
      - name: rabbitmq
        image: __ARENA_RABBITMQ_IMAGE__
        resources:
          requests:
            cpu: "__ARENA_RABBITMQ_CPU__"
            memory: "__ARENA_RABBITMQ_MEMORY__"
`,
	)

	source.Files[r6B2RabbitServicePath] = []byte(
		`apiVersion: v1
kind: Service
metadata:
  name: mq-rabbit-001
  namespace: __ARENA_NAMESPACE__
spec:
  ports:
  - port: 5672
`,
	)

	return source
}

func r6B2RabbitProfile() DeploymentProfile {
	profile := gate02Profile()

	profile.RabbitMQImage =
		r6B2RabbitImage

	profile.Resources.RabbitMQ =
		&PodResourceRequest{
			CPUMilli:  250,
			MemoryMiB: 512,
		}

	profile.MinIOImage =
		r6B2MinIOImage

	profile.Resources.MinIO =
		&PodResourceRequest{
			CPUMilli:  100,
			MemoryMiB: 128,
		}

	return profile
}

func r6B2ExpectedPreRabbitDemand(
	t *testing.T,
	source worldgen.Bundle,
	profile DeploymentProfile,
) a09bCapacityValues {
	t.Helper()

	requested := a09bCapacityValues{
		CPUMilli: len(source.World.Services)*
			profile.Resources.ArenaNode.CPUMilli +
			profile.Resources.Traffic.CPUMilli +
			profile.Resources.OTelCollector.CPUMilli,
		MemoryMiB: len(source.World.Services)*
			profile.Resources.ArenaNode.MemoryMiB +
			profile.Resources.Traffic.MemoryMiB +
			profile.Resources.OTelCollector.MemoryMiB,
		Pods: len(source.World.Services) + 2,
	}

	for _, resource := range source.World.Datastores {
		var req PodResourceRequest

		switch resource.Kind {
		case "redis":
			req = profile.Resources.Redis

		case "postgres":
			req = profile.Resources.Postgres

		case "minio":
			if profile.Resources.MinIO == nil {
				t.Fatalf(
					"ordinary MinIO resource %q lacks r6B2 MinIO profile",
					resource.Name,
				)
			}

			req = *profile.Resources.MinIO

		default:
			t.Fatalf(
				"r6B2 baseline resource %q has unsupported kind %q",
				resource.Name,
				resource.Kind,
			)
		}

		requested.CPUMilli += req.CPUMilli
		requested.MemoryMiB += req.MemoryMiB
		requested.Pods++
	}

	return requested
}

func TestB05R6B2LegacyClusterReportOmitsRabbitMQ(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	result, err := Materialize(
		source,
		"ep-r6b2-legacy",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize legacy world: %v",
			err,
		)
	}

	raw := result.Files[r6B2ClusterCapacityPath]

	if bytes.Contains(
		raw,
		[]byte(`"rabbitmq"`),
	) {
		t.Fatalf(
			"legacy cluster report acquired RabbitMQ field: %s",
			raw,
		)
	}
}

func TestB05R6B2RabbitMaterializationUsesPinnedProfileAndExactDemand(
	t *testing.T,
) {
	source := r6B2RabbitSource(t)
	profile := r6B2RabbitProfile()

	// The existing historical (Redis) demand helper intentionally excludes Rabbit.
	// It therefore gives us the exact pre-Rabbit baseline.
	legacyDemand :=
		r6B2ExpectedPreRabbitDemand(t, source, profile)

	profile.ClusterCapacity =
		ClusterCapacitySpec{
			CPUMilli: legacyDemand.CPUMilli +
				10000,
			MemoryMiB: legacyDemand.MemoryMiB +
				20000,
			Pods: legacyDemand.Pods +
				100,
		}

	result, err := Materialize(
		source,
		"ep-r6b2-rabbit",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize Rabbit world: %v",
			err,
		)
	}

	deployment :=
		result.Files[r6B2RabbitDeploymentPath]

	text := string(deployment)

	for _, required := range []string{
		r6B2RabbitImage,
		`cpu: "250m"`,
		`memory: "512Mi"`,
	} {
		if !strings.Contains(
			text,
			required,
		) {
			t.Fatalf(
				"Rabbit deployment lacks %q:\n%s",
				required,
				text,
			)
		}
	}

	for _, forbidden := range []string{
		"__ARENA_RABBITMQ_IMAGE__",
		"__ARENA_RABBITMQ_CPU__",
		"__ARENA_RABBITMQ_MEMORY__",
	} {
		if strings.Contains(
			text,
			forbidden,
		) {
			t.Fatalf(
				"Rabbit deployment retained %q",
				forbidden,
			)
		}
	}

	raw := result.Files[r6B2ClusterCapacityPath]

	var report r6B2CapacityReport

	if err := json.Unmarshal(
		raw,
		&report,
	); err != nil {
		t.Fatalf(
			"decode cluster report: %v",
			err,
		)
	}

	if report.WorkloadCounts.RabbitMQ != 1 {
		t.Fatalf(
			"rabbitmq workload count=%d want=1",
			report.WorkloadCounts.RabbitMQ,
		)
	}

	expected := a09bCapacityValues{
		CPUMilli: legacyDemand.CPUMilli +
			profile.Resources.RabbitMQ.CPUMilli,

		MemoryMiB: legacyDemand.MemoryMiB +
			profile.Resources.RabbitMQ.MemoryMiB,

		Pods: legacyDemand.Pods + 1,
	}

	if report.Requested != expected {
		t.Fatalf(
			"requested=%+v want=%+v",
			report.Requested,
			expected,
		)
	}

	wantPVCs :=
		a09bExpectedPVCCount(source)

	if report.RequestedPVCs != wantPVCs {
		t.Fatalf(
			"requested_pvcs=%d want=%d",
			report.RequestedPVCs,
			wantPVCs,
		)
	}

	if !report.WithinCapacity {
		t.Fatal(
			"safe Rabbit world reported outside capacity",
		)
	}
}

func TestB05R6B2RabbitMaterializationIsDeterministic(
	t *testing.T,
) {
	source := r6B2RabbitSource(t)
	profile := r6B2RabbitProfile()

	first, err := Materialize(
		source,
		"ep-r6b2-deterministic",
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	second, err := Materialize(
		source,
		"ep-r6b2-deterministic",
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	if first.MaterializedBundleSHA256 !=
		second.MaterializedBundleSHA256 {
		t.Fatalf(
			"materialized hashes differ %q != %q",
			first.MaterializedBundleSHA256,
			second.MaterializedBundleSHA256,
		)
	}

	if !reflect.DeepEqual(
		first.Files,
		second.Files,
	) {
		t.Fatal(
			"same Rabbit source/episode/profile produced different files",
		)
	}
}

func TestB05R6B2RabbitDemandCanTriggerClusterCapacityRejection(
	t *testing.T,
) {
	source := r6B2RabbitSource(t)
	profile := r6B2RabbitProfile()

	legacy :=
		r6B2ExpectedPreRabbitDemand(t, source, profile)

	// Find the smallest cluster CPU capacity whose 85%
	// safe limit admits the legacy workload.
	cpuCapacity :=
		(legacy.CPUMilli*100 + 84) /
			85

	for cpuCapacity*85/100 <
		legacy.CPUMilli {
		cpuCapacity++
	}

	rabbitCPU :=
		profile.Resources.RabbitMQ.CPUMilli

	if cpuCapacity*85/100 >=
		legacy.CPUMilli+rabbitCPU {
		t.Fatal(
			"test CPU fixture accidentally fits RabbitMQ",
		)
	}

	profile.ClusterCapacity =
		ClusterCapacitySpec{
			CPUMilli: cpuCapacity,
			MemoryMiB: legacy.MemoryMiB +
				50000,
			Pods: legacy.Pods +
				100,
		}

	_, err := Materialize(
		source,
		"ep-r6b2-unsafe",
		profile,
	)

	if err == nil {
		t.Fatal(
			"Rabbit-induced unsafe cluster capacity was accepted",
		)
	}

	for _, required := range []string{
		"cluster capacity unsafe",
		"cpu_milli",
	} {
		if !strings.Contains(
			err.Error(),
			required,
		) {
			t.Fatalf(
				"error=%q lacks %q",
				err,
				required,
			)
		}
	}
}
