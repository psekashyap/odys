package materialize

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func gate02Input() worldgen.GenerationInput {
	return worldgen.GenerationInput{
		// Generation config feeds deterministic provider selection;
		// under v4 (Factory-v4) 12010 is the first seed from the original
		// 12003 that generates, selects Redis async transport and only
		// PostgreSQL and Redis datastores, as the historical Gate02
		// profile requires (v2 used 12012, v3 used 12022).
		Seed:                    12010,
		Regime:                  "small_sparse",
		GeneratorSHA:            strings.Repeat("a", 40),
		WorldSchemaVersion:      "v1",
		GenerationConfigVersion: "v4",
		LoadProfile:             worldgen.LoadProfileHealthyNormal,
	}
}

func gate02Profile() DeploymentProfile {
	digest := "sha256:" + strings.Repeat("b", 64)

	return DeploymentProfile{
		Resources: ExecutionResourceProfile{
			ArenaNode:     PodResourceRequest{CPUMilli: 100, MemoryMiB: 128},
			Traffic:       PodResourceRequest{CPUMilli: 50, MemoryMiB: 64},
			Redis:         PodResourceRequest{CPUMilli: 100, MemoryMiB: 128},
			Postgres:      PodResourceRequest{CPUMilli: 200, MemoryMiB: 256},
			OTelCollector: PodResourceRequest{CPUMilli: 100, MemoryMiB: 128},
		},
		ClusterCapacity: ClusterCapacitySpec{
			CPUMilli:  10000,
			MemoryMiB: 20000,
			Pods:      100,
		},
		Name: "local-kind",

		ArenaNodeImage: "ghcr.io/example-owner/arena-runtime@" +
			digest,

		TrafficImage: "ghcr.io/example-owner/arena-runtime@" +
			digest,

		RedisImage: "redis:7@sha256:" +
			"71da9275c5f3fcb97d0fa0c8c5b36cc995327265420f17a04bfd544f458059f7",

		PostgresImage: "postgres:16@sha256:" +
			"f1c3376c26f2609ab9f29f71f824103fe2fcd8ee0346485cb6122a4f93df6f94",

		OTelCollectorImage: "otel/opentelemetry-collector:0.96.0@sha256:" +
			"71ac13c2a9b875b953cf6b96af6f06897ba9be07f6f9c90b10d34865853e78d2",
	}
}

func gate02Bundle(
	t *testing.T,
) worldgen.Bundle {
	t.Helper()

	bundle, err := worldgen.Generate(
		gate02Input(),
	)
	if err != nil {
		t.Fatalf(
			"generate Gate02 source bundle: %v",
			err,
		)
	}

	if bundle.World.AsyncTransport != nil {
		t.Fatalf(
			"Gate02 historical fixture selected non-Redis async transport %q; update the deterministic Redis fixture seed",
			bundle.World.AsyncTransport.Provider,
		)
	}

	return bundle
}

func TestGate02DeploymentProfileValidation(t *testing.T) {
	valid := gate02Profile()

	if err := valid.Validate(); err != nil {
		t.Fatalf(
			"valid deployment profile rejected: %v",
			err,
		)
	}

	tests := []struct {
		name   string
		mutate func(*DeploymentProfile)
	}{
		{
			name: "empty name",
			mutate: func(profile *DeploymentProfile) {
				profile.Name = ""
			},
		},
		{
			name: "empty arena node image",
			mutate: func(profile *DeploymentProfile) {
				profile.ArenaNodeImage = ""
			},
		},
		{
			name: "mutable arena node image",
			mutate: func(profile *DeploymentProfile) {
				profile.ArenaNodeImage =
					"ghcr.io/example-owner/arena-runtime:latest"
			},
		},
		{
			name: "uppercase digest",
			mutate: func(profile *DeploymentProfile) {
				profile.RedisImage =
					"redis:7@sha256:" +
						strings.Repeat("A", 64)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			profile := valid
			tc.mutate(&profile)

			if err := profile.Validate(); err == nil {
				t.Fatal(
					"hostile deployment profile unexpectedly accepted",
				)
			}
		})
	}
}

func TestGate02ProfileHashIsDeterministicAndByteAffecting(
	t *testing.T,
) {
	profile := gate02Profile()

	first, err := ProfileSHA256(profile)
	if err != nil {
		t.Fatalf(
			"hash deployment profile: %v",
			err,
		)
	}

	second, err := ProfileSHA256(profile)
	if err != nil {
		t.Fatalf(
			"rehash deployment profile: %v",
			err,
		)
	}

	if first != second {
		t.Fatalf(
			"profile hash nondeterministic: %q vs %q",
			first,
			second,
		)
	}

	changed := profile
	changed.Name = "local-kind-alt"

	third, err := ProfileSHA256(changed)
	if err != nil {
		t.Fatalf(
			"hash changed deployment profile: %v",
			err,
		)
	}

	if first == third {
		t.Fatal(
			"profile hash did not change after profile mutation",
		)
	}
}

