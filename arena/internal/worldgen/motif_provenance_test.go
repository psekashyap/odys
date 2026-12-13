package worldgen

import "testing"

func TestA05R3EveryGeneratedObjectHasMotifProvenance(
	t *testing.T,
) {
	bundle, err := Generate(
		baseGenerationInput(
			41001,
			"small_sparse",
		),
	)
	if err != nil {
		t.Fatalf("generate world: %v", err)
	}

	actorRefs := map[string]int{}
	resourceRefs := map[string]int{}

	knownActors := map[string]bool{}
	knownResources := map[string]bool{}

	for _, service := range bundle.World.Services {
		knownActors[service.Name] = true
	}

	for _, queue := range bundle.World.Queues {
		knownResources[queue.Name] = true
	}

	for _, datastore := range bundle.World.Datastores {
		knownResources[datastore.Name] = true
	}

	for _, motif := range bundle.World.MotifInstances {
		for _, actor := range motif.Actors {
			if !knownActors[actor] {
				t.Fatalf(
					"%s references unknown actor %q",
					motif.ID,
					actor,
				)
			}
			actorRefs[actor]++
		}

		for _, resource := range motif.Resources {
			if !knownResources[resource] {
				t.Fatalf(
					"%s references unknown resource %q",
					motif.ID,
					resource,
				)
			}
			resourceRefs[resource]++
		}
	}

	for actor := range knownActors {
		if actorRefs[actor] == 0 {
			t.Fatalf(
				"actor %q has no motif provenance",
				actor,
			)
		}
	}

	for resource := range knownResources {
		if resourceRefs[resource] == 0 {
			t.Fatalf(
				"resource %q has no motif provenance",
				resource,
			)
		}
	}
}
