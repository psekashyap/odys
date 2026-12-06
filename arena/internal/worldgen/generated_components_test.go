package worldgen

import (
	"reflect"
	"sort"
	"testing"
)

func TestA06R6bGeneratedComponentsEqualCompleteBindingGraph(
	t *testing.T,
) {
	bundle, err := Generate(
		baseGenerationInput(
			46001,
			"medium_mixed",
		),
	)
	if err != nil {
		t.Fatalf("generate world: %v", err)
	}

	world := bundle.World

	actors := make(
		map[string]struct{},
		len(world.Services),
	)
	resources := make(
		map[string]struct{},
		len(world.Datastores),
	)
	logicalResources := make(
		map[string]struct{},
		len(world.Queues),
	)

	for _, service := range world.Services {
		actors[service.Name] = struct{}{}
	}

	for _, resource := range world.Datastores {
		resources[resource.Name] = struct{}{}
	}

	if world.AsyncTransport != nil {
		switch world.AsyncTransport.Provider {
		case "rabbitmq", "kafka":
			if world.AsyncTransport.ResourceName == "" {
				t.Fatal(
					"physical async transport has empty resource name",
				)
			}

			resources[world.AsyncTransport.ResourceName] = struct{}{}

		case "redis_streams":
			// Redis Streams continues to use datastore-backed
			// physical queue resources.

		default:
			t.Fatalf(
				"unsupported async provider %q",
				world.AsyncTransport.Provider,
			)
		}
	}

	for _, queue := range world.Queues {
		logicalResources[queue.Name] = struct{}{}
	}

	realizationEdges := make(
		[]componentConnectivityEdge,
		0,
		len(world.Queues),
	)

	for _, queue := range world.Queues {
		physicalResource := queue.BackingResource

		if world.AsyncTransport != nil {
			switch world.AsyncTransport.Provider {
			case "redis_streams":
				// Redis Streams remains datastore-backed.

			case "rabbitmq", "kafka":
				if queue.BackingResource != "" {
					t.Fatalf(
						"queue %q retained datastore backing %q for provider %q",
						queue.Name,
						queue.BackingResource,
						world.AsyncTransport.Provider,
					)
				}

				physicalResource =
					world.AsyncTransport.ResourceName

			default:
				t.Fatalf(
					"unsupported async provider %q",
					world.AsyncTransport.Provider,
				)
			}
		}

		if physicalResource == "" {
			t.Fatalf(
				"queue %q has empty physical resource",
				queue.Name,
			)
		}

		realizationEdges = append(
			realizationEdges,
			componentConnectivityEdge{
				Source: TargetRef{
					Kind: TargetKindLogicalResource,
					Name: queue.Name,
				},
				Target: TargetRef{
					Kind: TargetKindResource,
					Name: physicalResource,
				},
			},
		)
	}

	wantComponents, err := computeComponents(
		actors,
		resources,
		logicalResources,
		world.Bindings,
		world.EntryServices,
		realizationEdges...,
	)
	if err != nil {
		t.Fatalf(
			"independent component recomputation: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		world.Components,
		wantComponents,
	) {
		t.Fatalf(
			"persisted components are not derived from complete binding graph\ngot:  %#v\nwant: %#v",
			world.Components,
			wantComponents,
		)
	}

	actorComponent := make(map[string]string)

	for _, component := range wantComponents {
		for _, member := range component.Members {
			if member.Kind != TargetKindActor {
				continue
			}

			if existing, duplicate := actorComponent[member.Name]; duplicate {
				t.Fatalf(
					"actor %q belongs to components %q and %q",
					member.Name,
					existing,
					component.ID,
				)
			}

			actorComponent[member.Name] = component.ID
		}
	}

	for _, service := range world.Services {
		want, ok := actorComponent[service.Name]
		if !ok {
			t.Fatalf(
				"service %q is absent from computed components",
				service.Name,
			)
		}

		if service.Component != want {
			t.Fatalf(
				"service %q persisted component=%q want computed %q",
				service.Name,
				service.Component,
				want,
			)
		}
	}

	// World.EntryServices remains the backend application-domain roots.
	// FrontDoor remains the separate traffic ingress contract.
	for _, trafficEntry := range world.Traffic.EntryServices {
		if trafficEntry == "" {
			t.Fatal("traffic contains empty entry actor")
		}

		for _, backendEntry := range world.EntryServices {
			if trafficEntry == backendEntry {
				t.Fatalf(
					"traffic FrontDoor %q leaked into backend entry_services",
					trafficEntry,
				)
			}
		}
	}

	componentEntries := make([]string, 0)
	for _, component := range world.Components {
		componentEntries = append(
			componentEntries,
			component.EntryServices...,
		)
	}

	sort.Strings(componentEntries)

	wantEntries := append(
		[]string(nil),
		world.EntryServices...,
	)
	sort.Strings(wantEntries)

	if !reflect.DeepEqual(
		componentEntries,
		wantEntries,
	) {
		t.Fatalf(
			"component entries=%v want backend entry_services=%v",
			componentEntries,
			wantEntries,
		)
	}

	// medium_mixed has two ServiceDomains, but FrontDoor balances across
	// their backend roots. Therefore the complete heterogeneous graph
	// should legitimately collapse them into one persisted Component.
	if len(world.ServiceDomains) != 3 {
		t.Fatalf(
			"service domains=%d want ingress + two backend domains",
			len(world.ServiceDomains),
		)
	}

	if len(world.Components) != 1 {
		t.Fatalf(
			"complete heterogeneous components=%d want 1",
			len(world.Components),
		)
	}
}
