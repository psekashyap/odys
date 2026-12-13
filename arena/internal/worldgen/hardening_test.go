package worldgen

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

func TestGate01FanoutDrawDeterministicAndBounded(t *testing.T) {
	first := rand.New(rand.NewSource(47001))
	second := rand.New(rand.NewSource(47001))

	for max := 0; max <= 12; max++ {
		for i := 0; i < 128; i++ {
			gotA := drawFanout(first, 2.2, max)
			gotB := drawFanout(second, 2.2, max)

			if gotA != gotB {
				t.Fatalf(
					"same PRNG state produced different fanout: %d vs %d",
					gotA,
					gotB,
				)
			}

			if max == 0 {
				if gotA != 0 {
					t.Fatalf(
						"max=0 fanout=%d want=0",
						gotA,
					)
				}
				continue
			}

			if gotA < 1 || gotA > max {
				t.Fatalf(
					"fanout=%d outside required range 1..%d",
					gotA,
					max,
				)
			}
		}
	}
}

func TestGate01DifferentSeedsChangeTopologyNotJustProvenance(t *testing.T) {
	unique := make(map[string]struct{})

	for seed := int64(47100); seed < 47108; seed++ {
		bundle, err := Generate(
			baseGenerationInput(seed, "small_sparse"),
		)
		if err != nil {
			t.Fatalf("seed=%d generate: %v", seed, err)
		}

		raw, err := json.Marshal(
			topologyOnlyProjection(bundle.World),
		)
		if err != nil {
			t.Fatalf(
				"seed=%d marshal topology projection: %v",
				seed,
				err,
			)
		}

		sum := sha256.Sum256(raw)
		unique[fmt.Sprintf("%x", sum[:])] = struct{}{}
	}

	if len(unique) < 4 {
		t.Fatalf(
			"8 different seeds produced only %d unique topology fingerprints; want >=4",
			len(unique),
		)
	}
}

func TestGate01GeneratedSlotTruthExactlyMatchesDay3Assignments(t *testing.T) {
	bundle, err := Generate(
		baseGenerationInput(47201, "small_sparse"),
	)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	services := make(map[string]ServiceSpec, len(bundle.World.Services))
	for _, service := range bundle.World.Services {
		services[service.Name] = service
	}

	for path, raw := range bundle.Files {
		if !strings.HasPrefix(path, "configs/") ||
			!strings.HasSuffix(path, ".yaml") {
			continue
		}

		cfg, err := config.Load(strings.NewReader(string(raw)))
		if err != nil {
			t.Fatalf(
				"load generated config %q: %v",
				path,
				err,
			)
		}

		service, ok := services[cfg.Service.Name]
		if !ok {
			t.Fatalf(
				"config %q names unknown service %q",
				path,
				cfg.Service.Name,
			)
		}

		truth := config.AssignSlots(cfg).GroundTruth()

		want := ServiceSlotMap{
			Calls:      testSortedBindings(truth.Calls),
			Routes:     testSortedRouteBindings(truth.Routes),
			Queues:     testSortedBindings(truth.Queues),
			Datastores: testSortedBindings(truth.Datastores),
		}

		if !reflect.DeepEqual(service.Slots, want) {
			t.Fatalf(
				"service %s slot truth mismatch:\ngot  %#v\nwant %#v",
				service.Name,
				service.Slots,
				want,
			)
		}
	}
}

func TestGate01GeneratorSourceHasNoHiddenRandomOrRuntimeInputs(t *testing.T) {
	raw, err := os.ReadFile("generator.go")
	if err != nil {
		t.Fatalf("read generator.go: %v", err)
	}

	source := string(raw)

	forbidden := []string{
		`"crypto/rand"`,
		"time.Now(",
		"os.Getenv(",
		"os.LookupEnv(",
		"uuid.New(",
		"uuid.NewString(",
		"rand.Seed(",
	}

	for _, needle := range forbidden {
		if strings.Contains(source, needle) {
			t.Fatalf(
				"generator source contains forbidden runtime/random source %q",
				needle,
			)
		}
	}

	if got := strings.Count(
		source,
		"rand.New(rand.NewSource(input.Seed))",
	); got != 1 {
		t.Fatalf(
			"generator-owned seeded PRNG construction count=%d want=1",
			got,
		)
	}
}

type topologyOnlyService struct {
	Name       string
	Role       string
	Component  string
	Layer      int
	Datastores []string
}

type topologyOnlyWorld struct {
	ServiceCount  int
	Components    []ComponentSpec
	EntryServices []string
	Services      []topologyOnlyService
	Edges         []EdgeSpec
	Queues        []QueueSpec
	Datastores    []DatastoreResourceSpec
}

func topologyOnlyProjection(
	world WorldSpec,
) topologyOnlyWorld {
	services := make(
		[]topologyOnlyService,
		0,
		len(world.Services),
	)

	for _, service := range world.Services {
		services = append(
			services,
			topologyOnlyService{
				Name:       service.Name,
				Role:       service.Role,
				Component:  service.Component,
				Layer:      service.Layer,
				Datastores: service.Datastores,
			},
		)
	}

	return topologyOnlyWorld{
		ServiceCount:  world.ServiceCount,
		Components:    world.Components,
		EntryServices: world.EntryServices,
		Services:      services,
		Edges:         world.Edges,
		Queues:        world.Queues,
		Datastores:    world.Datastores,
	}
}

func testSortedRouteBindings(
	values map[string][]string,
) []RouteSlotBinding {
	slots := make([]string, 0, len(values))
	for slot := range values {
		slots = append(slots, slot)
	}

	for i := 0; i < len(slots); i++ {
		for j := i + 1; j < len(slots); j++ {
			if slots[j] < slots[i] {
				slots[i], slots[j] = slots[j], slots[i]
			}
		}
	}

	result := make([]RouteSlotBinding, 0, len(slots))
	for _, slot := range slots {
		result = append(
			result,
			RouteSlotBinding{
				Slot: slot,
				Targets: append(
					[]string(nil),
					values[slot]...,
				),
			},
		)
	}

	return result
}

func testSortedBindings(
	values map[string]string,
) []SlotBinding {
	// Production ordering is part of the serialized contract. Build expected
	// truth independently from the config package's returned maps.
	slots := make([]string, 0, len(values))
	for slot := range values {
		slots = append(slots, slot)
	}

	for i := 0; i < len(slots); i++ {
		for j := i + 1; j < len(slots); j++ {
			if slots[j] < slots[i] {
				slots[i], slots[j] = slots[j], slots[i]
			}
		}
	}

	result := make([]SlotBinding, 0, len(slots))
	for _, slot := range slots {
		result = append(
			result,
			SlotBinding{
				Slot:   slot,
				Target: values[slot],
			},
		)
	}

	return result
}
