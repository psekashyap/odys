// Command d9tool is the A3 offline tool for the D9_MULTISEED_PILOT_V1 seed
// authority. It is pure and cluster-free: it only runs the in-process world
// generator and the production selector, reads explicit input paths, and
// prints its results to stdout (or writes them under -out).
//
//	d9tool history   regenerate historical worlds (Day 8, E0001, G1-G36) and print identities
//	d9tool e0001     re-derive the sealed D7 E0001 schedule and compare its SHA-256
//	d9tool derive    derive the sealed pilot schedule (only after pre-registration)
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func main() {
	if len(os.Args) < 2 {
		fail("usage: d9tool history|e0001|derive [flags]")
	}
	var err error
	switch os.Args[1] {
	case "history":
		err = history(os.Args[2:])
	case "e0001":
		err = e0001(os.Args[2:])
	case "derive":
		err = derive(os.Args[2:])
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "D9TOOL_ERROR:", msg)
	os.Exit(2)
}

func emit(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		fail(err.Error())
	}
	fmt.Println(string(raw))
}

// worldRecord is one regenerated world's identity.
type worldRecord struct {
	Population        string                      `json:"population"`
	Key               string                      `json:"key"`
	Regime            string                      `json:"regime"`
	Seed              int64                       `json:"seed"`
	LoadProfile       string                      `json:"load_profile"`
	GeneratorSHA      string                      `json:"generator_sha"`
	WorldBundleSHA256 string                      `json:"world_bundle_sha256"`
	ExpectedBundle    string                      `json:"expected_world_bundle_sha256,omitempty"`
	BundleMatches     *bool                       `json:"bundle_matches,omitempty"`
	ExpectedExact     string                      `json:"expected_exact_topology_fingerprint,omitempty"`
	ExactMatches      *bool                       `json:"exact_matches,omitempty"`
	Fingerprint       factory.TopologyFingerprint `json:"fingerprint"`
	Error             string                      `json:"error,omitempty"`
}

func generate(pop, key, regime string, seed int64, profile, gen, wantBundle, wantExact string) worldRecord {
	r := worldRecord{Population: pop, Key: key, Regime: regime, Seed: seed, LoadProfile: profile, GeneratorSHA: gen, ExpectedBundle: wantBundle, ExpectedExact: wantExact}
	b, err := worldgen.Generate(worldgen.GenerationInput{Seed: seed, Regime: regime, GeneratorSHA: gen, WorldSchemaVersion: "v1",
		GenerationConfigVersion: "v4", LoadProfile: worldgen.HealthyLoadProfile(profile), TraceSink: true})
	if err != nil {
		r.Error = err.Error()

		return r
	}
	fp, err := factory.FingerprintTopology(b.World)
	if err != nil {
		r.Error = err.Error()

		return r
	}
	r.WorldBundleSHA256, r.Fingerprint = b.WorldBundleSHA256, fp
	if wantBundle != "" {
		m := wantBundle == b.WorldBundleSHA256
		r.BundleMatches = &m
	}
	if wantExact != "" {
		m := wantExact == fp.ExactTopologyFingerprint
		r.ExactMatches = &m
	}

	return r
}