func TestGate02MaterializationResolvesNamespaceAndArenaRepository(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	result, err := Materialize(
		source,
		"ep-0001",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize generated world: %v",
			err,
		)
	}

	if result.Namespace != "arena-ep-0001" {
		t.Fatalf(
			"namespace=%q want arena-ep-0001",
			result.Namespace,
		)
	}

	if result.DeploymentProfileSHA256 == "" {
		t.Fatal(
			"deployment profile hash is empty",
		)
	}

	if result.MaterializedBundleSHA256 == "" {
		t.Fatal(
			"materialized bundle hash is empty",
		)
	}

	wantArenaImage := profile.ArenaNodeImage

	foundArenaImage := 0
	foundManifest := 0

	for path, raw := range result.Files {
		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		foundManifest++

		text := string(raw)

		if strings.Contains(
			text,
			"__ARENA_NAMESPACE__",
		) {
			t.Fatalf(
				"%s retained namespace placeholder",
				path,
			)
		}

		if strings.Contains(
			text,
			"image: arena-runtime@sha256:",
		) {
			t.Fatalf(
				"%s retained unresolved logical Arena repository",
				path,
			)
		}

		foundArenaImage += strings.Count(
			text,
			wantArenaImage,
		)

		if !strings.Contains(
			text,
			"namespace: arena-ep-0001",
		) &&
			path != "manifests/namespace.yaml" {
			t.Fatalf(
				"%s does not use materialized namespace",
				path,
			)
		}
	}

	if foundManifest == 0 {
		t.Fatal(
			"materialized result contains no manifests",
		)
	}

	if foundArenaImage < 2 {
		t.Fatalf(
			"resolved Arena image occurrence count=%d want at least service + traffic images",
			foundArenaImage,
		)
	}
}

func TestGate02MaterializationDoesNotMutateStage1Bundle(
	t *testing.T,
) {
	source := gate02Bundle(t)

	before := cloneBundleFiles(
		source.Files,
	)

	if _, err := Materialize(
		source,
		"ep-0002",
		gate02Profile(),
	); err != nil {
		t.Fatalf(
			"materialize source bundle: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		before,
		source.Files,
	) {
		t.Fatal(
			"materialization mutated deterministic Stage-1 bundle",
		)
	}
}

func TestGate02MaterializedObservationGetsEpisodeButNoPrivateWorldHash(
	t *testing.T,
) {
	source := gate02Bundle(t)

	result, err := Materialize(
		source,
		"ep-0003",
		gate02Profile(),
	)
	if err != nil {
		t.Fatalf(
			"materialize observation: %v",
			err,
		)
	}

	raw, ok := result.Files["observation.json"]
	if !ok {
		t.Fatal(
			"materialized observation.json missing",
		)
	}

	var document map[string]any

	if err := json.Unmarshal(
		raw,
		&document,
	); err != nil {
		t.Fatalf(
			"decode observation.json: %v",
			err,
		)
	}

	if got, _ := document["episode_id"].(string); got != "ep-0003" {
		t.Fatalf(
			"observation episode_id=%q want ep-0003",
			got,
		)
	}

	text := string(raw)

	if strings.Contains(
		text,
		source.WorldBundleSHA256,
	) {
		t.Fatal(
			"brain-visible observation leaks private world bundle hash",
		)
	}

	for _, forbidden := range []string{
		"world_bundle_sha256",
		"seed",
		"regime",
		"world_id",
		"world_fingerprint",
	} {
		if strings.Contains(
			strings.ToLower(text),
			forbidden,
		) {
			t.Fatalf(
				"brain-visible observation contains forbidden private key %q",
				forbidden,
			)
		}
	}
}

func TestGate02MaterializationPreservesHashedWorldTruth(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	result, err := Materialize(
		source,
		"ep-0004",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize world truth: %v",
			err,
		)
	}

	sourceRaw, ok := source.Files["world_truth.json"]
	if !ok {
		t.Fatal("source world_truth.json missing")
	}

	resultRaw, ok := result.Files["world_truth.json"]
	if !ok {
		t.Fatal("materialized world_truth.json missing")
	}

	if string(sourceRaw) != string(resultRaw) {
		t.Fatal("materialization mutated hashed world truth")
	}

	if _, exists := result.Files["ground_truth.json"]; exists {
		t.Fatal("materialization created legacy ground_truth.json")
	}

	var document map[string]any
	if err := json.Unmarshal(resultRaw, &document); err != nil {
		t.Fatalf(
			"decode world_truth.json: %v",
			err,
		)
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
				"world_truth.json contains materialization/episode field %q",
				forbidden,
			)
		}
	}
}

