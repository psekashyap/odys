package worldgen

import (
	"strings"
	"testing"
)

func TestA06R6dRejectsCrossComponentBinding(
	t *testing.T,
) {
	components := []ComponentSpec{
		{
			ID: "component-01",
			Members: []TargetRef{
				{
					Kind: TargetKindActor,
					Name: "svc-a",
				},
			},
			EntryServices: []string{
				"svc-a",
			},
		},
		{
			ID: "component-02",
			Members: []TargetRef{
				{
					Kind: TargetKindActor,
					Name: "svc-b",
				},
			},
			EntryServices: []string{
				"svc-b",
			},
		},
	}

	bindings := []BindingSpec{
		{
			Kind: BindingKindCalls,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-a",
			},
			Target: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-b",
			},
		},
	}

	err := validateComponentBindings(
		components,
		bindings,
	)
	if err == nil {
		t.Fatal(
			"cross-component binding was accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"cross-component",
	) {
		t.Fatalf(
			"error=%q want cross-component rejection",
			err,
		)
	}
}
