package worldgen

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func r6C2RabbitWorld(
	t *testing.T,
) WorldSpec {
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
			"R6C2 fixture has no queues",
		)
	}

	queues := append(
		[]QueueSpec(nil),
		bundle.World.Queues...,
	)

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

	world := bundle.World
	world.Queues = queues
	world.AsyncTransport = realization

	return world
}

func TestB05R6C2RedisProviderCapacityRecordsCandidateAudit(
	t *testing.T,
) {
	var redisBundle Bundle
	found := false

	for seed := int64(52000); seed < 52400; seed++ {
		bundle, err := Generate(
			baseGenerationInput(
				seed,
				"medium_mixed",
			),
		)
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

		if bundle.World.AsyncTransport == nil {
			redisBundle = bundle
			found = true
			break
		}
	}

	if !found {
		t.Fatal(
			"no ordinary Redis Streams world found in promotion seed range",
		)
	}

	raw :=
		redisBundle.Files["private/provider_capacity.json"]

	var report ProviderCapacityReportFile

	if err := json.Unmarshal(
		raw,
		&report,
	); err != nil {
		t.Fatalf(
			"decode Redis provider-capacity JSON: %v",
			err,
		)
	}

	if report.RabbitMQ != nil {
		t.Fatal(
			"Redis-selected world acquired top-level RabbitMQ capacity report",
		)
	}

	if report.Kafka != nil {
		t.Fatal(
			"Redis-selected world acquired top-level Kafka capacity report",
		)
	}

	if report.AsyncTransport == nil {
		t.Fatal(
			"Redis-selected world omitted async transport candidate audit",
		)
	}

	if report.AsyncTransport.SelectedProvider != "redis_streams" {
		t.Fatalf(
			"Redis selected_provider=%q want redis_streams",
			report.AsyncTransport.SelectedProvider,
		)
	}

	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatal(err)
	}

	want :=
		policy.AllowedProviders["async_transport"]

	if len(report.AsyncTransport.Candidates) != len(want) {
		t.Fatalf(
			"Redis candidate reports=%d want=%d",
			len(report.AsyncTransport.Candidates),
			len(want),
		)
	}

	for index, provider := range want {
		candidate :=
			report.AsyncTransport.Candidates[index]

		if candidate.Provider != provider {
			t.Fatalf(
				"Redis candidate[%d]=%q want=%q",
				index,
				candidate.Provider,
				provider,
			)
		}

		if !candidate.Feasible {
			t.Fatalf(
				"Redis generated-world candidate %q unexpectedly infeasible",
				provider,
			)
		}

		switch provider {
		case "kafka":
			if candidate.Kafka == nil {
				t.Fatal(
					"Kafka candidate omitted Kafka capacity report",
				)
			}

			if candidate.RabbitMQ != nil {
				t.Fatal(
					"Kafka candidate acquired RabbitMQ report",
				)
			}

		case "rabbitmq":
			if candidate.RabbitMQ == nil {
				t.Fatal(
					"RabbitMQ candidate omitted RabbitMQ capacity report",
				)
			}

			if candidate.Kafka != nil {
				t.Fatal(
					"RabbitMQ candidate acquired Kafka report",
				)
			}

		case "redis_streams":
			if candidate.RabbitMQ != nil ||
				candidate.Kafka != nil {

				t.Fatalf(
					"Redis candidate acquired broker report: %#v",
					candidate,
				)
			}

		default:
			t.Fatalf(
				"unexpected async provider %q",
				provider,
			)
		}
	}
}

func TestB05R6C2RabbitPhysicalResourceParticipatesInComponents(
	t *testing.T,
) {
	world := r6C2RabbitWorld(t)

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
			"compute Rabbit components: %v",
			err,
		)
	}

	found := 0

	for _, component := range components {
		for _, member := range component.Members {
			if member.Kind != TargetKindResource {
				continue
			}

			if member.Name == generatedRabbitMQResourceName {
				found++
			}
		}
	}

	if found != 1 {
		t.Fatalf(
			"Rabbit physical-resource membership=%d want=1",
			found,
		)
	}
}

func TestB05R6C2RabbitCapacityAppearsInProviderReport(
	t *testing.T,
) {
	world := r6C2RabbitWorld(t)

	report, err :=
		evaluateWorldProviderCapacities(
			world,
		)
	if err != nil {
		t.Fatalf(
			"evaluate Rabbit provider capacity: %v",
			err,
		)
	}

	if report.RabbitMQ == nil {
		t.Fatal(
			"Rabbit provider-capacity report omitted RabbitMQ",
		)
	}

	if !report.RabbitMQ.Passed {
		t.Fatal(
			"healthy Rabbit capacity did not pass",
		)
	}

	if report.RabbitMQ.Provider != "rabbitmq" {
		t.Fatalf(
			"Rabbit report provider=%q",
			report.RabbitMQ.Provider,
		)
	}

	if report.RabbitMQ.ReservedHeadroom != 0.20 {
		t.Fatalf(
			"Rabbit headroom=%v want=0.20",
			report.RabbitMQ.ReservedHeadroom,
		)
	}

	if len(report.RabbitMQ.Dimensions) != 3 {
		t.Fatalf(
			"Rabbit dimensions=%d want=3",
			len(report.RabbitMQ.Dimensions),
		)
	}

	raw, err := canonicalJSON(report)
	if err != nil {
		t.Fatal(err)
	}

	var decoded map[string]any

	if err := json.Unmarshal(
		raw,
		&decoded,
	); err != nil {
		t.Fatal(err)
	}

	if _, exists := decoded["rabbitmq"]; !exists {
		t.Fatal(
			"canonical provider report lacks rabbitmq field",
		)
	}
}

func TestB05R6C2WorldCapacityRejectsUnsafeRabbitMQ(
	t *testing.T,
) {
	world := r6C2RabbitWorld(t)

	unsafe :=
		*world.AsyncTransport.RabbitMQCapacity

	unsafe.MaxChannels = 1

	world.AsyncTransport.RabbitMQCapacity =
		&unsafe

	_, err :=
		evaluateWorldProviderCapacities(
			world,
		)

	if err == nil {
		t.Fatal(
			"unsafe Rabbit world capacity accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"rabbitmq provider capacity exceeded",
	) {
		t.Fatalf(
			"error=%q lacks Rabbit capacity evidence",
			err,
		)
	}
}

func TestB05R6C2RabbitRealizationRejectsIncompleteQueueMembership(
	t *testing.T,
) {
	world := r6C2RabbitWorld(t)

	if len(world.AsyncTransport.Queues) < 2 {
		t.Fatal(
			"fixture needs at least two queues",
		)
	}

	world.AsyncTransport.Queues =
		world.AsyncTransport.Queues[:1]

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
			"incomplete Rabbit queue membership accepted",
		)
	}
}
