// d8lv2-target-facts: offline, read-only. Real production.TargetFacts for one candidate-generator world.
// Usage: d8lv2-target-facts GENERATOR_SHA REGIME SEED
package main

import (
	"encoding/json"
	"os"
	"strconv"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func main() {
	seed, _ := strconv.ParseInt(os.Args[3], 10, 64)
	b, err := worldgen.Generate(worldgen.GenerationInput{Seed: seed, Regime: os.Args[2], GeneratorSHA: os.Args[1], WorldSchemaVersion: "v1",
		GenerationConfigVersion: "v4", LoadProfile: worldgen.HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true})
	if err != nil {
		panic(err)
	}
	f, err := production.TargetFacts(b)
	json.NewEncoder(os.Stdout).Encode(map[string]any{"bundle": b.WorldBundleSHA256, "facts": f, "err": func() string {
		if err != nil {
			return err.Error()
		}
		return ""
	}()})
}
