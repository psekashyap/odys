package worldgen

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

type KafkaCapacitySpec struct {
	MaxClients             int     `json:"max_clients"`
	MaxConsumerGroups      int     `json:"max_consumer_groups"`
	MaxPartitions          int     `json:"max_partitions"`
	MaxConsumerConcurrency int     `json:"max_consumer_concurrency"`
	Headroom               float64 `json:"headroom"`
}

type KafkaCapacityDimensionReport struct {
	Name               string                        `json:"name"`
	ConfiguredCapacity int                           `json:"configured_capacity"`
	Demand             int                           `json:"demand"`
	SafeCapacity       int                           `json:"safe_capacity"`
	Passed             bool                          `json:"passed"`
	Contributors       []ProviderCapacityContributor `json:"contributors"`
}

type KafkaCapacityReport struct {
	Provider         string                         `json:"provider"`
	ReservedHeadroom float64                        `json:"reserved_headroom"`
	Passed           bool                           `json:"passed"`
	Dimensions       []KafkaCapacityDimensionReport `json:"dimensions"`
}

const (
	defaultKafkaMaxClients             = 128
	defaultKafkaMaxConsumerGroups      = 64
	defaultKafkaMaxPartitions          = 256
	defaultKafkaMaxConsumerConcurrency = 128

	// Every Kafka-using arena-node process eagerly owns two
	// long-lived clients before consumer-group clients are added:
	//
	//   1. the ordinary application producer client
	//   2. the dedicated DLQ producer client
	//
	// Keep this constant coupled to the runtime constructor regression.
	kafkaEagerClientsPerReplica = 2
)

func defaultKafkaCapacity() KafkaCapacitySpec {
	return KafkaCapacitySpec{
		MaxClients:             defaultKafkaMaxClients,
		MaxConsumerGroups:      defaultKafkaMaxConsumerGroups,
		MaxPartitions:          defaultKafkaMaxPartitions,
		MaxConsumerConcurrency: defaultKafkaMaxConsumerConcurrency,
		Headroom:               defaultProviderHeadroom,
	}
}

// generatedKafkaCapacityInputs reflects the current generated runtime
// contract without changing any generator topology decisions.
//
// Day4B currently materializes exactly one arena-node replica per service
// and every generated ConsumerConfig uses Concurrency == 1.
func generatedKafkaCapacityInputs(
	queues []QueueSpec,
	services []ServiceSpec,
) (
	map[string]int,
	map[string]int,
	error,
) {
	replicasByActor := make(
		map[string]int,
		len(services),
	)

	for _, service := range services {
		if strings.TrimSpace(service.Name) == "" {
			return nil, nil, fmt.Errorf(
				"Kafka capacity service has empty name",
			)
		}

		if _, duplicate :=
			replicasByActor[service.Name]; duplicate {
			return nil, nil, fmt.Errorf(
				"Kafka capacity duplicate service %q",
				service.Name,
			)
		}

		// Current generated Kubernetes contract:
		// exactly one arena-node replica per service.
		replicasByActor[service.Name] = 1
	}

	concurrencyByQueue := make(
		map[string]int,
		len(queues),
	)

	for _, queue := range queues {
		if strings.TrimSpace(queue.Name) == "" {
			return nil, nil, fmt.Errorf(
				"Kafka capacity queue has empty name",
			)
		}

		if _, duplicate :=
			concurrencyByQueue[queue.Name]; duplicate {
			return nil, nil, fmt.Errorf(
				"Kafka capacity duplicate queue %q",
				queue.Name,
			)
		}

		// Runtime qualification currently permits exactly one worker
		// per ConsumerConfig.
		concurrencyByQueue[queue.Name] = 1
	}

	return replicasByActor, concurrencyByQueue, nil
}

