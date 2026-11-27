package worldgen

import (
	"reflect"
	"testing"
)

func TestA05R1WorldSpecOwnsOrderedMotifInstances(t *testing.T) {
	worldType := reflect.TypeOf(WorldSpec{})

	field, ok := worldType.FieldByName("MotifInstances")
	if !ok {
		t.Fatal("WorldSpec missing MotifInstances")
	}

	if field.Type.Kind() != reflect.Slice {
		t.Fatalf(
			"WorldSpec.MotifInstances kind=%s want slice",
			field.Type.Kind(),
		)
	}

	instanceType := field.Type.Elem()
	if instanceType.Kind() != reflect.Struct {
		t.Fatalf(
			"MotifInstances element kind=%s want struct",
			instanceType.Kind(),
		)
	}

	for _, name := range []string{
		"ID",
		"Kind",
		"Actors",
		"Resources",
	} {
		if _, ok := instanceType.FieldByName(name); !ok {
			t.Fatalf("MotifInstance missing %s", name)
		}
	}
}
