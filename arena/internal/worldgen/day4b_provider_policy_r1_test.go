package worldgen

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestB12R1ProviderPolicyV22IsCanonicalCheckedInArtifact(
	t *testing.T,
) {
	raw, err := os.ReadFile(
		"provider_policy_v2_2_day4b.json",
	)
	if err != nil {
		t.Fatalf(
			"provider policy artifact missing: %v",
			err,
		)
	}

	var policy map[string]any
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatalf(
			"decode provider policy: %v",
			err,
		)
	}

	canonical, err := canonicalJSON(policy)
	if err != nil {
		t.Fatalf(
			"canonicalize provider policy: %v",
			err,
		)
	}

	if !bytes.Equal(raw, canonical) {
		t.Fatal(
			"provider_policy_v2_2_day4b.json is not canonical JSON",
		)
	}

	if got := policy["catalogue_version"]; got != "v2.2-day4b" {
		t.Fatalf(
			"catalogue_version=%v want v2.2-day4b",
			got,
		)
	}
}

func TestB12R1ProviderPolicyHashDerivedFromCanonicalBytes(
	t *testing.T,
) {
	raw := ProviderPolicyBytes()
	sum := sha256.Sum256(raw)
	want := hex.EncodeToString(sum[:])

	if got := ProviderPolicySHA256(); got != want {
		t.Fatalf(
			"provider policy hash=%q want=%q",
			got,
			want,
		)
	}

	raw[0] ^= 0xff

	if got := ProviderPolicySHA256(); got != want {
		t.Fatal(
			"caller mutation changed embedded provider policy identity",
		)
	}
}

func TestB13R1QualifiedProvidersAreAdmitted(
	t *testing.T,
) {
	cases := []struct {
		capability string
		provider   string
	}{
		{"relational_store", "postgres"},
		{"key_value_cache", "redis"},
		{"async_transport", "kafka"},
		{"async_transport", "rabbitmq"},
		{"async_transport", "redis_streams"},
	}

	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			if err := ProviderAllowedForCapability(
				tc.capability,
				tc.provider,
			); err != nil {
				t.Fatalf(
					"qualified provider rejected: %v",
					err,
				)
			}
		})
	}
}

func TestB11P4PromotedMinIOIsAdmitted(
	t *testing.T,
) {
	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatalf(
			"load promoted policy: %v",
			err,
		)
	}

	wantGates := []string{
		"connectivity",
		"healthy_baseline",
		"operations",
		"telemetry",
	}

	record :=
		policy.QualificationSnapshot["minio"]

	if record.Status != providerStatusQualified {
		t.Fatalf(
			"MinIO status=%q want qualified",
			record.Status,
		)
	}

	if !reflect.DeepEqual(
		record.RequiredQualification,
		wantGates,
	) {
		t.Fatalf(
			"MinIO required gates=%v want=%v",
			record.RequiredQualification,
			wantGates,
		)
	}

	for _, gate := range wantGates {
		if record.Qualification[gate] != "green" {
			t.Fatalf(
				"MinIO qualification %s=%q want green",
				gate,
				record.Qualification[gate],
			)
		}
	}

	if err := ProviderAllowedForCapability(
		"object_store",
		"minio",
	); err != nil {
		t.Fatalf(
			"qualified MinIO rejected: %v",
			err,
		)
	}
}

func TestB13R1AllowedListCannotBypassQualification(
	t *testing.T,
) {
	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatalf(
			"load policy: %v",
			err,
		)
	}

	record :=
		policy.QualificationSnapshot["minio"]

	record.Status =
		providerStatusDefined

	for _, gate := range record.RequiredQualification {
		record.Qualification[gate] =
			qualificationPending
	}

	policy.QualificationSnapshot["minio"] =
		record

	policy.AllowedProviders["object_store"] =
		[]string{
			"minio",
		}

	err = validateProviderPolicy(policy)

	if err == nil {
		t.Fatal(
			"allowed-list injection admitted locally unqualified MinIO",
		)
	}

	if !strings.Contains(
		err.Error(),
		`provider "minio"`,
	) {
		t.Fatalf(
			"rejection=%q lacks provider evidence",
			err,
		)
	}
}

func TestB13R1QualifiedStatusCannotBypassPendingCapability(
	t *testing.T,
) {
	policy, err := currentProviderPolicy()
	if err != nil {
		t.Fatalf(
			"load policy: %v",
			err,
		)
	}

	record :=
		policy.QualificationSnapshot["minio"]

	record.Status =
		providerStatusQualified

	if len(record.RequiredQualification) == 0 {
		t.Fatal(
			"MinIO required qualification is empty",
		)
	}

	pendingGate :=
		record.RequiredQualification[0]

	record.Qualification[pendingGate] =
		qualificationPending

	policy.QualificationSnapshot["minio"] =
		record

	err = validateProviderPolicy(policy)

	if err == nil {
		t.Fatal(
			"qualified status bypassed locally pending MinIO qualification",
		)
	}

	if !strings.Contains(
		err.Error(),
		"is qualified but required qualification",
	) {
		t.Fatalf(
			"rejection=%q want pending-capability evidence",
			err,
		)
	}
}

func TestB13R1GenerationInputStillCannotSupplyPolicyIdentity(
	t *testing.T,
) {
	typ := reflect.TypeOf(GenerationInput{})

	for _, name := range []string{
		"ProviderPolicySHA256",
		"ProviderPolicyHash",
		"ProviderPolicyCatalogueVersion",
	} {
		if _, exists := typ.FieldByName(name); exists {
			t.Fatalf(
				"GenerationInput exposes caller-controlled %s",
				name,
			)
		}
	}
}

func TestB12R1GeneratedWorldCarriesEmbeddedPolicyIdentity(
	t *testing.T,
) {
	_, bundle := d6FirstGenerated(
		t,
		baseGenerationInput(
			49001,
			"small_dense",
		),
		nil,
	)

	version, err := ProviderPolicyCatalogueVersion()
	if err != nil {
		t.Fatalf(
			"provider policy version: %v",
			err,
		)
	}

	if bundle.World.ProviderPolicyCatalogueVersion !=
		version {
		t.Fatalf(
			"world policy version=%q want=%q",
			bundle.World.ProviderPolicyCatalogueVersion,
			version,
		)
	}

	if bundle.World.ProviderPolicySHA256 !=
		ProviderPolicySHA256() {
		t.Fatalf(
			"world policy hash=%q want=%q",
			bundle.World.ProviderPolicySHA256,
			ProviderPolicySHA256(),
		)
	}

	if !bytes.Contains(
		bundle.Files["world.json"],
		[]byte(ProviderPolicySHA256()),
	) {
		t.Fatal(
			"hashed world.json does not carry provider policy identity",
		)
	}

	if bundle.WorldSeal.ProviderPolicySHA256 !=
		ProviderPolicySHA256() {
		t.Fatalf(
			"WorldSeal policy hash=%q want=%q",
			bundle.WorldSeal.ProviderPolicySHA256,
			ProviderPolicySHA256(),
		)
	}
}
