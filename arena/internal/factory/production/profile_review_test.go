package production

import (
	"fmt"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// This is an offline support audit, not outcome-based scheduling. It applies
// the unchanged profile derivation and >=1 target request/second rule to a
// fixed candidate set, at the strongest declared rung of each family.
func TestProfileSupportAtUnchangedTargetFloor(t *testing.T) {
	s := mustLoad(t)
	counts := map[string]int{}
	for ri, regime := range s.Authority.Epoch.ControlledFaultRegimes {
		for c := 0; c < s.Authority.Epoch.SeedsPerSlot; c++ {
			seed := SeedAt(s.Authority, testRuntime, 1, ri, c)
			bundle, err := worldgen.Generate(GenerationInput(s.Authority, testRuntime, regime, seed, "HEALTHY_NORMAL"))
			if err != nil {
				t.Logf("%s seed=%d generation refused: %v", regime, seed, err)
				continue
			}
			for _, profile := range []string{"HEALTHY_LOW", "HEALTHY_NORMAL", "HEALTHY_HIGH"} {
				if profile == "HEALTHY_HIGH" && !highRegimes[regime] {
					continue
				}
				req, err := worldgen.DeriveWorldLoadProfile(worldgen.HealthyLoadProfile(profile), bundle.World)
				if err != nil || !req.Eligible() {
					continue
				}
				b := bundle
				b.World = worldgen.WithLoadProfile(bundle.World, req)
				if _, err := worldgen.CheckLoadProfileCapacity(b.World); err != nil {
					continue
				}
				facts, err := TargetFacts(b)
				if err != nil {
					t.Fatal(err)
				}
				for _, fam := range s.Authority.FaultFamilies {
					eligible := eligibleTargets(fam, fam.Ladder[len(fam.Ladder)-1], facts)
					for _, fact := range eligible {
						if fact.ExpectedRPS < 1 {
							t.Fatal("target floor weakened")
						}
					}
					if len(eligible) > 0 {
						counts[fmt.Sprintf("%s/%s/%s", regime, profile, fam.Family)]++
					}
				}
			}
		}
	}
	for _, regime := range s.Authority.Epoch.ControlledFaultRegimes {
		for _, profile := range []string{"HEALTHY_LOW", "HEALTHY_NORMAL", "HEALTHY_HIGH"} {
			for _, family := range s.Authority.FaultFamilies {
				key := fmt.Sprintf("%s/%s/%s", regime, profile, family.Family)
				t.Logf("PROFILE_SUPPORT %s eligible_worlds=%d/%d", key, counts[key], s.Authority.Epoch.SeedsPerSlot)
			}
		}
	}
}

func TestSealedStrataMatchHealthyCellsForEveryFamily(t *testing.T) {
	a := mustLoad(t).Authority
	want := map[string]int{}
	for _, c := range a.Epoch.HealthyCells {
		want[c.Regime+"/"+c.LoadProfile] = c.Count * 5
	}
	got := map[string]map[string]int{}
	// 28 epochs contain 280 faults: five complete 56-slot cycles.
	for epoch := int64(1); epoch <= 28; epoch++ {
		tpl, err := a.Template(epoch)
		if err != nil {
			t.Fatal(err)
		}
		for _, slot := range tpl {
			if slot.EpisodeMode != factory.EpisodeModeControlledFault {
				continue
			}
			if got[slot.FaultFamily] == nil {
				got[slot.FaultFamily] = map[string]int{}
			}
			got[slot.FaultFamily][slot.Regime+"/"+slot.LoadProfile]++
		}
	}
	for _, family := range a.FaultFamilies {
		cells := got[family.Family]
		if len(cells) != len(want) {
			t.Fatalf("%s support %+v", family.Family, cells)
		}
		for key, count := range want {
			if cells[key] != count {
				t.Fatalf("%s %s got %d want %d", family.Family, key, cells[key], count)
			}
		}
	}
}
