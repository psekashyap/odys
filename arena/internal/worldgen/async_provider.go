package worldgen

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"
)

const (
	asyncProviderSelectionDomain  = "async-transport-v1"
	generatedRabbitMQResourceName = "mq-rabbit-001"
	generatedKafkaResourceName    = "mq-kafka-001"
)

type providerSelectionMaterial struct {
	Domain               string                      `json:"domain"`
	Capability           string                      `json:"capability"`
	Input                generationSelectionIdentity `json:"input"`
	ProviderPolicySHA256 string                      `json:"provider_policy_sha256"`
	Candidates           []string                    `json:"candidates"`
}

// selectDeterministicProvider deliberately does not consume the
// generator topology PRNG.
//
// Selection is a pure function of:
//   - the GenerationInput topology identity (selectionIdentity)
//   - canonical provider-policy SHA-256
//   - capability name
//   - sorted provider candidates
//
// No second rand.Rand is constructed.
func selectDeterministicProvider(
	input GenerationInput,
	providerPolicySHA256 string,
	capability string,
	candidates []string,
) (string, error) {
	if strings.TrimSpace(providerPolicySHA256) == "" {
		return "", fmt.Errorf(
			"provider policy sha256 is required",
		)
	}

	if strings.TrimSpace(capability) == "" {
		return "", fmt.Errorf(
			"provider capability is required",
		)
	}

	if len(candidates) == 0 {
		return "", fmt.Errorf(
			"no provider candidates for capability %q",
			capability,
		)
	}

	sorted := append(
		[]string(nil),
		candidates...,
	)

	sort.Strings(sorted)

	for i, provider := range sorted {
		if strings.TrimSpace(provider) == "" {
			return "", fmt.Errorf(
				"provider candidate is empty",
			)
		}

		if i > 0 && provider == sorted[i-1] {
			return "", fmt.Errorf(
				"duplicate provider candidate %q",
				provider,
			)
		}
	}

	material := providerSelectionMaterial{
		Domain:               asyncProviderSelectionDomain,
		Capability:           capability,
		Input:                input.selectionIdentity(),
		ProviderPolicySHA256: providerPolicySHA256,
		Candidates:           sorted,
	}

	raw, err := canonicalJSON(material)
	if err != nil {
		return "", fmt.Errorf(
			"serialize deterministic provider selection material: %w",
			err,
		)
	}

	sum := sha256.Sum256(raw)

	// Interpret the first 64 digest bits as an unsigned big-endian value.
	// This provides deterministic selection without another PRNG.
	var value uint64

	for i := 0; i < 8; i++ {
		value = (value << 8) | uint64(sum[i])
	}

	index := int(value % uint64(len(sorted)))

	return sorted[index], nil
}

func selectAsyncTransportProvider(
	input GenerationInput,
	policy providerPolicyDocument,
) (string, error) {
	candidates, exists := policy.AllowedProviders["async_transport"]
	if !exists {
		return "", fmt.Errorf(
			"provider policy has no async_transport allowed-provider set",
		)
	}

	selected, err := selectDeterministicProvider(
		input,
		ProviderPolicySHA256(),
		"async_transport",
		candidates,
	)
	if err != nil {
		return "", err
	}

	// Deterministic selection never bypasses admission.
	if err := providerAdmitted(
		policy,
		"async_transport",
		selected,
	); err != nil {
		return "", fmt.Errorf(
			"admit selected async provider %q: %w",
			selected,
			err,
		)
	}

	return selected, nil
}

