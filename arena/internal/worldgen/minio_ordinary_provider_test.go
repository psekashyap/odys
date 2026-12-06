package worldgen

import (
	"reflect"
	"testing"
)

func cloneDatastoreResourcesForP5(
	source []DatastoreResourceSpec,
) []DatastoreResourceSpec {
	result := make(
		[]DatastoreResourceSpec,
		len(source),
	)

	for i := range source {
		result[i] = source[i]
		result[i].Services = append(
			[]string(nil),
			source[i].Services...,
		)
	}

	return result
}

func TestB11P5DatastoreProviderRealizationIsDeterministic(
	t *testing.T,
) {
	policy, err :=
		currentProviderPolicy()

	if err != nil {
		t.Fatal(err)
	}

	structural :=
		[]DatastoreResourceSpec{
			{
				Name: "ds-001",
				Kind: "postgres",
				Services: []string{
					"svc-001",
					"svc-002",
				},
			},
			{
				Name: "ds-002",
				Kind: "redis",
				Services: []string{
					"svc-003",
				},
			},
			{
				Name: "ds-003",
				Kind: "postgres",
				Services: []string{
					"svc-004",
				},
			},
			{
				Name: "ds-004",
				Kind: "postgres",
				Services: []string{
					"svc-005",
				},
			},
		}

	var selectedSeed int64
	var first []DatastoreResourceSpec

	for seed := int64(52000); seed < 52200; seed++ {

		candidate :=
			cloneDatastoreResourcesForP5(
				structural,
			)

		input :=
			baseGenerationInput(
				seed,
				"medium_mixed",
			)

		if err :=
			realizeDatastoreProviders(
				input,
				policy,
				candidate,
			); err != nil {

			t.Fatalf(
				"realize seed=%d: %v",
				seed,
				err,
			)
		}

		hasMinIO := false

		for _, resource := range candidate {

			if resource.Kind ==
				"minio" {

				hasMinIO = true
				break
			}
		}

		if !hasMinIO {
			continue
		}

		selectedSeed = seed
		first = candidate
		break
	}

	if selectedSeed == 0 {
		t.Fatal(
			"no deterministic MinIO realization found in focused seed window",
		)
	}

	second :=
		cloneDatastoreResourcesForP5(
			structural,
		)

	if err :=
		realizeDatastoreProviders(
			baseGenerationInput(
				selectedSeed,
				"medium_mixed",
			),
			policy,
			second,
		); err != nil {

		t.Fatal(err)
	}

	if !reflect.DeepEqual(
		first,
		second,
	) {
		t.Fatal(
			"datastore provider realization is not deterministic",
		)
	}

	if first[0].Kind != "postgres" {
		t.Fatalf(
			"first relational resource kind=%q want postgres",
			first[0].Kind,
		)
	}

	if first[1].Kind != "redis" {
		t.Fatalf(
			"Redis semantic resource kind=%q want redis",
			first[1].Kind,
		)
	}

	for i := range structural {
		if first[i].Name !=
			structural[i].Name {

			t.Fatalf(
				"resource %d name changed %q -> %q",
				i,
				structural[i].Name,
				first[i].Name,
			)
		}

		if !reflect.DeepEqual(
			first[i].Services,
			structural[i].Services,
		) {
			t.Fatalf(
				"resource %s ownership changed before=%v after=%v",
				structural[i].Name,
				structural[i].Services,
				first[i].Services,
			)
		}
	}

	t.Logf(
		"B11_P5_DATASTORE_REALIZATION_SEED=%d",
		selectedSeed,
	)
}

func TestB11P5MinIODefaultProviderCapacityIsNeutral(
	t *testing.T,
) {
	capacity, err :=
		defaultProviderCapacity(
			"minio",
		)

	if err != nil {
		t.Fatalf(
			"MinIO default capacity rejected: %v",
			err,
		)
	}

	if capacity !=
		(ProviderCapacitySpec{}) {

		t.Fatalf(
			"MinIO invented provider ceiling: %#v",
			capacity,
		)
	}
}

func TestB11P5RedisSemanticsAreNeverRealizedAsMinIO(
	t *testing.T,
) {
	policy, err :=
		currentProviderPolicy()

	if err != nil {
		t.Fatal(err)
	}

	resources :=
		[]DatastoreResourceSpec{
			{
				Name: "ds-001",
				Kind: "postgres",
				Services: []string{
					"svc-001",
				},
			},
			{
				Name: "ds-002",
				Kind: "redis",
				Services: []string{
					"svc-002",
				},
			},
			{
				Name: "ds-003",
				Kind: "postgres",
				Services: []string{
					"svc-003",
				},
			},
		}

	for seed := int64(52000); seed < 52100; seed++ {

		candidate :=
			cloneDatastoreResourcesForP5(
				resources,
			)

		if err :=
			realizeDatastoreProviders(
				baseGenerationInput(
					seed,
					"medium_mixed",
				),
				policy,
				candidate,
			); err != nil {

			t.Fatal(err)
		}

		if candidate[1].Kind !=
			"redis" {

			t.Fatalf(
				"seed=%d changed Redis semantic resource to %q",
				seed,
				candidate[1].Kind,
			)
		}
	}
}
