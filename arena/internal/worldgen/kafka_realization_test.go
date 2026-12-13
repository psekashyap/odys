package worldgen

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func k5BKafkaFixture(
	t *testing.T,
) Bundle {
	t.Helper()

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
			"K5-B fixture has no logical queues",
		)
	}

	if len(bundle.World.Services) == 0 {
		t.Fatal(
			"K5-B fixture has no services",
		)
	}

	return bundle
}

func k5BKafkaWorld(
	t *testing.T,
) WorldSpec {
	t.Helper()

	bundle := k5BKafkaFixture(t)

	queues := append(
		[]QueueSpec(nil),
		bundle.World.Queues...,
	)

	realization, err :=
		realizeAsyncTransportProvider(
			"kafka",
			queues,
			bundle.World.Datastores,
			bundle.World.Services,
			defaultRabbitMQCapacity(),
		)
	if err != nil {
		t.Fatalf(
			"realize Kafka transport: %v",
			err,
		)
	}

	if realization == nil {
		t.Fatal(
			"Kafka realization is nil",
		)
	}

	world := bundle.World

	world.Queues = queues
	world.AsyncTransport = realization

	return world
}

func TestB09K5BKafkaRealizationPreservesLogicalTopology(
	t *testing.T,
) {
	bundle := k5BKafkaFixture(t)

	before := append(
		[]QueueSpec(nil),
		bundle.World.Queues...,
	)

	queues := append(
		[]QueueSpec(nil),
		before...,
	)

	realization, err :=
		realizeAsyncTransportProvider(
			"kafka",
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
			"Kafka realization is nil",
		)
	}

	if realization.Provider != "kafka" {
		t.Fatalf(
			"provider=%q want kafka",
			realization.Provider,
		)
	}

	if realization.ResourceName !=
		generatedKafkaResourceName {
		t.Fatalf(
			"resource=%q want=%q",
			realization.ResourceName,
			generatedKafkaResourceName,
		)
	}

	if realization.KafkaCapacity == nil {
		t.Fatal(
			"Kafka realization lacks capacity",
		)
	}

	if realization.RabbitMQCapacity != nil {
		t.Fatal(
			"Kafka realization acquired RabbitMQ capacity",
		)
	}

	if realization.KafkaCapacity.Headroom !=
		defaultProviderHeadroom {
		t.Fatalf(
			"Kafka headroom=%v want=%v",
			realization.KafkaCapacity.Headroom,
			defaultProviderHeadroom,
		)
	}

	wantQueues := make(
		[]string,
		0,
		len(before),
	)

	for index := range before {
		wantQueues = append(
			wantQueues,
			before[index].Name,
		)

		if queues[index].Name !=
			before[index].Name ||
			queues[index].Producer !=
				before[index].Producer ||
			queues[index].Consumer !=
				before[index].Consumer {
			t.Fatalf(
				"Kafka realization changed logical topology at queue %d: before=%+v after=%+v",
				index,
				before[index],
				queues[index],
			)
		}

		if queues[index].BackingResource != "" {
			t.Fatalf(
				"Kafka queue %q retained datastore backing %q",
				queues[index].Name,
				queues[index].BackingResource,
			)
		}
	}

	sort.Strings(
		wantQueues,
	)

	if !reflect.DeepEqual(
		realization.Queues,
		wantQueues,
	) {
		t.Fatalf(
			"Kafka realization queues=%v want=%v",
			realization.Queues,
			wantQueues,
		)
	}
}

func TestB09K5BKafkaRealizationIsDeterministic(
	t *testing.T,
) {
	bundle := k5BKafkaFixture(t)

	firstQueues := append(
		[]QueueSpec(nil),
		bundle.World.Queues...,
	)

	secondQueues := append(
		[]QueueSpec(nil),
		bundle.World.Queues...,
	)

	first, err :=
		realizeAsyncTransportProvider(
			"kafka",
			firstQueues,
			bundle.World.Datastores,
			bundle.World.Services,
			defaultRabbitMQCapacity(),
		)
	if err != nil {
		t.Fatal(err)
	}

	second, err :=
		realizeAsyncTransportProvider(
			"kafka",
			secondQueues,
			bundle.World.Datastores,
			bundle.World.Services,
			defaultRabbitMQCapacity(),
		)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(
		first,
		second,
	) {
		t.Fatalf(
			"Kafka realization is nondeterministic:\nfirst=%+v\nsecond=%+v",
			first,
			second,
		)
	}

	if !reflect.DeepEqual(
		firstQueues,
		secondQueues,
	) {
		t.Fatal(
			"Kafka queue realization is nondeterministic",
		)
	}
}

