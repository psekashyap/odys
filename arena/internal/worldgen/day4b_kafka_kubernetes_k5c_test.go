package worldgen

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

func k5CKafkaRuntime(
	t *testing.T,
) asyncTransportRuntime {
	t.Helper()

	capacity := defaultKafkaCapacity()

	world := WorldSpec{
		Queues: []QueueSpec{
			{
				Name:     "q-k5c",
				Producer: "svc-a",
				Consumer: "svc-b",
			},
		},
		AsyncTransport: &AsyncTransportRealization{
			Provider:     "kafka",
			ResourceName: generatedKafkaResourceName,
			Queues: []string{
				"q-k5c",
			},
			KafkaCapacity: &capacity,
		},
	}

	runtime, err :=
		resolveAsyncTransportRuntime(
			world,
		)
	if err != nil {
		t.Fatal(err)
	}

	return runtime
}

func TestB09K5CKafkaRuntimeResolverAcceptsQualifiedShape(
	t *testing.T,
) {
	runtime := k5CKafkaRuntime(t)

	if runtime.Provider != "kafka" {
		t.Fatalf(
			"provider=%q want kafka",
			runtime.Provider,
		)
	}

	if runtime.ResourceName !=
		generatedKafkaResourceName {
		t.Fatalf(
			"resource=%q want=%q",
			runtime.ResourceName,
			generatedKafkaResourceName,
		)
	}

	if runtime.Legacy {
		t.Fatal(
			"Kafka runtime marked legacy",
		)
	}
}

