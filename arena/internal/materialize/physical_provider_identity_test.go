package materialize

import (
	"strings"
	"testing"
)

func TestA06PhysicalProviderInstancesMaterializeProfileImages(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	result, err := Materialize(
		source,
		"ep-provider-identity",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize physical provider instances: %v",
			err,
		)
	}

	if len(source.World.Datastores) == 0 {
		t.Fatal("fixture has no physical datastore resources")
	}

	for _, resource := range source.World.Datastores {
		path := "manifests/infra/" +
			resource.Name +
			"-deployment.yaml"

		raw, ok := result.Files[path]
		if !ok {
			t.Fatalf(
				"materialized datastore deployment missing: %s",
				path,
			)
		}

		text := string(raw)

		switch resource.Kind {
		case "redis":
			if !strings.Contains(
				text,
				profile.RedisImage,
			) {
				t.Fatalf(
					"%s does not contain deployment-profile Redis image",
					path,
				)
			}

			if strings.Contains(
				text,
				logicalRedisImage,
			) {
				t.Fatalf(
					"%s retained logical Redis image placeholder",
					path,
				)
			}

		case "postgres":
			if !strings.Contains(
				text,
				profile.PostgresImage,
			) {
				t.Fatalf(
					"%s does not contain deployment-profile PostgreSQL image",
					path,
				)
			}

			if strings.Contains(
				text,
				logicalPostgresImage,
			) {
				t.Fatalf(
					"%s retained logical PostgreSQL image placeholder",
					path,
				)
			}

		default:
			t.Fatalf(
				"unsupported datastore %q kind=%q",
				resource.Name,
				resource.Kind,
			)
		}
	}
}
