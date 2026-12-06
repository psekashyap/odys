package worldgen

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestB09K6CEmitQualificationOnlyKafkaBundle(
	t *testing.T,
) {
	outDir := os.Getenv(
		"ARENA_K6C_BUNDLE_DIR",
	)
	if outDir == "" {
		t.Skip(
			"ARENA_K6C_BUNDLE_DIR is not set",
		)
	}

	// Use an ordinary policy-admitted generated world as structural input.
	// Kafka itself remains unqualified/unselectable in canonical policy.
	bundle, err := Generate(
		baseGenerationInput(
			46001,
			"small_sparse",
		),
	)
	if err != nil {
		t.Fatalf(
			"generate structural qualification world: %v",
			err,
		)
	}

	if len(bundle.World.Queues) == 0 {
		t.Fatal(
			"K6-C qualification fixture has no queues",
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
		t.Fatalf(
			"realize qualification-only Kafka transport: %v",
			err,
		)
	}

	if realization == nil {
		t.Fatal(
			"qualification-only Kafka realization is nil",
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

	world := bundle.World
	world.Queues = queues
	world.AsyncTransport = realization

	// Re-render the complete Kubernetes surface from non-manifest
	// deterministic inputs. Never retain manifests produced for the
	// originally selected canonical provider.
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
			"render qualification-only Kafka Kubernetes bundle: %v",
			err,
		)
	}

	required := []string{
		"manifests/namespace.yaml",
		"manifests/infra/mq-kafka-001-deployment.yaml",
		"manifests/infra/mq-kafka-001-service.yaml",
		"manifests/infra/otel-configmap.yaml",
		"manifests/infra/otel-deployment.yaml",
		"manifests/infra/otel-service.yaml",
		"manifests/traffic/configmap.yaml",
		"manifests/traffic/deployment.yaml",
	}

	for _, path := range required {
		raw, present := files[path]
		if !present || len(raw) == 0 {
			t.Fatalf(
				"qualification bundle missing %q",
				path,
			)
		}
	}

	kafkaDeployment :=
		string(
			files["manifests/infra/mq-kafka-001-deployment.yaml"],
		)

	for _, requiredText := range []string{
		"name: mq-kafka-001",
		"name: kafka-config",
		"name: kafka",
		"__ARENA_KAFKA_IMAGE__",
		"advertised.listeners=PLAINTEXT://mq-kafka-001:9092",
		"controller.listener.names=CONTROLLER",
		"containerPort: 9092",
		"containerPort: 9093",
	} {
		if !strings.Contains(
			kafkaDeployment,
			requiredText,
		) {
			t.Fatalf(
				"Kafka deployment lacks %q",
				requiredText,
			)
		}
	}

	for _, forbidden := range []string{
		"KAFKA_ADVERTISED_LISTENERS",
		"kind: StatefulSet",
		"kind: PersistentVolumeClaim",
	} {
		if strings.Contains(
			kafkaDeployment,
			forbidden,
		) {
			t.Fatalf(
				"Kafka deployment contains forbidden %q",
				forbidden,
			)
		}
	}

	kafkaWiredServices := 0

	for path, raw := range files {
		if !strings.HasPrefix(
			path,
			"manifests/services/",
		) ||
			!strings.HasSuffix(
				path,
				"/deployment.yaml",
			) {
			continue
		}

		text := string(raw)

		hasTransport := strings.Contains(
			text,
			"ARENA_ASYNC_TRANSPORT",
		) &&
			strings.Contains(
				text,
				`value: "kafka"`,
			)

		hasBroker := strings.Contains(
			text,
			"ARENA_KAFKA_BROKERS",
		) &&
			strings.Contains(
				text,
				"mq-kafka-001:9092",
			)

		if hasTransport != hasBroker {
			t.Fatalf(
				"incomplete Kafka runtime wiring in %s",
				path,
			)
		}

		if hasTransport {
			kafkaWiredServices++
		}
	}

	if kafkaWiredServices == 0 {
		t.Fatal(
			"no service deployment acquired Kafka runtime wiring",
		)
	}

	bundle.World = world
	bundle.Files = files

	if err := os.MkdirAll(
		outDir,
		0o700,
	); err != nil {
		t.Fatalf(
			"create K6-C output directory: %v",
			err,
		)
	}

	raw, err := json.MarshalIndent(
		bundle,
		"",
		"  ",
	)
	if err != nil {
		t.Fatalf(
			"encode K6-C qualification bundle: %v",
			err,
		)
	}

	raw = append(
		raw,
		'\n',
	)

	outPath := filepath.Join(
		outDir,
		"qualification_bundle.json",
	)

	if err := os.WriteFile(
		outPath,
		raw,
		0o600,
	); err != nil {
		t.Fatalf(
			"write K6-C qualification bundle: %v",
			err,
		)
	}

	sum := sha256.Sum256(raw)

	t.Logf(
		"K6C_QUALIFICATION_BUNDLE=PASS provider=%s resource=%s queues=%d kafka_wired_services=%d artifact_sha256=%s output=%s",
		realization.Provider,
		realization.ResourceName,
		len(queues),
		kafkaWiredServices,
		hex.EncodeToString(sum[:]),
		outPath,
	)
}
