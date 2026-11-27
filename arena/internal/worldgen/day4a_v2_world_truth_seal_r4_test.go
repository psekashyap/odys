package worldgen

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestA04R4WorldTruthIsInsideHashedBundle(t *testing.T) {
	input := baseGenerationInput(41001, "small_sparse")

	bundle, err := Generate(input)
	if err != nil {
		t.Fatalf("generate world: %v", err)
	}

	raw, ok := bundle.Files["world_truth.json"]
	if !ok {
		t.Fatal("hashed bundle missing private world_truth.json")
	}

	var truth map[string]any
	if err := json.Unmarshal(raw, &truth); err != nil {
		t.Fatalf("decode world_truth.json: %v", err)
	}

	for _, forbidden := range []string{
		"world_bundle_sha256",
		"deployment_profile_sha256",
		"episode_id",
		"faults",
		"compound",
		"disturbances",
		"expected_verdict",
	} {
		if containsJSONKey(truth, forbidden) {
			t.Fatalf("world_truth.json contains forbidden key %q", forbidden)
		}
	}

	if got := canonicalBundleSHA256(bundle.Files); got != bundle.WorldBundleSHA256 {
		t.Fatalf(
			"world bundle hash=%q recomputed=%q",
			bundle.WorldBundleSHA256,
			got,
		)
	}

	changed := cloneBundleFiles(bundle.Files)
	changed["world_truth.json"] = append(
		append([]byte(nil), raw...),
		' ',
	)

	if canonicalBundleSHA256(changed) == bundle.WorldBundleSHA256 {
		t.Fatal("changing private world truth did not change canonical world hash")
	}
}

func TestA04R4WorldSealIsExternalAndBindsWorldIdentity(t *testing.T) {
	input := baseGenerationInput(41001, "small_sparse")

	bundle, err := Generate(input)
	if err != nil {
		t.Fatalf("generate world: %v", err)
	}

	if _, exists := bundle.Files["world_seal.json"]; exists {
		t.Fatal("world_seal.json must not be inside hashed world bundle")
	}

	typ := reflect.TypeOf(bundle)
	field, ok := typ.FieldByName("WorldSeal")
	if !ok {
		t.Fatal("Bundle missing external WorldSeal")
	}

	value := reflect.ValueOf(bundle).FieldByIndex(field.Index).Interface()

	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal WorldSeal: %v", err)
	}

	var seal map[string]any
	if err := json.Unmarshal(raw, &seal); err != nil {
		t.Fatalf("decode WorldSeal: %v", err)
	}

	required := map[string]string{
		"world_bundle_sha256":    bundle.WorldBundleSHA256,
		"generator_sha":          input.GeneratorSHA,
		"world_schema_version":   input.WorldSchemaVersion,
		"provider_policy_sha256": ProviderPolicySHA256(),
	}

	for key, want := range required {
		got, ok := seal[key].(string)
		if !ok || got == "" {
			t.Fatalf("WorldSeal missing %q", key)
		}
		if got != want {
			t.Fatalf("WorldSeal %s=%q want %q", key, got, want)
		}
	}
}

func containsJSONKey(value any, key string) bool {
	switch value := value.(type) {
	case map[string]any:
		for k, child := range value {
			if k == key || containsJSONKey(child, key) {
				return true
			}
		}
	case []any:
		for _, child := range value {
			if containsJSONKey(child, key) {
				return true
			}
		}
	}

	return false
}

func cloneBundleFiles(files map[string][]byte) map[string][]byte {
	cloned := make(map[string][]byte, len(files))

	for path, raw := range files {
		cloned[path] = append([]byte(nil), raw...)
	}

	return cloned
}