func evaluateAsyncProviderCandidates(
	policy providerPolicyDocument,
	queues []QueueSpec,
	services []ServiceSpec,
) ([]AsyncProviderCandidateCapacityReport, error) {
	candidates, exists :=
		policy.AllowedProviders["async_transport"]

	if !exists {
		return nil, fmt.Errorf(
			"provider policy has no async_transport allowed-provider set",
		)
	}

	evaluations := make(
		[]AsyncProviderCandidateCapacityReport,
		0,
		len(candidates),
	)

	for _, provider := range candidates {
		if err := providerAdmitted(
			policy,
			"async_transport",
			provider,
		); err != nil {
			return nil, fmt.Errorf(
				"admit async provider candidate %q: %w",
				provider,
				err,
			)
		}

		evaluation :=
			AsyncProviderCandidateCapacityReport{
				Provider: provider,
			}

		switch provider {
		case "redis_streams":
			// Redis Streams remains capacity-feasible here.
			// Queue demand is accounted in the Redis datastore
			// capacity report during world capacity evaluation.
			evaluation.Feasible = true

		case "rabbitmq":
			replicasByActor, concurrencyByQueue, err :=
				generatedRabbitMQCapacityInputs(
					queues,
					services,
				)
			if err != nil {
				return nil, fmt.Errorf(
					"build RabbitMQ feasibility inputs: %w",
					err,
				)
			}

			report, err := evaluateRabbitMQCapacity(
				defaultRabbitMQCapacity(),
				queues,
				replicasByActor,
				concurrencyByQueue,
			)
			if err != nil {
				return nil, fmt.Errorf(
					"evaluate RabbitMQ feasibility: %w",
					err,
				)
			}

			evaluation.Feasible = report.Passed
			evaluation.RabbitMQ = &report

		case "kafka":
			replicasByActor, concurrencyByQueue, err :=
				generatedKafkaCapacityInputs(
					queues,
					services,
				)
			if err != nil {
				return nil, fmt.Errorf(
					"build Kafka feasibility inputs: %w",
					err,
				)
			}

			report, err := evaluateKafkaCapacity(
				defaultKafkaCapacity(),
				queues,
				replicasByActor,
				concurrencyByQueue,
			)
			if err != nil {
				return nil, fmt.Errorf(
					"evaluate Kafka feasibility: %w",
					err,
				)
			}

			evaluation.Feasible = report.Passed
			evaluation.Kafka = &report

		default:
			return nil, fmt.Errorf(
				"unsupported async transport provider %q",
				provider,
			)
		}

		evaluations = append(
			evaluations,
			evaluation,
		)
	}

	return evaluations, nil
}

func capacityFeasibleAsyncProviders(
	policy providerPolicyDocument,
	queues []QueueSpec,
	services []ServiceSpec,
) ([]string, error) {
	evaluations, err :=
		evaluateAsyncProviderCandidates(
			policy,
			queues,
			services,
		)

	if err != nil {
		return nil, err
	}

	feasible := make(
		[]string,
		0,
		len(evaluations),
	)

	for _, evaluation := range evaluations {
		if evaluation.Feasible {
			feasible = append(
				feasible,
				evaluation.Provider,
			)
		}
	}

	if len(feasible) == 0 {
		return nil, fmt.Errorf(
			"no capacity-feasible async transport providers",
		)
	}

	return feasible, nil
}

func selectCapacityFeasibleAsyncTransportProvider(
	input GenerationInput,
	policy providerPolicyDocument,
	queues []QueueSpec,
	services []ServiceSpec,
) (string, error) {
	candidates, err := capacityFeasibleAsyncProviders(
		policy,
		queues,
		services,
	)
	if err != nil {
		return "", err
	}

	requested :=
		strings.TrimSpace(
			input.RequestedAsyncProvider,
		)

	if requested != "" {
		if err := providerAdmitted(
			policy,
			"async_transport",
			requested,
		); err != nil {
			return "", fmt.Errorf(
				"requested async provider %q is not admitted: %w",
				requested,
				err,
			)
		}

		for _, candidate := range candidates {
			if candidate == requested {
				return requested, nil
			}
		}

		return "", fmt.Errorf(
			"requested async provider %q is not capacity-feasible",
			requested,
		)
	}

	return selectDeterministicProvider(
		input,
		ProviderPolicySHA256(),
		"async_transport",
		candidates,
	)
}

func generatedRabbitMQCapacityInputs(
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
				"RabbitMQ capacity service has empty name",
			)
		}

		if _, duplicate := replicasByActor[service.Name]; duplicate {
			return nil, nil, fmt.Errorf(
				"RabbitMQ capacity duplicate service %q",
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
				"RabbitMQ capacity queue has empty name",
			)
		}

		if _, duplicate := concurrencyByQueue[queue.Name]; duplicate {
			return nil, nil, fmt.Errorf(
				"RabbitMQ capacity duplicate queue %q",
				queue.Name,
			)
		}

		// Generated ConsumerConfig.Concurrency is currently 1.
		concurrencyByQueue[queue.Name] = 1
	}

	return replicasByActor, concurrencyByQueue, nil
}

