// world-judge: Day 9 nine-family OFFLINE diagnostic world planner. No Kubernetes call, no network.
// DIAGNOSTIC/UNQUALIFIED: it reserves nothing and admits nothing.
//
//	world-judge judge REGIME PROFILE SEED GENERATOR_SHA IMAGE_REPOSITORY IMAGE_DIGEST
//
// prints the production WorldJudge judgment of the world (verdict, world bundle, fingerprint, async provider,
// datastore kinds, queues and every static target fact; nine_family_targets adds the NF-TARGET rules), exactly as the D9 controller would judge it under the
// pilot deployment contract (kind-local, 12000m, 48128 MiB, 165 pods, world schema v1, generation config v4).
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func die(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "world-judge: "+format+"\n", a...)
	os.Exit(1)
}

func main() {
	if len(os.Args) != 8 || os.Args[1] != "judge" {
		die("usage: judge REGIME PROFILE SEED GENERATOR_SHA IMAGE_REPOSITORY IMAGE_DIGEST")
	}
	a := os.Args[2:]
	seed, err := strconv.ParseInt(a[2], 10, 64)
	if err != nil {
		die("seed: %v", err)
	}
	auth := production.Authority{
		Contracts:  production.Contracts{WorldSchemaVersion: "v1", GenerationConfigVersion: worldgen.GenerationConfigVersion},
		Deployment: production.Deployment{ProfileName: "kind-local", ClusterCPUMilli: 12000, ClusterMemoryMiB: 48128, ClusterPods: 165},
	}
	rt := production.Runtime{GeneratorSHA: a[3], ArenaImageRepository: a[4], ArenaImageDigest: a[5]}
	if err := rt.Validate(); err != nil {
		die("%v", err)
	}
	j, err := production.WorldJudge{Authority: auth, Runtime: rt}.Judge(a[0], seed, a[1], fmt.Sprintf("nfplan-%d", seed))
	if err != nil {
		die("judge: %v", err)
	}
	out := map[string]any{"regime": a[0], "profile": a[1], "seed": seed, "judgment": j}
	if j.Verdict == production.VerdictEligible {
		b, err := worldgen.Generate(production.GenerationInput(auth, rt, a[0], seed, a[1]))
		if err != nil {
			die("generate: %v", err)
		}
		kinds := map[string][]string{}
		for _, d := range b.World.Datastores {
			kinds[d.Kind] = append(kinds[d.Kind], d.Name)
		}
		slots, err := production.ServiceSlots(b)
		if err != nil {
			die("slots: %v", err)
		}
		nine, err := production.NineFamilyTargetFacts(b)
		if err != nil {
			die("nine-family facts: %v", err)
		}
		out["datastores"], out["queues"], out["entry_services"], out["slots"], out["nine_family_targets"] = kinds, b.World.Queues, b.World.EntryServices, slots, nine
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
}
