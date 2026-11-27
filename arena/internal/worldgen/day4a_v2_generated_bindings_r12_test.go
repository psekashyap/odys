package worldgen

import (
	"fmt"
	"reflect"
	"testing"
)

func TestA06R4GeneratedBindingsExactlyProjectCurrentTopology(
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

	world := bundle.World

	actors := make(map[string]struct{}, len(world.Services))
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

	for _, queue := range world.Queues {
		logicalResources[queue.Name] = struct{}{}
	}

	expected := make([]BindingSpec, 0)

	// Only synchronous edges are actor-to-actor calls.
	for _, edge := range world.Edges {
		switch edge.Kind {
		case "sync":
			expected = append(
				expected,
				BindingSpec{
					Kind: BindingKindCalls,
					Source: TargetRef{
						Kind: TargetKindActor,
						Name: edge.From,
					},
					Target: TargetRef{
						Kind: TargetKindActor,
						Name: edge.To,
					},
				},
			)

		case "async":
			// Async transport is represented below through the
			// queue's produces/consumes bindings. It must not
			// also become a calls relation.
		default:
			t.Fatalf(
				"unexpected edge kind %q",
				edge.Kind,
			)
		}
	}

	// FrontDoor balancing is structural connectivity.
	// Round-robin target order remains in the route-slot contract.
	for _, service := range world.Services {
		if service.Role != "front_door" {
			continue
		}

		for _, route := range service.Slots.Routes {
			for _, target := range route.Targets {
				expected = append(
					expected,
					BindingSpec{
						Kind: BindingKindBalancesTo,
						Source: TargetRef{
							Kind: TargetKindActor,
							Name: service.Name,
						},
						Target: TargetRef{
							Kind: TargetKindActor,
							Name: target,
						},
					},
				)
			}
		}
	}

	// Existing datastore operations are query/get only, therefore reads.
	for _, resource := range world.Datastores {
		for _, service := range resource.Services {
			expected = append(
				expected,
				BindingSpec{
					Kind: BindingKindReads,
					Source: TargetRef{
						Kind: TargetKindActor,
						Name: service,
					},
					Target: TargetRef{
						Kind: TargetKindResource,
						Name: resource.Name,
					},
				},
			)
		}
	}

	// Queue identity is a logical resource backed by Redis Streams.
	for _, queue := range world.Queues {
		expected = append(
			expected,
			BindingSpec{
				Kind: BindingKindProduces,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: queue.Producer,
				},
				Target: TargetRef{
					Kind: TargetKindLogicalResource,
					Name: queue.Name,
				},
			},
			BindingSpec{
				Kind: BindingKindConsumes,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: queue.Consumer,
				},
				Target: TargetRef{
					Kind: TargetKindLogicalResource,
					Name: queue.Name,
				},
			},
		)
	}

	for _, binding := range world.Bindings {
		if err := validateBinding(
			binding,
			actors,
			resources,
			logicalResources,
		); err != nil {
			t.Fatalf(
				"generated invalid binding %#v: %v",
				binding,
				err,
			)
		}

		switch binding.Kind {
		case BindingKindWrites:
			t.Fatalf(
				"current read-only datastore topology emitted writes binding %#v",
				binding,
			)

		case BindingKindRoutesTo:
			t.Fatalf(
				"FrontDoor balancing incorrectly emitted routes_to %#v",
				binding,
			)
		}
	}

	if !reflect.DeepEqual(
		bindingMultiset(world.Bindings),
		bindingMultiset(expected),
	) {
		t.Fatalf(
			"generated bindings do not exactly project current topology\ngot:  %v\nwant: %v",
			bindingMultiset(world.Bindings),
			bindingMultiset(expected),
		)
	}

	assertCanonicalBindingOrder(
		t,
		world.Bindings,
	)
}

func bindingMultiset(
	bindings []BindingSpec,
) map[string]int {
	result := make(map[string]int, len(bindings))

	for _, binding := range bindings {
		key := fmt.Sprintf(
			"%s|%s:%s|%s:%s",
			binding.Kind,
			binding.Source.Kind,
			binding.Source.Name,
			binding.Target.Kind,
			binding.Target.Name,
		)

		result[key]++
	}

	return result
}

func assertCanonicalBindingOrder(
	t *testing.T,
	bindings []BindingSpec,
) {
	t.Helper()

	for i := 1; i < len(bindings); i++ {
		if compareBindingOrder(
			bindings[i-1],
			bindings[i],
		) > 0 {
			t.Fatalf(
				"bindings are not canonical at index %d: %#v before %#v",
				i,
				bindings[i-1],
				bindings[i],
			)
		}
	}
}

func compareBindingOrder(
	left BindingSpec,
	right BindingSpec,
) int {
	leftRank := bindingKindRank(left.Kind)
	rightRank := bindingKindRank(right.Kind)

	if leftRank < rightRank {
		return -1
	}
	if leftRank > rightRank {
		return 1
	}

	leftKey := fmt.Sprintf(
		"%s\x00%s\x00%s\x00%s",
		left.Source.Kind,
		left.Source.Name,
		left.Target.Kind,
		left.Target.Name,
	)

	rightKey := fmt.Sprintf(
		"%s\x00%s\x00%s\x00%s",
		right.Source.Kind,
		right.Source.Name,
		right.Target.Kind,
		right.Target.Name,
	)

	switch {
	case leftKey < rightKey:
		return -1
	case leftKey > rightKey:
		return 1
	default:
		return 0
	}
}

func bindingKindRank(kind BindingKind) int {
	switch kind {
	case BindingKindCalls:
		return 0
	case BindingKindBalancesTo:
		return 1
	case BindingKindRoutesTo:
		return 2
	case BindingKindReads:
		return 3
	case BindingKindWrites:
		return 4
	case BindingKindProduces:
		return 5
	case BindingKindConsumes:
		return 6
	default:
		return 100
	}
}
