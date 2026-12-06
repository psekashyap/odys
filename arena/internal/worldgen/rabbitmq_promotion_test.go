package worldgen

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

const r6DCOldPolicySHA256 = "e5db3a147600bebbfd09817b0bf48d440" +
	"4e7356db9d1abfb8b2098aef5af395e"

func r6DCGeneratedAsyncProvider(
	world WorldSpec,
) string {
	if world.AsyncTransport == nil {
		return "redis_streams"
	}

	return world.AsyncTransport.Provider
}

func TestB05R6DCPolicyKeepsRabbitQualifiedAfterMinIOPromotion(
	t *testing.T,
) {
	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatal(err)
	}

	rabbit :=
		policy.QualificationSnapshot["rabbitmq"]

	if rabbit.Status != providerStatusQualified {
		t.Fatalf(
			"Rabbit status=%q want qualified",
			rabbit.Status,
		)
	}

	for _, gate := range rabbit.RequiredQualification {
		if rabbit.Qualification[gate] != "green" {
			t.Fatalf(
				"Rabbit qualification %s=%q want green",
				gate,
				rabbit.Qualification[gate],
			)
		}
	}

	if err := ProviderAllowedForCapability(
		"async_transport",
		"rabbitmq",
	); err != nil {
		t.Fatalf(
			"qualified Rabbit rejected after MinIO promotion: %v",
			err,
		)
	}

	minio :=
		policy.QualificationSnapshot["minio"]

	if minio.Status != providerStatusQualified {
		t.Fatalf(
			"MinIO status=%q want qualified",
			minio.Status,
		)
	}

	for _, gate := range minio.RequiredQualification {
		if minio.Qualification[gate] != "green" {
			t.Fatalf(
				"MinIO qualification %s=%q want green",
				gate,
				minio.Qualification[gate],
			)
		}
	}

	if err := ProviderAllowedForCapability(
		"object_store",
		"minio",
	); err != nil {
		t.Fatalf(
			"qualified MinIO rejected after promotion: %v",
			err,
		)
	}

	if ProviderPolicySHA256() ==
		r6DCOldPolicySHA256 {
		t.Fatal(
			"later provider promotions did not change canonical policy identity",
		)
	}
}

