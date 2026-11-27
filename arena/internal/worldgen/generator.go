package worldgen

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"gopkg.in/yaml.v3"
)

const (
	observationSchemaVersion = "v1"
	faultSchemaVersion       = "v1"
	serviceEndpointPath      = "/work"
	worldBundleHashDomain    = "arena.world.bundle.v1"
)

func Generate(input GenerationInput) (Bundle, error) {
	if err := validateGenerationInput(input); err != nil {
		return Bundle{}, err
	}

	policy, err := currentProviderPolicy()
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"load provider policy: %w",
			err,
		)
	}

	regime, err := resolveRegime(input.Regime)
	if err != nil {
		return Bundle{}, err
	}

	// Generation owns exactly one explicitly seeded PRNG.
	rng := rand.New(rand.NewSource(input.Seed))

	serviceCount := regime.minServices
	if regime.maxServices > regime.minServices {
		serviceCount += rng.Intn(
			regime.maxServices - regime.minServices + 1,
		)
	}

	services := make([]ServiceSpec, serviceCount)
	for i := range services {
		services[i] = ServiceSpec{
			Name:            fmt.Sprintf("svc-%03d", i+1),
			Datastores:      []string{},
			GracefulDegrade: true,
			Slots: ServiceSlotMap{
				Calls:      []SlotBinding{},
				Routes:     []RouteSlotBinding{},
				Queues:     []SlotBinding{},
				Datastores: []SlotBinding{},
			},
		}
	}

	componentCount := regime.minComponents
	if regime.maxComponents > regime.minComponents {
		componentCount += rng.Intn(
			regime.maxComponents - regime.minComponents + 1,
		)
	}

	serviceDomains := make(
		[]ServiceDomainSpec,
		0,
		componentCount+1,
	)
	serviceDomains = append(
		serviceDomains,
		ServiceDomainSpec{
			ID: "domain-ingress",
		},
	)

	componentMembers := make([][]int, componentCount)
	servicePermutation := rng.Perm(serviceCount)

	for i, serviceIndex := range servicePermutation {
		componentIndex := i % componentCount
		componentMembers[componentIndex] = append(
			componentMembers[componentIndex],
			serviceIndex,
		)
	}

	components := make([]ComponentSpec, componentCount)
	entryServices := make([]string, 0, componentCount)
	entryFlags := make([]bool, serviceCount)

	for componentIndex := range componentMembers {
		members := componentMembers[componentIndex]
		componentID := fmt.Sprintf(
			"component-%02d",
			componentIndex+1,
		)
		domainID := fmt.Sprintf(
			"domain-%02d",
			componentIndex+1,
		)
		serviceDomains = append(
			serviceDomains,
			ServiceDomainSpec{
				ID: domainID,
			},
		)

		entryPosition := rng.Intn(len(members))
		members[0], members[entryPosition] =
			members[entryPosition], members[0]

		if len(members) > 2 {
			rng.Shuffle(
				len(members)-1,
				func(i, j int) {
					i++
					j++
					members[i], members[j] =
						members[j], members[i]
				},
			)
		}

		for layer, serviceIndex := range members {
			services[serviceIndex].Component = componentID
			services[serviceIndex].Domain = domainID
			services[serviceIndex].Layer = layer
		}

		entryIndex := members[0]
		entryFlags[entryIndex] = true
		services[entryIndex].Role = "entry"

		entry := services[entryIndex].Name
		entryServices = append(entryServices, entry)

		components[componentIndex] = ComponentSpec{
			ID:            componentID,
			EntryServices: []string{entry},
		}

		componentMembers[componentIndex] = members
	}

	// The mandatory reachability edges pruning may never remove: a Day-6
	// component's chain, or a bounded-depth component's spanning tree.
	var edges []EdgeSpec
	var mandatoryEdges map[[2]string]bool
	componentMotif := "DirectRequestChain"
	if regime.boundedSyncDepth > 0 {
		edges, mandatoryEdges = generateLayeredEdges(
			rng,
			services,
			componentMembers,
			regime,
		)
		componentMotif = MotifBoundedDepthRequestDAG
	} else {
		edges = generateEdges(
			rng,
			services,
			componentMembers,
			regime,
		)
	}

	queues, err :=
		markCapacityFeasibleAsyncEdgesAndCreateQueues(
			rng,
			edges,
			regime.asyncRatio,
			policy,
			services,
		)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"derive common async provider envelope: %w",
			err,
		)
	}

	asyncProvider := ""

	if len(queues) > 0 {
		asyncProvider, err =
			selectCapacityFeasibleAsyncTransportProvider(
				input,
				policy,
				queues,
				services,
			)
		if err != nil {
			return Bundle{}, fmt.Errorf(
				"select generated async provider: %w",
				err,
			)
		}
	}

	assignRoles(
		services,
		edges,
		entryFlags,
	)

	datastores := assignDatastores(
		rng,
		services,
		regime.sharedDatastoreRatio,
	)

	if err := realizeDatastoreProviders(
		input,
		policy,
		datastores,
	); err != nil {
		return Bundle{}, fmt.Errorf(
			"realize generated datastore providers: %w",
			err,
		)
	}

	for _, resource := range datastores {
		capability := ""
		switch resource.Kind {
		case "postgres":
			capability = "relational_store"
		case "redis":
			capability = "key_value_cache"
		case "minio":
			capability = "object_store"
		default:
			return Bundle{}, fmt.Errorf(
				"generated datastore %q has unsupported provider %q",
				resource.Name,
				resource.Kind,
			)
		}

		if err := providerAdmitted(
			policy,
			capability,
			resource.Kind,
		); err != nil {
			return Bundle{}, fmt.Errorf(
				"admit generated datastore provider %q: %w",
				resource.Name,
				err,
			)
		}
	}

	if err := assignDefaultProviderCapacities(
		datastores,
	); err != nil {
		return Bundle{}, fmt.Errorf(
			"assign provider capacities: %w",
			err,
		)
	}

	asyncTransport, err :=
		realizeAsyncTransportProvider(
			asyncProvider,
			queues,
			datastores,
			services,
			defaultRabbitMQCapacity(),
		)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"realize async transport provider: %w",
			err,
		)
	}

	drawWorkloadProfiles(rng, services)

	// Provider capacity alone does not prove that the generated world can
	// execute its own traffic. Every request executes every path of the
	// request DAG (D6-RC-02) and every queue receives one record per
	// execution of its producer (D6-RC-01). Workload and datastore costs
	// exist only now, so enforce the executable contract (per-hop timeout
	// headroom, admission, serialized consumer utilization at 1 RPS) after
	// those costs are final, pruning only forward-skip edges and never the
	// mandatory reachability chain.
	chainEdges := mandatoryEdges
	if chainEdges == nil {
		chainEdges = make(map[[2]string]bool)
		for _, members := range componentMembers {
			for position := 0; position+1 < len(members); position++ {
				chainEdges[[2]string{
					services[members[position]].Name,
					services[members[position+1]].Name,
				}] = true
			}
		}
	}

	edges, queues, err = enforceExecutionFeasibility(
		input,
		services,
		edges,
		queues,
		datastores,
		entryServices,
		chainEdges,
		regime.baselineUtilization,
		asyncProvider,
		regime.boundedSyncDepth > 0,
	)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"enforce generated execution feasibility: %w",
			err,
		)
	}

	// Pruning may restore worker edges to sync; roles must match the final
	// executable topology.
	assignRoles(
		services,
		edges,
		entryFlags,
	)

	// Rebuild provider realization so physical queue membership matches the
	// final executable logical queue set exactly.
	asyncTransport, err = realizeAsyncTransportProvider(
		asyncProvider,
		queues,
		datastores,
		services,
		defaultRabbitMQCapacity(),
	)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"re-realize executable async transport provider: %w",
			err,
		)
	}

	motifInstances := make(
		[]MotifInstance,
		0,
		len(componentMembers)+len(queues)+len(datastores),
	)
	chainMotifByComponent := make(map[string]int)
	serviceComponent := make(map[string]string, len(services))
	nextMotifNumber := 1

	for _, service := range services {
		serviceComponent[service.Name] = service.Component
	}

	for _, members := range componentMembers {
		actors := make(
			[]string,
			0,
			len(members),
		)
		for _, serviceIndex := range members {
			actors = append(
				actors,
				services[serviceIndex].Name,
			)
		}

		componentID := services[members[0]].Component
		chainMotifByComponent[componentID] =
			len(motifInstances)

		motifInstances = append(
			motifInstances,
			MotifInstance{
				ID: fmt.Sprintf(
					"motif-%03d",
					nextMotifNumber,
				),
				Kind:      componentMotif,
				Actors:    actors,
				Resources: []string{},
			},
		)
		nextMotifNumber++
	}

	for _, queue := range queues {
		motifInstances = append(
			motifInstances,
			MotifInstance{
				ID: fmt.Sprintf(
					"motif-%03d",
					nextMotifNumber,
				),
				Kind: "AsyncWorker",
				Actors: []string{
					queue.Producer,
					queue.Consumer,
				},
				Resources: []string{
					queue.Name,
				},
			},
		)
		nextMotifNumber++
	}

	for _, datastore := range datastores {
		if len(datastore.Services) > 1 {
			motifInstances = append(
				motifInstances,
				MotifInstance{
					ID: fmt.Sprintf(
						"motif-%03d",
						nextMotifNumber,
					),
					Kind: "SharedDatastore",
					Actors: append(
						[]string(nil),
						datastore.Services...,
					),
					Resources: []string{
						datastore.Name,
					},
				},
			)
			nextMotifNumber++
			continue
		}

		if len(datastore.Services) != 1 {
			continue
		}

		owner := datastore.Services[0]
		componentID := serviceComponent[owner]
		motifIndex, ok :=
			chainMotifByComponent[componentID]
		if !ok {
			return Bundle{}, fmt.Errorf(
				"datastore %s owner %s has no component motif",
				datastore.Name,
				owner,
			)
		}

		motifInstances[motifIndex].Resources =
			append(
				motifInstances[motifIndex].Resources,
				datastore.Name,
			)
	}

	syncOutgoing := map[string][]string{}
	syncIncoming := map[string][]string{}

	for _, edge := range edges {
		if edge.Kind != "sync" {
			continue
		}

		syncOutgoing[edge.From] = append(
			syncOutgoing[edge.From],
			edge.To,
		)
		syncIncoming[edge.To] = append(
			syncIncoming[edge.To],
			edge.From,
		)
	}

	fanOutSources := make(
		[]string,
		0,
		len(syncOutgoing),
	)
	for source, targets := range syncOutgoing {
		if len(targets) >= 2 {
			fanOutSources = append(
				fanOutSources,
				source,
			)
		}
	}
	sort.Strings(fanOutSources)

	for _, source := range fanOutSources {
		targets := append(
			[]string(nil),
			syncOutgoing[source]...,
		)
		sort.Strings(targets)

		actors := append(
			[]string{source},
			targets...,
		)

		motifInstances = append(
			motifInstances,
			MotifInstance{
				ID: fmt.Sprintf(
					"motif-%03d",
					nextMotifNumber,
				),
				Kind:      "FanOut",
				Actors:    actors,
				Resources: []string{},
			},
		)
		nextMotifNumber++
	}

	fanInTargets := make(
		[]string,
		0,
		len(syncIncoming),
	)
	for target, sources := range syncIncoming {
		if len(sources) >= 2 {
			fanInTargets = append(
				fanInTargets,
				target,
			)
		}
	}
	sort.Strings(fanInTargets)

	for _, target := range fanInTargets {
		sources := append(
			[]string(nil),
			syncIncoming[target]...,
		)
		sort.Strings(sources)

		actors := append(
			sources,
			target,
		)

		motifInstances = append(
			motifInstances,
			MotifInstance{
				ID: fmt.Sprintf(
					"motif-%03d",
					nextMotifNumber,
				),
				Kind:      "FanIn",
				Actors:    actors,
				Resources: []string{},
			},
		)
		nextMotifNumber++
	}

	frontDoorTargets, err := frontDoorTargetsFor(
		entryServices,
		services,
	)
	if err != nil {
		return Bundle{}, err
	}

	motifInstances = append(
		motifInstances,
		MotifInstance{
			ID: fmt.Sprintf(
				"motif-%03d",
				nextMotifNumber,
			),
			Kind: "FrontDoor",
			Actors: append(
				[]string{frontDoorName},
				frontDoorTargets...,
			),
			Resources: []string{},
		},
	)
	nextMotifNumber++

	// CacheAside is semantic provenance over an existing structural
	// shape. It must not create services, edges, resources, or consume
	// RNG: the cache actor already reads Redis and already has a sync
	// edge to its origin.
	if owner, origin, resource, ok := selectCacheAside(
		datastores,
		edges,
	); ok {
		motifInstances = append(
			motifInstances,
			MotifInstance{
				ID: fmt.Sprintf(
					"motif-%03d",
					nextMotifNumber,
				),
				Kind: "CacheAside",
				Actors: []string{
					owner,
					origin,
				},
				Resources: []string{
					resource,
				},
			},
		)

		nextMotifNumber++
	}

	frontDoor := newFrontDoorService()

	// Prepend only after all backend component/index-based generation is
	// complete. This keeps componentMembers indices backend-local while the
	// serialized service list remains lexically natural: svc-000, svc-001...
	services = append(
		[]ServiceSpec{frontDoor},
		services...,
	)

	// v4: the traffic is the requested healthy load profile, with no PRNG
	// draw; the topology above is independent of it. Its rate is derived
	// below from the world's own safe execution peak, which depends on the
	// baseline utilization target and the entry, never on the rate, so the
	// world is first assembled at the one-request-per-second floor.
	traffic := trafficForLoadProfile(
		LoadProfileRequest{},
		regime.baselineUtilization,
	)

	bindings, err := buildStructuralBindings(
		services,
		edges,
		queues,
		datastores,
		motifInstances,
	)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"build structural bindings: %w",
			err,
		)
	}

	if err := validatePrimaryCallDAG(
		services,
		bindings,
	); err != nil {
		return Bundle{}, fmt.Errorf(
			"validate primary call DAG: %w",
			err,
		)
	}

	computedComponents, err := assignComputedComponentsForAsyncTransport(
		services,
		datastores,
		queues,
		asyncTransport,
		bindings,
		entryServices,
	)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"compute heterogeneous components: %w",
			err,
		)
	}

	if err := validateComponentBindings(
		computedComponents,
		bindings,
	); err != nil {
		return Bundle{}, fmt.Errorf(
			"validate heterogeneous components: %w",
			err,
		)
	}

	world := WorldSpec{
		Seed:                           input.Seed,
		Regime:                         input.Regime,
		GeneratorSHA:                   input.GeneratorSHA,
		WorldSchemaVersion:             input.WorldSchemaVersion,
		GenerationConfigVersion:        input.GenerationConfigVersion,
		ProviderPolicyCatalogueVersion: policy.CatalogueVersion,
		ProviderPolicySHA256:           ProviderPolicySHA256(),
		FaultSchemaVersion:             faultSchemaVersion,
		ServiceCount:                   len(services),
		ServiceDomains:                 serviceDomains,
		Components:                     computedComponents,
		EntryServices:                  entryServices,
		Services:                       services,
		Edges:                          edges,
		Queues:                         queues,
		AsyncTransport:                 asyncTransport,
		Datastores:                     datastores,
		Bindings:                       bindings,
		MotifInstances:                 motifInstances,
		Traffic:                        traffic,
	}

	// The assembled v4 world's capacity includes the trace-retention bound
	// (boundsLoadByTraceRetention): a world whose trace evidence cannot be
	// retained even at the one-request-per-second executable minimum is
	// infeasible whether or not this bundle renders a sink -- the WorldSpec
	// is identical either way, and its traffic floor is one rps.
	if capacity, err := EvaluateWorldExecutionCapacity(world); err != nil {
		return Bundle{}, fmt.Errorf("evaluate generated world capacity: %w", err)
	} else if !capacity.Feasible {
		if capacity.LimitingCause == LimitingCauseTraceRetention {
			return Bundle{}, fmt.Errorf("%w: %w: the trace sink retains the evidence of at most %d milli-rps, below the 1 rps executable minimum",
				ErrWorldInfeasible, ErrTraceEvidenceUnretainable, capacity.TraceRetainableMilliRPS)
		}

		return Bundle{}, fmt.Errorf("%w: safe peak %d milli-rps is below the 1 rps executable minimum", ErrWorldInfeasible, capacity.SafePeakMilliRPS)
	}

	loadProfile, err := deriveWorldLoadProfile(input.LoadProfile, world)
	if err != nil {
		return Bundle{}, err
	}
	world.Traffic = trafficForLoadProfile(loadProfile, regime.baselineUtilization)
	world.LoadProfile = &loadProfile

	// V2 world overrides: validated against the assembled world, then
	// recorded in the WorldSpec and realized in the bundle below. Nil
	// leaves every byte unchanged.
	if input.Overrides != nil {
		if err := input.Overrides.Validate(world); err != nil {
			return Bundle{}, err
		}
		world.Overrides = input.Overrides.clone()
		world.Edges = world.Overrides.EdgePolicies.apply(world.Edges) // F04 edge policies (overrides.go): configs, world.json, MaxInflight agree
		world.Traffic.TargetedStreams = append([]TargetedStream(nil), world.Overrides.TargetedLoad...)
		world.LatencyResolution = world.Overrides.LatencyBuckets.resolution(world)
	}

	files := make(map[string][]byte, len(services)+6)

	datastoreByName := make(
		map[string]DatastoreResourceSpec,
		len(world.Datastores),
	)
	for _, datastore := range world.Datastores {
		datastoreByName[datastore.Name] = datastore
	}

	for i := range world.Services {
		cfg := buildServiceConfig(
			input,
			world,
			i,
			datastoreByName,
		)

		applyServiceConfigOverrides(&cfg, world.Overrides)

		raw, err := yaml.Marshal(cfg)
		if err != nil {
			return Bundle{}, fmt.Errorf(
				"marshal config for %s: %w",
				world.Services[i].Name,
				err,
			)
		}

		// Day 3's strict loader is the authoritative generated-config gate.
		validated, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			return Bundle{}, fmt.Errorf(
				"Day 3 validation rejected generated config for %s: %w",
				world.Services[i].Name,
				err,
			)
		}

		world.Services[i].Slots = slotMapFromConfig(validated)

		files["configs/"+world.Services[i].Name+".yaml"] = raw
	}

	worldBytes, err := canonicalJSON(world)
	if err != nil {
		return Bundle{}, fmt.Errorf("serialize world spec: %w", err)
	}
	files["world.json"] = worldBytes

	observation := ObservationManifestTemplate{
		ObservationSchemaVersion: observationSchemaVersion,
		WorldSchemaVersion:       input.WorldSchemaVersion,
		GeneratorSHA:             input.GeneratorSHA,
		ServiceCount:             len(services),
		TelemetryPolicy: TelemetryPolicyTemplate{
			RequestedDurationSeconds: 300,
			WarmupDurationSeconds:    30,
			CollectionPolicy:         "world-only",
		},
	}

	observationBytes, err := canonicalJSON(observation)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"serialize observation template: %w",
			err,
		)
	}
	files["observation_template.json"] = observationBytes

	worldTruth := WorldTruth{
		Seed:                    input.Seed,
		Regime:                  input.Regime,
		GeneratorSHA:            input.GeneratorSHA,
		WorldSchemaVersion:      input.WorldSchemaVersion,
		GenerationConfigVersion: input.GenerationConfigVersion,
		FaultSchemaVersion:      faultSchemaVersion,
		Topology:                world,
	}

	worldTruthBytes, err := canonicalJSON(worldTruth)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"serialize world truth: %w",
			err,
		)
	}
	files["world_truth.json"] = worldTruthBytes

	trafficBytes, err := canonicalJSON(world.Traffic)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"serialize traffic configuration: %w",
			err,
		)
	}
	files["traffic.json"] = trafficBytes

	topology := PrivateTopology{
		ServiceDomains: world.ServiceDomains,
		Components:     world.Components,
		EntryServices:  world.EntryServices,
		Services:       world.Services,
		Edges:          world.Edges,
		Queues:         world.Queues,
		AsyncTransport: world.AsyncTransport,
		Datastores:     world.Datastores,
	}

	topologyBytes, err := canonicalJSON(topology)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"serialize private topology: %w",
			err,
		)
	}
	files["private/topology.json"] = topologyBytes

	slotTruth := PrivateSlotMap{
		Services: make(
			[]ServiceSlotTruth,
			0,
			len(world.Services),
		),
	}
	for _, service := range world.Services {
		slotTruth.Services = append(
			slotTruth.Services,
			ServiceSlotTruth{
				Service: service.Name,
				Slots:   service.Slots,
			},
		)
	}

	slotBytes, err := canonicalJSON(slotTruth)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"serialize private slot map: %w",
			err,
		)
	}
	files["private/slot_map.json"] = slotBytes

	providerCapacity, err := evaluateWorldProviderCapacities(
		world,
	)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"evaluate provider capacity: %w",
			err,
		)
	}

	providerCapacityBytes, err := canonicalJSON(
		providerCapacity,
	)
	if err != nil {
		return Bundle{}, fmt.Errorf(
			"serialize provider capacity report: %w",
			err,
		)
	}

	files["private/provider_capacity.json"] =
		providerCapacityBytes

	if err := addKubernetesTemplates(
		files,
		world,
		input.TraceSink,
	); err != nil {
		return Bundle{}, fmt.Errorf(
			"generate Kubernetes templates: %w",
			err,
		)
	}

	worldBundleSHA256 := canonicalBundleSHA256(files)

	return Bundle{
		World:             world,
		Files:             files,
		WorldBundleSHA256: worldBundleSHA256,
		WorldSeal: WorldSeal{
			WorldBundleSHA256:    worldBundleSHA256,
			GeneratorSHA:         input.GeneratorSHA,
			WorldSchemaVersion:   input.WorldSchemaVersion,
			ProviderPolicySHA256: ProviderPolicySHA256(),
		},
	}, nil
}

