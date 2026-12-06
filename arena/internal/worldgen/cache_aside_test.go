package worldgen

import "testing"

func TestR40SmallSparseGeneratesExplicitCacheAsideMotif(
	t *testing.T,
) {
	bundle, err := Generate(
		GenerationInput{
			Seed:                    47001,
			Regime:                  "small_sparse",
			GeneratorSHA:            "e7ee68c7f5162c44fa691cdfaf7223c88be1b006",
			WorldSchemaVersion:      "v1",
			GenerationConfigVersion: "v4",
			LoadProfile:             testLoadProfile,
		},
	)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	world := bundle.World

	services := make(
		map[string]ServiceSpec,
		len(world.Services),
	)
	for _, service := range world.Services {
		services[service.Name] = service
	}

	datastores := make(
		map[string]DatastoreResourceSpec,
		len(world.Datastores),
	)
	for _, resource := range world.Datastores {
		datastores[resource.Name] = resource
	}

	var found []MotifInstance

	for _, motif := range world.MotifInstances {
		if motif.Kind == "CacheAside" {
			found = append(found, motif)
		}
	}

	if len(found) == 0 {
		t.Fatal(
			"small_sparse world has no CacheAside motif",
		)
	}

	for _, motif := range found {
		if len(motif.Actors) != 2 {
			t.Fatalf(
				"CacheAside %s actors=%v, want [cache_actor origin_actor]",
				motif.ID,
				motif.Actors,
			)
		}

		if len(motif.Resources) != 1 {
			t.Fatalf(
				"CacheAside %s resources=%v, want one Redis resource",
				motif.ID,
				motif.Resources,
			)
		}

		cacheActor := motif.Actors[0]
		originActor := motif.Actors[1]
		resourceName := motif.Resources[0]

		cacheService, ok := services[cacheActor]
		if !ok {
			t.Fatalf(
				"CacheAside %s cache actor %q does not exist",
				motif.ID,
				cacheActor,
			)
		}

		if _, ok := services[originActor]; !ok {
			t.Fatalf(
				"CacheAside %s origin actor %q does not exist",
				motif.ID,
				originActor,
			)
		}

		resource, ok := datastores[resourceName]
		if !ok {
			t.Fatalf(
				"CacheAside %s resource %q does not exist",
				motif.ID,
				resourceName,
			)
		}

		if resource.Kind != "redis" {
			t.Fatalf(
				"CacheAside %s resource %q kind=%q, want redis",
				motif.ID,
				resourceName,
				resource.Kind,
			)
		}

		ownsResource := false
		for _, ref := range cacheService.Datastores {
			if ref == resourceName {
				ownsResource = true
				break
			}
		}

		if !ownsResource {
			t.Fatalf(
				"CacheAside %s actor %q does not read resource %q",
				motif.ID,
				cacheActor,
				resourceName,
			)
		}

		hasOriginEdge := false
		for _, edge := range world.Edges {
			if edge.Kind == "sync" &&
				edge.From == cacheActor &&
				edge.To == originActor {
				hasOriginEdge = true
				break
			}
		}

		if !hasOriginEdge {
			t.Fatalf(
				"CacheAside %s has no sync origin edge %s -> %s",
				motif.ID,
				cacheActor,
				originActor,
			)
		}
	}
}
