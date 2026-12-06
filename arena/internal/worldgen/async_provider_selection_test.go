package worldgen

import (
	"bytes"
	"reflect"
	"testing"
)

func TestB05R6C1SelectorIsDeterministicAndOrderIndependent(
	t *testing.T,
) {
	input := baseGenerationInput(
		51001,
		"medium_mixed",
	)

	first, err := selectDeterministicProvider(
		input,
		ProviderPolicySHA256(),
		"async_transport",
		[]string{
			"rabbitmq",
			"redis_streams",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	second, err := selectDeterministicProvider(
		input,
		ProviderPolicySHA256(),
		"async_transport",
		[]string{
			"redis_streams",
			"rabbitmq",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if first != second {
		t.Fatalf(
			"candidate ordering changed provider %q != %q",
			first,
			second,
		)
	}

	seen := map[string]bool{}

	for seed := int64(51000); seed < 51128; seed++ {
		testInput := baseGenerationInput(
			seed,
			"medium_mixed",
		)

		provider, err := selectDeterministicProvider(
			testInput,
			ProviderPolicySHA256(),
			"async_transport",
			[]string{
				"rabbitmq",
				"redis_streams",
			},
		)
		if err != nil {
			t.Fatalf(
				"seed=%d: %v",
				seed,
				err,
			)
		}

		seen[provider] = true

		repeat, err := selectDeterministicProvider(
			testInput,
			ProviderPolicySHA256(),
			"async_transport",
			[]string{
				"rabbitmq",
				"redis_streams",
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		if repeat != provider {
			t.Fatalf(
				"seed=%d nondeterministic provider",
				seed,
			)
		}
	}

	if !seen["rabbitmq"] || !seen["redis_streams"] {
		t.Fatalf(
			"selector distribution=%v want both providers",
			seen,
		)
	}
}

func TestB05R6C1SelectorRejectsEmptyCandidateSet(
	t *testing.T,
) {
	_, err := selectDeterministicProvider(
		baseGenerationInput(
			51001,
			"medium_mixed",
		),
		ProviderPolicySHA256(),
		"async_transport",
		nil,
	)

	if err == nil {
		t.Fatal(
			"empty provider candidate set accepted",
		)
	}
}

func TestB05R6C1CurrentPolicyProducesDeterministicAdmittedAsyncGeneration(
	t *testing.T,
) {
	input := baseGenerationInput(
		46001,
		"medium_mixed",
	)

	first, err := Generate(input)
	if err != nil {
		t.Fatal(err)
	}

	second, err := Generate(input)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(
		first.Files["world.json"],
		second.Files["world.json"],
	) {
		t.Fatal(
			"same tuple produced different world.json bytes",
		)
	}

	provider := "redis_streams"

	if first.World.AsyncTransport != nil {
		provider =
			first.World.AsyncTransport.Provider
	}

	if err := ProviderAllowedForCapability(
		"async_transport",
		provider,
	); err != nil {
		t.Fatalf(
			"generated provider %q is not admitted: %v",
			provider,
			err,
		)
	}
}

func TestB05R6C1RabbitRealizationPreservesLogicalQueueTopology(
	t *testing.T,
) {
	bundle, err := Generate(
		baseGenerationInput(
			46001,
			"medium_mixed",
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(bundle.World.Queues) == 0 {
		t.Fatal(
			"fixture has no queues",
		)
	}

	queues := append(
		[]QueueSpec(nil),
		bundle.World.Queues...,
	)

	type logicalQueue struct {
		Name     string
		Producer string
		Consumer string
	}

	before := make(
		[]logicalQueue,
		0,
		len(queues),
	)

	for _, queue := range queues {
		before = append(
			before,
			logicalQueue{
				Name:     queue.Name,
				Producer: queue.Producer,
				Consumer: queue.Consumer,
			},
		)
	}

	realization, err := realizeAsyncTransportProvider(
		"rabbitmq",
		queues,
		bundle.World.Datastores,
		bundle.World.Services,
		defaultRabbitMQCapacity(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if realization == nil {
		t.Fatal(
			"Rabbit realization is nil",
		)
	}

	if realization.Provider != "rabbitmq" {
		t.Fatalf(
			"provider=%q",
			realization.Provider,
		)
	}

	if realization.ResourceName != generatedRabbitMQResourceName {
		t.Fatalf(
			"resource=%q",
			realization.ResourceName,
		)
	}

	after := make(
		[]logicalQueue,
		0,
		len(queues),
	)

	for _, queue := range queues {
		after = append(
			after,
			logicalQueue{
				Name:     queue.Name,
				Producer: queue.Producer,
				Consumer: queue.Consumer,
			},
		)

		if queue.BackingResource != "" {
			t.Fatalf(
				"Rabbit queue %q retained datastore backing %q",
				queue.Name,
				queue.BackingResource,
			)
		}
	}

	if !reflect.DeepEqual(before, after) {
		t.Fatal(
			"provider realization changed logical queue topology",
		)
	}
}

func TestB05R6C1RabbitRealizationRejectsUnsafeCapacity(
	t *testing.T,
) {
	bundle, err := Generate(
		baseGenerationInput(
			46001,
			"medium_mixed",
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(bundle.World.Queues) == 0 {
		t.Fatal(
			"fixture has no queues",
		)
	}

	queues := append(
		[]QueueSpec(nil),
		bundle.World.Queues...,
	)

	unsafe := defaultRabbitMQCapacity()
	unsafe.MaxChannels = 1

	_, err = realizeAsyncTransportProvider(
		"rabbitmq",
		queues,
		bundle.World.Datastores,
		bundle.World.Services,
		unsafe,
	)

	if err == nil {
		t.Fatal(
			"unsafe RabbitMQ capacity accepted",
		)
	}

	// Capacity rejection must happen before queue mutation.
	if !reflect.DeepEqual(
		queues,
		bundle.World.Queues,
	) {
		t.Fatal(
			"failed Rabbit capacity mutated queue state",
		)
	}
}