func TestGate02MaterializationRejectsUnsafeEpisodeIDs(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	for _, episodeID := range []string{
		"",
		"UPPER",
		"../prod",
		"prod_namespace",
		"-bad",
		"bad-",
		strings.Repeat("a", 58),
	} {
		t.Run(
			fmt.Sprintf("%q", episodeID),
			func(t *testing.T) {
				if _, err := Materialize(
					source,
					episodeID,
					profile,
				); err == nil {
					t.Fatal(
						"unsafe episode ID unexpectedly accepted",
					)
				}
			},
		)
	}
}

func TestGate02EpisodeIDAffectsMaterializationNotStage1Identity(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	first, err := Materialize(
		source,
		"ep-a",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize ep-a: %v",
			err,
		)
	}

	second, err := Materialize(
		source,
		"ep-b",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize ep-b: %v",
			err,
		)
	}

	if first.MaterializedBundleSHA256 ==
		second.MaterializedBundleSHA256 {
		t.Fatal(
			"different episode IDs produced same materialized bundle hash",
		)
	}

	if source.WorldBundleSHA256 == "" {
		t.Fatal(
			"Stage-1 world bundle hash unexpectedly empty",
		)
	}
}

type gate02HelperInput struct {
	Input     worldgen.GenerationInput `json:"input"`
	EpisodeID string                   `json:"episode_id"`
	Profile   DeploymentProfile        `json:"profile"`
}

func TestGate02MaterializationSameTupleSeparateProcesses(
	t *testing.T,
) {
	payload := gate02HelperInput{
		Input:     gate02Input(),
		EpisodeID: "ep-process",
		Profile:   gate02Profile(),
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf(
			"marshal helper input: %v",
			err,
		)
	}

	run := func() []byte {
		t.Helper()

		cmd := exec.Command(
			os.Args[0],
			"-test.run=^TestGate02HelperProcess$",
		)

		cmd.Env = append(
			os.Environ(),
			"ARENA_GATE02_HELPER=1",
			"ARENA_GATE02_INPUT="+string(raw),
		)

		output, err := cmd.Output()
		if err != nil {
			t.Fatalf(
				"Gate02 helper process: %v",
				err,
			)
		}

		return bytes.TrimSpace(output)
	}

	first := run()
	second := run()

	if !bytes.Equal(
		first,
		second,
	) {
		t.Fatalf(
			"separate-process materialization differs:\nfirst=%s\nsecond=%s",
			first,
			second,
		)
	}
}

func TestGate02HelperProcess(t *testing.T) {
	if os.Getenv(
		"ARENA_GATE02_HELPER",
	) != "1" {
		return
	}

	var payload gate02HelperInput

	if err := json.Unmarshal(
		[]byte(os.Getenv("ARENA_GATE02_INPUT")),
		&payload,
	); err != nil {
		t.Fatalf(
			"decode Gate02 helper input: %v",
			err,
		)
	}

	source, err := worldgen.Generate(
		payload.Input,
	)
	if err != nil {
		t.Fatalf(
			"helper generate source: %v",
			err,
		)
	}

	result, err := Materialize(
		source,
		payload.EpisodeID,
		payload.Profile,
	)
	if err != nil {
		t.Fatalf(
			"helper materialize: %v",
			err,
		)
	}

	type helperOutput struct {
		Namespace                string            `json:"namespace"`
		DeploymentProfileSHA256  string            `json:"deployment_profile_sha256"`
		MaterializedBundleSHA256 string            `json:"materialized_bundle_sha256"`
		Files                    map[string][]byte `json:"files"`
	}

	output, err := json.Marshal(
		helperOutput{
			Namespace:                result.Namespace,
			DeploymentProfileSHA256:  result.DeploymentProfileSHA256,
			MaterializedBundleSHA256: result.MaterializedBundleSHA256,
			Files:                    result.Files,
		},
	)
	if err != nil {
		t.Fatalf(
			"encode helper output: %v",
			err,
		)
	}

	fmt.Print(
		string(output),
	)
}

func cloneBundleFiles(
	source map[string][]byte,
) map[string][]byte {
	result := make(
		map[string][]byte,
		len(source),
	)

	for path, raw := range source {
		result[path] = append(
			[]byte(nil),
			raw...,
		)
	}

	return result
}

func TestGate02MaterializationIsDeterministicForSameInputs(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	first, err := Materialize(
		source,
		"ep-deterministic",
		profile,
	)
	if err != nil {
		t.Fatalf("first materialization: %v", err)
	}

	second, err := Materialize(
		source,
		"ep-deterministic",
		profile,
	)
	if err != nil {
		t.Fatalf("second materialization: %v", err)
	}

	if first.MaterializedBundleSHA256 !=
		second.MaterializedBundleSHA256 {
		t.Fatalf(
			"same inputs produced different materialized hashes: %q vs %q",
			first.MaterializedBundleSHA256,
			second.MaterializedBundleSHA256,
		)
	}
}
