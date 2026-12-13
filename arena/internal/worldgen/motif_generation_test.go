package worldgen

import (
	"fmt"
	"reflect"
	"testing"
)

func TestA05R2GeneratedMotifsAreDeterministicAndReferenceRealActors(
	t *testing.T,
) {
	input := baseGenerationInput(
		41001,
		"small_sparse",
	)

	first, err := Generate(input)
	if err != nil {
		t.Fatalf("first generation: %v", err)
	}

	second, err := Generate(input)
	if err != nil {
		t.Fatalf("second generation: %v", err)
	}

	if len(first.World.MotifInstances) == 0 {
		t.Fatal("generated world contains no motif instances")
	}

	if !reflect.DeepEqual(
		first.World.MotifInstances,
		second.World.MotifInstances,
	) {
		t.Fatal("same generation tuple produced different motif instances")
	}

	actors := make(map[string]bool, len(first.World.Services))
	for _, service := range first.World.Services {
		actors[service.Name] = true
	}

	seenIDs := map[string]bool{}

	for index, motif := range first.World.MotifInstances {
		wantID := fmt.Sprintf(
			"motif-%03d",
			index+1,
		)

		if motif.ID != wantID {
			t.Fatalf(
				"motif[%d].ID=%q want %q",
				index,
				motif.ID,
				wantID,
			)
		}

		if seenIDs[motif.ID] {
			t.Fatalf(
				"duplicate motif ID %q",
				motif.ID,
			)
		}
		seenIDs[motif.ID] = true

		if motif.Kind == "" {
			t.Fatalf(
				"%s has empty kind",
				motif.ID,
			)
		}

		if len(motif.Actors) == 0 {
			t.Fatalf(
				"%s has no actors",
				motif.ID,
			)
		}

		for _, actor := range motif.Actors {
			if !actors[actor] {
				t.Fatalf(
					"%s references unknown actor %q",
					motif.ID,
					actor,
				)
			}
		}
	}
}
