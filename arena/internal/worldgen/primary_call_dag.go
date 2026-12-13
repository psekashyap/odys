package worldgen

import (
	"fmt"
	"sort"
)

func validatePrimaryCallDAG(
	services []ServiceSpec,
	bindings []BindingSpec,
) error {
	serviceByName := make(
		map[string]ServiceSpec,
		len(services),
	)

	for _, service := range services {
		if service.Name == "" {
			return fmt.Errorf(
				"primary call DAG contains service with empty name",
			)
		}

		if _, duplicate := serviceByName[service.Name]; duplicate {
			return fmt.Errorf(
				"primary call DAG contains duplicate service %q",
				service.Name,
			)
		}

		serviceByName[service.Name] = service
	}

	adjacency := make(map[string][]string, len(services))

	type primaryEdge struct {
		kind   BindingKind
		source ServiceSpec
		target ServiceSpec
	}

	primaryEdges := make([]primaryEdge, 0)

	for _, binding := range bindings {
		if binding.Kind != BindingKindCalls &&
			binding.Kind != BindingKindBalancesTo {
			continue
		}

		if binding.Source.Kind != TargetKindActor ||
			binding.Target.Kind != TargetKindActor {
			return fmt.Errorf(
				"primary binding %s must connect actors: %s:%s -> %s:%s",
				binding.Kind,
				binding.Source.Kind,
				binding.Source.Name,
				binding.Target.Kind,
				binding.Target.Name,
			)
		}

		source, ok := serviceByName[binding.Source.Name]
		if !ok {
			return fmt.Errorf(
				"primary binding %s references unknown source actor %q",
				binding.Kind,
				binding.Source.Name,
			)
		}

		target, ok := serviceByName[binding.Target.Name]
		if !ok {
			return fmt.Errorf(
				"primary binding %s references unknown target actor %q",
				binding.Kind,
				binding.Target.Name,
			)
		}

		if source.Name == target.Name {
			return fmt.Errorf(
				"primary call DAG self-edge %q -> %q",
				source.Name,
				target.Name,
			)
		}

		adjacency[source.Name] = append(
			adjacency[source.Name],
			target.Name,
		)

		primaryEdges = append(
			primaryEdges,
			primaryEdge{
				kind:   binding.Kind,
				source: source,
				target: target,
			},
		)
	}

	for actor := range adjacency {
		sort.Strings(adjacency[actor])
	}

	actors := make([]string, 0, len(serviceByName))
	for actor := range serviceByName {
		actors = append(actors, actor)
	}
	sort.Strings(actors)

	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)

	state := make(map[string]int, len(serviceByName))

	var visit func(string) error
	visit = func(actor string) error {
		switch state[actor] {
		case visiting:
			return fmt.Errorf(
				"primary call DAG cycle detected at actor %q",
				actor,
			)
		case visited:
			return nil
		}

		state[actor] = visiting

		for _, next := range adjacency[actor] {
			if err := visit(next); err != nil {
				return err
			}
		}

		state[actor] = visited
		return nil
	}

	for _, actor := range actors {
		if err := visit(actor); err != nil {
			return err
		}
	}

	for _, edge := range primaryEdges {
		switch edge.kind {
		case BindingKindCalls:
			if edge.source.Layer >= edge.target.Layer {
				return fmt.Errorf(
					"primary call violates layer ordering: %q layer=%d -> %q layer=%d",
					edge.source.Name,
					edge.source.Layer,
					edge.target.Name,
					edge.target.Layer,
				)
			}

		case BindingKindBalancesTo:
			sourceRank := edge.source.Layer
			if edge.source.Role == "front_door" &&
				edge.source.Domain == "domain-ingress" {
				sourceRank = -1
			}

			if sourceRank >= edge.target.Layer {
				return fmt.Errorf(
					"primary balance violates layer ordering: %q rank=%d -> %q layer=%d",
					edge.source.Name,
					sourceRank,
					edge.target.Name,
					edge.target.Layer,
				)
			}
		}
	}

	return nil
}