func validateGenerationInput(input GenerationInput) error {
	switch {
	case strings.TrimSpace(input.Regime) == "":
		return fmt.Errorf("regime is required")
	case strings.TrimSpace(input.GeneratorSHA) == "":
		return fmt.Errorf("generator_sha is required")
	case strings.TrimSpace(input.WorldSchemaVersion) == "":
		return fmt.Errorf("world_schema_version is required")
	case strings.TrimSpace(input.GenerationConfigVersion) == "":
		return fmt.Errorf("generation_config_version is required")
	}
	if err := validGenerationConfigVersion(input.GenerationConfigVersion); err != nil {
		return err
	}
	if err := CheckLoadProfile(input.LoadProfile); err != nil {
		return fmt.Errorf("load_profile is required: %w", err)
	}

	_, err := resolveRegime(input.Regime)
	return err
}

func drawFanout(
	rng *rand.Rand,
	s float64,
	max int,
) int {
	if max <= 0 {
		return 0
	}

	if max == 1 {
		return 1
	}

	// rand.NewZipf returns values in [0, imax]. Using imax=max-1 and
	// shifting by one gives the required outbound fan-out range [1, max].
	zipf := rand.NewZipf(
		rng,
		s,
		1,
		uint64(max-1),
	)

	return 1 + int(zipf.Uint64())
}

