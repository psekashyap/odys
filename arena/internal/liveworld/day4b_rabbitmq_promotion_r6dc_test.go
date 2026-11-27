package liveworld

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type r6DCClusterCapacityProjection struct {
	WorkloadCounts struct {
		RabbitMQ int `json:"rabbitmq,omitempty"`
	} `json:"workload_counts"`
}

func TestB05R6DCOrdinaryRabbitGenerateToMaterialize(
	t *testing.T,
) {
	request := gate07DeployRequest()

	var bundle worldgen.Bundle
	found := false

	for seed := int64(52000); seed < 52400; seed++ {
		candidate := request
		candidate.GenerationInput.Seed = seed

		generated, err := worldgen.Generate(
			candidate.GenerationInput,
		)
		if err != nil {
			t.Fatalf(
				"seed=%d: %v",
				seed,
				err,
			)
		}

		if generated.World.AsyncTransport == nil {
			continue
		}

		if generated.World.AsyncTransport.Provider !=
			"rabbitmq" {
			continue
		}

		request = candidate
		bundle = generated
		found = true
		break
	}

	if !found {
		t.Fatal(
			"no ordinary Rabbit world found in promotion seed range",
		)
	}

	effectiveProfile, err :=
		effectiveDeploymentProfileForWorld(
			bundle.World,
			request.Profile,
		)
	if err != nil {
		t.Fatalf(
			"effective Rabbit profile: %v",
			err,
		)
	}

	if effectiveProfile.RabbitMQImage !=
		currentRabbitMQImage {
		t.Fatalf(
			"Rabbit image=%q want=%q",
			effectiveProfile.RabbitMQImage,
			currentRabbitMQImage,
		)
	}

	if effectiveProfile.Resources.RabbitMQ == nil {
		t.Fatal(
			"ordinary Rabbit world lacks execution resources",
		)
	}

	materialized, err := materialize.Materialize(
		bundle,
		request.EpisodeID,
		effectiveProfile,
	)
	if err != nil {
		t.Fatalf(
			"materialize ordinary Rabbit world: %v",
			err,
		)
	}

	resource :=
		bundle.World.AsyncTransport.ResourceName

	deploymentPath :=
		"manifests/infra/" +
			resource +
			"-deployment.yaml"

	deploymentRaw, ok :=
		materialized.Files[deploymentPath]

	if !ok {
		t.Fatalf(
			"materialized Rabbit deployment missing %q",
			deploymentPath,
		)
	}

	deploymentText :=
		string(deploymentRaw)

	if !strings.Contains(
		deploymentText,
		currentRabbitMQImage,
	) {
		t.Fatal(
			"materialized Rabbit deployment lacks exact pinned image",
		)
	}

	if strings.Contains(
		deploymentText,
		"__ARENA_RABBITMQ_",
	) {
		t.Fatal(
			"materialized Rabbit deployment retained logical placeholders",
		)
	}

	var capacity r6DCClusterCapacityProjection

	if err := json.Unmarshal(
		materialized.Files["private/cluster_capacity.json"],
		&capacity,
	); err != nil {
		t.Fatalf(
			"decode cluster capacity: %v",
			err,
		)
	}

	if capacity.WorkloadCounts.RabbitMQ != 1 {
		t.Fatalf(
			"Rabbit workload count=%d want=1",
			capacity.WorkloadCounts.RabbitMQ,
		)
	}

	plan, err := buildDeployPlan(
		bundle,
		materialized,
	)
	if err != nil {
		t.Fatalf(
			"build deploy plan for ordinary Rabbit world: %v",
			err,
		)
	}

	if len(plan.asyncExpectations) !=
		len(bundle.World.Queues) {
		t.Fatalf(
			"Rabbit async expectations=%d queues=%d",
			len(plan.asyncExpectations),
			len(bundle.World.Queues),
		)
	}

	for _, expectation := range plan.asyncExpectations {
		if expectation.Provider != "rabbitmq" {
			t.Fatalf(
				"queue %q provider=%q want rabbitmq",
				expectation.Queue,
				expectation.Provider,
			)
		}

		if expectation.BackingResource != resource {
			t.Fatalf(
				"queue %q backing=%q want=%q",
				expectation.Queue,
				expectation.BackingResource,
				resource,
			)
		}
	}

	t.Logf(
		"R6DC_GENERATE_MATERIALIZE=PASS seed=%d resource=%s profile_sha=%s bundle_sha=%s",
		request.GenerationInput.Seed,
		resource,
		materialized.DeploymentProfileSHA256,
		materialized.MaterializedBundleSHA256,
	)
}
