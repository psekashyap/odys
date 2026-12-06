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
	k5DKafkaImage = "apache/kafka@sha256:" +
		"77e3df9054047a88b520d0cc46e16696d3b22022e1d580aeccd2632df6532837"

	k5DKafkaDeploymentPath = "manifests/infra/mq-kafka-001-deployment.yaml"

	k5DKafkaServicePath = "manifests/infra/mq-kafka-001-service.yaml"

	k5DClusterCapacityPath = "private/cluster_capacity.json"
)

type k5DWorkloadCounts struct {
	ArenaNode     int `json:"arena_node"`
	Traffic       int `json:"traffic"`
	Redis         int `json:"redis"`
	Postgres      int `json:"postgres"`
	RabbitMQ      int `json:"rabbitmq,omitempty"`
	Kafka         int `json:"kafka,omitempty"`
	OTelCollector int `json:"otel_collector"`
}

type k5DHeadroomPercent struct {
	CPU    int `json:"cpu"`
	Memory int `json:"memory"`
	Pods   int `json:"pods"`
}

type k5DCapacityReport struct {
	Requested       a09bCapacityValues `json:"requested"`
	HeadroomPercent k5DHeadroomPercent `json:"headroom_percent"`
	WorkloadCounts  k5DWorkloadCounts  `json:"workload_counts"`
	RequestedPVCs   int                `json:"requested_pvcs"`
	WithinCapacity  bool               `json:"within_capacity"`
}

