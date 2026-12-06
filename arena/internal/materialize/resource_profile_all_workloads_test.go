package materialize

import (
	"fmt"
	"strings"
	"testing"
)

func TestA09aDeploymentProfileResourcesRenderForAllWorkloads(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	profile.Resources = ExecutionResourceProfile{
		ArenaNode: PodResourceRequest{
			CPUMilli:  101,
			MemoryMiB: 129,
		},
		Traffic: PodResourceRequest{
			CPUMilli:  51,
			MemoryMiB: 65,
		},
		Redis: PodResourceRequest{
			CPUMilli:  102,
			MemoryMiB: 130,
		},
		Postgres: PodResourceRequest{
			CPUMilli:  202,
			MemoryMiB: 258,
		},
		OTelCollector: PodResourceRequest{
			CPUMilli:  103,
			MemoryMiB: 131,
		},
	}

	result, err := Materialize(
		source,
		"ep-a09a-all-workloads",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize all-workload resource profile: %v",
			err,
		)
	}

	require := func(
		path string,
		request PodResourceRequest,
	) {
		t.Helper()

		raw, ok := result.Files[path]
		if !ok {
			t.Fatalf(
				"missing materialized manifest %q",
				path,
			)
		}

		text := string(raw)

		for _, want := range []string{
			"resources:",
			"requests:",
			fmt.Sprintf(
				`cpu: "%dm"`,
				request.CPUMilli,
			),
			fmt.Sprintf(
				`memory: "%dMi"`,
				request.MemoryMiB,
			),
		} {
			if !strings.Contains(
				text,
				want,
			) {
				t.Fatalf(
					"%s missing resource request %q",
					path,
					want,
				)
			}
		}
	}

	if len(source.World.Services) == 0 {
		t.Fatal("generated world has no services")
	}

	for _, service := range source.World.Services {
		require(
			"manifests/services/"+
				service.Name+
				"/deployment.yaml",
			profile.Resources.ArenaNode,
		)
	}

	require(
		"manifests/traffic/deployment.yaml",
		profile.Resources.Traffic,
	)

	require(
		"manifests/infra/otel-deployment.yaml",
		profile.Resources.OTelCollector,
	)

	seenRedis := false
	seenPostgres := false

	for _, resource := range source.World.Datastores {
		path := "manifests/infra/" +
			resource.Name +
			"-deployment.yaml"

		switch resource.Kind {
		case "redis":
			seenRedis = true
			require(
				path,
				profile.Resources.Redis,
			)

		case "postgres":
			seenPostgres = true
			require(
				path,
				profile.Resources.Postgres,
			)

		default:
			t.Fatalf(
				"unexpected datastore kind %q",
				resource.Kind,
			)
		}
	}

	if !seenRedis {
		t.Fatal("test world has no Redis physical resource")
	}

	if !seenPostgres {
		t.Fatal("test world has no Postgres physical resource")
	}
}
