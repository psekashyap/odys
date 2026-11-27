package worldgen

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func gate01BoundaryBundle(
	t *testing.T,
) (GenerationInput, Bundle) {
	t.Helper()

	input := baseGenerationInput(
		11001,
		"small_sparse",
	)

	bundle, err := Generate(input)
	if err != nil {
		t.Fatalf(
			"generate boundary-test world: %v",
			err,
		)
	}

	return input, bundle
}

func TestGate01Stage1BundleSerializesNoRuntimeOrWorldIdentity(
	t *testing.T,
) {
	_, bundle := gate01BoundaryBundle(t)

	for path, raw := range bundle.Files {
		lower := strings.ToLower(
			string(raw),
		)

		for _, forbidden := range []string{
			"episode_id",
			"world_id",
			"world_fingerprint",
			"world_bundle_sha256",
			"generated_at",
			"created_at",
			"started_at",
			"runtime_timestamp",
			"run_id",
		} {
			if strings.Contains(
				lower,
				forbidden,
			) {
				t.Fatalf(
					"%s serializes forbidden Stage-1 identity/runtime field %q",
					path,
					forbidden,
				)
			}
		}
	}
}

func TestGate01NamespacePlaceholderIsConfinedToManifests(
	t *testing.T,
) {
	_, bundle := gate01BoundaryBundle(t)

	found := 0

	for path, raw := range bundle.Files {
		if !strings.Contains(
			string(raw),
			kubernetesNamespacePlaceholder,
		) {
			continue
		}

		found++

		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			t.Fatalf(
				"namespace placeholder escaped Kubernetes templates into %s",
				path,
			)
		}
	}

	if found == 0 {
		t.Fatal(
			"namespace placeholder not found in completed Stage-1 manifests",
		)
	}
}

func TestGate01ObservationTemplateRejectsPrivateWorldKnowledge(
	t *testing.T,
) {
	input, bundle := gate01BoundaryBundle(t)

	raw := requireBundleFile(
		t,
		bundle,
		"observation_template.json",
	)

	var document any

	if err := json.Unmarshal(
		raw,
		&document,
	); err != nil {
		t.Fatalf(
			"decode observation template: %v",
			err,
		)
	}

	forbiddenKeys := map[string]struct{}{
		"seed":                {},
		"regime":              {},
		"world_bundle_sha256": {},
		"world_id":            {},
		"world_fingerprint":   {},
		"topology":            {},
		"edges":               {},
		"slot_map":            {},
		"shared_datastore":    {},
		"shared_datastores":   {},
		"component":           {},
		"components":          {},
		"queues":              {},
		"datastores":          {},
	}

	var walk func(
		value any,
		path string,
	)

	walk = func(
		value any,
		path string,
	) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				normalized := strings.ToLower(
					strings.TrimSpace(key),
				)

				if _, forbidden := forbiddenKeys[normalized]; forbidden {
					t.Fatalf(
						"observation template exposes private key %q at %s",
						key,
						path,
					)
				}

				walk(
					child,
					path+"."+key,
				)
			}

		case []any:
			for index, child := range typed {
				walk(
					child,
					fmt.Sprintf(
						"%s[%d]",
						path,
						index,
					),
				)
			}
		}
	}

	walk(
		document,
		"$",
	)

	text := string(raw)

	if strings.Contains(
		text,
		input.Regime,
	) {
		t.Fatalf(
			"observation template exposes regime value %q",
			input.Regime,
		)
	}

	seedText := strconv.FormatInt(
		input.Seed,
		10,
	)

	if strings.Contains(
		text,
		seedText,
	) {
		t.Fatalf(
			"observation template exposes generation seed %q",
			seedText,
		)
	}

	if strings.Contains(
		text,
		bundle.WorldBundleSHA256,
	) {
		t.Fatal(
			"observation template exposes private world bundle hash",
		)
	}
}

func TestGate01WorldTruthContainsNoEpisodeOutcomeFields(
	t *testing.T,
) {
	bundle, err := Generate(
		baseGenerationInput(41001, "small_sparse"),
	)
	if err != nil {
		t.Fatalf("generate world: %v", err)
	}

	raw, ok := bundle.Files["world_truth.json"]
	if !ok {
		t.Fatal("world_truth.json missing")
	}

	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decode world_truth.json: %v", err)
	}

	for _, forbidden := range []string{
		"episode_id",
		"world_bundle_sha256",
		"deployment_profile_sha256",
		"faults",
		"compound",
		"disturbances",
		"expected_verdict",
	} {
		if _, exists := document[forbidden]; exists {
			t.Fatalf(
				"world_truth.json contains forbidden episode field %q",
				forbidden,
			)
		}
	}
}

func containsStringValue(
	value any,
	want string,
) bool {
	switch typed := value.(type) {
	case string:
		return strings.EqualFold(
			strings.TrimSpace(typed),
			want,
		)

	case map[string]any:
		for _, child := range typed {
			if containsStringValue(
				child,
				want,
			) {
				return true
			}
		}

	case []any:
		for _, child := range typed {
			if containsStringValue(
				child,
				want,
			) {
				return true
			}
		}
	}

	return false
}