func generateEdges(
	rng *rand.Rand,
	services []ServiceSpec,
	componentMembers [][]int,
	regime regimeConfig,
) []EdgeSpec {
	serviceCount := len(services)

	seen := make([][]bool, serviceCount)
	for i := range seen {
		seen[i] = make([]bool, serviceCount)
	}

	edges := make([]EdgeSpec, 0, serviceCount*2)

	addEdge := func(from, to int) {
		if from == to || seen[from][to] {
			return
		}

		seen[from][to] = true

		edges = append(
			edges,
			EdgeSpec{
				From:         services[from].Name,
				To:           services[to].Name,
				Kind:         "sync",
				TimeoutMs:    1000,
				RetryCount:   1,
				BackoffMs:    10,
				Parallel:     false,
				Required:     true,
				PayloadBytes: 128,
			},
		)
	}

	for _, members := range componentMembers {
		// members are already ordered by generated layer.
		//
		// Every non-terminal service draws its TOTAL outbound edge count
		// from the regime's Zipf distribution. One of those drawn slots is
		// reserved for the immediately following layer. That creates a
		// deterministic reachability chain:
		//
		// entry -> layer 1 -> layer 2 -> ... -> terminal
		//
		// Additional drawn slots select other later-layer targets.
		//
		// Therefore reachability is constructive without adding edges
		// outside the fan-out draw.
		for position := 0; position < len(members)-1; position++ {

			from := members[position]
			maxFanout := len(members) - position - 1

			fanout := drawFanout(
				rng,
				regime.fanoutS,
				maxFanout,
			)

			// This edge consumes one slot from the Zipf-drawn total fan-out
			// and guarantees the next layer remains reachable.
			addEdge(
				from,
				members[position+1],
			)

			remaining := fanout - 1
			if remaining <= 0 {
				continue
			}

			candidates := append(
				[]int(nil),
				members[position+2:]...,
			)

			rng.Shuffle(
				len(candidates),
				func(i, j int) {
					candidates[i], candidates[j] =
						candidates[j], candidates[i]
				},
			)

			if remaining > len(candidates) {
				remaining = len(candidates)
			}

			for _, to := range candidates[:remaining] {
				addEdge(from, to)
			}
		}
	}

	return edges
}

