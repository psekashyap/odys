package episodeharness_test

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

func allScenarios(t *testing.T) []episodeharness.Scenario {
	return []episodeharness.Scenario{e1(t), e2(t, f5), e3(t, f1, f5), e4(t, f4, f2), e5(t, f5)}
}

func TestScenarioShapes(t *testing.T) {
	for _, sc := range allScenarios(t) {
		if err := sc.Validate(); err != nil {
			t.Fatalf("%s: %v", sc.ID, err)
		}
		p := sc.Plan
		// Window and traffic never depend on the arm or fault set: both are
		// Brain-visible.
		if p.ObservationWindow != episodeharness.ObservationWindow || p.Traffic != episodeharness.Traffic {
			t.Fatalf("%s window %v traffic %+v", sc.ID, p.ObservationWindow, p.Traffic)
		}
		switch sc.ID {
		case episodeharness.E1:
			if p.Arm != episode.ArmHealthy || len(p.Faults) != 0 || p.Variant != episode.VariantSteady || p.Relationship != episode.RelationshipNone {
				t.Fatalf("E1 %+v", p)
			}
		case episodeharness.E2:
			if p.Arm != episode.ArmFaulted || len(p.Faults) != 1 || p.Relationship != episode.RelationshipNone {
				t.Fatalf("E2 %+v", p)
			}
		case episodeharness.E3:
			a, b := p.Faults[0], p.Faults[1]
			if p.Relationship != episode.RelationshipIndependent || !(a.Offset < b.Offset+b.TTL && b.Offset < a.Offset+a.TTL) {
				t.Fatalf("E3 is not an overlapping independent pair: %+v", p)
			}
		case episodeharness.E4:
			c, e := p.Faults[0], p.Faults[1]
			if p.Relationship != episode.RelationshipCausalChain || !(c.Offset < e.Offset && e.Offset < c.Offset+c.TTL) {
				t.Fatalf("E4 is not a causal chain: %+v", p)
			}
		case episodeharness.E5:
			f := p.Faults[0]
			if sc.Edge != episodeharness.EdgeRecoveryBeyondWindow || f.Offset+f.TTL != p.ObservationWindow {
				t.Fatalf("E5 edge not explicit: %+v edge %s", p, sc.Edge)
			}
		}
		if sc.ID != episodeharness.E5 && sc.Edge != episodeharness.EdgeNone {
			t.Fatalf("%s carries edge %s", sc.ID, sc.Edge)
		}
	}
}

func TestExpectationsUseExistingCP1Semantics(t *testing.T) {
	want := map[episodeharness.ID]episodeharness.Expectation{
		episodeharness.E1: {Validity: episode.Valid},
		episodeharness.E2: {Validity: episode.Valid, Recovery: episode.RecoveryRecovered},
		episodeharness.E3: {Validity: episode.Valid, Recovery: episode.RecoveryRecovered},
		episodeharness.E4: {Validity: episode.Valid, Recovery: episode.RecoveryRecovered},
		episodeharness.E5: {Validity: episode.Valid, Recovery: episode.RecoveryNotObserved,
			Findings: []episode.FindingKind{episode.FindingRecoveryNotObserved}},
	}
	for _, sc := range allScenarios(t) {
		got := sc.Expectation()
		if !reflect.DeepEqual(got, want[sc.ID]) {
			t.Fatalf("%s expectation %+v", sc.ID, got)
		}
		// Every expectation is exactly what episode.DeriveVerdict yields.
		var outcomes []episode.FaultOutcome
		for _, f := range sc.Plan.Faults {
			outcomes = append(outcomes, episode.FaultOutcome{FaultID: f.FaultID, Expected: f.Expected,
				Actuation: episode.ActuationApplied, Effect: episode.EffectObserved, Recovery: got.Recovery})
		}
		v := episode.DeriveVerdict(outcomes)
		var kinds []episode.FindingKind
		for _, f := range v.Findings {
			kinds = append(kinds, f.Kind)
		}
		if v.Validity != got.Validity || !reflect.DeepEqual(kinds, got.Findings) {
			t.Fatalf("%s: DeriveVerdict %+v disagrees with expectation %+v", sc.ID, v, got)
		}
	}
	// The frozen distinction the E5 edge must preserve.
	unverifiable := episode.DeriveVerdict([]episode.FaultOutcome{{FaultID: f5, Expected: episode.ExpectedRequired,
		Actuation: episode.ActuationApplied, Effect: episode.EffectObserved, Recovery: episode.RecoveryUnverifiable}})
	if unverifiable.Validity != episode.Invalid {
		t.Fatal("RECOVERY_UNVERIFIABLE must stay INVALID")
	}
}

