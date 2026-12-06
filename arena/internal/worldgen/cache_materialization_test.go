package worldgen

import "testing"

func TestR40CacheAsideMaterializesExplicitRuntimeBinding(
	t *testing.T,
) {
	input := GenerationInput{
		Seed:                    47001,
		Regime:                  "small_sparse",
		GeneratorSHA:            "r40-cache-materialization",
		WorldSchemaVersion:      "v1",
		GenerationConfigVersion: "v4",
		LoadProfile:             testLoadProfile,
	}

	bundle, err := Generate(input)
	if err != nil {
		t.Fatalf(
			"generate: %v",
			err,
		)
	}

	world := bundle.World

	var cacheMotif *MotifInstance

	for i := range world.MotifInstances {
		if world.MotifInstances[i].Kind != "CacheAside" {
			continue
		}

		if cacheMotif != nil {
			t.Fatal(
				"multiple CacheAside motifs generated",
			)
		}

		cacheMotif = &world.MotifInstances[i]
	}

	if cacheMotif == nil {
		t.Fatal(
			"CacheAside motif missing",
		)
	}

	if len(cacheMotif.Actors) != 2 ||
		len(cacheMotif.Resources) != 1 {
		t.Fatalf(
			"invalid CacheAside motif: %#v",
			cacheMotif,
		)
	}

	cacheActor := cacheMotif.Actors[0]
	originActor := cacheMotif.Actors[1]
	cacheResource := cacheMotif.Resources[0]

	serviceIndex := -1

	for i := range world.Services {
		if world.Services[i].Name == cacheActor {
			serviceIndex = i
			break
		}
	}

	if serviceIndex < 0 {
		t.Fatalf(
			"cache actor %q missing",
			cacheActor,
		)
	}

	datastoreByName := make(
		map[string]DatastoreResourceSpec,
		len(world.Datastores),
	)

	for _, resource := range world.Datastores {
		datastoreByName[resource.Name] =
			resource
	}

	cfg := buildServiceConfig(
		input,
		world,
		serviceIndex,
		datastoreByName,
	)

	if len(cfg.Endpoints) != 1 {
		t.Fatalf(
			"endpoints=%d, want 1",
			len(cfg.Endpoints),
		)
	}

	ep := cfg.Endpoints[0]

	if ep.Cache == nil {
		t.Fatal(
			"CacheAside did not materialize CacheConfig",
		)
	}

	if ep.Cache.Datastore != cacheResource {
		t.Fatalf(
			"cache datastore=%q, want %q",
			ep.Cache.Datastore,
			cacheResource,
		)
	}

	if ep.Cache.Origin != originActor {
		t.Fatalf(
			"cache origin=%q, want %q",
			ep.Cache.Origin,
			originActor,
		)
	}

	originCalls := 0

	for _, call := range ep.Calls {
		if call.Kind == "sync" &&
			call.Target == originActor {
			originCalls++
		}
	}

	if originCalls != 1 {
		t.Fatalf(
			"sync origin calls=%d, want 1",
			originCalls,
		)
	}

	cacheGets := 0

	for _, op := range ep.Datastore {
		if op.Ref == cacheResource &&
			op.Op == "get" {
			cacheGets++
		}
	}

	if cacheGets != 1 {
		t.Fatalf(
			"cache Redis GETs=%d, want 1",
			cacheGets,
		)
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf(
			"materialized config invalid: %v",
			err,
		)
	}
}
