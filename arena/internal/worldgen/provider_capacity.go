package worldgen

import (
	"fmt"
	"math"
	"sort"

	"github.com/psekashyap/odys/arena/internal/config"
)

type ProviderCapacityContributor struct {
	Actor            string `json:"actor"`
	Replicas         int    `json:"replicas"`
	PerReplicaDemand int    `json:"per_replica_demand"`
	Demand           int    `json:"demand"`
}

type ProviderCapacityReport struct {
	Resource           string                        `json:"resource"`
	Kind               string                        `json:"kind"`
	ConfiguredCapacity int                           `json:"configured_capacity"`
	Demand             int                           `json:"demand"`
	ReservedHeadroom   float64                       `json:"reserved_headroom"`
	SafeCapacity       int                           `json:"safe_capacity"`
	Passed             bool                          `json:"passed"`
	Contributors       []ProviderCapacityContributor `json:"contributors"`
}

func evaluatePostgresCapacity(
	resource DatastoreResourceSpec,
	replicasByActor map[string]int,
	perReplicaPool int,
) (ProviderCapacityReport, error) {
	if resource.Kind != "postgres" {
		return ProviderCapacityReport{}, fmt.Errorf(
			"postgres capacity evaluator received resource %q kind=%q",
			resource.Name,
			resource.Kind,
		)
	}

	if resource.Name == "" {
		return ProviderCapacityReport{}, fmt.Errorf(
			"postgres capacity resource name is required",
		)
	}

	if resource.Capacity.MaxConnections <= 0 {
		return ProviderCapacityReport{}, fmt.Errorf(
			"postgres resource %q max_connections must be > 0",
			resource.Name,
		)
	}

	if resource.Capacity.Headroom < 0 ||
		resource.Capacity.Headroom >= 1 {
		return ProviderCapacityReport{}, fmt.Errorf(
			"postgres resource %q headroom must be >= 0 and < 1",
			resource.Name,
		)
	}

	if perReplicaPool <= 0 {
		return ProviderCapacityReport{}, fmt.Errorf(
			"postgres per-replica pool must be > 0",
		)
	}

	actors := append(
		[]string(nil),
		resource.Services...,
	)
	sort.Strings(actors)

	contributors := make(
		[]ProviderCapacityContributor,
		0,
		len(actors),
	)

	seen := make(map[string]struct{}, len(actors))
	totalDemand := 0

	for _, actor := range actors {
		if actor == "" {
			return ProviderCapacityReport{}, fmt.Errorf(
				"postgres resource %q has empty contributing actor",
				resource.Name,
			)
		}

		if _, duplicate := seen[actor]; duplicate {
			return ProviderCapacityReport{}, fmt.Errorf(
				"postgres resource %q lists actor %q more than once",
				resource.Name,
				actor,
			)
		}
		seen[actor] = struct{}{}

		replicas, ok := replicasByActor[actor]
		if !ok {
			return ProviderCapacityReport{}, fmt.Errorf(
				"postgres resource %q actor %q has no replica count",
				resource.Name,
				actor,
			)
		}

		if replicas <= 0 {
			return ProviderCapacityReport{}, fmt.Errorf(
				"postgres resource %q actor %q replicas must be > 0",
				resource.Name,
				actor,
			)
		}

		demand := replicas * perReplicaPool
		totalDemand += demand

		contributors = append(
			contributors,
			ProviderCapacityContributor{
				Actor:            actor,
				Replicas:         replicas,
				PerReplicaDemand: perReplicaPool,
				Demand:           demand,
			},
		)
	}

	safeCapacity := int(
		math.Floor(
			float64(resource.Capacity.MaxConnections) *
				(1 - resource.Capacity.Headroom),
		),
	)

	return ProviderCapacityReport{
		Resource:           resource.Name,
		Kind:               resource.Kind,
		ConfiguredCapacity: resource.Capacity.MaxConnections,
		Demand:             totalDemand,
		ReservedHeadroom:   resource.Capacity.Headroom,
		SafeCapacity:       safeCapacity,
		Passed:             totalDemand <= safeCapacity,
		Contributors:       contributors,
	}, nil
}

const (
	defaultPostgresMaxConnections = 100
	defaultRedisMaxClients        = 10000
	defaultProviderHeadroom       = 0.20
)