func buildAsyncQueuesForEdgeIndexes(
	edges []EdgeSpec,
	indexes []int,
) []QueueSpec {
	selected := make(
		map[int]struct{},
		len(indexes),
	)

	for _, index := range indexes {
		selected[index] = struct{}{}
	}

	queues := make(
		[]QueueSpec,
		0,
		len(indexes),
	)

	queueNumber := 0

	for index := range edges {
		if _, ok := selected[index]; !ok {
			continue
		}

		queueNumber++

		queues = append(
			queues,
			QueueSpec{
				Name: fmt.Sprintf(
					"queue-%03d",
					queueNumber,
				),
				Producer: edges[index].From,
				Consumer: edges[index].To,
			},
		)
	}

	return queues
}

func markCapacityFeasibleAsyncEdgesAndCreateQueues(
	rng *rand.Rand,
	edges []EdgeSpec,
	asyncRatio float64,
	policy providerPolicyDocument,
	services []ServiceSpec,
) ([]QueueSpec, error) {
	if len(edges) < 2 || asyncRatio <= 0 {
		return []QueueSpec{}, nil
	}

	asyncCount := int(
		math.Round(
			float64(len(edges)) *
				asyncRatio,
		),
	)

	if asyncCount < 1 {
		asyncCount = 1
	}

	if asyncCount >= len(edges) {
		asyncCount = len(edges) - 1
	}

	permutation :=
		rng.Perm(
			len(edges),
		)

	candidateIndexes :=
		permutation[:asyncCount]

	allowed, exists :=
		policy.AllowedProviders["async_transport"]

	if !exists ||
		len(allowed) == 0 {
		return nil, fmt.Errorf(
			"provider policy has no async_transport allowed-provider set",
		)
	}

	acceptedCount := 0

	for count := 1; count <= len(candidateIndexes); count++ {

		trialQueues :=
			buildAsyncQueuesForEdgeIndexes(
				edges,
				candidateIndexes[:count],
			)

		feasible, err :=
			capacityFeasibleAsyncProviders(
				policy,
				trialQueues,
				services,
			)
		if err != nil {
			return nil, fmt.Errorf(
				"evaluate async envelope candidate count %d: %w",
				count,
				err,
			)
		}

		allFeasible :=
			len(feasible) ==
				len(allowed)

		if allFeasible {
			for index := range allowed {
				if feasible[index] !=
					allowed[index] {

					allFeasible = false
					break
				}
			}
		}

		if !allFeasible {
			break
		}

		acceptedCount = count
	}

	if acceptedCount == 0 {
		return nil, fmt.Errorf(
			"no non-empty async queue subset keeps every admitted provider capacity-feasible",
		)
	}

	acceptedIndexes :=
		candidateIndexes[:acceptedCount]

	for _, edgeIndex := range acceptedIndexes {

		edges[edgeIndex].Kind =
			"async"
	}

	queues :=
		buildAsyncQueuesForEdgeIndexes(
			edges,
			acceptedIndexes,
		)

	queueByEndpoints :=
		make(
			map[string]string,
			len(queues),
		)

	for _, queue := range queues {
		key :=
			queue.Producer +
				"\x00" +
				queue.Consumer

		queueByEndpoints[key] =
			queue.Name
	}

	for index := range edges {
		if edges[index].Kind !=
			"async" {

			continue
		}

		key :=
			edges[index].From +
				"\x00" +
				edges[index].To

		queueName, ok :=
			queueByEndpoints[key]

		if !ok {
			return nil, fmt.Errorf(
				"async edge %s -> %s has no generated queue",
				edges[index].From,
				edges[index].To,
			)
		}

		edges[index].Queue =
			queueName
	}

	return queues, nil
}

