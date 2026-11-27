package materialize

import (
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestA10BrainObservationSchemaIsExactAllowlist(
	t *testing.T,
) {
	assertExactJSONFields(
		t,
		reflect.TypeOf(BrainObservation{}),
		[]string{
			"observation_schema_version",
			"world_schema_version",
			"generator_sha",
			"service_count",
			"telemetry_policy",
			"episode_id",
		},
	)

	assertExactJSONFields(
		t,
		reflect.TypeOf(worldgen.TelemetryPolicyTemplate{}),
		[]string{
			"requested_duration_seconds",
			"warmup_duration_seconds",
			"collection_policy",
		},
	)
}

func assertExactJSONFields(
	t *testing.T,
	typ reflect.Type,
	want []string,
) {
	t.Helper()

	if typ.Kind() != reflect.Struct {
		t.Fatalf(
			"type=%s kind=%s want struct",
			typ,
			typ.Kind(),
		)
	}

	if typ.NumField() != len(want) {
		t.Fatalf(
			"type=%s fields=%d want=%d",
			typ,
			typ.NumField(),
			len(want),
		)
	}

	for i, wantJSON := range want {
		field := typ.Field(i)

		if field.Anonymous {
			t.Fatalf(
				"type=%s field=%s is anonymous; Brain schema must be explicit",
				typ,
				field.Name,
			)
		}

		if got := field.Tag.Get("json"); got != wantJSON {
			t.Fatalf(
				"type=%s field=%s json tag=%q want=%q",
				typ,
				field.Name,
				got,
				wantJSON,
			)
		}

		switch field.Type.Kind() {
		case reflect.Map, reflect.Interface:
			t.Fatalf(
				"type=%s field=%s uses fail-open kind=%s",
				typ,
				field.Name,
				field.Type.Kind(),
			)
		}

		if field.Type.Kind() == reflect.Slice &&
			field.Type.Elem().Kind() == reflect.Uint8 {
			t.Fatalf(
				"type=%s field=%s exposes raw byte payload",
				typ,
				field.Name,
			)
		}
	}
}