func defaultProviderCapacity(
	kind string,
) (ProviderCapacitySpec, error) {
	switch kind {
	case "postgres":
		return ProviderCapacitySpec{
			MaxConnections: defaultPostgresMaxConnections,
			Headroom:       defaultProviderHeadroom,
		}, nil

	case "redis":
		return ProviderCapacitySpec{
			MaxClients: defaultRedisMaxClients,
			Headroom:   defaultProviderHeadroom,
		}, nil

	case "minio":
		// Arena has no provider-level MinIO connection/client
		// ceiling. CPU, memory and pod scheduling remain the
		// authoritative capacity controls in materialization.
		return ProviderCapacitySpec{}, nil

	default:
		return ProviderCapacitySpec{}, fmt.Errorf(
			"unsupported physical provider kind %q",
			kind,
		)
	}
}

func assignDefaultProviderCapacities(
	resources []DatastoreResourceSpec,
) error {
	for i := range resources {
		capacity, err := defaultProviderCapacity(
			resources[i].Kind,
		)
		if err != nil {
			return fmt.Errorf(
				"resource %q: %w",
				resources[i].Name,
				err,
			)
		}

		resources[i].Capacity = capacity
	}

	return nil
}

func evaluateRedisCapacity(
	resource DatastoreResourceSpec,
	queues []QueueSpec,
	replicasByActor map[string]int,
	datastorePool int,
	queuePool int,
) (ProviderCapacityReport, error) {
	if resource.Kind != "redis" {
		return ProviderCapacityReport{}, fmt.Errorf(
			"redis capacity evaluator received resource %q kind=%q",
			resource.Name,
			resource.Kind,
		)
	}

	if resource.Name == "" {
		return ProviderCapacityReport{}, fmt.Errorf(
			"redis capacity resource name is required",
		)
	}

	if resource.Capacity.MaxClients <= 0 {
		return ProviderCapacityReport{}, fmt.Errorf(
			"redis resource %q maxclients must be > 0",
			resource.Name,
		)
	}

	if resource.Capacity.Headroom < 0 ||
		resource.Capacity.Headroom >= 1 {
		return ProviderCapacityReport{}, fmt.Errorf(
			"redis resource %q headroom must be >= 0 and < 1",
			resource.Name,
		)
	}

	if datastorePool <= 0 {
		return ProviderCapacityReport{}, fmt.Errorf(
			"redis datastore pool must be > 0",
		)
	}

	if queuePool <= 0 {
		return ProviderCapacityReport{}, fmt.Errorf(
			"redis queue pool must be > 0",
		)
	}

	datastoreActors := make(map[string]struct{})

	for _, actor := range resource.Services {
		if actor == "" {
			return ProviderCapacityReport{}, fmt.Errorf(
				"redis resource %q has empty contributing actor",
				resource.Name,
			)
		}

		if _, duplicate := datastoreActors[actor]; duplicate {
			return ProviderCapacityReport{}, fmt.Errorf(
				"redis resource %q lists actor %q more than once",
				resource.Name,
				actor,
			)
		}

		datastoreActors[actor] = struct{}{}
	}

	queueActors := make(map[string]struct{})

	for _, queue := range queues {
		if queue.BackingResource != resource.Name {
			continue
		}

		for _, actor := range []string{
			queue.Producer,
			queue.Consumer,
		} {
			if actor == "" {
				return ProviderCapacityReport{}, fmt.Errorf(
					"redis-backed queue %q has empty actor",
					queue.Name,
				)
			}

			// One arena-node process owns one queue Redis client even
			// when it participates in multiple queues.
			queueActors[actor] = struct{}{}
		}
	}

	allActors := make(map[string]struct{})

	for actor := range datastoreActors {
		allActors[actor] = struct{}{}
	}

	for actor := range queueActors {
		allActors[actor] = struct{}{}
	}

	actors := make(
		[]string,
		0,
		len(allActors),
	)

	for actor := range allActors {
		actors = append(actors, actor)
	}

	sort.Strings(actors)

	contributors := make(
		[]ProviderCapacityContributor,
		0,
		len(actors),
	)

	totalDemand := 0

	for _, actor := range actors {
		replicas, ok := replicasByActor[actor]
		if !ok {
			return ProviderCapacityReport{}, fmt.Errorf(
				"redis resource %q actor %q has no replica count",
				resource.Name,
				actor,
			)
		}

		if replicas <= 0 {
			return ProviderCapacityReport{}, fmt.Errorf(
				"redis resource %q actor %q replicas must be > 0",
				resource.Name,
				actor,
			)
		}

		perReplicaDemand := 0

		if _, ok := datastoreActors[actor]; ok {
			perReplicaDemand += datastorePool
		}

		if _, ok := queueActors[actor]; ok {
			perReplicaDemand += queuePool
		}

		demand := replicas * perReplicaDemand
		totalDemand += demand

		contributors = append(
			contributors,
			ProviderCapacityContributor{
				Actor:            actor,
				Replicas:         replicas,
				PerReplicaDemand: perReplicaDemand,
				Demand:           demand,
			},
		)
	}

	safeCapacity := int(
		math.Floor(
			float64(resource.Capacity.MaxClients) *
				(1 - resource.Capacity.Headroom),
		),
	)

	return ProviderCapacityReport{
		Resource:           resource.Name,
		Kind:               resource.Kind,
		ConfiguredCapacity: resource.Capacity.MaxClients,
		Demand:             totalDemand,
		ReservedHeadroom:   resource.Capacity.Headroom,
		SafeCapacity:       safeCapacity,
		Passed:             totalDemand <= safeCapacity,
		Contributors:       contributors,
	}, nil
}

