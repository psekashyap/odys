package worldgen

import (
	"fmt"
	"sort"
)

type componentConnectivityEdge struct {
	Source TargetRef
	Target TargetRef
}

func computeComponents(
	actors map[string]struct{},
	resources map[string]struct{},
	logicalResources map[string]struct{},
	bindings []BindingSpec,
	entryServices []string,
	realizationEdges ...componentConnectivityEdge,
) ([]ComponentSpec, error) {
	nodes := make(map[TargetRef]struct{})
	adjacency := make(map[TargetRef]map[TargetRef]struct{})

	addNode := func(ref TargetRef) {
		nodes[ref] = struct{}{}
		if _, ok := adjacency[ref]; !ok {
			adjacency[ref] = make(map[TargetRef]struct{})
		}
	}

	for name := range actors {
		addNode(TargetRef{
			Kind: TargetKindActor,
			Name: name,
		})
	}

	for name := range resources {
		addNode(TargetRef{
			Kind: TargetKindResource,
			Name: name,
		})
	}

	for name := range logicalResources {
		addNode(TargetRef{
			Kind: TargetKindLogicalResource,
			Name: name,
		})
	}

	for _, binding := range bindings {
		if err := validateBinding(
			binding,
			actors,
			resources,
			logicalResources,
		); err != nil {
			return nil, fmt.Errorf(
				"invalid binding: %w",
				err,
			)
		}

		addNode(binding.Source)
		addNode(binding.Target)

		// Components are connected components of the complete
		// heterogeneous graph, so binding direction is irrelevant.
		adjacency[binding.Source][binding.Target] = struct{}{}
		adjacency[binding.Target][binding.Source] = struct{}{}
	}

	for _, edge := range realizationEdges {
		if edge.Source.Name == "" ||
			edge.Target.Name == "" {
			return nil, fmt.Errorf(
				"component realization edge has empty endpoint",
			)
		}

		if edge.Source == edge.Target {
			return nil, fmt.Errorf(
				"component realization self-edge %s:%s",
				edge.Source.Kind,
				edge.Source.Name,
			)
		}

		if _, ok := adjacency[edge.Source]; !ok {
			return nil, fmt.Errorf(
				"component realization source %s:%s does not exist",
				edge.Source.Kind,
				edge.Source.Name,
			)
		}

		if _, ok := adjacency[edge.Target]; !ok {
			return nil, fmt.Errorf(
				"component realization target %s:%s does not exist",
				edge.Target.Kind,
				edge.Target.Name,
			)
		}

		adjacency[edge.Source][edge.Target] = struct{}{}
		adjacency[edge.Target][edge.Source] = struct{}{}
	}

	entrySet := make(map[string]struct{}, len(entryServices))
	for _, entry := range entryServices {
		if _, ok := actors[entry]; !ok {
			return nil, fmt.Errorf(
				"entry service %q does not resolve to an actor",
				entry,
			)
		}
		entrySet[entry] = struct{}{}
	}

	orderedNodes := make([]TargetRef, 0, len(nodes))
	for node := range nodes {
		orderedNodes = append(
			orderedNodes,
			node,
		)
	}
	sort.Slice(
		orderedNodes,
		func(i, j int) bool {
			return targetRefLess(
				orderedNodes[i],
				orderedNodes[j],
			)
		},
	)

	visited := make(map[TargetRef]struct{}, len(nodes))
	components := make([]ComponentSpec, 0)

	for _, root := range orderedNodes {
		if _, seen := visited[root]; seen {
			continue
		}

		stack := []TargetRef{root}
		visited[root] = struct{}{}

		members := make([]TargetRef, 0)

		for len(stack) > 0 {
			last := len(stack) - 1
			current := stack[last]
			stack = stack[:last]

			members = append(
				members,
				current,
			)

			for next := range adjacency[current] {
				if _, seen := visited[next]; seen {
					continue
				}

				visited[next] = struct{}{}
				stack = append(
					stack,
					next,
				)
			}
		}

		sort.Slice(
			members,
			func(i, j int) bool {
				return targetRefLess(
					members[i],
					members[j],
				)
			},
		)

		entries := make([]string, 0)
		for _, member := range members {
			if member.Kind != TargetKindActor {
				continue
			}

			if _, ok := entrySet[member.Name]; !ok {
				continue
			}

			entries = append(
				entries,
				member.Name,
			)
		}
		sort.Strings(entries)

		if len(entries) == 0 {
			return nil, fmt.Errorf(
				"heterogeneous component rooted at %s:%s has no entry service",
				root.Kind,
				root.Name,
			)
		}

		components = append(
			components,
			ComponentSpec{
				Members:       members,
				EntryServices: entries,
			},
		)
	}

	// orderedNodes is canonical, so component discovery order is already
	// canonical by each component's lowest-ranked member. Assign IDs only
	// after the graph structure has been computed.
	for i := range components {
		components[i].ID = fmt.Sprintf(
			"component-%02d",
			i+1,
		)
	}

	return components, nil
}