func TestB09K5BKafkaRealizationRejectsDatastoreCollisionBeforeMutation(
	t *testing.T,
) {
	bundle := k5BKafkaFixture(t)

	queues := append(
		[]QueueSpec(nil),
		bundle.World.Queues...,
	)

	before := append(
		[]QueueSpec(nil),
		queues...,
	)

	_, err :=
		realizeAsyncTransportProvider(
			"kafka",
			queues,
			[]DatastoreResourceSpec{
				{
					Name: generatedKafkaResourceName,
					Kind: "redis",
				},
			},
			bundle.World.Services,
			defaultRabbitMQCapacity(),
		)

	if err == nil {
		t.Fatal(
			"Kafka datastore-name collision accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"collides with datastore",
	) {
		t.Fatalf(
			"collision error=%q",
			err,
		)
	}

	if !reflect.DeepEqual(
		queues,
		before,
	) {
		t.Fatal(
			"failed Kafka collision mutated queues",
		)
	}
}

func TestB09K5BKafkaCapacityFailureOccursBeforeQueueMutation(
	t *testing.T,
) {
	const queueCount = 205

	queues := make(
		[]QueueSpec,
		0,
		queueCount,
	)

	for index := 0; index < queueCount; index++ {
		queues = append(
			queues,
			QueueSpec{
				Name: fmt.Sprintf(
					"q-k5b-%03d",
					index,
				),
				Producer:        "svc-a",
				Consumer:        "svc-b",
				BackingResource: "legacy-backing",
			},
		)
	}

	before := append(
		[]QueueSpec(nil),
		queues...,
	)

	_, err :=
		realizeAsyncTransportProvider(
			"kafka",
			queues,
			nil,
			[]ServiceSpec{
				{
					Name: "svc-a",
				},
				{
					Name: "svc-b",
				},
			},
			defaultRabbitMQCapacity(),
		)

	if err == nil {
		t.Fatal(
			"unsafe generated Kafka capacity accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"kafka provider capacity exceeded",
	) {
		t.Fatalf(
			"capacity error=%q",
			err,
		)
	}

	if !reflect.DeepEqual(
		queues,
		before,
	) {
		t.Fatal(
			"failed Kafka capacity gate mutated queues",
		)
	}
}

func TestB09K5BKafkaPhysicalResourceParticipatesInComponents(
	t *testing.T,
) {
	world :=
		k5BKafkaWorld(t)

	components, err :=
		assignComputedComponentsForAsyncTransport(
			world.Services,
			world.Datastores,
			world.Queues,
			world.AsyncTransport,
			world.Bindings,
			world.EntryServices,
		)
	if err != nil {
		t.Fatalf(
			"compute Kafka components: %v",
			err,
		)
	}

	found := 0

	for _, component := range components {
		for _, member := range component.Members {
			if member.Kind !=
				TargetKindResource {
				continue
			}

			if member.Name ==
				generatedKafkaResourceName {
				found++
			}
		}
	}

	if found != 1 {
		t.Fatalf(
			"Kafka physical resource component occurrences=%d want=1",
			found,
		)
	}
}

func TestB09K5BKafkaComponentsRejectRetainedDatastoreBacking(
	t *testing.T,
) {
	world :=
		k5BKafkaWorld(t)

	world.Queues[0].BackingResource =
		"forbidden-kafka-backing"

	_, err :=
		assignComputedComponentsForAsyncTransport(
			world.Services,
			world.Datastores,
			world.Queues,
			world.AsyncTransport,
			world.Bindings,
			world.EntryServices,
		)

	if err == nil {
		t.Fatal(
			"Kafka component realization accepted retained datastore backing",
		)
	}

	if !strings.Contains(
		err.Error(),
		"kafka queue",
	) ||
		!strings.Contains(
			err.Error(),
			"retained datastore backing",
		) {
		t.Fatalf(
			"retained-backing error=%q",
			err,
		)
	}
}
