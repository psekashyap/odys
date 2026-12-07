package liveworld

// DEF-032 (Day 8, DIAGNOSTIC/UNQUALIFIED, offline): what a new candidate
// source revision does to the sealed worlds' identity.
//
// The world configs set generator_sha to the candidate source revision.
// generator_sha is not only identity: worldgen's deterministic provider
// selection (worldgen/async_provider.go selectDeterministicProvider,
// datastore_provider.go selectDatastorePhysicalProvider) hashes
// GenerationInput.selectionIdentity(), which includes GeneratorSHA. A new
// generator_sha therefore re-draws the async transport provider (and the
// physical datastore providers) of every world, and with them its queues,
// traffic rate and capacity: the world is a different world, not a
// re-labelled one: every world fact, selection, independence proof and
// span-budget verdict computed under generator aeb3767a is valid only for
// generator aeb3767a, and worlds must be re-selected under a new
// generator_sha (TestDEF032WorldDeployFacts prints the deploy facts
// span_budget_v3 needs for any world under any generator_sha).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const def032SealedGeneratorSHA = "aeb3767a36688a79bb954c846569feca94719fe9"

type def032World struct {
	regime   string
	seed     int64
	bundle   string
	topology string
}

// The sealed worlds of the Day-8 campaign under the sealed generator_sha.
var def032SealedWorlds = []def032World{
	{"small_sparse", 91000001, "464a0cf7e6e73d270e382ecf239f776102be5fc375b6f1e501ad8af546f050f5", "a2cf658cbea0131ab34d554620113955119d44ec23cb564c82c43a3b5d3c788f"},
	{"small_dense", 91000035, "753a102cb18290d06abd67d653e57a68778573fbc070b2917ee36a44c2085025", "74bb231139e66775c1c2660cfac58f0cdfdca86a5baedf305c177a0d25c2c6bd"},
	{"small_dense", 482302501, "ec49f4f1f3714dbf0a1d54770eabe7086b10c18ec108fd70a2ec286c1bab5e94", "9119889a01e73824ffd9331e799507f167e8eeb2420ee392b769589c79236e2e"},
	{"small_dense", 670547661, "51d8750a6140d0d60be9d39c9781a888f8ca8ed3439e69397ee70287663bef36", "f066b859b10fc5efcff47d7c9e2023a3b65b9cb76c76b3214c63cf1799446817"},
	{"medium_mixed", 1025543874, "aa18d329ef43127ffc62631574ceb7ce61f0d2092b3d3d21bf888f63bbaff650", "8c1252819dcc4b1f0602b76f6f17cec56500e24957a5d4efed9504cbab8f07ef"},
}

func def032Generate(t *testing.T, regime string, seed int64, generatorSHA string) (worldgen.Bundle, error) {
	t.Helper()
	spec := EpisodeSpec{
		Seed: seed, Regime: regime, GeneratorSHA: generatorSHA,
		WorldSchemaVersion: "v1", GenerationConfigVersion: "v4", LoadProfile: "HEALTHY_NORMAL",
		EpisodeID: "d8lv3-def032offline", ProfileName: "kind-local",
		ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
		ArenaImageDigest:     "sha256:c93b741557bcacc9e73c92b1210cf49745e1f971b930e6c87b161c9f3b7dae8e",
		ClusterCPUMilli:      12000, ClusterMemoryMiB: 48128, ClusterPods: 165, TraceSink: true, LoadProfileTraffic: true,
	}
	request, err := parseDeployRequest(spec.Args())
	if err != nil {
		t.Fatalf("parse deploy request: %v", err)
	}

	return worldgen.Generate(request.GenerationInput)
}

// def032TopologyDigest is the sha256 of the generated WorldSpec with only
// GeneratorSHA cleared: services, edges, slots, datastores and their
// physical providers, async provider, queues, capacities and traffic.
func def032TopologyDigest(t *testing.T, bundle worldgen.Bundle) string {
	t.Helper()
	world := bundle.World
	world.GeneratorSHA = ""
	raw, err := json.Marshal(world)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

func def032Provider(bundle worldgen.Bundle) string {
	if bundle.World.AsyncTransport == nil {
		return "none"
	}

	return bundle.World.AsyncTransport.Provider
}

// TestDEF032GeneratorSHARedrawsWorldProviders proves that a different
// generator_sha changes the topology of the sealed worlds (so a new source
// revision used as generator_sha does not reproduce them) and that the
// topology digest is otherwise stable for the sealed SHA.
func TestDEF032GeneratorSHARedrawsWorldProviders(t *testing.T) {
	for _, w := range def032SealedWorlds {
		sealed, err := def032Generate(t, w.regime, w.seed, def032SealedGeneratorSHA)
		if err != nil {
			t.Fatalf("%s/%d: %v", w.regime, w.seed, err)
		}
		if sealed.WorldBundleSHA256 != w.bundle {
			t.Fatalf("%s/%d: bundle %s want sealed %s", w.regime, w.seed, sealed.WorldBundleSHA256, w.bundle)
		}
		again, _ := def032Generate(t, w.regime, w.seed, def032SealedGeneratorSHA)
		digest := def032TopologyDigest(t, sealed)
		if w.topology != "" && digest != w.topology {
			t.Fatalf("%s/%d: topology digest %s want pinned %s", w.regime, w.seed, digest, w.topology)
		}
		if def032TopologyDigest(t, again) != digest {
			t.Fatalf("%s/%d: topology digest is not deterministic", w.regime, w.seed)
		}
		providers := map[string]int{}
		changed := 0
		for i := 1; i <= 24; i++ {
			other, err := def032Generate(t, w.regime, w.seed, fmt.Sprintf("%040x", 0xdef032000+i))
			if err != nil {
				providers["generation-refused"]++
				changed++
				continue
			}
			providers[def032Provider(other)]++
			if def032TopologyDigest(t, other) != digest {
				changed++
			}
		}
		if changed == 0 || len(providers) < 2 {
			t.Fatalf("%s/%d: generator_sha did not change the topology (%v)", w.regime, w.seed, providers)
		}
		t.Logf("DEF032_TOPOLOGY %s/%d sealed bundle=%s provider=%s topology_sha256=%s; under 24 other generator_sha: %d/24 topologies differ, providers %v",
			w.regime, w.seed, w.bundle, def032Provider(sealed), digest, changed, providers)
	}
}
