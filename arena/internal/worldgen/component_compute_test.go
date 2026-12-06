package worldgen

import (
	"reflect"
	"testing"
)

func TestA06R6aCompleteHeterogeneousComponentsAreComputedFromBindings(
	t *testing.T,
) {
	actors := map[string]struct{}{
		"svc-a1": {},
		"svc-a2": {},
		"svc-b1": {},
		"svc-b2": {},
	}

	resources := map[string]struct{}{
		"pg-a": {},
		"pg-b": {},
	}

	logicalResources := map[string]struct{}{
		"stream-a": {},
	}

	bindings := []BindingSpec{
		{
			Kind: BindingKindCalls,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-a1",
			},
			Target: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-a2",
			},
		},
		{
			Kind: BindingKindReads,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-a2",
			},
			Target: TargetRef{
				Kind: TargetKindResource,
				Name: "pg-a",
			},
		},
		{
			Kind: BindingKindProduces,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-a1",
			},
			Target: TargetRef{
				Kind: TargetKindLogicalResource,
				Name: "stream-a",
			},
		},
		{
			Kind: BindingKindConsumes,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-a2",
			},
			Target: TargetRef{
				Kind: TargetKindLogicalResource,
				Name: "stream-a",
			},
		},
		{
			Kind: BindingKindCalls,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-b1",
			},
			Target: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-b2",
			},
		},
		{
			Kind: BindingKindReads,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-b2",
			},
			Target: TargetRef{
				Kind: TargetKindResource,
				Name: "pg-b",
			},
		},
	}

	components, err := computeComponents(
		actors,
		resources,
		logicalResources,
		bindings,
		[]string{
			"svc-a1",
			"svc-b1",
		},
	)
	if err != nil {
		t.Fatalf("compute components: %v", err)
	}

	if len(components) != 2 {
		t.Fatalf(
			"components=%d want 2",
			len(components),
		)
	}

	want := []ComponentSpec{
		{
			ID: "component-01",
			Members: []TargetRef{
				{
					Kind: TargetKindActor,
					Name: "svc-a1",
				},
				{
					Kind: TargetKindActor,
					Name: "svc-a2",
				},
				{
					Kind: TargetKindResource,
					Name: "pg-a",
				},
				{
					Kind: TargetKindLogicalResource,
					Name: "stream-a",
				},
			},
			EntryServices: []string{
				"svc-a1",
			},
		},
		{
			ID: "component-02",
			Members: []TargetRef{
				{
					Kind: TargetKindActor,
					Name: "svc-b1",
				},
				{
					Kind: TargetKindActor,
					Name: "svc-b2",
				},
				{
					Kind: TargetKindResource,
					Name: "pg-b",
				},
			},
			EntryServices: []string{
				"svc-b1",
			},
		},
	}

	if !reflect.DeepEqual(
		components,
		want,
	) {
		t.Fatalf(
			"components=%#v\nwant=%#v",
			components,
			want,
		)
	}

	again, err := computeComponents(
		actors,
		resources,
		logicalResources,
		bindings,
		[]string{
			"svc-b1",
			"svc-a1",
		},
	)
	if err != nil {
		t.Fatalf(
			"recompute components: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		components,
		again,
	) {
		t.Fatal(
			"component computation depends on entry input order",
		)
	}
}