func TestB09K5CKafkaRuntimeRejectsMalformedCapacityOwnership(
	t *testing.T,
) {
	kafkaCapacity :=
		defaultKafkaCapacity()

	rabbitCapacity :=
		defaultRabbitMQCapacity()

	t.Run(
		"kafka_missing_capacity",
		func(t *testing.T) {
			world := WorldSpec{
				Queues: []QueueSpec{
					{
						Name: "q-a",
					},
				},
				AsyncTransport: &AsyncTransportRealization{
					Provider:     "kafka",
					ResourceName: generatedKafkaResourceName,
					Queues: []string{
						"q-a",
					},
				},
			}

			_, err :=
				resolveAsyncTransportRuntime(
					world,
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"kafka realization requires capacity",
				) {
				t.Fatalf(
					"missing-capacity error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"kafka_invalid_capacity",
		func(t *testing.T) {
			invalid :=
				defaultKafkaCapacity()

			invalid.MaxClients = 0

			world := WorldSpec{
				Queues: []QueueSpec{
					{
						Name: "q-a",
					},
				},
				AsyncTransport: &AsyncTransportRealization{
					Provider:     "kafka",
					ResourceName: generatedKafkaResourceName,
					Queues: []string{
						"q-a",
					},
					KafkaCapacity: &invalid,
				},
			}

			_, err :=
				resolveAsyncTransportRuntime(
					world,
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"capacity must be positive",
				) {
				t.Fatalf(
					"invalid-capacity error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"kafka_with_rabbit_capacity",
		func(t *testing.T) {
			world := WorldSpec{
				Queues: []QueueSpec{
					{
						Name: "q-a",
					},
				},
				AsyncTransport: &AsyncTransportRealization{
					Provider:     "kafka",
					ResourceName: generatedKafkaResourceName,
					Queues: []string{
						"q-a",
					},
					KafkaCapacity:    &kafkaCapacity,
					RabbitMQCapacity: &rabbitCapacity,
				},
			}

			_, err :=
				resolveAsyncTransportRuntime(
					world,
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"must not carry RabbitMQ capacity",
				) {
				t.Fatalf(
					"cross-provider error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"rabbit_with_kafka_capacity",
		func(t *testing.T) {
			world := WorldSpec{
				Queues: []QueueSpec{
					{
						Name: "q-a",
					},
				},
				AsyncTransport: &AsyncTransportRealization{
					Provider:     "rabbitmq",
					ResourceName: generatedRabbitMQResourceName,
					Queues: []string{
						"q-a",
					},
					RabbitMQCapacity: &rabbitCapacity,
					KafkaCapacity:    &kafkaCapacity,
				},
			}

			_, err :=
				resolveAsyncTransportRuntime(
					world,
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"must not carry Kafka capacity",
				) {
				t.Fatalf(
					"cross-provider error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"redis_with_kafka_capacity",
		func(t *testing.T) {
			world := WorldSpec{
				Queues: []QueueSpec{
					{
						Name: "q-a",
					},
				},
				AsyncTransport: &AsyncTransportRealization{
					Provider:     "redis_streams",
					ResourceName: "redis-q",
					Queues: []string{
						"q-a",
					},
					KafkaCapacity: &kafkaCapacity,
				},
			}

			_, err :=
				resolveAsyncTransportRuntime(
					world,
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"must not carry Kafka capacity",
				) {
				t.Fatalf(
					"cross-provider error=%v",
					err,
				)
			}
		},
	)
}

func TestB09K5CKafkaServiceEnvironmentIsProviderSpecific(
	t *testing.T,
) {
	runtime := k5CKafkaRuntime(t)

	cfg := config.Config{
		Consumers: []config.ConsumerConfig{
			{
				Queue: "q-k5c",
			},
		},
	}

	env :=
		serviceEnvironmentForAsyncRuntime(
			cfg,
			runtime,
		)

	values := make(
		map[string]string,
		len(env),
	)

	for _, item := range env {
		values[item.Name] =
			item.Value
	}

	if values["ARENA_ASYNC_TRANSPORT"] !=
		"kafka" {
		t.Fatalf(
			"ARENA_ASYNC_TRANSPORT=%q want kafka",
			values["ARENA_ASYNC_TRANSPORT"],
		)
	}

	if values["ARENA_KAFKA_BROKERS"] !=
		generatedKafkaResourceName+
			":9092" {
		t.Fatalf(
			"ARENA_KAFKA_BROKERS=%q",
			values["ARENA_KAFKA_BROKERS"],
		)
	}

	if _, exists :=
		values["ARENA_RABBITMQ_URL"]; exists {
		t.Fatal(
			"Kafka service env acquired RabbitMQ URL",
		)
	}
}

func TestB09K5CKafkaEnvironmentOmittedWithoutQueueWork(
	t *testing.T,
) {
	runtime := k5CKafkaRuntime(t)

	env :=
		serviceEnvironmentForAsyncRuntime(
			config.Config{},
			runtime,
		)

	for _, item := range env {
		switch item.Name {
		case "ARENA_ASYNC_TRANSPORT":
			t.Fatal(
				"non-queue service acquired async transport env",
			)

		case "ARENA_KAFKA_BROKERS":
			t.Fatal(
				"non-queue service acquired Kafka brokers env",
			)
		}
	}
}

func TestB09K5CKafkaDeploymentUsesQualifiedKRaftContract(
	t *testing.T,
) {
	text :=
		renderKafkaDeployment(
			generatedKafkaResourceName,
		)

	required := []string{
		"name: mq-kafka-001",
		"replicas: 1",
		"automountServiceAccountToken: false",
		"fsGroup: 1000",

		"name: kafka-config",
		"image: __ARENA_KAFKA_IMAGE__",
		`cpu: "__ARENA_KAFKA_CPU__"`,
		`memory: "__ARENA_KAFKA_MEMORY__"`,

		"allowPrivilegeEscalation: false",
		"runAsNonRoot: true",
		"runAsUser: 1000",
		"runAsGroup: 1000",
		"- ALL",

		"containerPort: 9092",
		"containerPort: 9093",

		"/etc/kafka/docker/server.properties",
		"/mnt/shared/config/server.properties",

		"advertised.listeners=PLAINTEXT://localhost:9092",
		"advertised.listeners=PLAINTEXT://mq-kafka-001:9092",
		"listeners=PLAINTEXT://:9092,CONTROLLER://:9093",
		"controller.listener.names=CONTROLLER",

		"/opt/kafka/bin/kafka-broker-api-versions.sh",
		"--bootstrap-server",
		"localhost:9092",

		"mountPath: /mnt/shared/config",
		"mountPath: /var/lib/kafka/data",
		"emptyDir: {}",
	}

	for _, item := range required {
		if !strings.Contains(
			text,
			item,
		) {
			t.Fatalf(
				"Kafka deployment lacks %q:\n%s",
				item,
				text,
			)
		}
	}

	if got := strings.Count(
		text,
		"image: __ARENA_KAFKA_IMAGE__",
	); got != 2 {
		t.Fatalf(
			"Kafka image placeholder occurrences=%d want=2",
			got,
		)
	}

	for _, forbidden := range []string{
		"KAFKA_ADVERTISED_LISTENERS",
		"persistentVolumeClaim:",
		"readOnlyRootFilesystem: true",
		"runAsUser: 0",
		"strimzi.io",
		"kind: Kafka",
	} {
		if strings.Contains(
			text,
			forbidden,
		) {
			t.Fatalf(
				"Kafka deployment contains forbidden %q",
				forbidden,
			)
		}
	}
}

func TestB09K5CKafkaServiceExposesClientPortOnly(
	t *testing.T,
) {
	text :=
		renderKafkaService(
			generatedKafkaResourceName,
		)

	for _, required := range []string{
		"name: mq-kafka-001",
		"name: kafka",
		"port: 9092",
		"targetPort: kafka",
	} {
		if !strings.Contains(
			text,
			required,
		) {
			t.Fatalf(
				"Kafka service lacks %q:\n%s",
				required,
				text,
			)
		}
	}

	if strings.Contains(
		text,
		"9093",
	) {
		t.Fatal(
			"Kafka Service exposed controller port 9093",
		)
	}
}

func TestB09K5CKafkaInfrastructureDispatchEmitsDirectManifests(
	t *testing.T,
) {
	bundle, err :=
		Generate(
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
			"K5-C fixture has no queues",
		)
	}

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
		t.Fatal(err)
	}

	world := bundle.World
	world.Queues = queues
	world.AsyncTransport = realization

	// Isolate addKubernetesTemplates from any manifests that
	// belonged to the originally generated provider.
	files := make(
		map[string][]byte,
		len(bundle.Files),
	)

	for path, raw := range bundle.Files {
		if strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		files[path] =
			append(
				[]byte(nil),
				raw...,
			)
	}

	if err :=
		addKubernetesTemplates(
			files,
			world,
			false,
		); err != nil {
		t.Fatalf(
			"render Kafka Kubernetes bundle: %v",
			err,
		)
	}

	base :=
		"manifests/infra/" +
			generatedKafkaResourceName

	deployment, ok :=
		files[base+"-deployment.yaml"]

	if !ok {
		t.Fatal(
			"Kafka deployment manifest missing",
		)
	}

	service, ok :=
		files[base+"-service.yaml"]

	if !ok {
		t.Fatal(
			"Kafka Service manifest missing",
		)
	}

	if !strings.Contains(
		string(deployment),
		logicalKafkaImage,
	) {
		t.Fatal(
			"Kafka deployment lost logical image placeholder",
		)
	}

	if !strings.Contains(
		string(service),
		"port: 9092",
	) {
		t.Fatal(
			"Kafka Service lacks client port",
		)
	}

	if strings.Contains(
		string(service),
		"9093",
	) {
		t.Fatal(
			"rendered Kafka Service exposed controller port",
		)
	}
}