func markAsyncEdgesAndCreateQueues(
	rng *rand.Rand,
	edges []EdgeSpec,
	asyncRatio float64,
) []QueueSpec {
	if len(edges) < 2 || asyncRatio <= 0 {
		return []QueueSpec{}
	}

	asyncCount := int(
		math.Round(float64(len(edges)) * asyncRatio),
	)
	if asyncCount < 1 {
		asyncCount = 1
	}
	if asyncCount >= len(edges) {
		asyncCount = len(edges) - 1
	}

	permutation := rng.Perm(len(edges))
	for _, edgeIndex := range permutation[:asyncCount] {
		edges[edgeIndex].Kind = "async"
	}

	queues := make([]QueueSpec, 0, asyncCount)
	queueNumber := 0

	for i := range edges {
		if edges[i].Kind != "async" {
			continue
		}

		queueNumber++
		queueName := fmt.Sprintf(
			"queue-%03d",
			queueNumber,
		)

		edges[i].Queue = queueName

		queues = append(
			queues,
			QueueSpec{
				Name:     queueName,
				Producer: edges[i].From,
				Consumer: edges[i].To,
			},
		)
	}

	return queues
}

func assignRoles(
	services []ServiceSpec,
	edges []EdgeSpec,
	entryFlags []bool,
) {
	indexByName := make(map[string]int, len(services))
	for i := range services {
		indexByName[services[i].Name] = i
	}

	outgoing := make([]int, len(services))
	incomingAsync := make([]bool, len(services))

	for _, edge := range edges {
		from := indexByName[edge.From]
		to := indexByName[edge.To]

		outgoing[from]++

		if edge.Kind == "async" {
			incomingAsync[to] = true
		}
	}

	for i := range services {
		if entryFlags[i] {
			services[i].Role = "entry"
			continue
		}

		switch {
		case incomingAsync[i]:
			services[i].Role = "worker"
		case outgoing[i] == 0:
			services[i].Role = "leaf"
		default:
			services[i].Role = "mid"
		}
	}
}

