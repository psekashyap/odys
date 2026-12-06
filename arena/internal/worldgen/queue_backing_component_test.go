package worldgen

import "testing"

func TestA06R7cQueueBackingConnectsLogicalQueueToPhysicalRedis(
	t *testing.T,
) {
	services := []ServiceSpec{
		{
			Name:   "svc-entry",
			Role:   "entry",
			Domain: "domain-01",
			Layer:  0,
		},
		{
			Name:   "svc-worker",
			Role:   "worker",
			Domain: "domain-01",
			Layer:  1,
		},
	}

	datastores := []DatastoreResourceSpec{
		{
			Name: "ds-redis",
			Kind: "redis",
		},
	}

	queues := []QueueSpec{
		{
			Name:            "queue-001",
			Producer:        "svc-entry",
			Consumer:        "svc-worker",
			BackingResource: "ds-redis",
		},
	}

	bindings := []BindingSpec{
		{
			Kind: BindingKindProduces,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-entry",
			},
			Target: TargetRef{
				Kind: TargetKindLogicalResource,
				Name: "queue-001",
			},
		},
		{
			Kind: BindingKindConsumes,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-worker",
			},
			Target: TargetRef{
				Kind: TargetKindLogicalResource,
				Name: "queue-001",
			},
		},
	}

	components, err := assignComputedComponents(
		services,
		datastores,
		queues,
		bindings,
		[]string{
			"svc-entry",
		},
	)
	if err != nil {
		t.Fatalf(
			"queue-backed Redis should be connected through logical resource: %v",
			err,
		)
	}

	if len(components) != 1 {
		t.Fatalf(
			"components=%d want 1",
			len(components),
		)
	}

	got := make(
		map[TargetRef]struct{},
		len(components[0].Members),
	)

	for _, member := range components[0].Members {
		got[member] = struct{}{}
	}

	for _, want := range []TargetRef{
		{
			Kind: TargetKindActor,
			Name: "svc-entry",
		},
		{
			Kind: TargetKindActor,
			Name: "svc-worker",
		},
		{
			Kind: TargetKindLogicalResource,
			Name: "queue-001",
		},
		{
			Kind: TargetKindResource,
			Name: "ds-redis",
		},
	} {
		if _, ok := got[want]; !ok {
			t.Fatalf(
				"computed component missing member %s:%s",
				want.Kind,
				want.Name,
			)
		}
	}
}
