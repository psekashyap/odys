package worldgen

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestB11P5OrdinaryGenerateNaturallyRealizesMinIO(
	t *testing.T,
) {
	const expectedPolicySHA = "e8ad6ae552b3c84f40b01377bead5fe7aa9eb4bc453ec26d07b70aa14de20625"
	const motif = "medium_mixed"
	const seedStart int64 = 52000
	const seedEnd int64 = 52128

	if got := ProviderPolicySHA256(); got != expectedPolicySHA {
		t.Fatalf(
			"provider policy SHA=%q want=%q",
			got,
			expectedPolicySHA,
		)
	}

	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatal(err)
	}

	var selectedSeed int64
	var first Bundle

	for seed := seedStart; seed < seedEnd; seed++ {
		bundle, err := Generate(
			baseGenerationInput(
				seed,
				motif,
			),
		)
		// Generation config v4 fails closed on a world whose trace
		// evidence cannot be retained at the 1 rps executable minimum.
		if errors.Is(err, ErrWorldInfeasible) {
			continue
		}
		if err != nil {
			t.Fatalf(
				"ordinary Generate seed=%d: %v",
				seed,
				err,
			)
		}

		hasMinIO := false

		for _, resource := range bundle.World.Datastores {
			if resource.Kind == "minio" {
				hasMinIO = true
				break
			}
		}

		if !hasMinIO {
			continue
		}

		selectedSeed = seed
		first = bundle
		break
	}

	if selectedSeed == 0 {
		t.Fatalf(
			"no ordinary MinIO world found in seeds [%d,%d)",
			seedStart,
			seedEnd,
		)
	}

	second, err := Generate(
		baseGenerationInput(
			selectedSeed,
			motif,
		),
	)
	if err != nil {
		t.Fatalf(
			"repeat Generate seed=%d: %v",
			selectedSeed,
			err,
		)
	}

	if !reflect.DeepEqual(
		first,
		second,
	) {
		t.Fatal(
			"ordinary repeated generation is not structurally deterministic",
		)
	}

	if first.WorldBundleSHA256 == "" {
		t.Fatal(
			"ordinary world bundle SHA missing",
		)
	}

	if first.WorldBundleSHA256 != second.WorldBundleSHA256 {
		t.Fatalf(
			"world bundle identity drift first=%q second=%q",
			first.WorldBundleSHA256,
			second.WorldBundleSHA256,
		)
	}

	if first.World.ProviderPolicySHA256 != expectedPolicySHA {
		t.Fatalf(
			"world provider policy SHA=%q want=%q",
			first.World.ProviderPolicySHA256,
			expectedPolicySHA,
		)
	}

	resourceKind := make(
		map[string]string,
		len(first.World.Datastores),
	)

	postgresCount := 0
	redisCount := 0
	minioCount := 0

	for _, resource := range first.World.Datastores {
		if _, duplicate := resourceKind[resource.Name]; duplicate {
			t.Fatalf(
				"duplicate datastore name %q",
				resource.Name,
			)
		}

		if len(resource.Services) == 0 {
			t.Fatalf(
				"datastore %q has no owners",
				resource.Name,
			)
		}

		resourceKind[resource.Name] = resource.Kind

		capability := ""

		switch resource.Kind {
		case "postgres":
			postgresCount++
			capability = "relational_store"

		case "redis":
			redisCount++
			capability = "key_value_cache"

		case "minio":
			minioCount++
			capability = "object_store"

			if resource.Capacity != (ProviderCapacitySpec{}) {
				t.Fatalf(
					"MinIO resource %q invented provider capacity %#v",
					resource.Name,
					resource.Capacity,
				)
			}

		default:
			t.Fatalf(
				"ordinary generated datastore %q has unsupported kind %q",
				resource.Name,
				resource.Kind,
			)
		}

		if err := providerAdmitted(
			policy,
			capability,
			resource.Kind,
		); err != nil {
			t.Fatalf(
				"ordinary resource %q provider %q not admitted: %v",
				resource.Name,
				resource.Kind,
				err,
			)
		}
	}

	if postgresCount == 0 {
		t.Fatal(
			"ordinary MinIO world lost required Postgres realization",
		)
	}

	if redisCount == 0 {
		t.Fatal(
			"ordinary MinIO world lost required Redis realization",
		)
	}

	if minioCount == 0 {
		t.Fatal(
			"ordinary world did not realize MinIO",
		)
	}

	if first.World.AsyncTransport.Provider == "redis_streams" {
		for _, queue := range first.World.Queues {
			if queue.BackingResource == "" {
				t.Fatalf(
					"redis_streams queue %q has no backing resource",
					queue.Name,
				)
			}

			kind, exists := resourceKind[queue.BackingResource]
			if !exists {
				t.Fatalf(
					"queue %q backing resource %q does not exist",
					queue.Name,
					queue.BackingResource,
				)
			}

			if kind != "redis" {
				t.Fatalf(
					"queue %q backing resource %q kind=%q want redis",
					queue.Name,
					queue.BackingResource,
					kind,
				)
			}
		}
	}

	cacheAsideCount := 0

	for _, motifInstance := range first.World.MotifInstances {
		if motifInstance.Kind != "CacheAside" {
			continue
		}

		cacheAsideCount++

		if len(motifInstance.Resources) != 1 {
			t.Fatalf(
				"CacheAside %q resources=%v want exactly one",
				motifInstance.ID,
				motifInstance.Resources,
			)
		}

		ref := motifInstance.Resources[0]

		kind, exists := resourceKind[ref]
		if !exists {
			t.Fatalf(
				"CacheAside %q resource %q missing",
				motifInstance.ID,
				ref,
			)
		}

		if kind != "redis" {
			t.Fatalf(
				"CacheAside %q resource %q kind=%q want redis",
				motifInstance.ID,
				ref,
				kind,
			)
		}
	}

	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(
		raw,
		[]byte(`"qualification_only"`),
	) {
		t.Fatal(
			"ordinary generated bundle contains qualification_only marker",
		)
	}

	if bytes.Contains(
		raw,
		[]byte(`"exclude_from_ml"`),
	) {
		t.Fatal(
			"ordinary generated bundle contains exclude_from_ml marker",
		)
	}

	t.Logf(
		"B11_P5_ORDINARY_GENERATE_SEED=%d",
		selectedSeed,
	)

	t.Logf(
		"B11_P5_ORDINARY_WORLD_SHA256=%s",
		first.WorldBundleSHA256,
	)

	t.Logf(
		"B11_P5_DATASTORE_COUNTS=postgres:%d redis:%d minio:%d",
		postgresCount,
		redisCount,
		minioCount,
	)

	t.Logf(
		"B11_P5_CACHE_ASIDE_COUNT=%d",
		cacheAsideCount,
	)

	t.Logf(
		"B11_P5_ASYNC_PROVIDER=%s",
		first.World.AsyncTransport.Provider,
	)

	t.Log(
		"B11_P5_ORDINARY_GENERATE_DETERMINISM=PASS",
	)

	t.Log(
		"B11_P5_ORDINARY_GENERATE_MINIO=PASS",
	)
}
