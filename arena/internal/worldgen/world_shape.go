package worldgen

import "fmt"

// Deployable shape shared by Generate and the execution-feasibility model:
// both must see exactly the same front door and cache-aside policy, so they
// are built by the same functions.

const frontDoorName = "svc-000"

func newFrontDoorService() ServiceSpec {
	return ServiceSpec{
		Name:            frontDoorName,
		Role:            "front_door",
		Component:       "",
		Domain:          "domain-ingress",
		Layer:           0,
		Work:            WorkloadProfile{CPUMilliseconds: 1, AllocKiB: 1},
		MaxConcurrent:   64,
		ShedLoadAbove:   0.85,
		GracefulDegrade: true,
		Datastores:      []string{},
		Slots: ServiceSlotMap{
			Calls:      []SlotBinding{},
			Routes:     []RouteSlotBinding{},
			Queues:     []SlotBinding{},
			Datastores: []SlotBinding{},
		},
	}
}

// frontDoorTargetsFor returns the front door's round-robin targets: every
// backend component entry. A one-component world still needs at least two
// distinct round-robin targets, so the first deterministic non-entry actor
// is added.
func frontDoorTargetsFor(
	entryServices []string,
	services []ServiceSpec,
) ([]string, error) {
	targets := append(
		[]string(nil),
		entryServices...,
	)

	if len(targets) < 2 {
		seen := make(map[string]struct{}, len(targets))
		for _, target := range targets {
			seen[target] = struct{}{}
		}

		for _, service := range services {
			if _, exists := seen[service.Name]; exists {
				continue
			}

			targets = append(
				targets,
				service.Name,
			)
			break
		}
	}

	if len(targets) < 2 {
		return nil, fmt.Errorf(
			"front door requires at least two distinct backend targets",
		)
	}

	return targets, nil
}

// selectCacheAside chooses the world's cache-aside actor: the first owner
// (in resource order) of a Redis resource that has a sync edge, preferring
// a single-owner Redis resource so cache semantics do not reinterpret an
// existing SharedDatastore motif, and its first sync edge's target as the
// origin.
func selectCacheAside(
	datastores []DatastoreResourceSpec,
	edges []EdgeSpec,
) (owner string, origin string, resource string, ok bool) {
	try := func(r DatastoreResourceSpec) bool {
		if r.Kind != "redis" {
			return false
		}

		for _, candidate := range r.Services {
			for _, edge := range edges {
				if edge.Kind != "sync" ||
					edge.From != candidate {
					continue
				}

				owner, origin, resource = candidate, edge.To, r.Name
				return true
			}
		}

		return false
	}

	for _, r := range datastores {
		if r.Kind != "redis" ||
			len(r.Services) != 1 {
			continue
		}

		if try(r) {
			return owner, origin, resource, true
		}
	}

	// Deterministic fallback for worlds without an eligible single-owner
	// Redis resource.
	for _, r := range datastores {
		if try(r) {
			return owner, origin, resource, true
		}
	}

	return "", "", "", false
}
