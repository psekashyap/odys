package worldgen

import (
	"strings"
	"testing"
)

func TestA07GeneratedPrimaryCallGraphIsValid(t *testing.T) {
	for _, seed := range []int64{
		43001,
		44001,
		46001,
	} {
		bundle, err := Generate(
			baseGenerationInput(
				seed,
				"medium_mixed",
			),
		)
		if err != nil {
			t.Fatalf(
				"seed=%d generate: %v",
				seed,
				err,
			)
		}

		if err := validatePrimaryCallDAG(
			bundle.World.Services,
			bundle.World.Bindings,
		); err != nil {
			t.Fatalf(
				"seed=%d primary call DAG: %v",
				seed,
				err,
			)
		}
	}
}

func TestA07PrimaryCallDAGRejectsSelfEdge(t *testing.T) {
	services := []ServiceSpec{
		{
			Name:   "svc-a",
			Role:   "entry",
			Domain: "domain-01",
			Layer:  0,
		},
	}

	err := validatePrimaryCallDAG(
		services,
		[]BindingSpec{
			{
				Kind: BindingKindCalls,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-a",
				},
				Target: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-a",
				},
			},
		},
	)
	if err == nil {
		t.Fatal("primary self-edge was accepted")
	}

	if !strings.Contains(err.Error(), "self-edge") {
		t.Fatalf(
			"error=%q want self-edge rejection",
			err,
		)
	}
}

func TestA07PrimaryCallDAGRejectsCycle(t *testing.T) {
	services := []ServiceSpec{
		{
			Name:   "svc-a",
			Domain: "domain-01",
			Layer:  0,
		},
		{
			Name:   "svc-b",
			Domain: "domain-01",
			Layer:  1,
		},
	}

	err := validatePrimaryCallDAG(
		services,
		[]BindingSpec{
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
			{
				Kind: BindingKindCalls,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-b",
				},
				Target: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-a",
				},
			},
		},
	)
	if err == nil {
		t.Fatal("primary call cycle was accepted")
	}

	if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf(
			"error=%q want cycle rejection",
			err,
		)
	}
}

func TestA07PrimaryCallsRequireDeeperLayer(t *testing.T) {
	services := []ServiceSpec{
		{
			Name:   "svc-a",
			Domain: "domain-01",
			Layer:  1,
		},
		{
			Name:   "svc-b",
			Domain: "domain-01",
			Layer:  0,
		},
	}

	err := validatePrimaryCallDAG(
		services,
		[]BindingSpec{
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
		},
	)
	if err == nil {
		t.Fatal(
			"backward-layer primary call was accepted",
		)
	}

	if !strings.Contains(err.Error(), "layer") {
		t.Fatalf(
			"error=%q want layer-order rejection",
			err,
		)
	}
}

func TestA07FrontDoorMayBalanceToBackendLayerZero(
	t *testing.T,
) {
	services := []ServiceSpec{
		{
			Name:   "svc-000",
			Role:   "front_door",
			Domain: "domain-ingress",
			Layer:  0,
		},
		{
			Name:   "svc-001",
			Role:   "entry",
			Domain: "domain-01",
			Layer:  0,
		},
	}

	err := validatePrimaryCallDAG(
		services,
		[]BindingSpec{
			{
				Kind: BindingKindBalancesTo,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-000",
				},
				Target: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-001",
				},
			},
		},
	)
	if err != nil {
		t.Fatalf(
			"valid FrontDoor balance rejected: %v",
			err,
		)
	}
}

func TestA07AsyncBindingsExcludedFromPrimaryDAG(
	t *testing.T,
) {
	services := []ServiceSpec{
		{
			Name:   "svc-a",
			Domain: "domain-01",
			Layer:  0,
		},
	}

	err := validatePrimaryCallDAG(
		services,
		[]BindingSpec{
			{
				Kind: BindingKindProduces,
				Source: TargetRef{
					Kind: TargetKindActor,
					Name: "svc-a",
				},
				Target: TargetRef{
					Kind: TargetKindLogicalResource,
					Name: "queue-a",
				},
			},
		},
	)
	if err != nil {
		t.Fatalf(
			"async binding leaked into primary DAG validation: %v",
			err,
		)
	}
}
