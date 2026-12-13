package worldgen

import "testing"

func TestA08aPostgresCapacityAccountsForReplicasAndHeadroom(
	t *testing.T,
) {
	resource := DatastoreResourceSpec{
		Name: "ds-pg",
		Kind: "postgres",
		Services: []string{
			"svc-a",
			"svc-b",
		},
		Capacity: ProviderCapacitySpec{
			MaxConnections: 50,
			Headroom:       0.20,
		},
	}

	report, err := evaluatePostgresCapacity(
		resource,
		map[string]int{
			"svc-a": 2,
			"svc-b": 1,
		},
		8,
	)
	if err != nil {
		t.Fatalf("evaluate postgres capacity: %v", err)
	}

	if report.Resource != "ds-pg" {
		t.Fatalf(
			"resource=%q want ds-pg",
			report.Resource,
		)
	}

	if report.Kind != "postgres" {
		t.Fatalf(
			"kind=%q want postgres",
			report.Kind,
		)
	}

	if report.ConfiguredCapacity != 50 {
		t.Fatalf(
			"configured=%d want 50",
			report.ConfiguredCapacity,
		)
	}

	// svc-a: 2 replicas * pool 8 = 16
	// svc-b: 1 replica  * pool 8 = 8
	if report.Demand != 24 {
		t.Fatalf(
			"demand=%d want 24",
			report.Demand,
		)
	}

	if report.SafeCapacity != 40 {
		t.Fatalf(
			"safe_capacity=%d want 40",
			report.SafeCapacity,
		)
	}

	if report.ReservedHeadroom != 0.20 {
		t.Fatalf(
			"headroom=%v want 0.20",
			report.ReservedHeadroom,
		)
	}

	if !report.Passed {
		t.Fatal(
			"valid postgres capacity unexpectedly failed",
		)
	}

	if len(report.Contributors) != 2 {
		t.Fatalf(
			"contributors=%d want 2",
			len(report.Contributors),
		)
	}

	if report.Contributors[0].Actor != "svc-a" ||
		report.Contributors[0].Replicas != 2 ||
		report.Contributors[0].PerReplicaDemand != 8 ||
		report.Contributors[0].Demand != 16 {
		t.Fatalf(
			"svc-a contributor=%#v",
			report.Contributors[0],
		)
	}

	if report.Contributors[1].Actor != "svc-b" ||
		report.Contributors[1].Replicas != 1 ||
		report.Contributors[1].PerReplicaDemand != 8 ||
		report.Contributors[1].Demand != 8 {
		t.Fatalf(
			"svc-b contributor=%#v",
			report.Contributors[1],
		)
	}
}

func TestA08aPostgresCapacityFailsAboveSafeCapacity(
	t *testing.T,
) {
	resource := DatastoreResourceSpec{
		Name: "ds-pg",
		Kind: "postgres",
		Services: []string{
			"svc-a",
			"svc-b",
		},
		Capacity: ProviderCapacitySpec{
			MaxConnections: 20,
			Headroom:       0.20,
		},
	}

	report, err := evaluatePostgresCapacity(
		resource,
		map[string]int{
			"svc-a": 2,
			"svc-b": 1,
		},
		8,
	)
	if err != nil {
		t.Fatalf("evaluate postgres capacity: %v", err)
	}

	// Safe capacity = 20 * 0.80 = 16.
	// Demand = 24.
	if report.SafeCapacity != 16 {
		t.Fatalf(
			"safe_capacity=%d want 16",
			report.SafeCapacity,
		)
	}

	if report.Demand != 24 {
		t.Fatalf(
			"demand=%d want 24",
			report.Demand,
		)
	}

	if report.Passed {
		t.Fatal(
			"over-capacity postgres resource unexpectedly passed",
		)
	}
}
