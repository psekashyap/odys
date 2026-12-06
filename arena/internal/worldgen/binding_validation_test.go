package worldgen

import "testing"

func TestA06R3BindingValidationRejectsInvalidReferencesAndKinds(
	t *testing.T,
) {
	actors := map[string]struct{}{
		"svc-001": {},
		"svc-002": {},
		"svc-003": {},
	}

	resources := map[string]struct{}{
		"postgres-001": {},
		"redis-001":    {},
	}

	logicalResources := map[string]struct{}{
		"stream-001": {},
	}

	valid := []BindingSpec{
		{
			Kind: BindingKindCalls,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-001",
			},
			Target: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-002",
			},
		},
		{
			Kind: BindingKindBalancesTo,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-001",
			},
			Target: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-003",
			},
		},
		{
			Kind: BindingKindRoutesTo,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-001",
			},
			Target: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-002",
			},
		},
		{
			Kind: BindingKindReads,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-002",
			},
			Target: TargetRef{
				Kind: TargetKindResource,
				Name: "postgres-001",
			},
		},
		{
			Kind: BindingKindWrites,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-002",
			},
			Target: TargetRef{
				Kind: TargetKindResource,
				Name: "redis-001",
			},
		},
		{
			Kind: BindingKindProduces,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-003",
			},
			Target: TargetRef{
				Kind: TargetKindLogicalResource,
				Name: "stream-001",
			},
		},
		{
			Kind: BindingKindConsumes,
			Source: TargetRef{
				Kind: TargetKindActor,
				Name: "svc-002",
			},
			Target: TargetRef{
				Kind: TargetKindLogicalResource,
				Name: "stream-001",
			},
		},
	}

	for _, binding := range valid {
		if err := validateBinding(
			binding,
			actors,
			resources,
			logicalResources,
		); err != nil {
			t.Fatalf(
				"valid binding kind=%q rejected: %v",
				binding.Kind,
				err,
			)
		}
	}

	invalid := []struct {
		name    string
		binding BindingSpec
	}{
		{
			name: "unknown binding kind",
			binding: BindingSpec{
				Kind: BindingKind("teleports_to"),
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-001",
				},
				Target: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-002",
				},
			},
		},
		{
			name: "empty source name",
			binding: BindingSpec{
				Kind: BindingKindCalls,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "",
				},
				Target: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-002",
				},
			},
		},
		{
			name: "empty target name",
			binding: BindingSpec{
				Kind: BindingKindCalls,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-001",
				},
				Target: TargetRef{
					Kind: TargetKindActor,
					Name: "",
				},
			},
		},
		{
			name: "source is not actor",
			binding: BindingSpec{
				Kind: BindingKindReads,
				Source: TargetRef{
					Kind: TargetKindResource,
					Name: "postgres-001",
				},
				Target: TargetRef{
					Kind: TargetKindResource,
					Name: "redis-001",
				},
			},
		},
		{
			name: "calls physical resource",
			binding: BindingSpec{
				Kind: BindingKindCalls,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-001",
				},
				Target: TargetRef{
					Kind: TargetKindResource,
					Name: "postgres-001",
				},
			},
		},
		{
			name: "reads actor",
			binding: BindingSpec{
				Kind: BindingKindReads,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-001",
				},
				Target: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-002",
				},
			},
		},
		{
			name: "produces physical resource",
			binding: BindingSpec{
				Kind: BindingKindProduces,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-003",
				},
				Target: TargetRef{
					Kind: TargetKindResource,
					Name: "redis-001",
				},
			},
		},
		{
			name: "unknown actor",
			binding: BindingSpec{
				Kind: BindingKindCalls,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-999",
				},
				Target: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-002",
				},
			},
		},
		{
			name: "unknown physical resource",
			binding: BindingSpec{
				Kind: BindingKindWrites,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-002",
				},
				Target: TargetRef{
					Kind: TargetKindResource,
					Name: "postgres-999",
				},
			},
		},
		{
			name: "unknown logical resource",
			binding: BindingSpec{
				Kind: BindingKindConsumes,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-002",
				},
				Target: TargetRef{
					Kind: TargetKindLogicalResource,
					Name: "stream-999",
				},
			},
		},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateBinding(
				tc.binding,
				actors,
				resources,
				logicalResources,
			); err == nil {
				t.Fatalf(
					"invalid binding accepted: %#v",
					tc.binding,
				)
			}
		})
	}
}
