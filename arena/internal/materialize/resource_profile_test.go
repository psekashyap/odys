package materialize

import (
	"strings"
	"testing"
)

func TestA09aDeploymentProfileOwnsArenaNodeResourceRequests(
	t *testing.T,
) {
	profile := gate02Profile()

	profile.Resources = ExecutionResourceProfile{
		ArenaNode: PodResourceRequest{
			CPUMilli:  100,
			MemoryMiB: 128,
		},
		Traffic: PodResourceRequest{
			CPUMilli:  50,
			MemoryMiB: 64,
		},
		Redis: PodResourceRequest{
			CPUMilli:  100,
			MemoryMiB: 128,
		},
		Postgres: PodResourceRequest{
			CPUMilli:  200,
			MemoryMiB: 256,
		},
		OTelCollector: PodResourceRequest{
			CPUMilli:  100,
			MemoryMiB: 128,
		},
	}

	if err := profile.Validate(); err != nil {
		t.Fatalf(
			"valid execution resource profile rejected: %v",
			err,
		)
	}

	firstHash, err := ProfileSHA256(profile)
	if err != nil {
		t.Fatalf(
			"hash deployment profile: %v",
			err,
		)
	}

	changed := profile
	changed.Resources.ArenaNode.CPUMilli++

	secondHash, err := ProfileSHA256(changed)
	if err != nil {
		t.Fatalf(
			"hash changed deployment profile: %v",
			err,
		)
	}

	if firstHash == secondHash {
		t.Fatal(
			"resource-profile mutation did not change deployment profile hash",
		)
	}

	source := gate02Bundle(t)

	result, err := Materialize(
		source,
		"ep-a09-resource",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize resource-profile world: %v",
			err,
		)
	}

	if len(source.World.Services) == 0 {
		t.Fatal("fixture has no arena-node services")
	}

	path := "manifests/services/" +
		source.World.Services[0].Name +
		"/deployment.yaml"

	raw, ok := result.Files[path]
	if !ok {
		t.Fatalf(
			"materialized service deployment missing: %s",
			path,
		)
	}

	text := string(raw)

	for _, want := range []string{
		"resources:",
		"requests:",
		`cpu: "100m"`,
		`memory: "128Mi"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf(
				"%s missing rendered arena-node resource request %q",
				path,
				want,
			)
		}
	}
}
