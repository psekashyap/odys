package worldgen

import (
	"fmt"
	"sort"
)

func buildStructuralBindings(
	services []ServiceSpec,
	edges []EdgeSpec,
	queues []QueueSpec,
	datastores []DatastoreResourceSpec,
	motifs []MotifInstance,
) ([]BindingSpec, error) {
	bindings := make([]BindingSpec, 0)

	actors := make(
		map[string]struct{},
		len(services),
	)
	for _, service := range services {
		actors[service.Name] = struct{}{}
	}

	resources := make(
		map[string]struct{},
		len(datastores),
	)
	for _, resource := range datastores {
		resources[resource.Name] = struct{}{}
	}

	logicalResources := make(
		map[string]struct{},
		len(queues),
	)
	for _, queue := range queues {
		logicalResources[queue.Name] = struct{}{}
	}

	for _, edge := range edges {
		switch edge.Kind {
		case "sync":
			bindings = append(
				bindings,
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
			// Async connectivity is represented through the queue
			// producer/consumer bindings below, never as calls.

		default:
			return nil, fmt.Errorf(
				"edge %s -> %s has unsupported kind %q",
				edge.From,
				edge.To,
				edge.Kind,
			)
		}
	}

	for _, motif := range motifs {
		if motif.Kind != "FrontDoor" {
			continue
		}

		if len(motif.Actors) < 3 {
			return nil, fmt.Errorf(
				"FrontDoor motif %s has %d actors, want at least 3",
				motif.ID,
				len(motif.Actors),
			)
		}

		source := motif.Actors[0]

		for _, target := range motif.Actors[1:] {
			bindings = append(
				bindings,
				BindingSpec{
					Kind: BindingKindBalancesTo,
					Source: TargetRef{
						Kind: TargetKindActor,
						Name: source,
					},
					Target: TargetRef{
						Kind: TargetKindActor,
						Name: target,
					},
				},
			)
		}
	}

	for _, resource := range datastores {
		for _, service := range resource.Services {
			bindings = append(
				bindings,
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

	for _, queue := range queues {
		bindings = append(
			bindings,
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

	for _, binding := range bindings {
		if err := validateBinding(
			binding,
			actors,
			resources,
			logicalResources,
		); err != nil {
			return nil, err
		}
	}

	sort.SliceStable(
		bindings,
		func(i, j int) bool {
			left := bindings[i]
			right := bindings[j]

			leftRank := structuralBindingRank(left.Kind)
			rightRank := structuralBindingRank(right.Kind)

			if leftRank != rightRank {
				return leftRank < rightRank
			}

			if left.Source.Kind != right.Source.Kind {
				return left.Source.Kind < right.Source.Kind
			}

			if left.Source.Name != right.Source.Name {
				return left.Source.Name < right.Source.Name
			}

			if left.Target.Kind != right.Target.Kind {
				return left.Target.Kind < right.Target.Kind
			}

			return left.Target.Name < right.Target.Name
		},
	)

	return bindings, nil
}

func structuralBindingRank(
	kind BindingKind,
) int {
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
