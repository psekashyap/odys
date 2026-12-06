package worldgen

import "testing"

func TestA08cRedisCapacityAddsSeparateClientsAndDeduplicatesQueueUsage(
	t *testing.T,
) {
	resource := DatastoreResourceSpec{
		Name: "ds-redis",
		Kind: "redis",
		Services: []string{
			"svc-cache",
			"svc-both",
		},
		Capacity: ProviderCapacitySpec{
			MaxClients: 100,
			Headroom:   0.20,
		},
	}

	queues := []QueueSpec{
		{
			Name:            "queue-001",
			Producer:        "svc-both",
			Consumer:        "svc-worker",
			BackingResource: "ds-redis",
		},
		{
			Name:            "queue-002",
			Producer:        "svc-both",
			Consumer:        "svc-worker",
			BackingResource: "ds-redis",
		},
		{
			Name:            "queue-other",
			Producer:        "svc-ignored-a",
			Consumer:        "svc-ignored-b",
			BackingResource: "ds-other",
		},
	}

	report, err := evaluateRedisCapacity(
		resource,
		queues,
		map[string]int{
			"svc-cache":  1,
			"svc-both":   2,
			"svc-worker": 1,
		},
		8,
		8,
	)
	if err != nil {
		t.Fatalf("evaluate redis capacity: %v", err)
	}

	// Datastore clients:
	//   svc-cache: 1 * 8 = 8
	//   svc-both:  2 * 8 = 16
	//
	// Queue clients:
	//   svc-both:   2 * 8 = 16
	//   svc-worker: 1 * 8 = 8
	//
	// queue-001 and queue-002 do not create separate queue clients.
	// Total physical Redis demand = 48.
	if report.Demand != 48 {
		t.Fatalf(
			"demand=%d want 48",
			report.Demand,
		)
	}

	if report.SafeCapacity != 80 {
		t.Fatalf(
			"safe_capacity=%d want 80",
			report.SafeCapacity,
		)
	}

	if !report.Passed {
		t.Fatal(
			"valid redis capacity unexpectedly failed",
		)
	}

	want := []ProviderCapacityContributor{
		{
			Actor:            "svc-both",
			Replicas:         2,
			PerReplicaDemand: 16,
			Demand:           32,
		},
		{
			Actor:            "svc-cache",
			Replicas:         1,
			PerReplicaDemand: 8,
			Demand:           8,
		},
		{
			Actor:            "svc-worker",
			Replicas:         1,
			PerReplicaDemand: 8,
			Demand:           8,
		},
	}

	if len(report.Contributors) != len(want) {
		t.Fatalf(
			"contributors=%d want %d",
			len(report.Contributors),
			len(want),
		)
	}

	for i := range want {
		if report.Contributors[i] != want[i] {
			t.Fatalf(
				"contributor[%d]=%#v want %#v",
				i,
				report.Contributors[i],
				want[i],
			)
		}
	}
}

func TestA08cRedisCapacityFailsAboveSafeCapacity(
	t *testing.T,
) {
	resource := DatastoreResourceSpec{
		Name: "ds-redis",
		Kind: "redis",
		Services: []string{
			"svc-a",
			"svc-b",
		},
		Capacity: ProviderCapacitySpec{
			MaxClients: 30,
			Headroom:   0.20,
		},
	}

	report, err := evaluateRedisCapacity(
		resource,
		nil,
		map[string]int{
			"svc-a": 2,
			"svc-b": 2,
		},
		8,
		8,
	)
	if err != nil {
		t.Fatalf("evaluate redis capacity: %v", err)
	}

	// Safe = floor(30 * 0.80) = 24.
	// Demand = 32.
	if report.SafeCapacity != 24 {
		t.Fatalf(
			"safe_capacity=%d want 24",
			report.SafeCapacity,
		)
	}

	if report.Demand != 32 {
		t.Fatalf(
			"demand=%d want 32",
			report.Demand,
		)
	}

	if report.Passed {
		t.Fatal(
			"over-capacity redis resource unexpectedly passed",
		)
	}
}

func TestA08cRedisCapacityAddsDatastoreAndQueueClientPools(
	t *testing.T,
) {
	resource := DatastoreResourceSpec{
		Name: "ds-redis",
		Kind: "redis",
		Services: []string{
			"svc-cache",
			"svc-both",
		},
		Capacity: ProviderCapacitySpec{
			MaxClients: 100,
			Headroom:   0.20,
		},
	}

	queues := []QueueSpec{
		{
			Name:            "queue-001",
			Producer:        "svc-both",
			Consumer:        "svc-worker",
			BackingResource: "ds-redis",
		},
	}

	report, err := evaluateRedisCapacity(
		resource,
		queues,
		map[string]int{
			"svc-cache":  1,
			"svc-both":   2,
			"svc-worker": 1,
		},
		8, // datastore Redis pool per replica
		8, // queue Redis pool per replica
	)
	if err != nil {
		t.Fatalf("evaluate redis capacity: %v", err)
	}

	// Datastore client demand:
	//   svc-cache: 1 * 8 = 8
	//   svc-both:  2 * 8 = 16
	//   subtotal = 24
	//
	// Queue client demand:
	//   svc-both:   2 * 8 = 16
	//   svc-worker: 1 * 8 = 8
	//   subtotal = 24
	//
	// svc-both owns two distinct redis.Client instances,
	// so its datastore and queue pools are additive.
	if report.Demand != 48 {
		t.Fatalf(
			"demand=%d want 48",
			report.Demand,
		)
	}
}
