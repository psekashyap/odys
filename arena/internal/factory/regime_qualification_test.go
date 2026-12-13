package factory

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestRegimeQualificationIsDeterministicAndHonest(t *testing.T) {
	cfg := RegimeQualificationConfig{
		Regimes: []string{"small_sparse"}, SeedStart: 910_000, SeedCount: 6,
		GeneratorSHA: testGeneratorSHA, WorldSchemaVersion: "v1", Workers: 3,
	}
	a, err := QualifyRegimes(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Workers = 1
	b, err := QualifyRegimes(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	if string(ra) != string(rb) {
		t.Fatal("the report depends on concurrency")
	}
	if a.Schema != RegimeQualificationSchema || a.LoadTargetDerivation != worldgen.LoadTargetDerivation ||
		a.GenerationConfigVersion != worldgen.GenerationConfigVersion || a.Regimes[0].DerivationSpotCheck != "PASS" {
		t.Fatalf("report identity %+v", a.Regimes[0])
	}

	for _, w := range a.Worlds["small_sparse"] {
		if w.Outcome != WorldEmitted {
			continue
		}
		if len(w.Profiles) != len(worldgen.HealthyLoadProfiles()) {
			t.Fatalf("seed %d: %d profile verdicts", w.Seed, len(w.Profiles))
		}
		for _, v := range w.Profiles {
			switch v.Status {
			case ProfileStatusEligible:
				if v.Reason != "" || v.TargetMilliRPS < 1 || !v.CapacityAdmitted {
					t.Fatalf("seed %d: eligible verdict %+v", w.Seed, v)
				}
			case ProfileStatusNotApplicable:
				// Structural: never mixed up with a capacity or evidence
				// ineligibility, nor with missing telemetry.
				if v.Reason != worldgen.IneligibleTopologyNotApplicable || v.TargetMilliRPS != 0 {
					t.Fatalf("seed %d: not-applicable verdict %+v", w.Seed, v)
				}
			case ProfileStatusIneligible:
				if v.Reason == "" || v.Reason == worldgen.IneligibleTopologyNotApplicable || v.TargetMilliRPS != 0 {
					t.Fatalf("seed %d: ineligible verdict %+v", w.Seed, v)
				}
			default:
				t.Fatalf("seed %d: status %q", w.Seed, v.Status)
			}
		}
	}
}

// A regime with too few emitted or tier-eligible worlds, or any unsafe
// emitted world, is RED; the thresholds are not tunable per run.
func TestRegimeSummaryVerdict(t *testing.T) {
	eligible := func(p worldgen.HealthyLoadProfile) ProfileVerdict {
		return ProfileVerdict{Profile: string(p), Status: ProfileStatusEligible, TargetMilliRPS: 500, CapacityAdmitted: true}
	}
	world := func(safe bool) WorldQualification {
		w := WorldQualification{Outcome: WorldEmitted, CapacitySafe: safe, ServiceCount: 20, SafePeakMilliRPS: 2000}
		for _, p := range worldgen.HealthyLoadProfiles() {
			w.Profiles = append(w.Profiles, eligible(p))
		}

		return w
	}
	var worlds []WorldQualification
	for i := 0; i < MinEmittedWorlds; i++ {
		worlds = append(worlds, world(true))
	}
	if s := summarizeRegime("r", worlds); s.Verdict != "GREEN" {
		t.Fatalf("a healthy sample is %s: %v", s.Verdict, s.VerdictReasons)
	}
	unsafe := append(append([]WorldQualification(nil), worlds...), world(false))
	if s := summarizeRegime("r", unsafe); s.Verdict != "RED" || s.CapacityUnsafe != 1 {
		t.Fatalf("an unsafe emitted world: %+v", s)
	}
	few := append([]WorldQualification(nil), worlds[:MinEmittedWorlds-1]...)
	for i := 0; i < 20; i++ {
		few = append(few, WorldQualification{Outcome: WorldFailClosed, FailClosedClass: "timeout_headroom"})
	}
	if s := summarizeRegime("r", few); s.Verdict != "RED" {
		t.Fatalf("too few emitted worlds: %+v", s)
	}
	if !reflect.DeepEqual(summarizeRegime("r", worlds), summarizeRegime("r", worlds)) {
		t.Fatal("summary is not deterministic")
	}
}