func TestScenarioConstructionIsDeterministic(t *testing.T) {
	build := func() []episodeharness.Scenario { return allScenarios(t) }
	a, b := build(), build()
	for i := range a {
		ca, err := a[i].Canonical()
		if err != nil {
			t.Fatal(err)
		}
		cb, _ := b[i].Canonical()
		da, _ := a[i].Digest()
		db, _ := b[i].Digest()
		if !bytes.Equal(ca, cb) || da != db || a[i].Plan.ID != b[i].Plan.ID {
			t.Fatalf("%s: repeated construction differs", a[i].ID)
		}
	}

	// Map insertion order in a binding never changes the scenario.
	c1 := harnesstest.Choice(f4)
	c2 := harnesstest.Choice(f4)
	c2.Params = map[string]int64{}
	c2.Params["lock_rows"] = c1.Params["lock_rows"]
	c2.Params["hold_ms"] = c1.Params["hold_ms"]
	s1, err := episodeharness.NewE2(c1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := episodeharness.NewE2(c2)
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := s1.Canonical()
	b2, _ := s2.Canonical()
	if !bytes.Equal(b1, b2) {
		t.Fatal("param order changed the canonical scenario")
	}

	// Different configuration, different plan identity.
	other := harnesstest.Choice(f4)
	other.Params["hold_ms"] = 6000
	s3, err := episodeharness.NewE2(other)
	if err != nil {
		t.Fatal(err)
	}
	if s3.Plan.ID == s1.Plan.ID {
		t.Fatal("a different binding kept the same plan id")
	}

	// Mutating the caller's binding after construction changes nothing.
	c1.Params["hold_ms"] = 7000
	if b, _ := s1.Canonical(); !bytes.Equal(b, b1) {
		t.Fatal("scenario aliases the caller's params")
	}
}

// Pinned digests: any change to a built-in scenario definition must bump
// episodeharness.Version, which changes these.
func TestScenarioDigestsArePinned(t *testing.T) {
	want := map[episodeharness.ID]string{
		episodeharness.E1: "sha256:4742936890d921b5af19f1337fba6baa26f304fcbcf72ccd824905fc8c476f71",
		episodeharness.E2: "sha256:9a56ed867d42fc69b43850c827b5bcc139986397c74371f319a12dc888fe6bcd",
		episodeharness.E3: "sha256:fb3288ca3b745d689605da5dc4f8663b8c8ed67d7c7be88fb94097ba84591c55",
		episodeharness.E4: "sha256:bfdbcf83c56eef057eb8d529aa41584ddb0bf99658b73ecb71df20b697d84602",
		episodeharness.E5: "sha256:38af6f6f1ce7bebefd634474ee552d6a94e971a9b7d4f348d915610db572300a",
	}
	for _, sc := range allScenarios(t) {
		d, err := sc.Digest()
		if err != nil {
			t.Fatal(err)
		}
		if d != want[sc.ID] {
			t.Errorf("%s digest %s, pinned %s", sc.ID, d, want[sc.ID])
		}
	}
}

func TestTruthSealIsReproducibleAcrossRuns(t *testing.T) {
	// The same scenario, episode id and world seal identically in two
	// independent runs: the truth holds no runtime instant.
	var seals []evaluator.TruthSeal
	for i := 0; i < 2; i++ {
		r := newRig(t, f5)
		sc := e2(t, f5)
		res, err := r.run(sc, "ep-0repro")
		archived(t, r, sc, res, err)
		seals = append(seals, res.TruthSeal)
	}
	if !seals[0].Equal(seals[1]) {
		t.Fatalf("truth seal differs across runs: %s vs %s", seals[0], seals[1])
	}
}

func TestScenarioValidationRejects(t *testing.T) {
	good := e2(t, f5)
	cases := map[string]func(s *episodeharness.Scenario){
		"version":          func(s *episodeharness.Scenario) { s.Version = 1 },
		"plan id tampered": func(s *episodeharness.Scenario) { s.Plan.ID = "scenario-E2-v1-0000000000000000" },
		"window":           func(s *episodeharness.Scenario) { s.Plan.ObservationWindow = 10 * time.Minute },
		"traffic":          func(s *episodeharness.Scenario) { s.Plan.Traffic.BaseRPS = 20 },
		"binding mismatch": func(s *episodeharness.Scenario) { s.Faults[0].FaultID = f4 },
		"missing binding":  func(s *episodeharness.Scenario) { s.Faults = nil },
		"wrong provider":   func(s *episodeharness.Scenario) { s.Faults[0].Target.ProviderKind = provider.KindPostgreSQL },
		"param out of bound": func(s *episodeharness.Scenario) {
			s.Faults[0].Params = map[string]int64{"latency_ms": 0}
		},
		"unknown param": func(s *episodeharness.Scenario) {
			s.Faults[0].Params = map[string]int64{"latency_ms": 5, "extra": 1}
		},
		"permitted expectation": func(s *episodeharness.Scenario) { s.Plan.Faults[0].Expected = episode.ExpectedPermitted },
		"edge on E2":            func(s *episodeharness.Scenario) { s.Edge = episodeharness.EdgeRecoveryBeyondWindow },
		"no recovery room": func(s *episodeharness.Scenario) {
			s.Plan.Faults[0].TTL = s.Plan.ObservationWindow - s.Plan.Faults[0].Offset
		},
		"grace too short": func(s *episodeharness.Scenario) { s.Timing.RecoveryGrace = s.Timing.RecoveryObservation },
	}
	for name, mutate := range cases {
		sc := good
		sc.Plan.Faults = append([]episode.FaultSchedule(nil), good.Plan.Faults...)
		sc.Faults = append([]episodeharness.FaultChoice(nil), good.Faults...)
		mutate(&sc)
		if err := sc.Validate(); !errors.Is(err, episodeharness.ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := episodeharness.NewE3(harnesstest.Choice(f5), harnesstest.Choice(f5)); err == nil {
		t.Error("duplicate fault id accepted")
	}
}

// The provider actuators are scenario faults with exactly their declared
// parameters; admission (QUALIFIED only) is what gates them at run time.
func TestProviderActuatorsAreScenarioFaultsWithDeclaredParams(t *testing.T) {
	declared := map[string]map[string]int64{
		actuator.ActuatorKafkaConsumerSlowdown:  {"partition": -1},
		actuator.ActuatorRabbitConsumerSlowdown: {"delay_ms": 10},
		actuator.ActuatorMinIOLatency:           {"latency_ms": 10},
	}
	for _, id := range unverified {
		choice := episodeharness.FaultChoice{
			FaultID: id,
			Target:  evaluator.FaultTarget{Service: "svc-x", ProviderKind: kindOf(t, id), ProviderRef: "x/target"},
			Params:  declared[id],
		}
		if _, err := episodeharness.NewE2(choice); err != nil {
			t.Errorf("E2 with %s: %v", id, err)
		}
		if _, err := episodeharness.NewE5(choice); err != nil {
			t.Errorf("E5 with %s: %v", id, err)
		}
		choice.Params = map[string]int64{"undeclared": 1}
		if _, err := episodeharness.NewE2(choice); !errors.Is(err, episodeharness.ErrInvalidScenario) {
			t.Errorf("E2 with %s and undeclared params: %v", id, err)
		}
	}
}

func kindOf(t *testing.T, id string) provider.Kind {
	t.Helper()
	for _, r := range actuator.UnverifiedRegistrations() {
		if r.Definition.ID == id {
			return r.Definition.Requirements.Provider
		}
	}
	t.Fatalf("no unverified actuator %s", id)

	return ""
}
