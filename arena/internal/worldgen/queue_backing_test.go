package worldgen

import (
	"reflect"
	"testing"
)

func TestA06R7aQueuesReferenceOneDeterministicPhysicalRedis(
	t *testing.T,
) {
	firstInput := baseGenerationInput(
		46000,
		"medium_mixed",
	)

	firstInput.RequestedAsyncProvider =
		"redis_streams"

	firstInput, first := d6FirstGenerated(t, firstInput, nil)

	secondInput := baseGenerationInput(
		firstInput.Seed,
		"medium_mixed",
	)

	secondInput.RequestedAsyncProvider =
		"redis_streams"

	second, err := Generate(secondInput)
	if err != nil {
		t.Fatalf("generate second world: %v", err)
	}

	if len(first.World.Queues) == 0 {
		t.Fatal("test world contains no logical queues")
	}

	if !reflect.DeepEqual(
		first.World.Queues,
		second.World.Queues,
	) {
		t.Fatal(
			"same seed produced different queue backing assignments",
		)
	}

	datastoreByName := make(
		map[string]DatastoreResourceSpec,
		len(first.World.Datastores),
	)

	for _, resource := range first.World.Datastores {
		datastoreByName[resource.Name] = resource
	}

	backing := ""

	for _, queue := range first.World.Queues {
		if queue.BackingResource == "" {
			t.Fatalf(
				"queue %q has empty physical backing resource",
				queue.Name,
			)
		}

		resource, ok := datastoreByName[queue.BackingResource]
		if !ok {
			t.Fatalf(
				"queue %q backing resource %q does not exist",
				queue.Name,
				queue.BackingResource,
			)
		}

		if resource.Kind != "redis" {
			t.Fatalf(
				"queue %q backing resource %q kind=%q want redis",
				queue.Name,
				queue.BackingResource,
				resource.Kind,
			)
		}

		if backing == "" {
			backing = queue.BackingResource
			continue
		}

		if queue.BackingResource != backing {
			t.Fatalf(
				"queue %q backing=%q want shared Day4A Redis %q",
				queue.Name,
				queue.BackingResource,
				backing,
			)
		}
	}

	if backing == "" {
		t.Fatal("no Redis backing resource resolved")
	}
}
