// Command gen writes the LABELED SYNTHETIC ODYS test bundles. Output is
// deterministic; bundles are generated on demand and never committed.
//
//	go run ./testsrc/gen <out-dir>          synthetic-v1 and canary-v1 (interaction + leak tests)
//	go run ./testsrc/gen large <out-dir>    large-v1: 200 services (performance tests only)
//	go run ./testsrc/gen stress <out-dir>   stress-v1: 200 services, ~100k logs and ~50k spans per episode,
//	                                         streamed into the chunked format (performance tests only)
//	go run ./testsrc/gen tokens             canary tokens as JSON (the single source for every leak scan)
//	go run ./testsrc/gen evidence <out-dir> [canary|large]
//	                                         LABELLED SYNTHETIC Day 9-layout evidence tree for odys-export
//	go run ./testsrc/gen factory <out-dir>  LABELLED SYNTHETIC Factory V2 episode source (FACTORY_V2_EPISODE layout,
//	                                         planted evaluator canaries) for odys-export --factory-episode
//	go run ./testsrc/gen factory-tokens     its canary tokens as JSON (instance tokens and short codes)
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

func write(dir string, opts ...synth.Options) {
	for _, o := range opts {
		id, err := synth.WriteBundle(filepath.Join(dir, o.Name), o)
		if err != nil {
			fmt.Fprintln(os.Stderr, "gen:", err)
			os.Exit(1)
		}
		fmt.Printf("%s  %s (SYNTHETIC_TEST)\n", id, o.Name)
	}
}

func main() {
	switch {
	case len(os.Args) == 3 && os.Args[1] == "factory":
		src, err := testkit.BuildFactoryFixture(os.Args[2], testkit.FactoryPlant{})
		if err != nil {
			fmt.Fprintln(os.Stderr, "gen:", err)
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(src)
	case len(os.Args) == 2 && os.Args[1] == "factory-tokens":
		_ = json.NewEncoder(os.Stdout).Encode(map[string][]string{"instance": testkit.FactoryCanaries(),
			"short": {testkit.FactoryCanaryFamily}})
	case len(os.Args) == 2 && os.Args[1] == "tokens":
		_ = json.NewEncoder(os.Stdout).Encode(map[string][]string{"instance": synth.CanaryInstanceTokens(), "vocabulary": synth.CanaryVocabularyTokens()})
	case len(os.Args) >= 3 && os.Args[1] == "evidence":
		o := synth.Default
		if len(os.Args) == 4 && os.Args[3] == "canary" {
			o = synth.CanaryOptions
		} else if len(os.Args) == 4 && os.Args[3] == "large" {
			o = synth.LargeOptions
		}
		ev, err := synth.WriteEvidence(os.Args[2], o)
		if err != nil {
			fmt.Fprintln(os.Stderr, "gen:", err)
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(ev)
	case len(os.Args) == 3 && os.Args[1] == "stress":
		id, err := synth.WriteStressBundle(filepath.Join(os.Args[2], synth.StressOptions.Name), synth.StressOptions)
		if err != nil {
			fmt.Fprintln(os.Stderr, "gen:", err)
			os.Exit(1)
		}
		fmt.Printf("%s  %s (SYNTHETIC_TEST)\n", id, synth.StressOptions.Name)
	case len(os.Args) == 3 && os.Args[1] == "large":
		write(os.Args[2], synth.LargeOptions)
	case len(os.Args) == 2:
		write(os.Args[1], synth.Default, synth.CanaryOptions)
	default:
		fmt.Fprintln(os.Stderr, "usage: gen <out-dir> | gen large <out-dir> | gen stress <out-dir> | gen tokens")
		os.Exit(2)
	}
}