type RabbitMQCapacitySpec struct {
	MaxConnections int     `json:"max_connections"`
	MaxChannels    int     `json:"max_channels"`
	MaxConcurrency int     `json:"max_concurrency"`
	Headroom       float64 `json:"headroom"`
}

type RabbitMQCapacityDimensionReport struct {
	Name               string                        `json:"name"`
	ConfiguredCapacity int                           `json:"configured_capacity"`
	Demand             int                           `json:"demand"`
	SafeCapacity       int                           `json:"safe_capacity"`
	Passed             bool                          `json:"passed"`
	Contributors       []ProviderCapacityContributor `json:"contributors"`
}

type RabbitMQCapacityReport struct {
	Provider         string                            `json:"provider"`
	ReservedHeadroom float64                           `json:"reserved_headroom"`
	Passed           bool                              `json:"passed"`
	Dimensions       []RabbitMQCapacityDimensionReport `json:"dimensions"`
}

const (
	defaultRabbitMQMaxConnections = 64
	defaultRabbitMQMaxChannels    = 256
	defaultRabbitMQMaxConcurrency = 128
)

func defaultRabbitMQCapacity() RabbitMQCapacitySpec {
	return RabbitMQCapacitySpec{
		MaxConnections: defaultRabbitMQMaxConnections,
		MaxChannels:    defaultRabbitMQMaxChannels,
		MaxConcurrency: defaultRabbitMQMaxConcurrency,
		Headroom:       defaultProviderHeadroom,
	}
}

