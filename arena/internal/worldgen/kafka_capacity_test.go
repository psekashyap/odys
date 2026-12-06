package worldgen

import (
	"encoding/json"
	"strings"
	"testing"
)

func k4KafkaDimension(
	t *testing.T,
	report KafkaCapacityReport,
	name string,
) KafkaCapacityDimensionReport {
	t.Helper()

	for _, dimension := range report.Dimensions {
		if dimension.Name == name {
			return dimension
		}
	}

	t.Fatalf(
		"Kafka capacity report missing dimension %q",
		name,
	)

	return KafkaCapacityDimensionReport{}
}

func TestB09K4KafkaCapacityModelsRuntimeOwnershipAndHeadroom(
	t *testing.T,
) {
	spec := KafkaCapacitySpec{
		MaxClients:             20,
		MaxConsumerGroups:      5,
		MaxPartitions:          5,
		MaxConsumerConcurrency: 10,
		Headroom:               0.20,
	}

	queues := []QueueSpec{
		{
			Name:     "q-a",
			Producer: "svc-a",
			Consumer: "svc-b",
		},
		{
			Name:     "q-b",
			Producer: "svc-b",
			Consumer: "svc-c",
		},
		{
			Name:     "q-c",
			Producer: "svc-a",
			Consumer: "svc-b",
		},
	}

	report, err := evaluateKafkaCapacity(
		spec,
		queues,
		map[string]int{
			"svc-a": 2,
			"svc-b": 3,
			"svc-c": 1,
		},
		map[string]int{
			"q-a": 1,
			"q-b": 2,
			"q-c": 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if report.Passed {
		t.Fatal(
			"Kafka capacity unexpectedly passed despite actual runtime client demand exceeding safe capacity",
		)
	}

	if report.Provider != "kafka" {
		t.Fatalf(
			"provider=%q want kafka",
			report.Provider,
		)
	}

	if report.ReservedHeadroom != 0.20 {
		t.Fatalf(
			"headroom=%v want 0.20",
			report.ReservedHeadroom,
		)
	}

	clients := k4KafkaDimension(
		t,
		report,
		"clients",
	)

	if clients.Demand != 19 ||
		clients.SafeCapacity != 16 ||
		clients.Passed {
		t.Fatalf(
			"clients=%#v want demand=19 safe=16 fail",
			clients,
		)
	}

	groups := k4KafkaDimension(
		t,
		report,
		"consumer_groups",
	)

	if groups.Demand != 2 ||
		groups.SafeCapacity != 4 ||
		!groups.Passed {
		t.Fatalf(
			"consumer_groups=%#v want demand=2 safe=4 pass",
			groups,
		)
	}

	partitions := k4KafkaDimension(
		t,
		report,
		"partitions",
	)

	if partitions.Demand != 3 ||
		partitions.SafeCapacity != 4 ||
		!partitions.Passed {
		t.Fatalf(
			"partitions=%#v want demand=3 safe=4 pass",
			partitions,
		)
	}

	concurrency := k4KafkaDimension(
		t,
		report,
		"consumer_concurrency",
	)

	if concurrency.Demand != 8 ||
		concurrency.SafeCapacity != 8 ||
		!concurrency.Passed {
		t.Fatalf(
			"consumer_concurrency=%#v want demand=8 safe=8 pass",
			concurrency,
		)
	}
}

func TestB09K4KafkaCapacityRejectsEveryDimensionAboveSafeCapacity(
	t *testing.T,
) {
	queues := []QueueSpec{
		{
			Name:     "q-a",
			Producer: "svc-a",
			Consumer: "svc-b",
		},
		{
			Name:     "q-b",
			Producer: "svc-b",
			Consumer: "svc-c",
		},
	}

	replicas := map[string]int{
		"svc-a": 1,
		"svc-b": 1,
		"svc-c": 1,
	}

	concurrency := map[string]int{
		"q-a": 1,
		"q-b": 1,
	}

	tests := []struct {
		name      string
		dimension string
		mutate    func(*KafkaCapacitySpec)
	}{
		{
			name:      "clients",
			dimension: "clients",
			mutate: func(
				spec *KafkaCapacitySpec,
			) {
				spec.MaxClients = 6
			},
		},
		{
			name:      "consumer_groups",
			dimension: "consumer_groups",
			mutate: func(
				spec *KafkaCapacitySpec,
			) {
				spec.MaxConsumerGroups = 2
			},
		},
		{
			name:      "partitions",
			dimension: "partitions",
			mutate: func(
				spec *KafkaCapacitySpec,
			) {
				spec.MaxPartitions = 2
			},
		},
		{
			name:      "consumer_concurrency",
			dimension: "consumer_concurrency",
			mutate: func(
				spec *KafkaCapacitySpec,
			) {
				spec.MaxConsumerConcurrency = 2
			},
		},
	}

	for _, tc := range tests {
		t.Run(
			tc.name,
			func(t *testing.T) {
				spec := KafkaCapacitySpec{
					MaxClients:             100,
					MaxConsumerGroups:      100,
					MaxPartitions:          100,
					MaxConsumerConcurrency: 100,
					Headroom:               0.20,
				}

				tc.mutate(&spec)

				report, err := evaluateKafkaCapacity(
					spec,
					queues,
					replicas,
					concurrency,
				)
				if err != nil {
					t.Fatal(err)
				}

				if report.Passed {
					t.Fatal(
						"over-capacity Kafka configuration unexpectedly passed",
					)
				}

				dimension := k4KafkaDimension(
					t,
					report,
					tc.dimension,
				)

				if dimension.Passed {
					t.Fatalf(
						"dimension %q unexpectedly passed: %#v",
						tc.dimension,
						dimension,
					)
				}

				if dimension.Demand <=
					dimension.SafeCapacity {
					t.Fatalf(
						"dimension %q demand=%d safe=%d does not prove overload",
						tc.dimension,
						dimension.Demand,
						dimension.SafeCapacity,
					)
				}
			},
		)
	}
}

func TestB09K4KafkaWorldCapacityDispatch(
	t *testing.T,
) {
	spec := defaultKafkaCapacity()

	world := WorldSpec{
		Services: []ServiceSpec{
			{
				Name: "svc-producer",
			},
			{
				Name: "svc-consumer",
			},
		},
		Queues: []QueueSpec{
			{
				Name:     "q-kafka",
				Producer: "svc-producer",
				Consumer: "svc-consumer",
			},
		},
		AsyncTransport: &AsyncTransportRealization{
			Provider:     "kafka",
			ResourceName: "mq-kafka-001",
			Queues: []string{
				"q-kafka",
			},
			KafkaCapacity: &spec,
		},
	}

	file, err := evaluateWorldProviderCapacities(
		world,
	)
	if err != nil {
		t.Fatal(err)
	}

	if file.Kafka == nil {
		t.Fatal(
			"Kafka provider-capacity report omitted Kafka",
		)
	}

	if !file.Kafka.Passed {
		t.Fatal(
			"healthy Kafka world failed capacity",
		)
	}

	if file.RabbitMQ != nil {
		t.Fatal(
			"Kafka world unexpectedly produced RabbitMQ capacity report",
		)
	}
}

func TestB09K4KafkaCapacityIsOptionalForHistoricalSerialization(
	t *testing.T,
) {
	legacy := ProviderCapacityReportFile{
		Resources: []ProviderCapacityReport{},
	}

	raw, err := json.Marshal(
		legacy,
	)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(
		string(raw),
		`"kafka"`,
	) {
		t.Fatalf(
			"historical capacity JSON acquired Kafka field: %s",
			raw,
		)
	}

	rabbit := ProviderCapacityReportFile{
		Resources: []ProviderCapacityReport{},
		RabbitMQ: &RabbitMQCapacityReport{
			Provider:         "rabbitmq",
			ReservedHeadroom: 0.20,
			Passed:           true,
			Dimensions:       []RabbitMQCapacityDimensionReport{},
		},
	}

	raw, err = json.Marshal(
		rabbit,
	)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(
		string(raw),
		`"kafka"`,
	) {
		t.Fatalf(
			"Rabbit-only capacity JSON acquired Kafka field: %s",
			raw,
		)
	}
}

func TestB09K4KafkaWorldRejectsMissingCapacity(
	t *testing.T,
) {
	world := WorldSpec{
		Services: []ServiceSpec{
			{
				Name: "svc-a",
			},
			{
				Name: "svc-b",
			},
		},
		Queues: []QueueSpec{
			{
				Name:     "q-kafka",
				Producer: "svc-a",
				Consumer: "svc-b",
			},
		},
		AsyncTransport: &AsyncTransportRealization{
			Provider:     "kafka",
			ResourceName: "mq-kafka-001",
			Queues: []string{
				"q-kafka",
			},
		},
	}

	_, err := evaluateWorldProviderCapacities(
		world,
	)

	if err == nil {
		t.Fatal(
			"Kafka world without capacity unexpectedly accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"requires kafka capacity",
	) {
		t.Fatalf(
			"missing-capacity error=%q",
			err,
		)
	}
}
