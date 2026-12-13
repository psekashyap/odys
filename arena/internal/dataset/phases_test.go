package dataset

import (
	"reflect"
	"testing"
	"time"
)

func record(phase string, start time.Time, d time.Duration, reason string) *PhaseRecord {
	criterion := reason
	switch phase {
	case "BASELINE":
		criterion = "ADMITTED"
	case "EFFECT":
		criterion = "OBSERVED"
	case "RECOVERY":
		criterion = "RECOVERED"
	}
	return &PhaseRecord{
		Phase: phase, Start: start, End: start.Add(d), DurationNS: int64(d),
		StopReason: reason, Criterion: criterion, Samples: 1, Consecutive: 1,
	}
}

// healthyPhases is an adaptive control: a baseline that closed on its
// stability criterion and a 2-minute healthy observation, no fault phases.
func healthyPhases() *Phases {
	start := t0.Add(-3 * time.Minute)

	policy := PhasePolicy{BaselineConsecutive: 1, EffectConsecutive: 1, RecoveryConsecutive: 1, HealthyMinObservationNS: int64(2 * time.Minute)}
	return &Phases{
		PolicyVersion: "arena.phase-policy.v1", PolicyDigest: policy.digest("arena.phase-policy.v1"),
		Policy:       policy,
		EpisodeStart: start, EpisodeEnd: t0.Add(2 * time.Minute), EpisodeDurationNS: int64(5 * time.Minute),
		Baseline:    record("BASELINE", start, 3*time.Minute, "MINIMUM_EVIDENCE_AND_STABLE"),
		Observation: record("OBSERVATION", t0, 2*time.Minute, "MINIMUM_EVIDENCE_AND_STABLE"),
	}
}

// Required test 13: the variable-phase record survives the manifest's
// write/read round trip exactly, including per-fault phases.
func TestAdaptivePhasesRoundTripThroughTheManifest(t *testing.T) {
	m := manifest(Decide(healthy()))
	m.Phases.Observation = record("OBSERVATION", t0, 5*time.Minute, "FAULT_PHASES_COMPLETE")
	m.Phases.EpisodeEnd = t0.Add(5 * time.Minute)
	m.Phases.EpisodeDurationNS = int64(8 * time.Minute)
	m.Phases.Faults = []FaultPhases{{
		FaultID: "F-POD-CRASH", AppliedAt: t0.Add(time.Minute), ClearedAt: t0.Add(3 * time.Minute),
		Effect:   record("EFFECT", t0.Add(time.Minute), 90*time.Second, "EFFECT_ESTABLISHED"),
		Recovery: record("RECOVERY", t0.Add(3*time.Minute), 30*time.Second, "RECOVERY_ESTABLISHED"),
	}}
	path, err := Write(t.TempDir(), m)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Phases, m.Phases) {
		t.Fatalf("phases changed across the round trip:\n got %+v\nwant %+v", back.Phases, m.Phases)
	}
}

// A TRAINABLE manifest must carry its phase record, and an inconsistent
// record is refused.
func TestAdaptivePhasesAreRequiredAndConsistent(t *testing.T) {
	m := manifest(Decide(healthy()))
	if err := m.Validate(); err != nil {
		t.Fatalf("control: %v", err)
	}
	missing := m
	missing.Phases = nil
	if err := missing.Validate(); err == nil {
		t.Error("a TRAINABLE manifest without its phase record was accepted")
	}
	for name, mutate := range map[string]func(*Phases){
		"no digest":           func(p *Phases) { p.PolicyDigest = "" },
		"wrong digest":        func(p *Phases) { p.PolicyDigest = "stale" },
		"no stop reason":      func(p *Phases) { p.Observation.StopReason = "" },
		"invalid stop reason": func(p *Phases) { p.Observation.StopReason = "EFFECT_ESTABLISHED" },
		"duration mismatch":   func(p *Phases) { p.Baseline.DurationNS++ },
		"episode mismatch":    func(p *Phases) { p.EpisodeDurationNS = 0 },
		"end before start":    func(p *Phases) { p.Observation.End = p.Observation.Start.Add(-time.Second) },
		"phase outside episode": func(p *Phases) {
			p.Observation.End = p.EpisodeEnd.Add(time.Second)
			p.Observation.DurationNS = int64(p.Observation.End.Sub(p.Observation.Start))
		},
		"false stable baseline": func(p *Phases) { p.Baseline.Criterion = "NOT_ADMITTED" },
		"false scientific recovery": func(p *Phases) {
			p.Observation = record("OBSERVATION", t0, 5*time.Minute, "FAULT_PHASES_COMPLETE")
			p.EpisodeEnd = t0.Add(5 * time.Minute)
			p.EpisodeDurationNS = int64(8 * time.Minute)
			p.Faults = []FaultPhases{{
				FaultID: "F-POD-CRASH", AppliedAt: t0.Add(time.Minute), ClearedAt: t0.Add(3 * time.Minute),
				Effect:   record("EFFECT", t0.Add(time.Minute), time.Minute, "EFFECT_ESTABLISHED"),
				Recovery: record("RECOVERY", t0.Add(3*time.Minute), time.Minute, "RECOVERY_ESTABLISHED"),
			}}
			p.Faults[0].Recovery.Criterion = "RECOVERY_NOT_OBSERVED"
		},
	} {
		bad := manifest(Decide(healthy()))
		mutate(bad.Phases)
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
