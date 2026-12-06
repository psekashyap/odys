package config

import (
	"reflect"
	"testing"
)

func TestA05FrontDoorEndpointOwnsRoutingPolicy(t *testing.T) {
	typ := reflect.TypeOf(EndpointConfig{})

	field, ok := typ.FieldByName("Routing")
	if !ok {
		t.Fatal("EndpointConfig missing Routing")
	}

	if field.Type.Kind() != reflect.Struct {
		t.Fatalf(
			"EndpointConfig.Routing kind=%s want struct",
			field.Type.Kind(),
		)
	}

	for _, name := range []string{
		"Policy",
		"Targets",
	} {
		if _, ok := field.Type.FieldByName(name); !ok {
			t.Fatalf("RoutingConfig missing %s", name)
		}
	}
}
