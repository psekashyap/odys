package worldgen

import (
	"reflect"
	"testing"
)

func TestA06R6cSharedInfrastructureCollapsesComponents(
	t *testing.T,
) {
	actors := map[string]struct{}{
		"a-entry": {},
		"a-leaf":  {},
		"b-entry": {},
		"b-leaf":  {},
	}

	disconnected := []BindingSpec{
		{
			Kind: BindingKindCalls,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "a-entry",
			},
			Target: TargetRef{
				Kind: TargetKindActor,
				Name: "a-leaf",
			},
		},
		{
			Kind: BindingKindCalls,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "b-entry",
			},
			Target: TargetRef{
				Kind: TargetKindActor,
				Name: "b-leaf",
			},
		},
	}

	before, err := computeComponents(
		actors,
		map[string]struct{}{},
		map[string]struct{}{},
		disconnected,
		[]string{
			"a-entry",
			"b-entry",
		},
	)
	if err != nil {
		t.Fatalf(
			"compute disconnected components: %v",
			err,
		)
	}

	if len(before) != 2 {
		t.Fatalf(
			"disconnected components=%d want 2",
			len(before),
		)
	}

	shared := append(
		[]BindingSpec(nil),
		disconnected...,
	)

	shared = append(
		shared,
		BindingSpec{
			Kind: BindingKindReads,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "a-leaf",
			},
			Target: TargetRef{
				Kind: TargetKindResource,
				Name: "pg-shared",
			},
		},
		BindingSpec{
			Kind: BindingKindReads,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "b-leaf",
			},
			Target: TargetRef{
				Kind: TargetKindResource,
				Name: "pg-shared",
			},
		},
	)

	after, err := computeComponents(
		actors,
		map[string]struct{}{
			"pg-shared": {},
		},
		map[string]struct{}{},
		shared,
		[]string{
			"a-entry",
			"b-entry",
		},
	)
	if err != nil {
		t.Fatalf(
			"compute shared-infrastructure component: %v",
			err,
		)
	}

	if len(after) != 1 {
		t.Fatalf(
			"shared infrastructure produced %d components want 1",
			len(after),
		)
	}

	if !reflect.DeepEqual(
		after[0].EntryServices,
		[]string{
			"a-entry",
			"b-entry",
		},
	) {
		t.Fatalf(
			"collapsed entries=%v",
			after[0].EntryServices,
		)
	}

	wantMembers := []TargetRef{
		{
			Kind: TargetKindActor,
			Name: "a-entry",
		},
		{
			Kind: TargetKindActor,
			Name: "a-leaf",
		},
		{
			Kind: TargetKindActor,
			Name: "b-entry",
		},
		{
			Kind: TargetKindActor,
			Name: "b-leaf",
		},
		{
			Kind: TargetKindResource,
			Name: "pg-shared",
		},
	}

	if !reflect.DeepEqual(
		after[0].Members,
		wantMembers,
	) {
		t.Fatalf(
			"collapsed members=%#v want=%#v",
			after[0].Members,
			wantMembers,
		)
	}
}
