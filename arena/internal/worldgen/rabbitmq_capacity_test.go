package worldgen

import "testing"

func rabbitMQDimension(
	t *testing.T,
	report RabbitMQCapacityReport,
	name string,
) RabbitMQCapacityDimensionReport {
	t.Helper()

	for _, dimension := range report.Dimensions {
		if dimension.Name == name {
			return dimension
		}
	}

	t.Fatalf(
		"RabbitMQ dimension %q not found",
		name,
	)

	return RabbitMQCapacityDimensionReport{}
}

func TestB05R5RabbitMQCapacityMatchesQualifiedRuntimeOwnership(
	t *testing.T,
) {
	spec := RabbitMQCapacitySpec{
		MaxConnections: 10,
		MaxChannels:    20,
		MaxConcurrency: 10,
		Headroom:       0.20,
	}

	queues := []QueueSpec{
		{
			Name:     "queue-001",
			Producer: "svc-a",
			Consumer: "svc-b",
		},
		{
			Name:     "queue-002",
			Producer: "svc-a",
			Consumer: "svc-b",
		},
		{
			Name:     "queue-003",
			Producer: "svc-c",
			Consumer: "svc-b",
		},
	}

	report, err := evaluateRabbitMQCapacity(
		spec,
		queues,
		map[string]int{
			"svc-a": 2,
			"svc-b": 1,
			"svc-c": 1,
		},
		map[string]int{
			"queue-001": 1,
			"queue-002": 1,
			"queue-003": 1,
		},
	)
	if err != nil {
		t.Fatalf(
			"evaluate RabbitMQ capacity: %v",
			err,
		)
	}

	if report.ReservedHeadroom != 0.20 {
		t.Fatalf(
			"headroom=%v want=0.20",
			report.ReservedHeadroom,
		)
	}

	if !report.Passed {
		t.Fatal(
			"valid RabbitMQ capacity unexpectedly failed",
		)
	}

	connections := rabbitMQDimension(
		t,
		report,
		"connections",
	)

	// One connection per RabbitMQ-using process.
	// svc-a=2, svc-b=1, svc-c=1 => 4.
	// Safe=floor(10*0.80)=8.
	if connections.Demand != 4 ||
		connections.SafeCapacity != 8 ||
		!connections.Passed {
		t.Fatalf(
			"connections=%#v",
			connections,
		)
	}

	channels := rabbitMQDimension(
		t,
		report,
		"channels",
	)

	// svc-a: 2 replicas * one publish channel = 2
	// svc-b: one publish + three consumer channels = 4
	// svc-c: one publish channel = 1
	// total=7; safe=floor(20*0.80)=16.
	if channels.Demand != 7 ||
		channels.SafeCapacity != 16 ||
		!channels.Passed {
		t.Fatalf(
			"channels=%#v",
			channels,
		)
	}

	concurrency := rabbitMQDimension(
		t,
		report,
		"consumer_concurrency",
	)

	// Current generated consumer contract is concurrency=1
	// per logical queue. svc-b consumes three queues.
	if concurrency.Demand != 3 ||
		concurrency.SafeCapacity != 8 ||
		!concurrency.Passed {
		t.Fatalf(
			"consumer concurrency=%#v",
			concurrency,
		)
	}
}

func TestB05R5RabbitMQCapacityRejectsChannelHeadroomBreach(
	t *testing.T,
) {
	report, err := evaluateRabbitMQCapacity(
		RabbitMQCapacitySpec{
			MaxConnections: 10,
			MaxChannels:    8,
			MaxConcurrency: 10,
			Headroom:       0.20,
		},
		[]QueueSpec{
			{
				Name:     "queue-001",
				Producer: "svc-a",
				Consumer: "svc-b",
			},
			{
				Name:     "queue-002",
				Producer: "svc-a",
				Consumer: "svc-b",
			},
			{
				Name:     "queue-003",
				Producer: "svc-c",
				Consumer: "svc-b",
			},
		},
		map[string]int{
			"svc-a": 2,
			"svc-b": 1,
			"svc-c": 1,
		},
		map[string]int{
			"queue-001": 1,
			"queue-002": 1,
			"queue-003": 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	channels := rabbitMQDimension(
		t,
		report,
		"channels",
	)

	// Safe=floor(8*0.80)=6, demand=7.
	if channels.Demand != 7 ||
		channels.SafeCapacity != 6 ||
		channels.Passed {
		t.Fatalf(
			"channels=%#v want demand=7 safe=6 failed",
			channels,
		)
	}

	if report.Passed {
		t.Fatal(
			"RabbitMQ capacity passed unsafe channel demand",
		)
	}
}

func TestB05R5RabbitMQCapacityRejectsConcurrencyHeadroomBreach(
	t *testing.T,
) {
	report, err := evaluateRabbitMQCapacity(
		RabbitMQCapacitySpec{
			MaxConnections: 20,
			MaxChannels:    20,
			MaxConcurrency: 3,
			Headroom:       0.20,
		},
		[]QueueSpec{
			{
				Name:     "queue-001",
				Producer: "svc-a",
				Consumer: "svc-b",
			},
			{
				Name:     "queue-002",
				Producer: "svc-a",
				Consumer: "svc-b",
			},
			{
				Name:     "queue-003",
				Producer: "svc-a",
				Consumer: "svc-b",
			},
		},
		map[string]int{
			"svc-a": 1,
			"svc-b": 1,
		},
		map[string]int{
			"queue-001": 1,
			"queue-002": 1,
			"queue-003": 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	concurrency := rabbitMQDimension(
		t,
		report,
		"consumer_concurrency",
	)

	// Safe=floor(3*0.80)=2, demand=3.
	if concurrency.Demand != 3 ||
		concurrency.SafeCapacity != 2 ||
		concurrency.Passed {
		t.Fatalf(
			"concurrency=%#v want demand=3 safe=2 failed",
			concurrency,
		)
	}

	if report.Passed {
		t.Fatal(
			"RabbitMQ capacity passed unsafe concurrency demand",
		)
	}
}

func TestB05R5RabbitMQDefaultCapacityReservesTwentyPercent(
	t *testing.T,
) {
	spec := defaultRabbitMQCapacity()

	if spec.Headroom != 0.20 {
		t.Fatalf(
			"headroom=%v want=0.20",
			spec.Headroom,
		)
	}

	if spec.MaxConnections <= 0 ||
		spec.MaxChannels <= 0 ||
		spec.MaxConcurrency <= 0 {
		t.Fatalf(
			"incomplete RabbitMQ capacity: %#v",
			spec,
		)
	}
}