func targetRefLess(
	left TargetRef,
	right TargetRef,
) bool {
	leftRank := targetKindRank(left.Kind)
	rightRank := targetKindRank(right.Kind)

	if leftRank != rightRank {
		return leftRank < rightRank
	}

	return left.Name < right.Name
}

func targetKindRank(
	kind TargetKind,
) int {
	switch kind {
	case TargetKindActor:
		return 0
	case TargetKindResource:
		return 1
	case TargetKindLogicalResource:
		return 2
	default:
		return 100
	}
}

func assignComputedComponents(
	services []ServiceSpec,
	datastores []DatastoreResourceSpec,
	queues []QueueSpec,
	bindings []BindingSpec,
	entryServices []string,
) ([]ComponentSpec, error) {
	return assignComputedComponentsForAsyncTransport(
		services,
		datastores,
		queues,
		nil,
		bindings,
		entryServices,
	)
}

func assignComputedComponentsForAsyncTransport(
	services []ServiceSpec,
	datastores []DatastoreResourceSpec,
	queues []QueueSpec,
	asyncTransport *AsyncTransportRealization,
	bindings []BindingSpec,
	entryServices []string) ([]ComponentSpec, error) {
	actors := make(
		map[string]struct{},
		len(services),
	)
	resources := make(
		map[string]struct{},
		len(datastores),
	)
	logicalResources := make(
		map[string]struct{},
		len(queues),
	)

	for _, service := range services {
		actors[service.Name] = struct{}{}
	}

	for _, resource := range datastores {
		resources[resource.Name] = struct{}{}
	}

	for _, queue := range queues {
		logicalResources[queue.Name] = struct{}{}
	}

	resourceKindByName := make(
		map[string]string,
		len(datastores),
	)

	for _, resource := range datastores {
		resourceKindByName[resource.Name] = resource.Kind
	}

	if asyncTransport != nil {
		if asyncTransport.ResourceName == "" {
			return nil, fmt.Errorf(
				"async transport resource name is required",
			)
		}

		if len(asyncTransport.Queues) != len(queues) {
			return nil, fmt.Errorf(
				"async transport queue realization count=%d want=%d",
				len(asyncTransport.Queues),
				len(queues),
			)
		}

		realizedQueues := make(
			map[string]struct{},
			len(asyncTransport.Queues),
		)

		for _, queueName := range asyncTransport.Queues {
			if queueName == "" {
				return nil, fmt.Errorf(
					"async transport realization contains empty queue",
				)
			}

			if _, duplicate := realizedQueues[queueName]; duplicate {
				return nil, fmt.Errorf(
					"async transport realization contains duplicate queue %q",
					queueName,
				)
			}

			realizedQueues[queueName] = struct{}{}
		}

		for _, queue := range queues {
			if _, exists := realizedQueues[queue.Name]; !exists {
				return nil, fmt.Errorf(
					"logical queue %q missing from async transport realization",
					queue.Name,
				)
			}
		}

		switch asyncTransport.Provider {
		case "redis_streams":
			// Existing physical resource remains the queue's
			// Redis datastore backing.

		case "rabbitmq":
			if _, collision := resources[asyncTransport.ResourceName]; collision {
				return nil, fmt.Errorf(
					"rabbitmq resource %q collides with datastore",
					asyncTransport.ResourceName,
				)
			}

			resources[asyncTransport.ResourceName] = struct{}{}

		case "kafka":
			if _, collision :=
				resources[asyncTransport.ResourceName]; collision {
				return nil, fmt.Errorf(
					"kafka resource %q collides with datastore",
					asyncTransport.ResourceName,
				)
			}

			resources[asyncTransport.ResourceName] = struct{}{}

		default:
			return nil, fmt.Errorf(
				"component realization encountered unsupported async provider %q",
				asyncTransport.Provider,
			)
		}
	}

	realizationEdges := make(
		[]componentConnectivityEdge,
		0,
		len(queues),
	)

	for _, queue := range queues {
		physicalResource := queue.BackingResource

		switch {
		case asyncTransport == nil:
			// Historical Day4A Redis Streams representation.

		case asyncTransport.Provider == "redis_streams":
			// Explicit Redis Streams representation keeps the
			// datastore-backed QueueSpec physical resource.

		case asyncTransport.Provider == "rabbitmq":
			if queue.BackingResource != "" {
				return nil, fmt.Errorf(
					"rabbitmq queue %q retained datastore backing %q",
					queue.Name,
					queue.BackingResource,
				)
			}

			physicalResource = asyncTransport.ResourceName

		case asyncTransport.Provider == "kafka":
			if queue.BackingResource != "" {
				return nil, fmt.Errorf(
					"kafka queue %q retained datastore backing %q",
					queue.Name,
					queue.BackingResource,
				)
			}

			physicalResource =
				asyncTransport.ResourceName

		default:
			return nil, fmt.Errorf(
				"queue %q encountered unsupported async provider %q",
				queue.Name,
				asyncTransport.Provider,
			)
		}

		if physicalResource == "" {
			return nil, fmt.Errorf(
				"queue %q has empty physical resource",
				queue.Name,
			)
		}

		if asyncTransport == nil ||
			asyncTransport.Provider == "redis_streams" {
			kind, ok := resourceKindByName[physicalResource]

			if !ok {
				return nil, fmt.Errorf(
					"queue %q backing resource %q does not exist",
					queue.Name,
					physicalResource,
				)
			}

			if kind != "redis" {
				return nil, fmt.Errorf(
					"queue %q backing resource %q kind=%q want redis",
					queue.Name,
					physicalResource,
					kind,
				)
			}
		}

		if _, exists := resources[physicalResource]; !exists {
			return nil, fmt.Errorf(
				"queue %q physical resource %q is not registered",
				queue.Name,
				physicalResource,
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

	components, err := computeComponents(
		actors,
		resources,
		logicalResources,
		bindings,
		entryServices,
		realizationEdges...,
	)
	if err != nil {
		return nil, err
	}

	componentByActor := make(
		map[string]string,
		len(services),
	)

	for _, component := range components {
		for _, member := range component.Members {
			if member.Kind != TargetKindActor {
				continue
			}

			if previous, duplicate := componentByActor[member.Name]; duplicate {
				return nil, fmt.Errorf(
					"actor %q belongs to components %q and %q",
					member.Name,
					previous,
					component.ID,
				)
			}

			componentByActor[member.Name] = component.ID
		}
	}

	for i := range services {
		componentID, ok := componentByActor[services[i].Name]
		if !ok {
			return nil, fmt.Errorf(
				"service %q has no computed heterogeneous component",
				services[i].Name,
			)
		}

		// This intentionally overwrites the temporary pre-connectivity
		// generation partition. That partition is now persisted as Domain.
		services[i].Component = componentID
	}

	return components, nil
}

func validateComponentBindings(
	components []ComponentSpec,
	bindings []BindingSpec,
) error {
	componentIDs := make(map[string]struct{}, len(components))
	componentByMember := make(map[TargetRef]string)

	for _, component := range components {
		if component.ID == "" {
			return fmt.Errorf(
				"component has empty ID",
			)
		}

		if _, duplicate := componentIDs[component.ID]; duplicate {
			return fmt.Errorf(
				"duplicate component ID %q",
				component.ID,
			)
		}
		componentIDs[component.ID] = struct{}{}

		for _, member := range component.Members {
			if member.Name == "" {
				return fmt.Errorf(
					"component %q contains member with empty name",
					component.ID,
				)
			}

			if previous, duplicate := componentByMember[member]; duplicate {
				return fmt.Errorf(
					"member %s:%s belongs to components %q and %q",
					member.Kind,
					member.Name,
					previous,
					component.ID,
				)
			}

			componentByMember[member] = component.ID
		}
	}

	for _, binding := range bindings {
		sourceComponent, ok := componentByMember[binding.Source]
		if !ok {
			return fmt.Errorf(
				"binding %s source %s:%s is absent from persisted components",
				binding.Kind,
				binding.Source.Kind,
				binding.Source.Name,
			)
		}

		targetComponent, ok := componentByMember[binding.Target]
		if !ok {
			return fmt.Errorf(
				"binding %s target %s:%s is absent from persisted components",
				binding.Kind,
				binding.Target.Kind,
				binding.Target.Name,
			)
		}

		if sourceComponent != targetComponent {
			return fmt.Errorf(
				"cross-component binding %s: %s:%s in %q -> %s:%s in %q",
				binding.Kind,
				binding.Source.Kind,
				binding.Source.Name,
				sourceComponent,
				binding.Target.Kind,
				binding.Target.Name,
				targetComponent,
			)
		}
	}

	return nil
}
