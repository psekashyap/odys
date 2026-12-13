package worldgen

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestA06R1TargetRefHasClosedTypedIdentity(t *testing.T) {
	if string(TargetKindActor) != "actor" {
		t.Fatalf(
			"TargetKindActor=%q want actor",
			TargetKindActor,
		)
	}

	if string(TargetKindResource) != "resource" {
		t.Fatalf(
			"TargetKindResource=%q want resource",
			TargetKindResource,
		)
	}

	if string(TargetKindLogicalResource) != "logical_resource" {
		t.Fatalf(
			"TargetKindLogicalResource=%q want logical_resource",
			TargetKindLogicalResource,
		)
	}

	typ := reflect.TypeOf(TargetRef{})

	if typ.NumField() != 2 {
		t.Fatalf(
			"TargetRef fields=%d want exactly 2",
			typ.NumField(),
		)
	}

	kind, ok := typ.FieldByName("Kind")
	if !ok {
		t.Fatal("TargetRef missing Kind")
	}

	if kind.Type != reflect.TypeOf(TargetKind("")) {
		t.Fatalf(
			"TargetRef.Kind type=%s want TargetKind",
			kind.Type,
		)
	}

	if got := kind.Tag.Get("json"); got != "kind" {
		t.Fatalf(
			"TargetRef.Kind json tag=%q want kind",
			got,
		)
	}

	name, ok := typ.FieldByName("Name")
	if !ok {
		t.Fatal("TargetRef missing Name")
	}

	if name.Type.Kind() != reflect.String {
		t.Fatalf(
			"TargetRef.Name type=%s want string",
			name.Type,
		)
	}

	if got := name.Tag.Get("json"); got != "name" {
		t.Fatalf(
			"TargetRef.Name json tag=%q want name",
			got,
		)
	}

	cases := []struct {
		ref  TargetRef
		want string
	}{
		{
			ref: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-001",
			},
			want: `{"kind":"actor","name":"svc-001"}`,
		},
		{
			ref: TargetRef{
				Kind: TargetKindResource,
				Name: "postgres-001",
			},
			want: `{"kind":"resource","name":"postgres-001"}`,
		},
		{
			ref: TargetRef{
				Kind: TargetKindLogicalResource,
				Name: "stream-001",
			},
			want: `{"kind":"logical_resource","name":"stream-001"}`,
		},
	}

	for _, tc := range cases {
		raw, err := json.Marshal(tc.ref)
		if err != nil {
			t.Fatalf(
				"marshal %#v: %v",
				tc.ref,
				err,
			)
		}

		if string(raw) != tc.want {
			t.Fatalf(
				"TargetRef JSON=%s want %s",
				raw,
				tc.want,
			)
		}
	}
}
