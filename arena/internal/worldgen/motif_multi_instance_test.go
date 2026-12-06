package worldgen

import (
	"reflect"
	"testing"
)

func TestA05MultipleSameKindMotifInstancesRemainDistinct(t *testing.T) {
	input := baseGenerationInput(
		46001,
		"medium_mixed",
	)

	first, err := Generate(input)
	if err != nil {
		t.Fatalf("first generation: %v", err)
	}

	second, err := Generate(input)
	if err != nil {
		t.Fatalf("second generation: %v", err)
	}

	serviceByName := make(
		map[string]ServiceSpec,
		len(first.World.Services),
	)
	for _, service := range first.World.Services {
		serviceByName[service.Name] = service
	}

	var firstChains []MotifInstance
	var secondChains []MotifInstance

	for _, motif := range first.World.MotifInstances {
		if motif.Kind == "DirectRequestChain" {
			firstChains = append(firstChains, motif)
		}
	}

	for _, motif := range second.World.MotifInstances {
		if motif.Kind == "DirectRequestChain" {
			secondChains = append(secondChains, motif)
		}
	}

	if len(firstChains) < 2 {
		t.Fatalf(
			"DirectRequestChain instances=%d want at least 2",
			len(firstChains),
		)
	}

	if !reflect.DeepEqual(firstChains, secondChains) {
		t.Fatal(
			"same generation tuple produced unstable DirectRequestChain instances",
		)
	}

	seenIDs := map[string]struct{}{}
	seenDomains := map[string]struct{}{}
	seenActors := map[string]string{}

	for _, motif := range firstChains {
		if _, duplicate := seenIDs[motif.ID]; duplicate {
			t.Fatalf(
				"duplicate DirectRequestChain motif ID %q",
				motif.ID,
			)
		}
		seenIDs[motif.ID] = struct{}{}

		if len(motif.Actors) == 0 {
			t.Fatalf(
				"%s has no actors",
				motif.ID,
			)
		}

		domain := ""

		for _, actor := range motif.Actors {
			service, ok := serviceByName[actor]
			if !ok {
				t.Fatalf(
					"%s references unknown actor %q",
					motif.ID,
					actor,
				)
			}

			if service.Role == "front_door" {
				t.Fatalf(
					"%s incorrectly contains front door actor %q",
					motif.ID,
					actor,
				)
			}

			if domain == "" {
				domain = service.Domain
			}

			if service.Domain != domain {
				t.Fatalf(
					"%s spans domains %q and %q",
					motif.ID,
					domain,
					service.Domain,
				)
			}

			if owner, exists := seenActors[actor]; exists {
				t.Fatalf(
					"actor %q collapsed across same-kind motifs %s and %s",
					actor,
					owner,
					motif.ID,
				)
			}

			seenActors[actor] = motif.ID
		}

		if domain == "" {
			t.Fatalf(
				"%s resolved to empty domain",
				motif.ID,
			)
		}

		if _, duplicate := seenDomains[domain]; duplicate {
			t.Fatalf(
				"multiple DirectRequestChain motifs collapsed onto domain %q",
				domain,
			)
		}

		seenDomains[domain] = struct{}{}
	}

	if len(seenDomains) != len(firstChains) {
		t.Fatalf(
			"distinct domains=%d DirectRequestChain instances=%d",
			len(seenDomains),
			len(firstChains),
		)
	}
}