func evaluateRabbitMQCapacity(
	spec RabbitMQCapacitySpec,
	queues []QueueSpec,
	replicasByActor map[string]int,
	consumerConcurrencyByQueue map[string]int,
) (RabbitMQCapacityReport, error) {
	switch {
	case spec.MaxConnections <= 0:
		return RabbitMQCapacityReport{}, fmt.Errorf(
			"rabbitmq max_connections must be > 0",
		)

	case spec.MaxChannels <= 0:
		return RabbitMQCapacityReport{}, fmt.Errorf(
			"rabbitmq max_channels must be > 0",
		)

	case spec.MaxConcurrency <= 0:
		return RabbitMQCapacityReport{}, fmt.Errorf(
			"rabbitmq max_concurrency must be > 0",
		)

	case spec.Headroom < 0 || spec.Headroom >= 1:
		return RabbitMQCapacityReport{}, fmt.Errorf(
			"rabbitmq headroom must be >= 0 and < 1",
		)

	case len(queues) == 0:
		return RabbitMQCapacityReport{}, fmt.Errorf(
			"rabbitmq capacity requires at least one logical queue",
		)
	}

	type actorDemand struct {
		consumerChannels    int
		consumerConcurrency int
	}

	demandByActor := make(
		map[string]*actorDemand,
	)

	seenQueues := make(
		map[string]struct{},
		len(queues),
	)

	for _, queue := range queues {
		if queue.Name == "" {
			return RabbitMQCapacityReport{}, fmt.Errorf(
				"rabbitmq capacity found queue with empty name",
			)
		}

		if _, duplicate := seenQueues[queue.Name]; duplicate {
			return RabbitMQCapacityReport{}, fmt.Errorf(
				"rabbitmq capacity found duplicate queue %q",
				queue.Name,
			)
		}
		seenQueues[queue.Name] = struct{}{}

		if queue.Producer == "" {
			return RabbitMQCapacityReport{}, fmt.Errorf(
				"rabbitmq queue %q has empty producer",
				queue.Name,
			)
		}

		if queue.Consumer == "" {
			return RabbitMQCapacityReport{}, fmt.Errorf(
				"rabbitmq queue %q has empty consumer",
				queue.Name,
			)
		}

		concurrency, ok :=
			consumerConcurrencyByQueue[queue.Name]
		if !ok {
			return RabbitMQCapacityReport{}, fmt.Errorf(
				"rabbitmq queue %q has no consumer concurrency",
				queue.Name,
			)
		}

		if concurrency <= 0 {
			return RabbitMQCapacityReport{}, fmt.Errorf(
				"rabbitmq queue %q consumer concurrency must be > 0",
				queue.Name,
			)
		}

		if _, ok := demandByActor[queue.Producer]; !ok {
			demandByActor[queue.Producer] =
				&actorDemand{}
		}

		consumerDemand, ok :=
			demandByActor[queue.Consumer]
		if !ok {
			consumerDemand = &actorDemand{}
			demandByActor[queue.Consumer] =
				consumerDemand
		}

		// Runtime contract qualified in R3/R4:
		// one dedicated AMQP channel per ConsumerConfig.
		consumerDemand.consumerChannels++
		consumerDemand.consumerConcurrency +=
			concurrency
	}

	actors := make(
		[]string,
		0,
		len(demandByActor),
	)

	for actor := range demandByActor {
		actors = append(
			actors,
			actor,
		)
	}

	sort.Strings(actors)

	connectionContributors := make(
		[]ProviderCapacityContributor,
		0,
		len(actors),
	)

	channelContributors := make(
		[]ProviderCapacityContributor,
		0,
		len(actors),
	)

	concurrencyContributors := make(
		[]ProviderCapacityContributor,
		0,
		len(actors),
	)

	connectionDemand := 0
	channelDemand := 0
	concurrencyDemand := 0

	for _, actor := range actors {
		replicas, ok :=
			replicasByActor[actor]
		if !ok {
			return RabbitMQCapacityReport{}, fmt.Errorf(
				"rabbitmq actor %q has no replica count",
				actor,
			)
		}

		if replicas <= 0 {
			return RabbitMQCapacityReport{}, fmt.Errorf(
				"rabbitmq actor %q replicas must be > 0",
				actor,
			)
		}

		actorRuntime :=
			demandByActor[actor]

		// Each RabbitMQ-using arena-node process owns:
		//   1 shared connection
		//   1 shared publishing channel
		//   N dedicated consumer channels
		connectionPerReplica := 1

		channelPerReplica :=
			1 +
				actorRuntime.consumerChannels

		concurrencyPerReplica :=
			actorRuntime.consumerConcurrency

		actorConnections :=
			replicas * connectionPerReplica

		actorChannels :=
			replicas * channelPerReplica

		actorConcurrency :=
			replicas * concurrencyPerReplica

		connectionDemand +=
			actorConnections

		channelDemand +=
			actorChannels

		concurrencyDemand +=
			actorConcurrency

		connectionContributors = append(
			connectionContributors,
			ProviderCapacityContributor{
				Actor:            actor,
				Replicas:         replicas,
				PerReplicaDemand: connectionPerReplica,
				Demand:           actorConnections,
			},
		)

		channelContributors = append(
			channelContributors,
			ProviderCapacityContributor{
				Actor:            actor,
				Replicas:         replicas,
				PerReplicaDemand: channelPerReplica,
				Demand:           actorChannels,
			},
		)

		if concurrencyPerReplica > 0 {
			concurrencyContributors = append(
				concurrencyContributors,
				ProviderCapacityContributor{
					Actor:            actor,
					Replicas:         replicas,
					PerReplicaDemand: concurrencyPerReplica,
					Demand:           actorConcurrency,
				},
			)
		}
	}

	safe := func(
		configured int,
	) int {
		return int(
			math.Floor(
				float64(configured) *
					(1 - spec.Headroom),
			),
		)
	}

	dimensions := []RabbitMQCapacityDimensionReport{
		{
			Name:               "connections",
			ConfiguredCapacity: spec.MaxConnections,
			Demand:             connectionDemand,
			SafeCapacity:       safe(spec.MaxConnections),
			Contributors:       connectionContributors,
		},
		{
			Name:               "channels",
			ConfiguredCapacity: spec.MaxChannels,
			Demand:             channelDemand,
			SafeCapacity:       safe(spec.MaxChannels),
			Contributors:       channelContributors,
		},
		{
			Name:               "consumer_concurrency",
			ConfiguredCapacity: spec.MaxConcurrency,
			Demand:             concurrencyDemand,
			SafeCapacity:       safe(spec.MaxConcurrency),
			Contributors:       concurrencyContributors,
		},
	}

	passed := true

	for index := range dimensions {
		dimensions[index].Passed =
			dimensions[index].Demand <=
				dimensions[index].SafeCapacity

		if !dimensions[index].Passed {
			passed = false
		}
	}

	return RabbitMQCapacityReport{
		Provider:         "rabbitmq",
		ReservedHeadroom: spec.Headroom,
		Passed:           passed,
		Dimensions:       dimensions,
	}, nil
}

