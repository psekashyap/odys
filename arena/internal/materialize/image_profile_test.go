package materialize

import (
	"reflect"
	"testing"
)

func TestA04R2DeploymentProfileOwnsConcreteImages(
	t *testing.T,
) {
	t.Parallel()

	profileType := reflect.TypeOf(
		DeploymentProfile{},
	)

	required := []string{
		"ArenaNodeImage",
		"TrafficImage",
		"RedisImage",
		"PostgresImage",
		"OTelCollectorImage",
	}

	for _, field := range required {
		got, exists := profileType.FieldByName(
			field,
		)

		if !exists {
			t.Errorf(
				"DeploymentProfile missing concrete image field %s",
				field,
			)
			continue
		}

		if got.Type.Kind() != reflect.String {
			t.Errorf(
				"DeploymentProfile.%s kind=%s want string",
				field,
				got.Type.Kind(),
			)
		}
	}

	if _, exists := profileType.FieldByName(
		"ArenaImageRepository",
	); exists {
		t.Errorf(
			"DeploymentProfile still uses repository-only Arena image identity",
		)
	}
}