func k5DKafkaSource(
	t *testing.T,
) worldgen.Bundle {
	t.Helper()

	source := gate02Bundle(t)

	if len(source.World.Queues) == 0 {
		t.Fatal(
			"K5-D historical source has no queues",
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

		source.World.Queues[i].BackingResource = ""
	}

	capacity := worldgen.KafkaCapacitySpec{
		MaxClients:             128,
		MaxConsumerGroups:      64,
		MaxPartitions:          256,
		MaxConsumerConcurrency: 128,
		Headroom:               0.20,
	}

	source.World.AsyncTransport =
		&worldgen.AsyncTransportRealization{
			Provider:      "kafka",
			ResourceName:  "mq-kafka-001",
			Queues:        queueNames,
			KafkaCapacity: &capacity,
		}

	// K5-C owns renderer qualification.
	// K5-D supplies only the materialization contract here.
	source.Files[k5DKafkaDeploymentPath] =
		[]byte(
			`apiVersion: apps/v1
kind: Deployment
metadata:
  name: mq-kafka-001
  namespace: __ARENA_NAMESPACE__
spec:
  template:
    spec:
      initContainers:
      - name: kafka-config
        image: __ARENA_KAFKA_IMAGE__
      containers:
      - name: kafka
        image: __ARENA_KAFKA_IMAGE__
        resources:
          requests:
            cpu: "__ARENA_KAFKA_CPU__"
            memory: "__ARENA_KAFKA_MEMORY__"
`,
		)

	source.Files[k5DKafkaServicePath] =
		[]byte(
			`apiVersion: v1
kind: Service
metadata:
  name: mq-kafka-001
  namespace: __ARENA_NAMESPACE__
spec:
  ports:
  - port: 9092
`,
		)

	return source
}

func k5DKafkaProfile() DeploymentProfile {
	profile := gate02Profile()

	profile.KafkaImage =
		k5DKafkaImage

	profile.Resources.Kafka =
		&PodResourceRequest{
			CPUMilli:  500,
			MemoryMiB: 1024,
		}

	return profile
}

func TestB09K5DLegacyClusterReportOmitsKafka(
	t *testing.T,
) {
	result, err := Materialize(
		gate02Bundle(t),
		"ep-k5d-legacy",
		gate02Profile(),
	)
	if err != nil {
		t.Fatalf(
			"materialize legacy world: %v",
			err,
		)
	}

	raw :=
		result.Files[k5DClusterCapacityPath]

	if bytes.Contains(
		raw,
		[]byte(`"kafka"`),
	) {
		t.Fatalf(
			"legacy cluster report acquired Kafka field: %s",
			raw,
		)
	}
}

func TestB09K5DRabbitClusterReportRemainsKafkaFree(
	t *testing.T,
) {
	result, err := Materialize(
		r6B2RabbitSource(t),
		"ep-k5d-rabbit",
		r6B2RabbitProfile(),
	)
	if err != nil {
		t.Fatalf(
			"materialize Rabbit world: %v",
			err,
		)
	}

	raw :=
		result.Files[k5DClusterCapacityPath]

	if bytes.Contains(
		raw,
		[]byte(`"kafka"`),
	) {
		t.Fatalf(
			"Rabbit cluster report acquired Kafka field: %s",
			raw,
		)
	}
}

func TestB09K5DKafkaWorldRequiresKafkaProfile(
	t *testing.T,
) {
	source := k5DKafkaSource(t)

	_, err := Materialize(
		source,
		"ep-k5d-no-profile",
		gate02Profile(),
	)

	if err == nil {
		t.Fatal(
			"Kafka world without Kafka profile accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"Kafka world requires kafka_image and kafka execution resources",
	) {
		t.Fatalf(
			"missing-profile error=%q",
			err,
		)
	}
}

func TestB09K5DKafkaMaterializationUsesPinnedProfileAndExactDemand(
	t *testing.T,
) {
	source := k5DKafkaSource(t)
	profile := k5DKafkaProfile()

	legacyDemand :=
		a09bExpectedClusterDemand(
			source,
			profile,
		)

	profile.ClusterCapacity =
		ClusterCapacitySpec{
			CPUMilli: legacyDemand.CPUMilli +
				20000,
			MemoryMiB: legacyDemand.MemoryMiB +
				40000,
			Pods: legacyDemand.Pods +
				100,
		}

	result, err := Materialize(
		source,
		"ep-k5d-kafka",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize Kafka world: %v",
			err,
		)
	}

	deployment :=
		result.Files[k5DKafkaDeploymentPath]

	text := string(deployment)

	if got := strings.Count(
		text,
		k5DKafkaImage,
	); got != 2 {
		t.Fatalf(
			"materialized Kafka image occurrences=%d want=2:\n%s",
			got,
			text,
		)
	}

	for _, required := range []string{
		`cpu: "500m"`,
		`memory: "1024Mi"`,
	} {
		if !strings.Contains(
			text,
			required,
		) {
			t.Fatalf(
				"Kafka deployment lacks %q:\n%s",
				required,
				text,
			)
		}
	}

	for _, forbidden := range []string{
		"__ARENA_KAFKA_IMAGE__",
		"__ARENA_KAFKA_CPU__",
		"__ARENA_KAFKA_MEMORY__",
	} {
		if strings.Contains(
			text,
			forbidden,
		) {
			t.Fatalf(
				"Kafka deployment retained %q",
				forbidden,
			)
		}
	}

	raw :=
		result.Files[k5DClusterCapacityPath]

	var report k5DCapacityReport

	if err := json.Unmarshal(
		raw,
		&report,
	); err != nil {
		t.Fatalf(
			"decode cluster capacity report: %v",
			err,
		)
	}

	if report.WorkloadCounts.Kafka != 1 {
		t.Fatalf(
			"Kafka workload count=%d want=1",
			report.WorkloadCounts.Kafka,
		)
	}

	if report.WorkloadCounts.RabbitMQ != 0 {
		t.Fatalf(
			"Kafka world acquired RabbitMQ workload count=%d",
			report.WorkloadCounts.RabbitMQ,
		)
	}

	expected := a09bCapacityValues{
		CPUMilli: legacyDemand.CPUMilli +
			profile.Resources.Kafka.CPUMilli,
		MemoryMiB: legacyDemand.MemoryMiB +
			profile.Resources.Kafka.MemoryMiB,
		Pods: legacyDemand.Pods + 1,
	}

	if report.Requested != expected {
		t.Fatalf(
			"requested=%+v want=%+v",
			report.Requested,
			expected,
		)
	}

	if report.HeadroomPercent !=
		(k5DHeadroomPercent{
			CPU:    15,
			Memory: 15,
			Pods:   10,
		}) {
		t.Fatalf(
			"headroom=%+v want CPU=15 Memory=15 Pods=10",
			report.HeadroomPercent,
		)
	}

	wantPVCs :=
		a09bExpectedPVCCount(source)

	if report.RequestedPVCs !=
		wantPVCs {
		t.Fatalf(
			"requested_pvcs=%d want=%d",
			report.RequestedPVCs,
			wantPVCs,
		)
	}

	if !report.WithinCapacity {
		t.Fatal(
			"safe Kafka world reported outside capacity",
		)
	}
}

func TestB09K5DKafkaMaterializationIsDeterministic(
	t *testing.T,
) {
	source := k5DKafkaSource(t)
	profile := k5DKafkaProfile()

	first, err := Materialize(
		source,
		"ep-k5d-deterministic",
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	second, err := Materialize(
		source,
		"ep-k5d-deterministic",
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
			"same Kafka source/episode/profile produced different files",
		)
	}
}

func TestB09K5DKafkaDemandCanTriggerClusterCapacityRejection(
	t *testing.T,
) {
	source := k5DKafkaSource(t)
	profile := k5DKafkaProfile()

	legacy :=
		a09bExpectedClusterDemand(
			source,
			profile,
		)

	cpuCapacity :=
		(legacy.CPUMilli*100 + 84) /
			85

	for cpuCapacity*85/100 <
		legacy.CPUMilli {
		cpuCapacity++
	}

	kafkaCPU :=
		profile.Resources.Kafka.CPUMilli

	if cpuCapacity*85/100 >=
		legacy.CPUMilli+kafkaCPU {
		t.Fatal(
			"test CPU fixture accidentally fits Kafka",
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
		"ep-k5d-unsafe",
		profile,
	)

	if err == nil {
		t.Fatal(
			"Kafka-induced unsafe cluster capacity was accepted",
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
