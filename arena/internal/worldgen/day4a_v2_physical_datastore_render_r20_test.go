package worldgen

import (
	"fmt"
	"strings"
	"testing"
)

func TestA06R7bPhysicalDatastoresRenderAsDistinctInstances(
	t *testing.T,
) {
	input := baseGenerationInput(
		46000,
		"medium_mixed",
	)

	input.RequestedAsyncProvider =
		"redis_streams"

	_, bundle := d6FirstGenerated(t, input, nil)

	resourceByName := make(
		map[string]DatastoreResourceSpec,
		len(bundle.World.Datastores),
	)

	kindCount := map[string]int{}

	for _, resource := range bundle.World.Datastores {
		resourceByName[resource.Name] = resource
		kindCount[resource.Kind]++

		deploymentPath := fmt.Sprintf(
			"manifests/infra/%s-deployment.yaml",
			resource.Name,
		)
		servicePath := fmt.Sprintf(
			"manifests/infra/%s-service.yaml",
			resource.Name,
		)

		deployment, ok := bundle.Files[deploymentPath]
		if !ok {
			t.Fatalf(
				"physical %s resource %q missing deployment %q",
				resource.Kind,
				resource.Name,
				deploymentPath,
			)
		}

		service, ok := bundle.Files[servicePath]
		if !ok {
			t.Fatalf(
				"physical %s resource %q missing service %q",
				resource.Kind,
				resource.Name,
				servicePath,
			)
		}

		for path, raw := range map[string][]byte{
			deploymentPath: deployment,
			servicePath:    service,
		} {
			if !strings.Contains(
				string(raw),
				"name: "+resource.Name,
			) {
				t.Fatalf(
					"%s does not materialize physical identity %q",
					path,
					resource.Name,
				)
			}
		}
	}

	if kindCount["postgres"] < 2 {
		t.Fatalf(
			"fixture postgres resources=%d want >=2",
			kindCount["postgres"],
		)
	}

	if kindCount["redis"] < 2 {
		t.Fatalf(
			"fixture redis resources=%d want >=2",
			kindCount["redis"],
		)
	}

	if _, legacy := bundle.Files["manifests/infra/postgres-deployment.yaml"]; legacy {
		t.Fatal(
			"legacy singleton postgres deployment still rendered",
		)
	}

	if _, legacy := bundle.Files["manifests/infra/redis-deployment.yaml"]; legacy {
		t.Fatal(
			"legacy singleton redis deployment still rendered",
		)
	}

	for _, service := range bundle.World.Services {
		if len(service.Datastores) == 0 {
			continue
		}

		ref := service.Datastores[0]
		resource, ok := resourceByName[ref]
		if !ok {
			t.Fatalf(
				"service %q datastore %q does not resolve",
				service.Name,
				ref,
			)
		}

		path := fmt.Sprintf(
			"manifests/services/%s/deployment.yaml",
			service.Name,
		)

		raw, ok := bundle.Files[path]
		if !ok {
			t.Fatalf(
				"service %q missing deployment %q",
				service.Name,
				path,
			)
		}

		text := string(raw)

		switch resource.Kind {
		case "postgres":
			want := "@" + resource.Name + ":5432"
			if !strings.Contains(text, want) {
				t.Fatalf(
					"service %q postgres resource=%q deployment lacks %q",
					service.Name,
					resource.Name,
					want,
				)
			}

		case "redis":
			want := resource.Name + ":6379"
			if !strings.Contains(text, want) {
				t.Fatalf(
					"service %q redis resource=%q deployment lacks %q",
					service.Name,
					resource.Name,
					want,
				)
			}

		case "minio":
			wantAddress := resource.Name + ":9000"
			if !strings.Contains(
				text,
				wantAddress,
			) {
				t.Fatalf(
					"service %q minio resource=%q deployment lacks %q",
					service.Name,
					resource.Name,
					wantAddress,
				)
			}

			wantSecret :=
				resource.Name + "-credentials"

			if !strings.Contains(
				text,
				wantSecret,
			) {
				t.Fatalf(
					"service %q minio resource=%q deployment lacks credential Secret ref %q",
					service.Name,
					resource.Name,
					wantSecret,
				)
			}

		default:
			t.Fatalf(
				"service %q resource %q has unsupported kind %q",
				service.Name,
				resource.Name,
				resource.Kind,
			)
		}
	}

	for _, queue := range bundle.World.Queues {
		for _, actor := range []string{
			queue.Producer,
			queue.Consumer,
		} {
			path := fmt.Sprintf(
				"manifests/services/%s/deployment.yaml",
				actor,
			)

			raw, ok := bundle.Files[path]
			if !ok {
				t.Fatalf(
					"queue %q actor %q missing deployment",
					queue.Name,
					actor,
				)
			}

			want := queue.BackingResource + ":6379"

			if !strings.Contains(
				string(raw),
				want,
			) {
				t.Fatalf(
					"queue %q actor %q deployment lacks backing Redis %q",
					queue.Name,
					actor,
					want,
				)
			}
		}
	}
}
