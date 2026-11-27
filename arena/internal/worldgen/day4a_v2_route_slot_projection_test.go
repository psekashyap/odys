package worldgen

import (
	"reflect"
	"testing"
)

func TestA05ServiceSlotMapHasSeparateRouteBindings(t *testing.T) {
	typ := reflect.TypeOf(ServiceSlotMap{})

	field, ok := typ.FieldByName("Routes")
	if !ok {
		t.Fatal("ServiceSlotMap missing Routes")
	}

	if field.Type.Kind() != reflect.Slice {
		t.Fatalf(
			"ServiceSlotMap.Routes kind=%s want slice",
			field.Type.Kind(),
		)
	}
}
