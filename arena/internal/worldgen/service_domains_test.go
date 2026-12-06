package worldgen

import (
	"reflect"
	"testing"
)

func TestA06R5ServiceDomainsOwnPreConnectivityPartitionSemantics(
	t *testing.T,
) {
	first, err := Generate(
		baseGenerationInput(
			46001,
			"medium_mixed",
		),
	)
	if err != nil {
		t.Fatalf("generate first world: %v", err)
	}

	second, err := Generate(
		baseGenerationInput(
			46001,
			"medium_mixed",
		),
	)
	if err != nil {
		t.Fatalf("generate second world: %v", err)
	}

	if !reflect.DeepEqual(
		first.World.ServiceDomains,
		second.World.ServiceDomains,
	) {
		t.Fatal(
			"same seed produced different service-domain catalogue",
		)
	}

	world := first.World

	if len(world.ServiceDomains) != 3 {
		t.Fatalf(
			"service domains=%d want 3: ingress + 2 backend domains",
			len(world.ServiceDomains),
		)
	}

	declared := make(map[string]struct{})
	for _, domain := range world.ServiceDomains {
		if domain.ID == "" {
			t.Fatal(
				"world contains service domain with empty ID",
			)
		}

		if _, duplicate := declared[domain.ID]; duplicate {
			t.Fatalf(
				"duplicate service domain %q",
				domain.ID,
			)
		}

		declared[domain.ID] = struct{}{}
	}

	if _, ok := declared["domain-ingress"]; !ok {
		t.Fatal("domain-ingress is not declared")
	}

	ingressActors := 0
	backendDomains := make(map[string]struct{})

	for _, service := range world.Services {
		if service.Domain == "" {
			t.Fatalf(
				"service %q has empty domain",
				service.Name,
			)
		}

		if _, ok := declared[service.Domain]; !ok {
			t.Fatalf(
				"service %q references undeclared domain %q",
				service.Name,
				service.Domain,
			)
		}

		if service.Role == "front_door" {
			ingressActors++

			if service.Domain != "domain-ingress" {
				t.Fatalf(
					"front door %q domain=%q want domain-ingress",
					service.Name,
					service.Domain,
				)
			}

			continue
		}

		if service.Domain == "domain-ingress" {
			t.Fatalf(
				"backend service %q leaked into ingress domain",
				service.Name,
			)
		}

		backendDomains[service.Domain] = struct{}{}
	}

	if ingressActors != 1 {
		t.Fatalf(
			"front door actors=%d want 1",
			ingressActors,
		)
	}

	if len(backendDomains) != 2 {
		t.Fatalf(
			"backend domains=%d want 2",
			len(backendDomains),
		)
	}

	for _, domain := range world.ServiceDomains {
		if domain.ID == "domain-ingress" {
			continue
		}

		if _, used := backendDomains[domain.ID]; !used {
			t.Fatalf(
				"declared backend domain %q owns no service",
				domain.ID,
			)
		}
	}
}
