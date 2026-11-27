package worldgen

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"
)

const datastoreProviderSelectionDomain = "datastore-physical-provider-v1"

type datastoreProviderSelectionMaterial struct {
	Domain               string                      `json:"domain"`
	Input                generationSelectionIdentity `json:"input"`
	ProviderPolicySHA256 string                      `json:"provider_policy_sha256"`
	ResourceName         string                      `json:"resource_name"`
	ResourceServices     []string                    `json:"resource_services"`
	Candidates           []string                    `json:"candidates"`
}

func selectDatastorePhysicalProvider(
	input GenerationInput,
	providerPolicySHA256 string,
	resource DatastoreResourceSpec,
	candidates []string,
) (string, error) {
	if strings.TrimSpace(
		providerPolicySHA256,
	) == "" {
		return "", fmt.Errorf(
			"provider policy sha256 is required",
		)
	}

	if strings.TrimSpace(
		resource.Name,
	) == "" {
		return "", fmt.Errorf(
			"datastore resource name is required",
		)
	}

	if len(candidates) == 0 {
		return "", fmt.Errorf(
			"datastore provider candidates are required",
		)
	}

	sorted := append(
		[]string(nil),
		candidates...,
	)

	sort.Strings(sorted)

	for i, provider := range sorted {
		if strings.TrimSpace(provider) == "" {
			return "", fmt.Errorf(
				"datastore provider candidate is empty",
			)
		}

		if i > 0 &&
			provider == sorted[i-1] {
			return "", fmt.Errorf(
				"duplicate datastore provider candidate %q",
				provider,
			)
		}
	}

	material :=
		datastoreProviderSelectionMaterial{
			Domain:               datastoreProviderSelectionDomain,
			Input:                input.selectionIdentity(),
			ProviderPolicySHA256: providerPolicySHA256,
			ResourceName:         resource.Name,
			ResourceServices: append(
				[]string(nil),
				resource.Services...,
			),
			Candidates: sorted,
		}

	raw, err :=
		canonicalJSON(material)

	if err != nil {
		return "", fmt.Errorf(
			"serialize datastore provider selection material: %w",
			err,
		)
	}

	sum := sha256.Sum256(raw)

	var value uint64

	for i := 0; i < 8; i++ {
		value =
			(value << 8) |
				uint64(sum[i])
	}

	index :=
		int(
			value %
				uint64(len(sorted)),
		)

	return sorted[index], nil
}

func realizeDatastoreProviders(
	input GenerationInput,
	policy providerPolicyDocument,
	resources []DatastoreResourceSpec,
) error {
	if len(resources) == 0 {
		return nil
	}

	relational :=
		policy.AllowedProviders["relational_store"]

	if !containsString(
		relational,
		"postgres",
	) {
		return fmt.Errorf(
			"provider policy does not admit required structural postgres provider",
		)
	}

	if err := providerAdmitted(
		policy,
		"relational_store",
		"postgres",
	); err != nil {
		return fmt.Errorf(
			"admit structural postgres provider: %w",
			err,
		)
	}

	candidates := []string{
		"postgres",
	}

	objectStores :=
		policy.AllowedProviders["object_store"]

	if containsString(
		objectStores,
		"minio",
	) {
		if err := providerAdmitted(
			policy,
			"object_store",
			"minio",
		); err != nil {
			return fmt.Errorf(
				"admit MinIO datastore provider: %w",
				err,
			)
		}

		candidates = append(
			candidates,
			"minio",
		)
	}

	// assignDatastores() owns structural topology and guarantees
	// the historical Postgres/Redis shape.
	//
	// Keep the first Postgres resource relational so every world
	// retains the existing relational-store invariant.
	//
	// Additional Postgres-shaped structural resources may realize
	// as MinIO deterministically beneath that unchanged topology.
	firstPostgresPreserved := false

	for i := range resources {
		switch resources[i].Kind {
		case "redis":
			// Redis is semantic, not interchangeable:
			// CacheAside and redis_streams backing depend on it.
			continue

		case "postgres":
			if !firstPostgresPreserved {
				firstPostgresPreserved = true
				continue
			}

			selected, err :=
				selectDatastorePhysicalProvider(
					input,
					ProviderPolicySHA256(),
					resources[i],
					candidates,
				)

			if err != nil {
				return fmt.Errorf(
					"select physical provider for datastore %q: %w",
					resources[i].Name,
					err,
				)
			}

			resources[i].Kind =
				selected

		default:
			return fmt.Errorf(
				"structural datastore %q has unsupported pre-realization kind %q",
				resources[i].Name,
				resources[i].Kind,
			)
		}
	}

	return nil
}
