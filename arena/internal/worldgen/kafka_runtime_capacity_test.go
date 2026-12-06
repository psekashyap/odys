package worldgen

import (
	"os"
	"strings"
	"testing"
)

func d4Found003FunctionBody(
	t *testing.T,
	source string,
	signature string,
) string {
	t.Helper()

	start := strings.Index(
		source,
		signature,
	)
	if start < 0 {
		t.Fatalf(
			"runtime function %q not found",
			signature,
		)
	}

	remainder := source[start:]

	next := strings.Index(
		remainder[1:],
		"\nfunc ",
	)

	if next < 0 {
		return remainder
	}

	return remainder[:next+1]
}

func TestD4Found003KafkaCapacityMatchesRuntimeClientConstruction(
	t *testing.T,
) {
	t.Parallel()

	raw, err := os.ReadFile(
		"../../cmd/arena-node/kafka_transport.go",
	)
	if err != nil {
		t.Fatalf(
			"read Kafka runtime source: %v",
			err,
		)
	}

	source := string(raw)

	openQueue := d4Found003FunctionBody(
		t,
		source,
		"func openKafkaQueue(",
	)

	dlqPublisher := d4Found003FunctionBody(
		t,
		source,
		"func openKafkaDLQPublisher(",
	)

	consumerRun := d4Found003FunctionBody(
		t,
		source,
		"func (r *kafkaRuntimeConsumer) Run(",
	)

	ordinaryProducerConstructors :=
		strings.Count(
			openQueue,
			"kgo.NewClient(",
		)

	dlqProducerConstructors :=
		strings.Count(
			dlqPublisher,
			"kgo.NewClient(",
		)

	consumerConstructors :=
		strings.Count(
			consumerRun,
			"kgo.NewClient(",
		)

	if ordinaryProducerConstructors != 1 {
		t.Fatalf(
			"ordinary producer constructors=%d want=1",
			ordinaryProducerConstructors,
		)
	}

	if !strings.Contains(
		openQueue,
		"openKafkaDLQPublisher(",
	) {
		t.Fatal(
			"openKafkaQueue no longer eagerly opens the DLQ publisher",
		)
	}

	if dlqProducerConstructors != 1 {
		t.Fatalf(
			"DLQ producer constructors=%d want=1",
			dlqProducerConstructors,
		)
	}

	if consumerConstructors != 1 {
		t.Fatalf(
			"consumer-group constructors=%d want=1",
			consumerConstructors,
		)
	}

	actualEager :=
		ordinaryProducerConstructors +
			dlqProducerConstructors

	if kafkaEagerClientsPerReplica !=
		actualEager {
		t.Fatalf(
			"capacity eager clients=%d runtime eager constructors=%d",
			kafkaEagerClientsPerReplica,
			actualEager,
		)
	}
}

func TestD4Found003KafkaClientDemandIncludesDedicatedDLQClient(
	t *testing.T,
) {
	t.Parallel()

	report, err := evaluateKafkaCapacity(
		KafkaCapacitySpec{
			MaxClients:             100,
			MaxConsumerGroups:      100,
			MaxPartitions:          100,
			MaxConsumerConcurrency: 100,
			Headroom:               0.20,
		},
		[]QueueSpec{
			{
				Name:     "q-a",
				Producer: "svc-a",
				Consumer: "svc-b",
			},
		},
		map[string]int{
			"svc-a": 1,
			"svc-b": 1,
		},
		map[string]int{
			"q-a": 1,
		},
	)
	if err != nil {
		t.Fatalf(
			"evaluate Kafka capacity: %v",
			err,
		)
	}

	clients := k4KafkaDimension(
		t,
		report,
		"clients",
	)

	// svc-a: ordinary producer + DLQ producer = 2
	// svc-b: ordinary producer + DLQ producer + consumer = 3
	// total = 5
	if clients.Demand != 5 {
		t.Fatalf(
			"client demand=%d want=5",
			clients.Demand,
		)
	}
}
