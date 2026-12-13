package worldgen

import (
	"strings"
	"testing"
)

func TestB05R6B1GeneratedWorldUsesAdmittedAsyncProvider(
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

	provider := "redis_streams"

	if bundle.World.AsyncTransport != nil {
		provider =
			bundle.World.AsyncTransport.Provider
	}

	if err := ProviderAllowedForCapability(
		"async_transport",
		provider,
	); err != nil {
		t.Fatalf(
			"generated async provider %q is not admitted: %v",
			provider,
			err,
		)
	}
}

func TestB05R6B1SyntheticRabbitWorldRendersDirectProvider(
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
			"fixture contains no logical queues",
		)
	}

	world := bundle.World

	queueNames := make(
		[]string,
		0,
		len(world.Queues),
	)

	for i := range world.Queues {
		queueNames = append(
			queueNames,
			world.Queues[i].Name,
		)

		// Synthetic Rabbit realization owns the async backing.
		world.Queues[i].BackingResource = ""
	}

	capacity := defaultRabbitMQCapacity()

	world.AsyncTransport =
		&AsyncTransportRealization{
			Provider:         "rabbitmq",
			ResourceName:     "mq-rabbit-001",
			Queues:           queueNames,
			RabbitMQCapacity: &capacity,
		}

	files := make(
		map[string][]byte,
		len(bundle.Files),
	)

	for path, raw := range bundle.Files {
		files[path] = append(
			[]byte(nil),
			raw...,
		)
	}

	if err := addKubernetesTemplates(
		files,
		world,
		false,
	); err != nil {
		t.Fatalf(
			"render Rabbit world: %v",
			err,
		)
	}

	deploymentPath :=
		"manifests/infra/" +
			"mq-rabbit-001-deployment.yaml"

	servicePath :=
		"manifests/infra/" +
			"mq-rabbit-001-service.yaml"

	deployment, ok := files[deploymentPath]
	if !ok {
		t.Fatalf(
			"Rabbit deployment missing %q",
			deploymentPath,
		)
	}

	service, ok := files[servicePath]
	if !ok {
		t.Fatalf(
			"Rabbit service missing %q",
			servicePath,
		)
	}

	deploymentText := string(deployment)

	for _, required := range []string{
		"__ARENA_RABBITMQ_IMAGE__",
		"__ARENA_RABBITMQ_CPU__",
		"__ARENA_RABBITMQ_MEMORY__",
		"containerPort: 5672",
		"rabbitmq-diagnostics",
		"startupProbe:",
		"readinessProbe:",
		"runAsUser: 100",
		"runAsGroup: 101",
	} {
		if !strings.Contains(
			deploymentText,
			required,
		) {
			t.Fatalf(
				"Rabbit deployment lacks %q",
				required,
			)
		}
	}

	if !strings.Contains(
		string(service),
		"port: 5672",
	) {
		t.Fatal(
			"Rabbit Service lacks AMQP port 5672",
		)
	}

	actors := make(
		map[string]struct{},
	)

	for _, queue := range world.Queues {
		actors[queue.Producer] =
			struct{}{}

		actors[queue.Consumer] =
			struct{}{}
	}

	for actor := range actors {
		path :=
			"manifests/services/" +
				actor +
				"/deployment.yaml"

		raw, ok := files[path]
		if !ok {
			t.Fatalf(
				"queue actor %q deployment missing",
				actor,
			)
		}

		text := string(raw)

		for _, required := range []string{
			"ARENA_ASYNC_TRANSPORT",
			`value: "rabbitmq"`,
			"ARENA_RABBITMQ_URL",
			"mq-rabbit-001:5672",
		} {
			if !strings.Contains(
				text,
				required,
			) {
				t.Fatalf(
					"actor %q lacks %q",
					actor,
					required,
				)
			}
		}

		if strings.Contains(
			text,
			"ARENA_REDIS_ADDR",
		) {
			t.Fatalf(
				"Rabbit actor %q retained queue Redis address",
				actor,
			)
		}

		if strings.Contains(
			text,
			"ARENA_REDIS_POOL_SIZE",
		) {
			t.Fatalf(
				"Rabbit actor %q retained queue Redis pool",
				actor,
			)
		}
	}
}

func TestB05R6B1RabbitRealizationRejectsIncompleteQueueSet(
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

	if len(bundle.World.Queues) < 2 {
		t.Fatal(
			"fixture needs at least two queues",
		)
	}

	capacity := defaultRabbitMQCapacity()

	world := bundle.World

	world.AsyncTransport =
		&AsyncTransportRealization{
			Provider:     "rabbitmq",
			ResourceName: "mq-rabbit-001",
			Queues: []string{
				world.Queues[0].Name,
			},
			RabbitMQCapacity: &capacity,
		}

	if _, err :=
		resolveAsyncTransportRuntime(
			world,
		); err == nil {
		t.Fatal(
			"incomplete Rabbit queue realization accepted",
		)
	}
}

func TestB05R6B1RabbitRealizationRejectsDatastoreNameCollision(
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

	if len(bundle.World.Queues) == 0 ||
		len(bundle.World.Datastores) == 0 {
		t.Fatal(
			"fixture requires queues and datastores",
		)
	}

	queueNames := make(
		[]string,
		0,
		len(bundle.World.Queues),
	)

	for _, queue := range bundle.World.Queues {
		queueNames = append(
			queueNames,
			queue.Name,
		)
	}

	capacity := defaultRabbitMQCapacity()

	world := bundle.World

	world.AsyncTransport =
		&AsyncTransportRealization{
			Provider:         "rabbitmq",
			ResourceName:     world.Datastores[0].Name,
			Queues:           queueNames,
			RabbitMQCapacity: &capacity,
		}

	if _, err :=
		resolveAsyncTransportRuntime(
			world,
		); err == nil {
		t.Fatal(
			"Rabbit resource/datastore name collision accepted",
		)
	}
}
