package worldgen

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

func generateFrontDoorTestWorld(t *testing.T) Bundle {
	t.Helper()

	bundle, err := Generate(GenerationInput{
		Seed:                    41001,
		Regime:                  "small_sparse",
		GeneratorSHA:            "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		WorldSchemaVersion:      "v1",
		GenerationConfigVersion: "v4",
		LoadProfile:             testLoadProfile,
	})
	if err != nil {
		t.Fatalf("generate world: %v", err)
	}

	return bundle
}

func TestA05GeneratedWorldHasDistinctFrontDoorTopology(t *testing.T) {
	bundle := generateFrontDoorTestWorld(t)
	world := bundle.World

	serviceByName := make(map[string]ServiceSpec, len(world.Services))
	for _, service := range world.Services {
		serviceByName[service.Name] = service
	}

	t.Run("exactly one distinct front door actor", func(t *testing.T) {
		var frontDoors []ServiceSpec

		for _, service := range world.Services {
			if service.Role == "front_door" {
				frontDoors = append(frontDoors, service)
			}
		}

		if len(frontDoors) != 1 {
			t.Fatalf(
				"front door actors=%d want 1",
				len(frontDoors),
			)
		}

		frontDoor := frontDoors[0]

		if frontDoor.Name != "svc-000" {
			t.Fatalf(
				"front door name=%q want svc-000",
				frontDoor.Name,
			)
		}

		if frontDoor.Domain != "domain-ingress" {
			t.Fatalf(
				"front door domain=%q want domain-ingress",
				frontDoor.Domain,
			)
		}
		if frontDoor.Component == "" {
			t.Fatalf(
				"front door %q has no computed heterogeneous component",
				frontDoor.Name,
			)
		}

		for _, entry := range world.EntryServices {
			if entry == frontDoor.Name {
				t.Fatal(
					"front door leaked into backend domain entry_services",
				)
			}
		}
	})

	t.Run("traffic enters only through front door", func(t *testing.T) {
		want := []string{"svc-000"}

		if !reflect.DeepEqual(world.Traffic.EntryServices, want) {
			t.Fatalf(
				"traffic entry_services=%v want %v",
				world.Traffic.EntryServices,
				want,
			)
		}
	})

	t.Run("backend domain entries remain backend roots", func(t *testing.T) {
		if len(world.EntryServices) == 0 {
			t.Fatal("world has no backend component entries")
		}

		for _, entry := range world.EntryServices {
			service, ok := serviceByName[entry]
			if !ok {
				t.Fatalf(
					"backend entry %q does not resolve",
					entry,
				)
			}

			if service.Role != "entry" {
				t.Fatalf(
					"backend entry %q role=%q want entry",
					entry,
					service.Role,
				)
			}
		}
	})

	t.Run("front door config routes to distinct backend actors only", func(t *testing.T) {
		raw, ok := bundle.Files["configs/svc-000.yaml"]
		if !ok {
			t.Fatal("front door config configs/svc-000.yaml missing")
		}

		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("load front door config: %v", err)
		}

		if cfg.Service.Role != "front_door" {
			t.Fatalf(
				"front door config role=%q want front_door",
				cfg.Service.Role,
			)
		}

		if len(cfg.Endpoints) != 1 {
			t.Fatalf(
				"front door endpoints=%d want 1",
				len(cfg.Endpoints),
			)
		}

		ep := cfg.Endpoints[0]

		if len(ep.Calls) != 0 {
			t.Fatalf(
				"front door ordinary calls=%d want 0",
				len(ep.Calls),
			)
		}

		if ep.Routing.Policy != "round_robin" {
			t.Fatalf(
				"routing policy=%q want round_robin",
				ep.Routing.Policy,
			)
		}

		if len(ep.Routing.Targets) < 2 {
			t.Fatalf(
				"routing targets=%d want at least 2",
				len(ep.Routing.Targets),
			)
		}

		seen := map[string]struct{}{}

		for _, target := range ep.Routing.Targets {
			if target == "svc-000" {
				t.Fatal("front door routes to itself")
			}

			service, exists := serviceByName[target]
			if !exists {
				t.Fatalf(
					"routing target %q is not a backend service",
					target,
				)
			}

			if service.Role == "front_door" {
				t.Fatalf(
					"routing target %q is another front door",
					target,
				)
			}

			if _, duplicate := seen[target]; duplicate {
				t.Fatalf(
					"duplicate routing target %q",
					target,
				)
			}

			seen[target] = struct{}{}
		}
	})

	t.Run("front door motif matches routing provenance", func(t *testing.T) {
		raw, ok := bundle.Files["configs/svc-000.yaml"]
		if !ok {
			t.Fatal("front door config missing")
		}

		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("load front door config: %v", err)
		}

		wantActors := append(
			[]string{"svc-000"},
			cfg.Endpoints[0].Routing.Targets...,
		)

		var found []MotifInstance
		for _, motif := range world.MotifInstances {
			if motif.Kind == "FrontDoor" {
				found = append(found, motif)
			}
		}

		if len(found) != 1 {
			t.Fatalf(
				"FrontDoor motifs=%d want 1",
				len(found),
			)
		}

		if !reflect.DeepEqual(found[0].Actors, wantActors) {
			t.Fatalf(
				"FrontDoor motif actors=%v want %v",
				found[0].Actors,
				wantActors,
			)
		}

		if len(found[0].Resources) != 0 {
			t.Fatalf(
				"FrontDoor motif resources=%v want none",
				found[0].Resources,
			)
		}
	})

	t.Run("route slot truth is separate and ordered", func(t *testing.T) {
		raw, ok := bundle.Files["configs/svc-000.yaml"]
		if !ok {
			t.Fatal("front door config missing")
		}

		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("load front door config: %v", err)
		}

		service, ok := serviceByName["svc-000"]
		if !ok {
			t.Fatal("front door service missing")
		}

		if len(service.Slots.Calls) != 0 {
			t.Fatalf(
				"front door call slots=%v want none",
				service.Slots.Calls,
			)
		}

		if len(service.Slots.Routes) != 1 {
			t.Fatalf(
				"front door route slots=%d want 1",
				len(service.Slots.Routes),
			)
		}

		route := service.Slots.Routes[0]

		if route.Slot != "r0" {
			t.Fatalf(
				"front door route slot=%q want r0",
				route.Slot,
			)
		}

		if !reflect.DeepEqual(
			route.Targets,
			cfg.Endpoints[0].Routing.Targets,
		) {
			t.Fatalf(
				"route slot targets=%v config targets=%v",
				route.Targets,
				cfg.Endpoints[0].Routing.Targets,
			)
		}
	})

	t.Run("service counts include front door", func(t *testing.T) {
		if world.ServiceCount != len(world.Services) {
			t.Fatalf(
				"world service_count=%d len(services)=%d",
				world.ServiceCount,
				len(world.Services),
			)
		}

		raw := bundle.Files["observation_template.json"]

		var observation ObservationManifestTemplate
		if err := json.Unmarshal(raw, &observation); err != nil {
			t.Fatalf(
				"decode observation template: %v",
				err,
			)
		}

		if observation.ServiceCount != len(world.Services) {
			t.Fatalf(
				"observation service_count=%d len(services)=%d",
				observation.ServiceCount,
				len(world.Services),
			)
		}
	})
}
