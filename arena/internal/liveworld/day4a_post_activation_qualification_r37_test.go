package liveworld

import (
	"reflect"
	"testing"
)

func TestDay4ATrafficQualificationDependencyIsExplicit(
	t *testing.T,
) {
	t.Parallel()

	dependenciesType := reflect.TypeOf(
		Dependencies{},
	)

	field, ok := dependenciesType.FieldByName(
		"TrafficVerifier",
	)
	if !ok {
		t.Fatal(
			"Dependencies missing TrafficVerifier; deploy cannot qualify health after traffic activation",
		)
	}

	if field.Type.Kind() != reflect.Interface {
		t.Fatalf(
			"TrafficVerifier kind=%v want interface",
			field.Type.Kind(),
		)
	}
}