func assignDatastores(
	rng *rand.Rand,
	services []ServiceSpec,
	sharedRatio float64,
) []DatastoreResourceSpec {
	if len(services) == 0 {
		return []DatastoreResourceSpec{}
	}

	permutation := rng.Perm(len(services))
	assigned := make([]bool, len(services))

	sharedCount := int(
		math.Round(float64(len(services)) * sharedRatio),
	)

	if sharedCount == 1 {
		sharedCount = 2
	}
	if sharedCount > len(services) {
		sharedCount = len(services)
	}

	resources := make([]DatastoreResourceSpec, 0)
	resourceNumber := 0
	position := 0
	remainingShared := sharedCount

	addResource := func(
		kind string,
		memberIndexes []int,
	) {
		resourceNumber++

		resource := DatastoreResourceSpec{
			Name: fmt.Sprintf(
				"ds-%03d",
				resourceNumber,
			),
			Kind:     kind,
			Services: make([]string, 0, len(memberIndexes)),
		}

		for _, serviceIndex := range memberIndexes {
			assigned[serviceIndex] = true
			services[serviceIndex].Datastores = append(
				services[serviceIndex].Datastores,
				resource.Name,
			)
			resource.Services = append(
				resource.Services,
				services[serviceIndex].Name,
			)
		}

		resources = append(resources, resource)
	}

	for remainingShared >= 2 {
		groupSize := 2
		if remainingShared == 3 {
			groupSize = 3
		}

		members := append(
			[]int(nil),
			permutation[position:position+groupSize]...,
		)

		kind := "postgres"
		if resourceNumber%2 == 1 {
			kind = "redis"
		}

		addResource(kind, members)

		position += groupSize
		remainingShared -= groupSize
	}

	hasPostgres := false
	hasRedis := false
	for _, resource := range resources {
		switch resource.Kind {
		case "postgres":
			hasPostgres = true
		case "redis":
			hasRedis = true
		}
	}

	findUnassigned := func() (int, bool) {
		for _, serviceIndex := range permutation {
			if !assigned[serviceIndex] {
				return serviceIndex, true
			}
		}
		return 0, false
	}

	if !hasPostgres {
		if serviceIndex, ok := findUnassigned(); ok {
			addResource(
				"postgres",
				[]int{serviceIndex},
			)
		}
	}

	if !hasRedis {
		if serviceIndex, ok := findUnassigned(); ok {
			addResource(
				"redis",
				[]int{serviceIndex},
			)
		}
	}

	for _, serviceIndex := range permutation {
		if assigned[serviceIndex] {
			continue
		}

		if rng.Float64() >= 0.20 {
			continue
		}

		kind := "postgres"
		if rng.Intn(2) == 1 {
			kind = "redis"
		}

		addResource(
			kind,
			[]int{serviceIndex},
		)
	}

	return resources
}

