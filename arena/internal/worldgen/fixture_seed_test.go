package worldgen

import (
	"errors"
	"testing"
)

// d6FirstGenerated returns the first input, scanning deterministically from
// input.Seed, whose world generates and satisfies accept (nil accepts any).
//
// Generation config v3 fails closed on a draft world that cannot execute
// its own traffic (ErrWorldInfeasible, D6-RC-02), and the v3 label changes
// the hashed provider selection material. A test whose subject is not
// executability but needs "a generated world" must therefore not depend on
// one particular seed. Only ErrWorldInfeasible is skipped: any other
// generation error still fails the test.
func d6FirstGenerated(t *testing.T, input GenerationInput, accept func(Bundle) bool) (GenerationInput, Bundle) {
	t.Helper()

	const scan = 64
	for i := int64(0); i < scan; i++ {
		in := input
		in.Seed = input.Seed + i
		bundle, err := Generate(in)
		if err != nil {
			if errors.Is(err, ErrWorldInfeasible) {
				continue
			}
			t.Fatalf("generate seed=%d regime=%s: %v", in.Seed, in.Regime, err)
		}
		if accept == nil || accept(bundle) {
			return in, bundle
		}
	}
	t.Fatalf("no seed in [%d, %d) of regime %s generated an acceptable world", input.Seed, input.Seed+scan, input.Regime)

	return GenerationInput{}, Bundle{}
}

// D6-RC-02 known limitation, made explicit: under generation config v3
// large_dense components chained 40-100 services through mandatory
// sequential sync edges, and that chain alone exceeded SyncTimeoutHeadroom
// of the 1000 ms hop timeout, so no forward-skip pruning could make a draft
// executable. Generation config v4 builds large_dense components as
// bounded-depth request DAGs (layered_dag.go, D7-FV4-005) and emits them;
// every emitted world is held to
// TestFactoryV4LargeDenseEmittedWorldsAreLargeDenseAndSafe. Whatever a seed
// does, it must emit or fail closed with ErrWorldInfeasible -- never fail
// with any other error.
func TestD6RC02LargeDenseFailsClosed(t *testing.T) {
	if testing.Short() {
		t.Skip("large_dense generation is slow")
	}
	emitted, failClosed := 0, 0
	for i := int64(0); i < 6; i++ {
		_, err := Generate(baseGenerationInput(910_000+i, "large_dense"))
		switch {
		case err == nil:
			emitted++
		case errors.Is(err, ErrWorldInfeasible):
			failClosed++
		default:
			t.Fatalf("large_dense seed %d failed with a non-fail-closed error: %v", 910_000+i, err)
		}
	}
	t.Logf("large_dense: emitted=%d fail_closed=%d", emitted, failClosed)
}
