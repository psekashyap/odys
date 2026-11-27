package worldgen

import (
	"errors"
	"reflect"
	"sort"
	"testing"
)

func TestA05R4SyncFanOutAndFanInHaveExplicitMotifs(
	t *testing.T,
) {
	foundFanOut := false
	foundFanIn := false

	for seed := int64(41001); seed <= 41050; seed++ {
		bundle, err := Generate(
			baseGenerationInput(seed, "small_sparse"),
		)
		// The subject is motif provenance, not one seed: a seed whose
		// draft fails closed as infeasible emits no world to inspect.
		if errors.Is(err, ErrWorldInfeasible) {
			continue
		}
		if err != nil {
			t.Fatalf("seed %d: generate world: %v", seed, err)
		}

		outgoing := map[string][]string{}
		incoming := map[string][]string{}

		for _, edge := range bundle.World.Edges {
			if edge.Kind != "sync" {
				continue
			}

			outgoing[edge.From] = append(
				outgoing[edge.From],
				edge.To,
			)
			incoming[edge.To] = append(
				incoming[edge.To],
				edge.From,
			)
		}

		for source, targets := range outgoing {
			if len(targets) < 2 {
				continue
			}

			foundFanOut = true
			sort.Strings(targets)

			wantActors := append(
				[]string{source},
				targets...,
			)

			if !hasMotif(
				bundle.World.MotifInstances,
				"FanOut",
				wantActors,
			) {
				t.Fatalf(
					"seed %d: sync fan-out %v has no FanOut motif",
					seed,
					wantActors,
				)
			}
		}

		for target, sources := range incoming {
			if len(sources) < 2 {
				continue
			}

			foundFanIn = true
			sort.Strings(sources)

			wantActors := append(
				append([]string(nil), sources...),
				target,
			)

			if !hasMotif(
				bundle.World.MotifInstances,
				"FanIn",
				wantActors,
			) {
				t.Fatalf(
					"seed %d: sync fan-in %v has no FanIn motif",
					seed,
					wantActors,
				)
			}
		}
	}

	if !foundFanOut {
		t.Fatal("test seed range produced no sync fan-out candidate")
	}
	if !foundFanIn {
		t.Fatal("test seed range produced no sync fan-in candidate")
	}
}

func hasMotif(
	motifs []MotifInstance,
	kind string,
	actors []string,
) bool {
	for _, motif := range motifs {
		if motif.Kind == kind &&
			reflect.DeepEqual(motif.Actors, actors) {
			return true
		}
	}

	return false
}