func assignQueueBacking(
	queues []QueueSpec,
	datastores []DatastoreResourceSpec,
) error {
	if len(queues) == 0 {
		return nil
	}

	backing := ""

	for _, resource := range datastores {
		if resource.Kind != "redis" {
			continue
		}

		if backing == "" || resource.Name < backing {
			backing = resource.Name
		}
	}

	if backing == "" {
		return fmt.Errorf(
			"logical queues require a physical redis backing resource",
		)
	}

	for i := range queues {
		queues[i].BackingResource = backing
	}

	return nil
}

func drawWorkloadProfiles(
	rng *rand.Rand,
	services []ServiceSpec,
) {
	for i := range services {
		services[i].Work = WorkloadProfile{
			CPUMilliseconds: 1 + rng.Intn(5),
			AllocKiB:        1 + rng.Intn(16),
		}

		services[i].MaxConcurrent = 24 + rng.Intn(25)

		// Healthy profiles deliberately operate well below this threshold.
		services[i].ShedLoadAbove = 0.85
		services[i].GracefulDegrade = true
	}
}

func buildServiceConfig(
	input GenerationInput,
	world WorldSpec,
	serviceIndex int,
	datastoreByName map[string]DatastoreResourceSpec,
) config.Config {
	service := world.Services[serviceIndex]

	cfg := config.Config{
		Service: config.ServiceConfig{
			Name:      service.Name,
			Role:      service.Role,
			Version:   input.WorldSchemaVersion,
			DeploySHA: input.GeneratorSHA,
		},
		Server: config.ServerConfig{
			Port:          8080,
			MaxConcurrent: service.MaxConcurrent,
		},
		Endpoints: []config.EndpointConfig{
			{
				Path:   serviceEndpointPath,
				Weight: 100,
				Work: config.WorkConfig{
					CPUMs: config.Dist{
						Kind: "fixed",
						Value: float64(
							service.Work.CPUMilliseconds,
						),
					},
					AllocKB: config.Dist{
						Kind:  "fixed",
						Value: float64(service.Work.AllocKiB),
					},
				},
				Calls:     []config.CallConfig{},
				Datastore: []config.DatastoreOp{},
			},
		},
		Consumers:  []config.ConsumerConfig{},
		Datastores: map[string]config.DatastoreConfig{},
		Telemetry: config.TelemetryConfig{
			OTelEndpointEnv: "OTEL_EXPORTER_OTLP_ENDPOINT",
			MetricDialect:   "canonical",
			LogFormat:       "json",
			SampleRatio:     1,
		},
		Behaviour: config.BehaviourConfig{
			QueueDepthMetric: true,
			ShedLoadAbove:    service.ShedLoadAbove,
			GracefulDegrade:  service.GracefulDegrade,
		},
	}

	if service.Role == "front_door" {
		for _, motif := range world.MotifInstances {
			if motif.Kind != "FrontDoor" ||
				len(motif.Actors) < 3 ||
				motif.Actors[0] != service.Name {
				continue
			}

			cfg.Endpoints[0].Routing = config.RoutingConfig{
				Policy: "round_robin",
				Targets: append(
					[]string(nil),
					motif.Actors[1:]...,
				),
			}
			break
		}
	}

	for _, edge := range world.Edges {
		if edge.From != service.Name {
			continue
		}

		call := config.CallConfig{
			Path:      serviceEndpointPath,
			Kind:      edge.Kind,
			TimeoutMs: edge.TimeoutMs,
			Retries: config.RetryConfig{
				Count:     edge.RetryCount,
				BackoffMs: edge.BackoffMs,
			},
			Parallel:     edge.Parallel,
			Required:     edge.Required,
			PayloadBytes: edge.PayloadBytes,
		}

		switch edge.Kind {
		case "sync":
			call.Target = edge.To

		case "async":
			call.Kind = "async_publish"
			call.Target = "queue:" + edge.Queue
			call.Path = ""
			call.TimeoutMs = 0
			call.Retries = config.RetryConfig{}
		}

		cfg.Endpoints[0].Calls = append(
			cfg.Endpoints[0].Calls,
			call,
		)
	}

	for _, queue := range world.Queues {
		if queue.Consumer != service.Name {
			continue
		}

		cfg.Consumers = append(
			cfg.Consumers,
			config.ConsumerConfig{
				Queue:        queue.Name,
				Concurrency:  1,
				ContinuePath: serviceEndpointPath,
				Work: config.WorkConfig{
					CPUMs: config.Dist{
						Kind: "fixed",
						Value: float64(
							service.Work.CPUMilliseconds,
						),
					},
					AllocKB: config.Dist{
						Kind:  "fixed",
						Value: float64(service.Work.AllocKiB),
					},
				},
				OnError: config.OnErrConfig{
					Retry: 1,
					DLQ:   true,
				},
			},
		)
	}

	if len(service.Datastores) > 0 {
		ref := service.Datastores[0]
		resource := datastoreByName[ref]

		switch resource.Kind {
		case "postgres":
			cfg.Datastores[ref] = config.DatastoreConfig{
				Kind:   "postgres",
				DSNEnv: datastoreEnvName(ref, "DSN"),
				Pool:   config.DefaultDatastorePoolSize,
			}

			// Every request also updates the datastore's contention row
			// once: the ordinary write that makes a held row lock on it
			// (F-PG-LOCK-CONTENTION) a real, observable wait for the world's
			// own workload. Healthy, it is one short autocommitted UPDATE.
			cfg.Endpoints[0].Datastore = append(
				cfg.Endpoints[0].Datastore,
				config.DatastoreOp{
					Ref: ref,
					Op:  "query",
					Rows: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					CostMs: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					HitRatio:      1,
					MissPenaltyMs: 0,
				},
				config.DatastoreOp{
					Ref: ref,
					Op:  "update",
					Rows: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					CostMs: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
					HitRatio:      1,
					MissPenaltyMs: 0,
				},
			)

		case "redis":
			cfg.Datastores[ref] = config.DatastoreConfig{
				Kind:    "redis",
				AddrEnv: datastoreEnvName(ref, "ADDR"),
				Pool:    config.DefaultDatastorePoolSize,
			}

			cfg.Endpoints[0].Datastore = append(
				cfg.Endpoints[0].Datastore,
				config.DatastoreOp{
					Ref: ref,
					Op:  "get",
					Rows: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					CostMs: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					HitRatio:      0.90,
					MissPenaltyMs: 2,
				},
			)
		case "minio":
			cfg.Datastores[ref] = config.DatastoreConfig{
				Kind:         "minio",
				AddrEnv:      datastoreEnvName(ref, "ADDR"),
				AccessKeyEnv: datastoreEnvName(ref, "ACCESS_KEY"),
				SecretKeyEnv: datastoreEnvName(ref, "SECRET_KEY"),
				Bucket:       ref,
				Pool:         config.DefaultDatastorePoolSize,
			}

			cfg.Endpoints[0].Datastore = append(
				cfg.Endpoints[0].Datastore,
				config.DatastoreOp{
					Ref: ref,
					Op:  "set",
					Rows: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					CostMs: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					HitRatio:      1,
					MissPenaltyMs: 0,
				},
				config.DatastoreOp{
					Ref: ref,
					Op:  "get",
					Rows: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					CostMs: config.Dist{
						Kind:  "fixed",
						Value: 1,
					},
					HitRatio:      1,
					MissPenaltyMs: 0,
				},
			)

		}
	}

	// Materialize evaluator-private CacheAside provenance into an
	// explicit runtime policy. The underlying origin remains an
	// ordinary sync call; cache outcome controls whether it executes.
	for _, motif := range world.MotifInstances {
		if motif.Kind != "CacheAside" ||
			len(motif.Actors) != 2 ||
			len(motif.Resources) != 1 ||
			motif.Actors[0] != service.Name {
			continue
		}

		cfg.Endpoints[0].Cache = &config.CacheConfig{
			Datastore: motif.Resources[0],
			Origin:    motif.Actors[1],
		}

		break
	}

	return cfg
}

