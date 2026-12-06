package worldgen

import (
	"fmt"
	"strings"
	"testing"
)

func containsProvider(
	providers []string,
	want string,
) bool {
	for _, provider := range providers {
		if provider == want {
			return true
		}
	}

	return false
}

func k7UnsafeRabbitCapacityFixture(
	t *testing.T,
) ([]QueueSpec, []ServiceSpec) {
	t.Helper()

	const serviceCount = 60

	services := make(
		[]ServiceSpec,
		serviceCount,
	)

	for index := range services {
		services[index] = ServiceSpec{
			Name: fmt.Sprintf(
				"k7-unsafe-svc-%03d",
				index+1,
			),
		}
	}

	queues := make(
		[]QueueSpec,
		serviceCount-1,
	)

	for index := range queues {
		queues[index] = QueueSpec{
			Name: fmt.Sprintf(
				"k7-unsafe-queue-%03d",
				index+1,
			),
			Producer: services[index].Name,
			Consumer: services[index+1].Name,
		}
	}

	replicasByActor, concurrencyByQueue, err :=
		generatedRabbitMQCapacityInputs(
			queues,
			services,
		)

	if err != nil {
		t.Fatalf(
			"build RabbitMQ unsafe fixture: %v",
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
		t.Fatalf(
			"evaluate RabbitMQ unsafe fixture: %v",
			err,
		)
	}

	if report.Passed {
		t.Fatalf(
			"RabbitMQ unsafe fixture unexpectedly passed: %#v",
			report,
		)
	}

	connectionFailure := false

	for _, dimension := range report.Dimensions {
		if dimension.Name != "connections" {
			continue
		}

		if dimension.Passed {
			t.Fatalf(
				"RabbitMQ unsafe connection dimension unexpectedly passed: %#v",
				dimension,
			)
		}

		if dimension.Demand <= dimension.SafeCapacity {
			t.Fatalf(
				"RabbitMQ unsafe fixture demand=%d safe=%d",
				dimension.Demand,
				dimension.SafeCapacity,
			)
		}

		connectionFailure = true
	}

	if !connectionFailure {
		t.Fatal(
			"RabbitMQ unsafe fixture lacks connection-capacity failure",
		)
	}

	return queues, services
}

func TestB09K7CapacityFeasibilityFiltersInfeasibleHashChoice(
	t *testing.T,
) {
	// Generation config v2 feeds deterministic provider selection;
	// 52009 is the first seed from the original 52005 whose raw hash
	// choice is still RabbitMQ.
	input := baseGenerationInput(
		52009,
		"medium_mixed",
	)

	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatal(err)
	}

	// This is the exact K7 reproducer that exposed the integration
	// defect: hashing across all admitted candidates chooses RabbitMQ
	// before physical feasibility is considered.
	rawSelected, err := selectAsyncTransportProvider(
		input,
		policy,
	)
	if err != nil {
		t.Fatal(err)
	}

	if rawSelected != "rabbitmq" {
		t.Fatalf(
			"raw provider=%q want rabbitmq reproducer",
			rawSelected,
		)
	}

	if err := ProviderAllowedForCapability(
		"async_transport",
		rawSelected,
	); err != nil {
		t.Fatalf(
			"raw provider must be admitted: %v",
			err,
		)
	}

	queues, services :=
		k7UnsafeRabbitCapacityFixture(t)

	feasible, err := capacityFeasibleAsyncProviders(
		policy,
		queues,
		services,
	)
	if err != nil {
		t.Fatalf(
			"evaluate feasible providers: %v",
			err,
		)
	}

	if containsProvider(
		feasible,
		"rabbitmq",
	) {
		t.Fatalf(
			"infeasible RabbitMQ remained in candidate set: %v",
			feasible,
		)
	}

	if len(feasible) == 0 {
		t.Fatal(
			"expected at least one feasible admitted provider",
		)
	}

	selected, err :=
		selectCapacityFeasibleAsyncTransportProvider(
			input,
			policy,
			queues,
			services,
		)
	if err != nil {
		t.Fatal(err)
	}

	if selected == "rabbitmq" {
		t.Fatal(
			"capacity-aware selector returned infeasible RabbitMQ",
		)
	}

	if !containsProvider(
		feasible,
		selected,
	) {
		t.Fatalf(
			"selected provider=%q not in feasible set=%v",
			selected,
			feasible,
		)
	}

	repeat, err :=
		selectCapacityFeasibleAsyncTransportProvider(
			input,
			policy,
			queues,
			services,
		)
	if err != nil {
		t.Fatal(err)
	}

	if repeat != selected {
		t.Fatalf(
			"capacity-aware selection not deterministic: first=%q repeat=%q",
			selected,
			repeat,
		)
	}

	t.Logf(
		"K7_FEASIBLE_FALLBACK=PASS raw=%s feasible=%v selected=%s",
		rawSelected,
		feasible,
		selected,
	)
}

func TestB09K7AllAdmittedAsyncCandidatesInfeasibleFailsClosed(
	t *testing.T,
) {
	queues, services :=
		k7UnsafeRabbitCapacityFixture(t)

	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatal(err)
	}

	// Restrict this synthetic policy to the exact provider that the
	// K7 reproducer proves is admitted but physically infeasible.
	allowed := make(
		map[string][]string,
		len(policy.AllowedProviders),
	)

	for capability, providers := range policy.AllowedProviders {
		allowed[capability] = append(
			[]string(nil),
			providers...,
		)
	}

	allowed["async_transport"] =
		[]string{
			"rabbitmq",
		}

	policy.AllowedProviders = allowed

	_, err = capacityFeasibleAsyncProviders(
		policy,
		queues,
		services,
	)

	if err == nil {
		t.Fatal(
			"all-infeasible admitted candidate set unexpectedly accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"no capacity-feasible async transport providers",
	) {
		t.Fatalf(
			"rejection=%q lacks fail-closed feasibility evidence",
			err,
		)
	}

	t.Log(
		"K7_ALL_INFEASIBLE=PASS fail_closed=true",
	)
}
