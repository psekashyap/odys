package worldgen

import (
	"testing"
)

func TestB10I3AMinIORequiresNoInventedProviderCapacity(
	t *testing.T,
) {
	world := WorldSpec{
		Services: []ServiceSpec{
			{
				Name: "svc-object",
			},
		},
		Datastores: []DatastoreResourceSpec{
			{
				Name: "ds-minio-001",
				Kind: "minio",
				Services: []string{
					"svc-object",
				},
				Capacity: ProviderCapacitySpec{},
			},
		},
	}

	report, err :=
		evaluateWorldProviderCapacities(
			world,
		)
	if err != nil {
		t.Fatalf(
			"MinIO capacity-neutral evaluation failed: %v",
			err,
		)
	}

	if len(report.Resources) != 0 {
		t.Fatalf(
			"MinIO invented provider capacity report: %#v",
			report.Resources,
		)
	}
}

func TestB10I3AMinIODoesNotSuppressRealProviderCapacity(
	t *testing.T,
) {
	world := WorldSpec{
		Services: []ServiceSpec{
			{
				Name: "svc-object",
			},
			{
				Name: "svc-db",
			},
		},
		Datastores: []DatastoreResourceSpec{
			{
				Name: "ds-minio-001",
				Kind: "minio",
				Services: []string{
					"svc-object",
				},
				Capacity: ProviderCapacitySpec{},
			},
			{
				Name: "ds-postgres-001",
				Kind: "postgres",
				Services: []string{
					"svc-db",
				},
				Capacity: ProviderCapacitySpec{
					MaxConnections: 100,
					Headroom:       0.20,
				},
			},
		},
	}

	report, err :=
		evaluateWorldProviderCapacities(
			world,
		)
	if err != nil {
		t.Fatal(err)
	}

	if len(report.Resources) != 1 {
		t.Fatalf(
			"capacity reports=%d want=1",
			len(report.Resources),
		)
	}

	if report.Resources[0].Kind !=
		"postgres" {
		t.Fatalf(
			"remaining report kind=%q want postgres",
			report.Resources[0].Kind,
		)
	}

	for _, item := range report.Resources {
		if item.Kind == "minio" {
			t.Fatal(
				"MinIO received fabricated provider capacity",
			)
		}
	}
}

func TestB11P4MinIOAdmissionPreservesCapacityNeutrality(
	t *testing.T,
) {
	if err := ProviderAllowedForCapability(
		"object_store",
		"minio",
	); err != nil {
		t.Fatalf(
			"qualified MinIO rejected: %v",
			err,
		)
	}

	world := WorldSpec{
		Services: []ServiceSpec{
			{
				Name: "svc-object",
			},
		},
		Datastores: []DatastoreResourceSpec{
			{
				Name: "ds-minio-001",
				Kind: "minio",
				Services: []string{
					"svc-object",
				},
				Capacity: ProviderCapacitySpec{},
			},
		},
	}

	report, err :=
		evaluateWorldProviderCapacities(
			world,
		)

	if err != nil {
		t.Fatalf(
			"qualified MinIO capacity evaluation failed: %v",
			err,
		)
	}

	if len(report.Resources) != 0 {
		t.Fatalf(
			"qualified MinIO invented provider capacity: %#v",
			report.Resources,
		)
	}
}