func datastoreEnvName(
	ref string,
	suffix string,
) string {
	canonical := strings.ToUpper(
		strings.ReplaceAll(ref, "-", "_"),
	)

	return "ARENA_" + canonical + "_" + suffix
}

func slotMapFromConfig(
	cfg config.Config,
) ServiceSlotMap {
	truth := config.AssignSlots(cfg).GroundTruth()

	return ServiceSlotMap{
		Calls:      sortedBindings(truth.Calls),
		Routes:     sortedRouteBindings(truth.Routes),
		Queues:     sortedBindings(truth.Queues),
		Datastores: sortedBindings(truth.Datastores),
	}
}

func sortedRouteBindings(
	values map[string][]string,
) []RouteSlotBinding {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	result := make([]RouteSlotBinding, 0, len(keys))
	for _, key := range keys {
		result = append(
			result,
			RouteSlotBinding{
				Slot: key,
				Targets: append(
					[]string(nil),
					values[key]...,
				),
			},
		)
	}

	return result
}

func sortedBindings(
	values map[string]string,
) []SlotBinding {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	result := make([]SlotBinding, 0, len(keys))
	for _, key := range keys {
		result = append(
			result,
			SlotBinding{
				Slot:   key,
				Target: values[key],
			},
		)
	}

	return result
}

func canonicalJSON(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(raw, '\n'), nil
}

func canonicalBundleSHA256(
	files map[string][]byte,
) string {
	return canonicalFramedSHA256(
		worldBundleHashDomain,
		files,
	)
}

// canonicalFramedSHA256 is the length-framed digest of a path->bytes map
// under a domain separator. It is the unchanged world-bundle framing,
// factored out so the private-truth digest cannot drift from it.
func canonicalFramedSHA256(
	domain string,
	files map[string][]byte,
) string {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	hash := sha256.New()
	_, _ = hash.Write(
		[]byte(domain),
	)

	var lengthBuffer [8]byte

	binary.BigEndian.PutUint64(
		lengthBuffer[:],
		uint64(len(paths)),
	)
	_, _ = hash.Write(
		lengthBuffer[:],
	)

	for _, path := range paths {
		pathBytes := []byte(path)

		binary.BigEndian.PutUint64(
			lengthBuffer[:],
			uint64(len(pathBytes)),
		)
		_, _ = hash.Write(
			lengthBuffer[:],
		)
		_, _ = hash.Write(
			pathBytes,
		)

		raw := files[path]

		binary.BigEndian.PutUint64(
			lengthBuffer[:],
			uint64(len(raw)),
		)
		_, _ = hash.Write(
			lengthBuffer[:],
		)
		_, _ = hash.Write(
			raw,
		)
	}

	return fmt.Sprintf(
		"%x",
		hash.Sum(nil),
	)
}

// privateTruthHashDomain separates the private-truth digest from the bundle
// digest, so neither can be substituted for the other.
const privateTruthHashDomain = "arena.worldgen.private_truth.v1"

// PrivateTruthSHA256 digests the world's private truth: the generated
// private/ members (topology, slot map, provider capacity). It is the
// evaluator-side world identity that goes with WorldBundleSHA256, computed
// with the same length-framed canonicalization as the bundle digest so a
// path or content change cannot be hidden by re-framing.
//
// It is derived from the bundle that was generated, never recomputed from a
// second generation.
func PrivateTruthSHA256(files map[string][]byte) (string, error) {
	private := make(map[string][]byte)

	for path, raw := range files {
		if strings.HasPrefix(path, "private/") {
			private[path] = raw
		}
	}

	if len(private) == 0 {
		return "", fmt.Errorf(
			"world bundle carries no private truth",
		)
	}

	return canonicalFramedSHA256(
		privateTruthHashDomain,
		private,
	), nil
}
