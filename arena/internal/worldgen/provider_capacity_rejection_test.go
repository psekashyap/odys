package worldgen

import "testing"

func TestA08eWorldCapacityEvaluationRejectsUnsafePhysicalProvider(
	t *testing.T,
) {
	t.Run("postgres", func(t *testing.T) {
		world := WorldSpec{
			Services: []ServiceSpec{
				{Name: "svc-a"},
				{Name: "svc-b"},
				{Name: "svc-c"},
			},
			Datastores: []DatastoreResourceSpec{
				{
					Name: "ds-pg",
					Kind: "postgres",
					Services: []string{
						"svc-a",
						"svc-b",
						"svc-c",
					},
					Capacity: ProviderCapacitySpec{
						MaxConnections: 20,
						Headroom:       0.20,
					},
				},
			},
		}

		// Demand = 3 * 8 = 24.
		// Safe capacity = floor(20 * 0.80) = 16.
		_, err := evaluateWorldProviderCapacities(
			world,
		)
		if err == nil {
			t.Fatal(
				"unsafe postgres capacity unexpectedly accepted",
			)
		}
	})

	t.Run("redis", func(t *testing.T) {
		world := WorldSpec{
			Services: []ServiceSpec{
				{Name: "svc-cache"},
				{Name: "svc-worker"},
			},
			Datastores: []DatastoreResourceSpec{
				{
					Name: "ds-redis",
					Kind: "redis",
					Services: []string{
						"svc-cache",
					},
					Capacity: ProviderCapacitySpec{
						MaxClients: 10,
						Headroom:   0.20,
					},
				},
			},
			Queues: []QueueSpec{
				{
					Name:            "queue-001",
					Producer:        "svc-cache",
					Consumer:        "svc-worker",
					BackingResource: "ds-redis",
				},
			},
		}

		// Datastore client demand:
		//   svc-cache = 8
		//
		// Queue client demand:
		//   svc-cache  = 8
		//   svc-worker = 8
		//
		// Total = 24.
		// Safe capacity = floor(10 * 0.80) = 8.
		_, err := evaluateWorldProviderCapacities(
			world,
		)
		if err == nil {
			t.Fatal(
				"unsafe redis capacity unexpectedly accepted",
			)
		}
	})
}
