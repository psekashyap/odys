package dataset

import (
	"slices"
	"testing"
)

func compoundEvidence(expected string, effects ...string) Evidence {
	e := faulted()
	base := e.Faults[0]
	e.Faults = nil
	for _, eff := range effects {
		f := base
		f.Effect, f.Expected = eff, expected
		e.Faults = append(e.Faults, f)
	}

	return e
}

// Required tests 13, 14 and 17: an under-load variant whose world did not
// realize its tier (an LD-003-clamped queue world) is never TRAINABLE;
// a realized tier is.
func TestUnderLoadVariantRequiresTheRealizedTier(t *testing.T) {
	e := faulted()
	e.RequiredLoadRPS = 20
	if d := Decide(e); d.Disposition != NotTrainable || !slices.Contains(d.Reasons, ReasonLoadNotRealized) {
		t.Fatalf("clamped world (effective %d < 20) admitted: %+v", e.EffectiveRPS, d)
	}
	e.EffectiveRPS, e.BaselineObservedRPS = 20, 19
	if d := Decide(e); d.Disposition != Trainable {
		t.Fatalf("realized tier refused: %+v", d)
	}
}

// PERMITTED effects may be absent (a context that tolerates the injected
// condition), but a faulted episode needs at least one demonstrated effect,
// and an unset or REQUIRED expectation still fails closed.
func TestPermittedEffectsAreObservedNotAssertedAndFailClosed(t *testing.T) {
	if d := Decide(compoundEvidence(ExpectedPermitted, EffectObserved, EffectNotObserved)); d.Disposition != Trainable {
		t.Fatalf("one tolerant path refused: %+v", d)
	}
	for name, e := range map[string]Evidence{
		"no effect at all":       compoundEvidence(ExpectedPermitted, EffectNotObserved, EffectNotObserved),
		"required not observed":  compoundEvidence("REQUIRED", EffectObserved, EffectNotObserved),
		"expectation unknown":    compoundEvidence("", EffectObserved, EffectNotObserved),
		"permitted unverifiable": compoundEvidence(ExpectedPermitted, EffectObserved, "UNVERIFIABLE"),
	} {
		if d := Decide(e); d.Disposition != NotTrainable {
			t.Errorf("%s: admitted %+v", name, d)
		}
	}
}