func evaluateKafkaCapacity(
	spec KafkaCapacitySpec,
	queues []QueueSpec,
	replicasByActor map[string]int,
	consumerConcurrencyByQueue map[string]int,
) (KafkaCapacityReport, error) {
	switch {
	case spec.MaxClients <= 0:
		return KafkaCapacityReport{}, fmt.Errorf(
			"kafka max_clients must be > 0",
		)

	case spec.MaxConsumerGroups <= 0:
		return KafkaCapacityReport{}, fmt.Errorf(
			"kafka max_consumer_groups must be > 0",
		)

	case spec.MaxPartitions <= 0:
		return KafkaCapacityReport{}, fmt.Errorf(
			"kafka max_partitions must be > 0",
		)

	case spec.MaxConsumerConcurrency <= 0:
		return KafkaCapacityReport{}, fmt.Errorf(
			"kafka max_consumer_concurrency must be > 0",
		)

	case spec.Headroom < 0 ||
		spec.Headroom >= 1:
		return KafkaCapacityReport{}, fmt.Errorf(
			"kafka headroom must be >= 0 and < 1",
		)

	case len(queues) == 0:
		return KafkaCapacityReport{}, fmt.Errorf(
			"kafka capacity requires at least one logical queue",
		)
	}

	type actorDemand struct {
		consumerClients     int
		consumerConcurrency int
	}

	demandByActor := make(
		map[string]*actorDemand,
	)

	consumerActors := make(
		map[string]struct{},
	)

	seenQueues := make(
		map[string]struct{},
		len(queues),
	)

	for _, queue := range queues {
		if strings.TrimSpace(queue.Name) == "" {
			return KafkaCapacityReport{}, fmt.Errorf(
				"kafka capacity found queue with empty name",
			)
		}

		if _, duplicate :=
			seenQueues[queue.Name]; duplicate {
			return KafkaCapacityReport{}, fmt.Errorf(
				"kafka capacity found duplicate queue %q",
				queue.Name,
			)
		}

		seenQueues[queue.Name] =
			struct{}{}

		if strings.TrimSpace(queue.Producer) == "" {
			return KafkaCapacityReport{}, fmt.Errorf(
				"kafka queue %q has empty producer",
				queue.Name,
			)
		}

		if strings.TrimSpace(queue.Consumer) == "" {
			return KafkaCapacityReport{}, fmt.Errorf(
				"kafka queue %q has empty consumer",
				queue.Name,
			)
		}

		concurrency, ok :=
			consumerConcurrencyByQueue[queue.Name]

		if !ok {
			return KafkaCapacityReport{}, fmt.Errorf(
				"kafka queue %q has no consumer concurrency",
				queue.Name,
			)
		}

		if concurrency <= 0 {
			return KafkaCapacityReport{}, fmt.Errorf(
				"kafka queue %q consumer concurrency must be > 0",
				queue.Name,
			)
		}

		if _, exists :=
			demandByActor[queue.Producer]; !exists {
			demandByActor[queue.Producer] =
				&actorDemand{}
		}

		consumerDemand, exists :=
			demandByActor[queue.Consumer]

		if !exists {
			consumerDemand =
				&actorDemand{}

			demandByActor[queue.Consumer] =
				consumerDemand
		}

		// Runtime contract qualified in K1/K2:
		// every ConsumerConfig.Run owns one independent
		// franz-go group client.
		consumerDemand.consumerClients++

		consumerDemand.consumerConcurrency +=
			concurrency

		// Runtime group ID is the service name. Multiple replicas
		// and multiple consumer clients for the same service remain
		// members of the same logical Kafka consumer group.
		consumerActors[queue.Consumer] =
			struct{}{}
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

	clientContributors := make(
		[]ProviderCapacityContributor,
		0,
		len(actors),
	)

	concurrencyContributors := make(
		[]ProviderCapacityContributor,
		0,
		len(actors),
	)

	clientDemand := 0
	concurrencyDemand := 0

	for _, actor := range actors {
		replicas, ok :=
			replicasByActor[actor]

		if !ok {
			return KafkaCapacityReport{}, fmt.Errorf(
				"kafka actor %q has no replica count",
				actor,
			)
		}

		if replicas <= 0 {
			return KafkaCapacityReport{}, fmt.Errorf(
				"kafka actor %q replicas must be > 0",
				actor,
			)
		}

		runtime :=
			demandByActor[actor]

		// Runtime openKafkaQueue eagerly retains both the ordinary
		// application producer and the dedicated DLQ producer.
		// Each configured consumer adds one distinct group client.
		clientsPerReplica :=
			kafkaEagerClientsPerReplica +
				runtime.consumerClients

		concurrencyPerReplica :=
			runtime.consumerConcurrency

		actorClients :=
			replicas *
				clientsPerReplica

		actorConcurrency :=
			replicas *
				concurrencyPerReplica

		clientDemand +=
			actorClients

		concurrencyDemand +=
			actorConcurrency

		clientContributors = append(
			clientContributors,
			ProviderCapacityContributor{
				Actor:            actor,
				Replicas:         replicas,
				PerReplicaDemand: clientsPerReplica,
				Demand:           actorClients,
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

	// Group identity is service-scoped, not replica-scoped.
	consumerGroupDemand :=
		len(consumerActors)

	// Day4B Kafka qualification currently maps one logical queue to
	// one Kafka topic with exactly one partition.
	partitionDemand :=
		len(queues)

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

	dimensions :=
		[]KafkaCapacityDimensionReport{
			{
				Name:               "clients",
				ConfiguredCapacity: spec.MaxClients,
				Demand:             clientDemand,
				SafeCapacity:       safe(spec.MaxClients),
				Contributors:       clientContributors,
			},
			{
				Name:               "consumer_groups",
				ConfiguredCapacity: spec.MaxConsumerGroups,
				Demand:             consumerGroupDemand,
				SafeCapacity:       safe(spec.MaxConsumerGroups),
				Contributors:       []ProviderCapacityContributor{},
			},
			{
				Name:               "partitions",
				ConfiguredCapacity: spec.MaxPartitions,
				Demand:             partitionDemand,
				SafeCapacity:       safe(spec.MaxPartitions),
				Contributors:       []ProviderCapacityContributor{},
			},
			{
				Name:               "consumer_concurrency",
				ConfiguredCapacity: spec.MaxConsumerConcurrency,
				Demand:             concurrencyDemand,
				SafeCapacity:       safe(spec.MaxConsumerConcurrency),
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

	return KafkaCapacityReport{
		Provider:         "kafka",
		ReservedHeadroom: spec.Headroom,
		Passed:           passed,
		Dimensions:       dimensions,
	}, nil
}
