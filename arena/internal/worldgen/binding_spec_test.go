package worldgen

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestA06R2BindingSpecHasClosedRelationContract(t *testing.T) {
	wantKinds := []struct {
		got  BindingKind
		want string
	}{
		{BindingKindCalls, "calls"},
		{BindingKindBalancesTo, "balances_to"},
		{BindingKindReads, "reads"},
		{BindingKindWrites, "writes"},
		{BindingKindProduces, "produces"},
		{BindingKindConsumes, "consumes"},
		{BindingKindRoutesTo, "routes_to"},
	}

	for _, tc := range wantKinds {
		if string(tc.got) != tc.want {
			t.Fatalf(
				"binding kind=%q want %q",
				tc.got,
				tc.want,
			)
		}
	}

	typ := reflect.TypeOf(BindingSpec{})

	if typ.NumField() != 3 {
		t.Fatalf(
			"BindingSpec fields=%d want exactly 3",
			typ.NumField(),
		)
	}

	kind, ok := typ.FieldByName("Kind")
	if !ok {
		t.Fatal("BindingSpec missing Kind")
	}
	if kind.Type != reflect.TypeOf(BindingKind("")) {
		t.Fatalf(
			"BindingSpec.Kind type=%s want BindingKind",
			kind.Type,
		)
	}
	if got := kind.Tag.Get("json"); got != "kind" {
		t.Fatalf(
			"BindingSpec.Kind json tag=%q want kind",
			got,
		)
	}

	source, ok := typ.FieldByName("Source")
	if !ok {
		t.Fatal("BindingSpec missing Source")
	}
	if source.Type != reflect.TypeOf(TargetRef{}) {
		t.Fatalf(
			"BindingSpec.Source type=%s want TargetRef",
			source.Type,
		)
	}
	if got := source.Tag.Get("json"); got != "source" {
		t.Fatalf(
			"BindingSpec.Source json tag=%q want source",
			got,
		)
	}

	target, ok := typ.FieldByName("Target")
	if !ok {
		t.Fatal("BindingSpec missing Target")
	}
	if target.Type != reflect.TypeOf(TargetRef{}) {
		t.Fatalf(
			"BindingSpec.Target type=%s want TargetRef",
			target.Type,
		)
	}
	if got := target.Tag.Get("json"); got != "target" {
		t.Fatalf(
			"BindingSpec.Target json tag=%q want target",
			got,
		)
	}

	binding := BindingSpec{
		Kind: BindingKindProduces,
		Source: TargetRef{
			Kind: TargetKindActor,
			Name: "svc-007",
		},
		Target: TargetRef{
			Kind: TargetKindLogicalResource,
			Name: "stream-002",
		},
	}

	raw, err := json.Marshal(binding)
	if err != nil {
		t.Fatalf("marshal binding: %v", err)
	}

	wantJSON := `{"kind":"produces","source":{"kind":"actor","name":"svc-007"},"target":{"kind":"logical_resource","name":"stream-002"}}`

	if string(raw) != wantJSON {
		t.Fatalf(
			"BindingSpec JSON=%s want %s",
			raw,
			wantJSON,
		)
	}
}
