package episodeharness_test

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// v5 is the single-fault Factory scenario (FactoryFaultVersion) of id.
func v5(t *testing.T, id string) episodeharness.Scenario {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 5000)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := e2(t, id).WithFactoryLoadTraffic(plan)
	if err != nil {
		t.Fatal(err)
	}

	return sc
}

// Item 6 (fixed Factory timing): adaptive early removal is OFF for a
// FactoryFaultVersion scenario. The effect is still established adaptively
// (EFFECT_ESTABLISHED), but the fault stays in place until its 600 s
// backstop, whatever its recovery mode, and the capture window stays the
// predeclared 17 min.
func TestFactoryFaultHoldsToTheBackstop(t *testing.T) {
	for _, id := range []string{f2, f6} {
		t.Run(id, func(t *testing.T) {
			r := newSteppedRig(t, id)
			sc := v5(t, id)
			res, err := r.run(sc, "ep-v5-backstop-"+id[2:])
			archived(t, r, sc, res, err)
			if got := res.Window.End.Sub(res.Window.Start); got != 17*time.Minute || got != sc.Plan.ObservationWindow {
				t.Fatalf("capture window %s", got)
			}
			if len(res.Faults) != 1 || len(res.Phases.Faults) != 1 {
				t.Fatalf("faults %+v", res.Faults)
			}
			rep, fp := res.Faults[0], res.Phases.Faults[0]
			checkPhase(t, "effect", fp.Effect, episodeharness.StopEffectEstablished)
			if rep.Outcome.Effect != episode.EffectObserved || rep.Outcome.Recovery != episode.RecoveryRecovered {
				t.Fatalf("outcome %+v", rep.Outcome)
			}
			onset := res.Window.Start.Add(sc.Plan.Faults[0].Offset + res.OnsetShift)
			if onset.Sub(res.Window.Start) < 180*time.Second || onset.Sub(res.Window.Start) > 240*time.Second {
				t.Fatalf("onset %s into the window", onset.Sub(res.Window.Start))
			}
			backstop := onset.Add(episodeharness.FactoryFaultTTL)
			// Removed at the backstop (TTL modes clear exactly there; the
			// controller removes a CONTROLLER_RECONCILE fault on its first
			// pass at or after it), never ~75 s after the effect.
			if rep.RemovedAt.Before(backstop) || rep.RemovedAt.After(backstop.Add(10*time.Second)) {
				t.Fatalf("removed %s after onset, want the %s backstop", rep.RemovedAt.Sub(onset), episodeharness.FactoryFaultTTL)
			}
			if tail := res.Window.End.Sub(backstop); tail < 180*time.Second {
				t.Fatalf("recovery tail after the backstop %s", tail)
			}
		})
	}
}

// The non-Factory reference E2 keeps adaptive early removal (unchanged).
func TestReferenceE2StillRemovesEarly(t *testing.T) {
	r := newSteppedRig(t, f6)
	sc := e2(t, f6)
	res, err := r.run(sc, "ep-e2-early-removal")
	archived(t, r, sc, res, err)
	rep := res.Faults[0]
	onset := res.Window.Start.Add(sc.Plan.Faults[0].Offset + res.OnsetShift)
	if d := rep.RemovedAt.Sub(onset); d >= sc.Plan.Faults[0].TTL {
		t.Fatalf("reference E2 removed %s after onset, want early removal before its %s TTL", d, sc.Plan.Faults[0].TTL)
	}
}
