package factory

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Compound episodes: member B's load is judged on member A's pre-fault segment
// (compound_fault_load); it can only add a reason, and a sidecar without a
// compound member is byte-for-byte the single-fault one.
func TestC14CompoundMemberBLoadOnMemberASegment(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	rate := float64(w.world.LoadProfile.TargetMilliRPS) / 1000
	var targets []string
	for _, s := range w.world.Services {
		if s.Name != "svc-000" {
			targets = append(targets, s.Name)
		}
	}
	a, b := targets[0], targets[1]
	injection := liveStart.Add(200 * time.Second)
	series := faultSeries(w, rate, 2.0, a, injection, false)
	series = append(series, raw("http_requests_total", map[string]string{"service": b, "endpoint": "/work", "status": "200"}, counterPerSecond(1.5)))
	brain := view(t, brainview.CaptureComplete, series...)

	single, err := ProduceEpisodeEvidence(cfEvidence(t, w, dataset.Trainable, brain, a, injection))
	if err != nil {
		t.Fatal(err)
	}
	in := cfEvidence(t, w, dataset.Trainable, brain, a, injection)
	in.CompoundFault = &ControlledFaultEvidence{InjectionAt: injection, TargetService: b}
	s, err := ProduceEpisodeEvidence(in)
	if err != nil {
		t.Fatal(err)
	}
	cb := s.CompoundFaultLoad
	if cb == nil || cb.TargetService != b || !cb.SegmentEnd.Equal(injection) || cb.Verdict != LoadQualifiedYes || cb.TargetObservedRPS == nil || *cb.TargetObservedRPS < 1.49 {
		t.Fatalf("member-B record %+v", cb)
	}
	if s.DatasetFitness != single.DatasetFitness {
		t.Fatalf("a qualified member B changed the fitness %s -> %s", single.DatasetFitness, s.DatasetFitness)
	}
	raw1, _ := json.Marshal(s)
	if back, err := DecodeDQSidecar(raw1); err != nil || back.CompoundFaultLoad == nil {
		t.Fatalf("round trip: %v", err)
	}
	// Non-retroactivity: no compound member, no compound field.
	rawSingle, _ := json.Marshal(single)
	if single.CompoundFaultLoad != nil || containsKey(rawSingle, "compound_fault_load") {
		t.Fatal("single-fault sidecar carries the compound field")
	}
	// Fail closed: member B below the floor adds the load reason.
	low := append(faultSeries(w, rate, 2.0, a, injection, false),
		raw("http_requests_total", map[string]string{"service": b, "endpoint": "/work", "status": "200"}, counterPerSecond(0.4)))
	in2 := cfEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, low...), a, injection)
	in2.CompoundFault = &ControlledFaultEvidence{InjectionAt: injection, TargetService: b}
	s2, err := ProduceEpisodeEvidence(in2)
	if err != nil {
		t.Fatal(err)
	}
	if s2.CompoundFaultLoad.Verdict != LoadQualifiedNo || !hasDQ(s2, DQLoadProfileNotQualified) {
		t.Fatalf("sub-floor member B %+v %v", s2.CompoundFaultLoad, s2.FitnessReasons)
	}
	// Adversarial: member B on another segment, on A's target, or without A.
	for name, mut := range map[string]func(*LiveEpisodeEvidence){
		"other segment": func(x *LiveEpisodeEvidence) { x.CompoundFault.InjectionAt = injection.Add(120 * time.Second) },
		"A's target":    func(x *LiveEpisodeEvidence) { x.CompoundFault.TargetService = a },
		"without A":     func(x *LiveEpisodeEvidence) { x.ControlledFault = nil },
	} {
		x := cfEvidence(t, w, dataset.Trainable, brain, a, injection)
		x.CompoundFault = &ControlledFaultEvidence{InjectionAt: injection, TargetService: b}
		mut(&x)
		if _, err := ProduceEpisodeEvidence(x); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func containsKey(raw []byte, key string) bool {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	_, ok := m[key]

	return ok
}