func TestB09K7OrdinaryGenerationProducesAdmittedAsyncProvidersDeterministically(
	t *testing.T,
) {
	seen := map[string]bool{}

	var kafkaSeed int64
	var rabbitSeed int64
	var redisSeed int64

	for seed := int64(52000); seed < 52400; seed++ {
		input := baseGenerationInput(
			seed,
			"medium_mixed",
		)

		bundle, err := Generate(input)
		// Generation config v3 fails closed on drafts that cannot execute
		// their own traffic (D6-RC-02); like any non-matching world they
		// are skipped by this scan.
		if errors.Is(err, ErrWorldInfeasible) {
			continue
		}
		if err != nil {
			t.Fatalf(
				"seed=%d: %v",
				seed,
				err,
			)
		}

		if len(bundle.World.Queues) == 0 {
			continue
		}

		provider :=
			r6DCGeneratedAsyncProvider(
				bundle.World,
			)

		if err := ProviderAllowedForCapability(
			"async_transport",
			provider,
		); err != nil {
			t.Fatalf(
				"seed=%d provider=%q not admitted: %v",
				seed,
				provider,
				err,
			)
		}

		switch provider {
		case "redis_streams":
			seen[provider] = true

			if redisSeed == 0 {
				redisSeed = seed
			}

			if bundle.World.AsyncTransport != nil {
				t.Fatalf(
					"seed=%d Redis generation lost legacy nil realization",
					seed,
				)
			}

			for _, queue := range bundle.World.Queues {
				if queue.BackingResource == "" {
					t.Fatalf(
						"seed=%d Redis queue %q has empty backing",
						seed,
						queue.Name,
					)
				}
			}

		case "kafka":
			seen[provider] = true

			if kafkaSeed == 0 {
				kafkaSeed = seed
			}

			realization :=
				bundle.World.AsyncTransport

			if realization == nil {
				t.Fatalf(
					"seed=%d Kafka provider lacks realization",
					seed,
				)
			}

			if realization.Provider != "kafka" {
				t.Fatalf(
					"seed=%d Kafka realization provider=%q",
					seed,
					realization.Provider,
				)
			}

			if realization.ResourceName == "" {
				t.Fatalf(
					"seed=%d Kafka resource name empty",
					seed,
				)
			}

			for _, queue := range bundle.World.Queues {
				if queue.BackingResource != "" {
					t.Fatalf(
						"seed=%d Kafka queue %q retained backing %q",
						seed,
						queue.Name,
						queue.BackingResource,
					)
				}
			}

			repeat, err := Generate(input)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(
				bundle,
				repeat,
			) {
				t.Fatalf(
					"seed=%d Kafka bundle is not byte/datum deterministic",
					seed,
				)
			}

		case "rabbitmq":
			seen[provider] = true

			if rabbitSeed == 0 {
				rabbitSeed = seed
			}

			realization :=
				bundle.World.AsyncTransport

			if realization == nil {
				t.Fatalf(
					"seed=%d Rabbit provider lacks realization",
					seed,
				)
			}

			if realization.ResourceName == "" {
				t.Fatalf(
					"seed=%d Rabbit resource name empty",
					seed,
				)
			}

			if realization.RabbitMQCapacity == nil {
				t.Fatalf(
					"seed=%d Rabbit capacity missing",
					seed,
				)
			}

			for _, queue := range bundle.World.Queues {
				if queue.BackingResource != "" {
					t.Fatalf(
						"seed=%d Rabbit queue %q retained backing %q",
						seed,
						queue.Name,
						queue.BackingResource,
					)
				}
			}

			deploymentPath :=
				"manifests/infra/" +
					realization.ResourceName +
					"-deployment.yaml"

			servicePath :=
				"manifests/infra/" +
					realization.ResourceName +
					"-service.yaml"

			if _, ok :=
				bundle.Files[deploymentPath]; !ok {
				t.Fatalf(
					"seed=%d Rabbit deployment missing %q",
					seed,
					deploymentPath,
				)
			}

			if _, ok :=
				bundle.Files[servicePath]; !ok {
				t.Fatalf(
					"seed=%d Rabbit service missing %q",
					seed,
					servicePath,
				)
			}

			if !bytes.Contains(
				bundle.Files["private/provider_capacity.json"],
				[]byte(`"rabbitmq"`),
			) {
				t.Fatalf(
					"seed=%d Rabbit private capacity report missing",
					seed,
				)
			}

			if !bytes.Contains(
				bundle.Files["private/topology.json"],
				[]byte(`"rabbitmq"`),
			) {
				t.Fatalf(
					"seed=%d Rabbit private topology missing realization",
					seed,
				)
			}

			repeat, err := Generate(input)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(
				bundle,
				repeat,
			) {
				t.Fatalf(
					"seed=%d Rabbit bundle is not byte/datum deterministic",
					seed,
				)
			}

		default:
			t.Fatalf(
				"seed=%d unexpected provider=%q",
				seed,
				provider,
			)
		}

		if seen["kafka"] &&
			seen["rabbitmq"] &&
			seen["redis_streams"] {
			break
		}
	}

	if !seen["kafka"] ||
		!seen["rabbitmq"] ||
		!seen["redis_streams"] {
		t.Fatalf(
			"ordinary provider distribution=%v",
			seen,
		)
	}

	t.Logf(
		"K7_PROVIDER_DISTRIBUTION=PASS kafka_seed=%d rabbit_seed=%d redis_seed=%d policy_sha=%s",
		kafkaSeed,
		rabbitSeed,
		redisSeed,
		ProviderPolicySHA256(),
	)
}
