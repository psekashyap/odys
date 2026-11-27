package episodeharness

import (
	"strconv"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// testChoice and testChoiceOther are two valid fault bindings. They are
// built here rather than taken from harnesstest, which imports this package.
func testChoice(t *testing.T) FaultChoice {
	t.Helper()

	return FaultChoice{
		FaultID: actuator.ActuatorPodCrash,
		Target: evaluator.FaultTarget{
			Service: "svc-orders", ProviderKind: provider.KindKubernetes,
			ProviderRef: provider.Ref("kubernetes/svc-orders"),
		},
		Params: map[string]int64{"pod_count": 1},
	}
}

func testChoiceOther(t *testing.T) FaultChoice {
	t.Helper()

	return FaultChoice{
		FaultID: actuator.ActuatorServiceLatency,
		Target: evaluator.FaultTarget{
			Service: "svc-cart", ProviderKind: actuator.KindWorkloadControl,
			ProviderRef: provider.Ref("workload-control/svc-cart"),
		},
		Params: map[string]int64{"latency_ms": 250},
	}
}

// DB5-012. E2's fault used to start at exactly +3:00 of every episode, so
// its onset was inferable from the window alone, with no telemetry at all.
// Each run now derives a bounded schedule shift from its own identity.

func onsetScenario(t *testing.T) Scenario {
	t.Helper()
	sc, err := NewE2(testChoice(t))
	if err != nil {
		t.Fatalf("E2: %v", err)
	}

	return sc
}

func TestV7OnsetIsDeterministicForARun(t *testing.T) {
	sc := onsetScenario(t)
	in := RunInput{EpisodeID: "ep-onset-determinism", EpisodeSeed: 4242}

	first := onsetShift(sc, in)
	for i := 0; i < 8; i++ {
		if got := onsetShift(sc, in); got != first {
			t.Fatalf("shift %s on attempt %d, want the same %s every time", got, i, first)
		}
	}
	// Reproducibility is the point: a run is replayable from its identity.
	if got := onsetShift(sc, RunInput{EpisodeID: "ep-onset-determinism", EpisodeSeed: 4242}); got != first {
		t.Fatalf("a rebuilt run input gives %s, want %s", got, first)
	}
}

func TestV7OnsetVariesWithTheRunIdentity(t *testing.T) {
	sc := onsetScenario(t)

	seen := map[time.Duration]int{}
	for i := 0; i < 200; i++ {
		seen[onsetShift(sc, RunInput{EpisodeID: "ep-" + strconv.Itoa(i), EpisodeSeed: int64(i)})]++
	}
	if len(seen) < 8 {
		t.Fatalf("only %d distinct onsets over 200 runs: %v", len(seen), seen)
	}
	// The V6 schedule (shift 0) must not be the only one, nor dominate.
	if seen[0] > 100 {
		t.Fatalf("the fixed V6 onset still dominates: %d of 200", seen[0])
	}

	// The seed alone changes the onset, and so does the episode id alone.
	a := onsetShift(sc, RunInput{EpisodeID: "ep-same", EpisodeSeed: 1})
	b := onsetShift(sc, RunInput{EpisodeID: "ep-same", EpisodeSeed: 2})
	c := onsetShift(sc, RunInput{EpisodeID: "ep-other", EpisodeSeed: 1})
	if a == b && a == c {
		t.Fatalf("onset %s ignores both the seed and the episode id", a)
	}
}

func TestV7E3OnsetVariesAndKeepsOverlap(t *testing.T) {
	sc, err := NewE3(testChoice(t), testChoiceOther(t))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[time.Duration]bool{}
	for i := 0; i < 100; i++ {
		shift := onsetShift(sc, RunInput{EpisodeID: "ep-e3-" + strconv.Itoa(i), EpisodeSeed: int64(i)})
		seen[shift] = true
		faults := shiftScenarioSchedule(sc, shift)
		if err := checkOnset(sc, faults); err != nil {
			t.Fatal(err)
		}
		if faults[1].Offset >= faults[0].Offset+faults[0].TTL {
			t.Fatalf("E3 lost overlap: %+v", faults)
		}
	}
	if len(seen) < 8 {
		t.Fatalf("E3 has only %d distinct onsets", len(seen))
	}
}

func TestV7OnsetAlwaysLeavesBaselineAndRecoveryInsideTheWindow(t *testing.T) {
	choice := testChoice(t)
	e2, err := NewE2(choice)
	if err != nil {
		t.Fatalf("E2: %v", err)
	}
	e3, err := NewE3(choice, testChoiceOther(t))
	if err != nil {
		t.Fatalf("E3: %v", err)
	}
	e4, err := NewE4(choice, testChoiceOther(t))
	if err != nil {
		t.Fatalf("E4: %v", err)
	}

	for _, sc := range []Scenario{e2, e3, e4} {
		for i := 0; i < 500; i++ {
			in := RunInput{EpisodeID: "ep-bounds-" + strconv.Itoa(i), EpisodeSeed: int64(i * 7)}
			faults := shiftSchedule(sc.Plan.Faults, onsetShift(sc, in))

			if err := checkOnset(sc, faults); err != nil {
				t.Fatalf("%s run %d: %v", sc.ID, i, err)
			}
			// The relative schedule is untouched: causal order and overlap
			// are exactly what the scenario declared.
			for j := range faults {
				if faults[j].Offset-sc.Plan.Faults[j].Offset != faults[0].Offset-sc.Plan.Faults[0].Offset {
					t.Fatalf("%s run %d moved faults by different amounts: %+v", sc.ID, i, faults)
				}
				if faults[j].TTL != sc.Plan.Faults[j].TTL {
					t.Fatalf("%s run %d changed a fault's duration", sc.ID, i)
				}
			}
		}
	}
}

// E5 varies onset and exposure while keeping recovery past the window edge.
func TestV7RecoveryBeyondWindowEdgeVariesWithoutMovingTheEnd(t *testing.T) {
	sc, err := NewE5(testChoice(t))
	if err != nil {
		t.Fatalf("E5: %v", err)
	}
	seen := map[time.Duration]bool{}
	for i := 0; i < 50; i++ {
		in := RunInput{EpisodeID: "ep-e5-" + strconv.Itoa(i), EpisodeSeed: int64(i)}
		shift := onsetShift(sc, in)
		seen[shift] = true
		faults := shiftScenarioSchedule(sc, shift)
		if err := checkOnset(sc, faults); err != nil {
			t.Fatal(err)
		}
		if faults[0].Offset+faults[0].TTL != sc.Plan.ObservationWindow {
			t.Fatalf("E5 end moved: %+v", faults)
		}
	}
	if len(seen) < 8 {
		t.Fatalf("E5 has only %d distinct onsets", len(seen))
	}
}

func TestV7HealthyEpisodeHasNoOnsetToHide(t *testing.T) {
	sc, err := NewE1()
	if err != nil {
		t.Fatalf("E1: %v", err)
	}
	if got := onsetShift(sc, RunInput{EpisodeID: "ep-e1", EpisodeSeed: 1}); got != 0 {
		t.Fatalf("a healthy episode was shifted by %s", got)
	}
}

// TestV7OnsetUsesNoAmbientRandomness pins determinism at the source: the
// draw is a pure function of the run identity and the step count.
func TestV7OnsetUsesNoAmbientRandomness(t *testing.T) {
	in := RunInput{EpisodeID: "ep-draw", EpisodeSeed: 99}
	first := onsetDraw(in, 240)
	for i := 0; i < 100; i++ {
		if got := onsetDraw(in, 240); got != first {
			t.Fatalf("draw %d on attempt %d, want %d", got, i, first)
		}
	}
	if first < 0 || first >= 240 {
		t.Fatalf("draw %d outside [0,240)", first)
	}
	if got := onsetDraw(in, 1); got != 0 {
		t.Fatalf("a single-step range drew %d", got)
	}
}
