package production

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Nine-family target rules: the five families without a static rule now have one. Over a
// fixed seed sweep every emitted fact obeys its rule, and each family is
// targetable somewhere (except where no swept world has the dependency).
func TestNFTargetRulesForTheFiveRulelessFamilies(t *testing.T) {
	seen := map[string]int{}
	for _, regime := range []string{"small_sparse", "medium_mixed"} {
		for seed := int64(1850001000); seed < 1850001030; seed++ {
			b, err := worldgen.Generate(worldgen.GenerationInput{Seed: seed, Regime: regime, GeneratorSHA: strings.Repeat("a", 40), WorldSchemaVersion: "v1",
				GenerationConfigVersion: worldgen.GenerationConfigVersion, LoadProfile: worldgen.HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true})
			if err != nil {
				continue
			}
			facts, err := NineFamilyTargetFacts(b)
			if err != nil {
				t.Fatal(err)
			}
			wave1, err := TargetFacts(b)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range wave1 {
				if !wave1Families[f.Family] {
					t.Fatalf("TargetFacts emitted a non-wave-1 fact %+v", f)
				}
			}
			w := b.World
			kind, entry, consumer := map[string]string{}, map[string]bool{}, map[string]bool{}
			for _, d := range w.Datastores {
				kind[d.Name] = d.Kind
			}
			for _, e := range w.EntryServices {
				entry[e] = true
			}
			for _, q := range w.Queues {
				consumer[q.Consumer] = true
			}
			slots, _ := ServiceSlots(b)
			provider := ""
			if w.AsyncTransport != nil {
				provider = w.AsyncTransport.Provider
			}
			for _, f := range facts {
				seen[f.Family]++
				switch f.Family {
				case "POD_CRASH_RESTART", "BAD_DEPLOY":
					if entry[f.Service] || f.MinCallerTimeoutMs <= 0 || f.Slot != "" {
						t.Fatalf("seed %d %+v", seed, f)
					}
				case "KAFKA_CONSUMER_SLOWDOWN":
					if provider != "kafka" || !consumer[f.Service] || !strings.HasPrefix(f.Slot, "q") || slots[f.Service].Queues[f.Slot] == "" {
						t.Fatalf("seed %d %+v", seed, f)
					}
				case "RABBIT_CONSUMER_SLOWDOWN":
					if provider != "rabbitmq" || !consumer[f.Service] || !strings.HasPrefix(f.Slot, "q") || slots[f.Service].Queues[f.Slot] == "" {
						t.Fatalf("seed %d %+v", seed, f)
					}
				case "MINIO_LATENCY":
					if kind[slots[f.Service].Datastores[f.Slot]] != "minio" || entry[f.Service] || f.MinCallerTimeoutMs <= 0 {
						t.Fatalf("seed %d %+v", seed, f)
					}
				}
			}
		}
	}
	for _, fam := range []string{"POD_CRASH_RESTART", "BAD_DEPLOY", "KAFKA_CONSUMER_SLOWDOWN", "MINIO_LATENCY"} {
		if seen[fam] == 0 {
			t.Errorf("no %s fact over the sweep: %v", fam, seen)
		}
	}
	t.Logf("facts per family: %v", seen)
}
