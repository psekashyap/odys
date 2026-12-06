package production

import (
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// TargetFacts (the sealed wave-1 contract) is exactly the nine-family facts
// filtered to the four wave-1 families, in order, over a seed sweep; the
// nine-family facts add only NF families.
func TestNFAdmTargetFactsAreTheWave1FilterOfTheNineFamilyFacts(t *testing.T) {
	n := 0
	for _, regime := range []string{"small_sparse", "small_dense", "medium_mixed"} {
		for seed := int64(1850002000); seed < 1850002020; seed++ {
			b, err := worldgen.Generate(worldgen.GenerationInput{Seed: seed, Regime: regime, GeneratorSHA: strings.Repeat("b", 40), WorldSchemaVersion: "v1",
				GenerationConfigVersion: worldgen.GenerationConfigVersion, LoadProfile: worldgen.HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true})
			if err != nil {
				continue
			}
			wave1Facts, err := TargetFacts(b)
			if err != nil {
				t.Fatal(err)
			}
			nine, err := NineFamilyTargetFacts(b)
			if err != nil {
				t.Fatal(err)
			}
			var filtered []TargetFact
			for _, f := range nine {
				if wave1Families[f.Family] {
					filtered = append(filtered, f)
				} else if _, ok := wave1NF[f.Family]; !ok {
					t.Fatalf("%s seed %d: nine-family fact of unknown family %+v", regime, seed, f)
				}
			}
			if !reflect.DeepEqual(wave1Facts, filtered) && !(len(wave1Facts) == 0 && len(filtered) == 0) {
				t.Fatalf("%s seed %d: TargetFacts is not the wave-1 filter of the nine-family facts", regime, seed)
			}
			n++
		}
	}
	if n < 20 {
		t.Fatalf("only %d worlds generated", n)
	}
}

// The real judge: the zero-value (revision-2) judge records TargetFacts and
// the nine-family judge NineFamilyTargetFacts; every other judgment field is
// identical.
func TestNFAdmRealJudgeNineFamilyOnlyChangesTargets(t *testing.T) {
	if testing.Short() {
		t.Skip("real world generation")
	}
	rev2 := mustLoadPilot(t).Authority
	rev3 := mustRev3(t, "nf-case-0", 0, 2).Authority
	w2, w3 := rev2.WorldJudge(pilotTestRuntime), rev3.WorldJudge(pilotTestRuntime)
	if w2.NineFamily || !w3.NineFamily || !reflect.DeepEqual(w2.Authority, w3.Authority) {
		t.Fatalf("judges %t %t", w2.NineFamily, w3.NineFamily)
	}
	eligible := 0
	for seed := int64(1850003000); seed < 1850003012 && eligible < 3; seed++ {
		const regime, profile = "small_sparse", "HEALTHY_NORMAL"
		j2, err := w2.Judge(regime, seed, profile, "ep-nfadm")
		if err != nil {
			t.Fatal(err)
		}
		j3, err := w3.Judge(regime, seed, profile, "ep-nfadm")
		if err != nil {
			t.Fatal(err)
		}
		if j2.Verdict != VerdictEligible {
			if !reflect.DeepEqual(j2, j3) {
				t.Fatalf("seed %d: ineligible judgments differ", seed)
			}

			continue
		}
		eligible++
		b, err := worldgen.Generate(GenerationInput(w2.Authority, pilotTestRuntime, regime, seed, profile))
		if err != nil {
			t.Fatal(err)
		}
		want2, _ := TargetFacts(b)
		want3, _ := NineFamilyTargetFacts(b)
		if !reflect.DeepEqual(j2.Targets, want2) || !reflect.DeepEqual(j3.Targets, want3) {
			t.Fatalf("seed %d: judge targets are not the expected facts", seed)
		}
		for _, f := range j2.Targets {
			if !wave1Families[f.Family] {
				t.Fatalf("seed %d: revision-2 judge emitted %s", seed, f.Family)
			}
		}
		j3.Targets = j2.Targets
		if !reflect.DeepEqual(j2, j3) {
			t.Fatalf("seed %d: the nine-family judge changed more than the targets", seed)
		}
	}
	if eligible == 0 {
		t.Fatal("no eligible world in the sweep")
	}
}