type AsyncProviderCandidateCapacityReport struct {
	Provider string `json:"provider"`
	Feasible bool   `json:"feasible"`

	RabbitMQ *RabbitMQCapacityReport `json:"rabbitmq,omitempty"`
	Kafka    *KafkaCapacityReport    `json:"kafka,omitempty"`
}

type AsyncTransportCapacityAudit struct {
	SelectedProvider string                                 `json:"selected_provider"`
	Candidates       []AsyncProviderCandidateCapacityReport `json:"candidates"`
}

type ProviderCapacityReportFile struct {
	Resources []ProviderCapacityReport `json:"resources"`
	RabbitMQ  *RabbitMQCapacityReport  `json:"rabbitmq,omitempty"`
	Kafka     *KafkaCapacityReport     `json:"kafka,omitempty"`

	AsyncTransport *AsyncTransportCapacityAudit `json:"async_transport,omitempty"`
}

func evaluateWorldProviderCapacities(
	world WorldSpec,
) (ProviderCapacityReportFile, error) {
	replicasByActor := make(
		map[string]int,
		len(world.Services),
	)

	for _, service := range world.Services {
		if service.Name == "" {
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"capacity evaluation found service with empty name",
			)
		}

		if _, duplicate := replicasByActor[service.Name]; duplicate {
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"capacity evaluation found duplicate service %q",
				service.Name,
			)
		}

		// Day4A Kubernetes materialization renders exactly one replica
		// for every arena-node service.
		replicasByActor[service.Name] = 1
	}

	resources := append(
		[]DatastoreResourceSpec(nil),
		world.Datastores...,
	)

	sort.Slice(
		resources,
		func(i, j int) bool {
			return resources[i].Name < resources[j].Name
		},
	)

	file := ProviderCapacityReportFile{
		Resources: make(
			[]ProviderCapacityReport,
			0,
			len(resources),
		),
	}

	for _, resource := range resources {
		var (
			report ProviderCapacityReport
			err    error
		)

		switch resource.Kind {
		case "postgres":
			report, err = evaluatePostgresCapacity(
				resource,
				replicasByActor,
				config.DefaultDatastorePoolSize,
			)

		case "redis":
			report, err = evaluateRedisCapacity(
				resource,
				world.Queues,
				replicasByActor,
				config.DefaultDatastorePoolSize,
				config.DefaultQueueRedisPoolSize,
			)

		case "minio":
			// MinIO exposes no provider-level connection/client
			// ceiling used by Arena. Do not invent one.
			//
			// CPU, memory and pod scheduling capacity are
			// accounted by the deployment materializer.
			continue

		default:
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"capacity evaluation resource %q has unsupported kind %q",
				resource.Name,
				resource.Kind,
			)
		}

		if err != nil {
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"evaluate capacity for %q: %w",
				resource.Name,
				err,
			)
		}

		if !report.Passed {
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"provider capacity exceeded for %q: demand=%d safe_capacity=%d",
				report.Resource,
				report.Demand,
				report.SafeCapacity,
			)
		}

		file.Resources = append(
			file.Resources,
			report,
		)
	}

	if world.AsyncTransport != nil {
		switch world.AsyncTransport.Provider {
		case "redis_streams":
			// Redis queue demand remains part of the Redis datastore
			// capacity report.

		case "rabbitmq":
			if world.AsyncTransport.RabbitMQCapacity == nil {
				return ProviderCapacityReportFile{}, fmt.Errorf(
					"rabbitmq world requires rabbitmq capacity",
				)
			}

			replicasByRabbitActor, concurrencyByQueue, err :=
				generatedRabbitMQCapacityInputs(
					world.Queues,
					world.Services,
				)
			if err != nil {
				return ProviderCapacityReportFile{}, fmt.Errorf(
					"build rabbitmq capacity inputs: %w",
					err,
				)
			}

			rabbitReport, err := evaluateRabbitMQCapacity(
				*world.AsyncTransport.RabbitMQCapacity,
				world.Queues,
				replicasByRabbitActor,
				concurrencyByQueue,
			)
			if err != nil {
				return ProviderCapacityReportFile{}, fmt.Errorf(
					"evaluate rabbitmq capacity: %w",
					err,
				)
			}

			if !rabbitReport.Passed {
				return ProviderCapacityReportFile{}, fmt.Errorf(
					"rabbitmq provider capacity exceeded",
				)
			}

			file.RabbitMQ = &rabbitReport

		case "kafka":
			if world.AsyncTransport.KafkaCapacity == nil {
				return ProviderCapacityReportFile{}, fmt.Errorf(
					"kafka world requires kafka capacity",
				)
			}

			replicasByKafkaActor, concurrencyByQueue, err :=
				generatedKafkaCapacityInputs(
					world.Queues,
					world.Services,
				)

			if err != nil {
				return ProviderCapacityReportFile{}, fmt.Errorf(
					"build kafka capacity inputs: %w",
					err,
				)
			}

			kafkaReport, err := evaluateKafkaCapacity(
				*world.AsyncTransport.KafkaCapacity,
				world.Queues,
				replicasByKafkaActor,
				concurrencyByQueue,
			)

			if err != nil {
				return ProviderCapacityReportFile{}, fmt.Errorf(
					"evaluate kafka capacity: %w",
					err,
				)
			}

			if !kafkaReport.Passed {
				return ProviderCapacityReportFile{}, fmt.Errorf(
					"kafka provider capacity exceeded",
				)
			}

			file.Kafka = &kafkaReport

		default:
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"capacity evaluation encountered unsupported async provider %q",
				world.AsyncTransport.Provider,
			)
		}
	}

	selectedAsyncProvider := ""

	if world.AsyncTransport != nil {
		selectedAsyncProvider =
			world.AsyncTransport.Provider
	} else if len(world.Queues) > 0 {
		// Redis Streams intentionally preserves the historical
		// Day4A representation: logical queues have Redis backing
		// while World.AsyncTransport remains nil.
		selectedAsyncProvider =
			"redis_streams"
	}

	if selectedAsyncProvider != "" {
		policy, err :=
			currentProviderPolicy()

		if err != nil {
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"load provider policy for async capacity audit: %w",
				err,
			)
		}

		if err := providerAdmitted(
			policy,
			"async_transport",
			selectedAsyncProvider,
		); err != nil {
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"admit selected async provider for capacity audit %q: %w",
				selectedAsyncProvider,
				err,
			)
		}

		candidates, err :=
			evaluateAsyncProviderCandidates(
				policy,
				world.Queues,
				world.Services,
			)

		if err != nil {
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"evaluate async provider candidates: %w",
				err,
			)
		}

		selectedFeasible := false

		for _, candidate := range candidates {

			if candidate.Provider !=
				selectedAsyncProvider {

				continue
			}

			selectedFeasible =
				candidate.Feasible

			break
		}

		if !selectedFeasible {
			return ProviderCapacityReportFile{}, fmt.Errorf(
				"selected async provider %q is not capacity-feasible",
				selectedAsyncProvider,
			)
		}

		file.AsyncTransport =
			&AsyncTransportCapacityAudit{
				SelectedProvider: selectedAsyncProvider,
				Candidates:       candidates,
			}
	}

	return file, nil
}
