package worldgen

import (
	"strconv"
	"strings"
	"testing"
)

func TestA08bGeneratedPhysicalProviderCapacityMatchesRenderedConfiguration(
	t *testing.T,
) {
	bundle, err := Generate(
		baseGenerationInput(
			46001,
			"medium_mixed",
		),
	)
	if err != nil {
		t.Fatalf("generate world: %v", err)
	}

	if len(bundle.World.Datastores) == 0 {
		t.Fatal("generated world has no physical datastore resources")
	}

	for _, resource := range bundle.World.Datastores {
		path := "manifests/infra/" +
			resource.Name +
			"-deployment.yaml"

		raw, ok := bundle.Files[path]
		if !ok {
			t.Fatalf(
				"resource %q missing deployment %q",
				resource.Name,
				path,
			)
		}

		text := string(raw)

		switch resource.Kind {
		case "postgres":
			if resource.Capacity.Headroom != 0.20 {
				t.Fatalf(
					"postgres resource %q headroom=%v want 0.20",
					resource.Name,
					resource.Capacity.Headroom,
				)
			}

			if resource.Capacity.MaxConnections <= 0 {
				t.Fatalf(
					"postgres resource %q max_connections=%d want >0",
					resource.Name,
					resource.Capacity.MaxConnections,
				)
			}

			if resource.Capacity.MaxClients != 0 {
				t.Fatalf(
					"postgres resource %q maxclients=%d want 0",
					resource.Name,
					resource.Capacity.MaxClients,
				)
			}

			want := "max_connections=" +
				strconv.Itoa(
					resource.Capacity.MaxConnections,
				)

			if !strings.Contains(text, want) {
				t.Fatalf(
					"postgres resource %q deployment does not enforce %q",
					resource.Name,
					want,
				)
			}

		case "redis":
			if resource.Capacity.Headroom != 0.20 {
				t.Fatalf(
					"redis resource %q headroom=%v want 0.20",
					resource.Name,
					resource.Capacity.Headroom,
				)
			}

			if resource.Capacity.MaxClients <= 0 {
				t.Fatalf(
					"redis resource %q maxclients=%d want >0",
					resource.Name,
					resource.Capacity.MaxClients,
				)
			}

			if resource.Capacity.MaxConnections != 0 {
				t.Fatalf(
					"redis resource %q max_connections=%d want 0",
					resource.Name,
					resource.Capacity.MaxConnections,
				)
			}

			want := strconv.Itoa(
				resource.Capacity.MaxClients,
			)

			if !strings.Contains(text, "--maxclients") ||
				!strings.Contains(text, want) {
				t.Fatalf(
					"redis resource %q deployment does not enforce maxclients=%d",
					resource.Name,
					resource.Capacity.MaxClients,
				)
			}

		case "minio":
			if resource.Capacity != (ProviderCapacitySpec{}) {
				t.Fatalf(
					"minio resource %q invented provider capacity: %#v",
					resource.Name,
					resource.Capacity,
				)
			}

			if strings.Contains(
				text,
				"max_connections=",
			) || strings.Contains(
				text,
				"--maxclients",
			) {
				t.Fatalf(
					"minio resource %q rendered fabricated provider ceiling",
					resource.Name,
				)
			}

		default:
			t.Fatalf(
				"unsupported physical provider %q kind=%q",
				resource.Name,
				resource.Kind,
			)
		}
	}
}
