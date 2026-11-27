package worldgen

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestA04R3ProviderPolicyIsCanonicalCheckedInArtifact(t *testing.T) {
	raw, err := os.ReadFile("provider_policy_v1.json")
	if err != nil {
		t.Fatalf("provider policy artifact missing: %v", err)
	}

	var policy map[string]any
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatalf("decode provider policy: %v", err)
	}

	canonical, err := canonicalJSON(policy)
	if err != nil {
		t.Fatalf("canonicalize provider policy: %v", err)
	}

	if !bytes.Equal(raw, canonical) {
		t.Fatal("provider_policy_v1.json is not canonical JSON")
	}

	if policy["catalogue_version"] == "" {
		t.Fatal("provider policy missing catalogue_version")
	}

	allowed, ok := policy["allowed_providers"].(map[string]any)
	if !ok {
		t.Fatal("provider policy missing allowed_providers")
	}

	required := map[string]string{
		"relational_store": "postgres",
		"key_value_cache":  "redis",
		"async_transport":  "redis_streams",
	}

	for capability, provider := range required {
		values, ok := allowed[capability].([]any)
		if !ok {
			t.Fatalf("missing allowed provider list for %s", capability)
		}

		found := false
		for _, value := range values {
			if value == provider {
				found = true
			}
		}

		if !found {
			t.Fatalf("%s missing provider %s", capability, provider)
		}
	}

	qualification, ok := policy["qualification_snapshot"].(map[string]any)
	if !ok || len(qualification) == 0 {
		t.Fatal("provider policy missing qualification_snapshot")
	}
}

func TestA04R3GenerationInputCannotAcceptArbitraryProviderPolicyHash(t *testing.T) {
	typ := reflect.TypeOf(GenerationInput{})

	for _, name := range []string{
		"ProviderPolicySHA256",
		"ProviderPolicyHash",
	} {
		if _, exists := typ.FieldByName(name); exists {
			t.Fatalf("GenerationInput exposes caller-controlled %s", name)
		}
	}
}

func TestA04R3ProviderPolicyHashIsDerivedFromCanonicalBytes(t *testing.T) {
	raw := ProviderPolicyBytes()

	sum := sha256.Sum256(raw)
	want := hex.EncodeToString(sum[:])

	if got := ProviderPolicySHA256(); got != want {
		t.Fatalf(
			"provider policy hash=%q want SHA-256 of canonical bytes %q",
			got,
			want,
		)
	}

	raw[0] ^= 0xff

	if got := ProviderPolicySHA256(); got != want {
		t.Fatal("caller mutation changed embedded provider policy identity")
	}
}