func realizeAsyncTransportProvider(
	provider string,
	queues []QueueSpec,
	datastores []DatastoreResourceSpec,
	services []ServiceSpec,
	rabbitCapacity RabbitMQCapacitySpec,
) (*AsyncTransportRealization, error) {
	if len(queues) == 0 {
		if provider != "" {
			return nil, fmt.Errorf(
				"async provider %q selected without logical queues",
				provider,
			)
		}

		return nil, nil
	}

	switch provider {
	case "redis_streams":
		if err := assignQueueBacking(
			queues,
			datastores,
		); err != nil {
			return nil, err
		}

		// Preserve the historical Redis-world bytes and runtime behavior.
		// nil realization remains the historical Redis representation.
		return nil, nil

	case "rabbitmq":
		for _, datastore := range datastores {
			if datastore.Name == generatedRabbitMQResourceName {
				return nil, fmt.Errorf(
					"RabbitMQ resource %q collides with datastore",
					generatedRabbitMQResourceName,
				)
			}
		}

		replicasByActor, concurrencyByQueue, err :=
			generatedRabbitMQCapacityInputs(
				queues,
				services,
			)
		if err != nil {
			return nil, err
		}

		report, err := evaluateRabbitMQCapacity(
			rabbitCapacity,
			queues,
			replicasByActor,
			concurrencyByQueue,
		)
		if err != nil {
			return nil, fmt.Errorf(
				"evaluate generated RabbitMQ capacity: %w",
				err,
			)
		}

		if !report.Passed {
			return nil, fmt.Errorf(
				"rabbitmq provider capacity exceeded",
			)
		}

		queueNames := make(
			[]string,
			0,
			len(queues),
		)

		// Mutation occurs only after capacity has fully passed.
		for i := range queues {
			queueNames = append(
				queueNames,
				queues[i].Name,
			)

			queues[i].BackingResource = ""
		}

		sort.Strings(queueNames)

		capacity := rabbitCapacity

		return &AsyncTransportRealization{
			Provider:         "rabbitmq",
			ResourceName:     generatedRabbitMQResourceName,
			Queues:           queueNames,
			RabbitMQCapacity: &capacity,
		}, nil

	case "kafka":
		for _, datastore := range datastores {
			if datastore.Name == generatedKafkaResourceName {
				return nil, fmt.Errorf(
					"Kafka resource %q collides with datastore",
					generatedKafkaResourceName,
				)
			}
		}

		replicasByActor, concurrencyByQueue, err :=
			generatedKafkaCapacityInputs(
				queues,
				services,
			)
		if err != nil {
			return nil, fmt.Errorf(
				"build generated Kafka capacity inputs: %w",
				err,
			)
		}

		capacity := defaultKafkaCapacity()

		report, err := evaluateKafkaCapacity(
			capacity,
			queues,
			replicasByActor,
			concurrencyByQueue,
		)
		if err != nil {
			return nil, fmt.Errorf(
				"evaluate generated Kafka capacity: %w",
				err,
			)
		}

		if !report.Passed {
			return nil, fmt.Errorf(
				"kafka provider capacity exceeded",
			)
		}

		queueNames := make(
			[]string,
			0,
			len(queues),
		)

		// Mutation occurs only after every validation and
		// capacity gate has passed.
		for i := range queues {
			queueNames = append(
				queueNames,
				queues[i].Name,
			)

			queues[i].BackingResource = ""
		}

		sort.Strings(queueNames)

		return &AsyncTransportRealization{
			Provider:      "kafka",
			ResourceName:  generatedKafkaResourceName,
			Queues:        queueNames,
			KafkaCapacity: &capacity,
		}, nil

	default:
		return nil, fmt.Errorf(
			"unsupported async transport provider %q",
			provider,
		)
	}
}