// history regenerates the historical worlds whose generation inputs are known.
func history(args []string) error {
	fs := flag.NewFlagSet("history", flag.ExitOnError)
	sched := fs.String("e0001", "", "E0001 SCHEDULE.json")
	_ = fs.Parse(args)
	day8 := []struct {
		key, regime string
		seed        int64
		bundle      string
	}{
		{"S1", "small_sparse", 91000001, "767aa913eda50322c71bc7d5a6e64a63307959dd55d2062f4adda447af18eeb2"},
		{"K", "small_sparse", 91000128, "261ec2dc34b10912473acccb89182652a0ad234018348f193ebec785572d211f"},
		{"D84", "small_dense", 91001084, "6fad366727e1ce1b3d01e71cae3b6494737a736fc0f37c085af003ad20a0f4fc"},
		{"D85", "small_dense", 91000085, "21c96f918e79335b7b6809669f4226c8a137da165e95ac3dc8f9a97313cd26ea"},
	}
	for _, w := range day8 {
		emit(generate("DAY8", w.key, w.regime, w.seed, "HEALTHY_NORMAL", "4cb1e7583dfc34bf47c14712473e0c627dc2b6da", w.bundle, ""))
	}
	if *sched != "" {
		raw, err := os.ReadFile(*sched)
		if err != nil {
			return err
		}
		var s production.Schedule
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		for _, sl := range s.Slots {
			emit(generate("D7_E0001", sl.ProductionID, sl.Regime, sl.Seed, sl.LoadProfile, s.Runtime.GeneratorSHA, sl.WorldBundleSHA256, sl.Fingerprint.ExactTopologyFingerprint))
		}
	}
	// G1-G36 regime/profile come from the embedded corpus file.
	raw, err := os.ReadFile("internal/factory/production/novelty/factory-v4-g1-g36-worlds.json")
	if err != nil {
		return err
	}
	var doc struct {
		Worlds []struct {
			WorldID     string                      `json:"world_id"`
			Generation  int                         `json:"campaign_generation"`
			Regime      string                      `json:"regime"`
			Seed        int64                       `json:"seed"`
			LoadProfile string                      `json:"load_profile"`
			Generator   string                      `json:"generator_sha"`
			Fingerprint factory.TopologyFingerprint `json:"fingerprint"`
		} `json:"worlds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	for _, w := range doc.Worlds {
		emit(generate("D7_G1_G36", fmt.Sprintf("G%d", w.Generation), w.Regime, w.Seed, w.LoadProfile, w.Generator, "", w.Fingerprint.ExactTopologyFingerprint))
	}
	return nil
}

// e0001 re-derives the sealed D7 E0001 schedule from the embedded authority,
// the sealed parameters and the schedule's runtime, and compares bytes.
func e0001(args []string) error {
	fs := flag.NewFlagSet("e0001", flag.ExitOnError)
	sched := fs.String("schedule", "", "E0001 SCHEDULE.json")
	params := fs.String("params", "", "SEALED-PARAMETERS.json")
	_ = fs.Parse(args)
	s, err := production.Load()
	if err != nil {
		return err
	}
	want, err := os.ReadFile(*sched)
	if err != nil {
		return err
	}
	var ws production.Schedule
	if err := json.Unmarshal(want, &ws); err != nil {
		return err
	}
	praw, err := os.ReadFile(*params)
	if err != nil {
		return err
	}
	p, err := production.DecodeSealedParameters(praw, s)
	if err != nil {
		return err
	}
	got, err := production.Derive(production.DeriveInput{Sealed: s, Runtime: ws.Runtime, Params: &p, Epoch: 1,
		Judge: production.WorldJudge{Authority: s.Authority, Runtime: ws.Runtime}})
	if err != nil {
		return err
	}
	raw, sha, err := got.Encode()
	if err != nil {
		return err
	}
	_, wantSHA, _ := ws.Encode()
	diff := 0
	for i := range got.Slots {
		if got.Slots[i].Seed != ws.Slots[i].Seed || got.Slots[i].WorldBundleSHA256 != ws.Slots[i].WorldBundleSHA256 {
			diff++
			emit(map[string]any{"slot": i, "got_seed": got.Slots[i].Seed, "want_seed": ws.Slots[i].Seed,
				"got_bundle": got.Slots[i].WorldBundleSHA256, "want_bundle": ws.Slots[i].WorldBundleSHA256})
		}
	}
	emit(map[string]any{"E0001_REDERIVED_SHA256": sha, "sealed_sha256_reencoded": wantSHA, "byte_identical": string(raw) == string(want),
		"authority_sha256": s.SHA256, "params_sha256": p.SHA256, "slot_seed_or_bundle_differences": diff})

	return nil
}
