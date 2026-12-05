// Command factory-target is an offline, read-only V2 smoke planning tool. For one
// candidate world (regime, seed, load profile and the runtime/generator
// identity) it runs the production judge exactly as the D9 pilot schedule
// does (production.PilotAuthority.WorldJudge: factory.QualifyWorld, the
// profile verdict, liveworld.EpisodeSpec.StaticAdmission, worldgen.Generate
// with production.GenerationInput, and the authority's target facts) and
// filters the world's target facts with production.EligibleTargets for one
// admitted family at the family's most severe predeclared rung (the rung
// DerivePilot evaluates a pilot slot's target rule at). It adds no rule of
// its own and writes nothing but stdout.
//
//	factory-target -authority PILOT-AUTHORITY.json -world TARGETS.json \
//	  [-family BAD_DEPLOY] [-seed N] [-regime R] [-load-profile P] \
//	  [-generator-sha SHA] [-image-repository REPO] [-image-digest sha256:...] \
//	  [-sequence N] -episode-id ep-... [-gate-a-episode-id ep-...]
//
// -world is a targets file (or a bare world block): its episode.world block
// gives every world input; each flag overrides one field. The world's
// deployment and contract fields must equal the authority's (they are the
// judge's inputs). Without -sequence the eligible targets are printed in
// EligibleTargets' own order (the world's target facts, services in name
// order). With -sequence N they are printed in exactly the order DerivePilot
// selects a slot's target from at production sequence N
// (PilotAuthority.PilotTargetOrder: the authority's keyed target draw), and
// the pilot selector's candidate identities at N are printed too. Either
// order is outcome-blind: it is fixed before anything is deployed.
//
// Exit 0: a judgment was printed (ELIGIBLE or not); 1: refused input or a
// judge error; 2: usage.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Schema is the output record schema.
const Schema = "arena.v2.smoke-target.v1"

// World is a targets file's episode.world block (the arena-gate episode
// world identity).
type World struct {
	ArenaImageDigest        string `json:"arena_image_digest"`
	ArenaImageRepository    string `json:"arena_image_repository"`
	ClusterCPUMilli         int    `json:"cluster_cpu_milli"`
	ClusterMemoryMiB        int    `json:"cluster_memory_mib"`
	ClusterPods             int    `json:"cluster_pods"`
	GenerationConfigVersion string `json:"generation_config_version"`
	GeneratorSHA            string `json:"generator_sha"`
	LoadProfile             string `json:"load_profile"`
	ProfileName             string `json:"profile_name"`
	Regime                  string `json:"regime"`
	Seed                    int64  `json:"seed"`
	WorldSchemaVersion      string `json:"world_schema_version"`
	// WorldOverrides are the episode world's sealed world inputs (targets
	// file episode.world.world_overrides, e.g. the F04 bounded-lock lane),
	// decoded strictly like the rest of the block (no unknown field at any
	// depth). decodeWorld also requires the deploy parser's own rules for
	// the flag: the exact schema and a non-zero block. worldgen validates the
	// content against the generated world; the judge generates WITH them.
	WorldOverrides *worldgen.WorldOverrides `json:"world_overrides,omitempty"`
}

// Target is one eligible fault target.
type Target struct {
	Service            string  `json:"service"`
	Slot               string  `json:"slot"`
	ExpectedRPS        float64 `json:"expected_rps"`
	MinCallerTimeoutMs int     `json:"min_caller_timeout_ms"`
	WorstCallLatencyMs float64 `json:"worst_call_latency_ms"`
}

// Candidate is the pilot selector's candidate identity at -sequence.
type Candidate struct {
	CandidateID string `json:"candidate_id"`
	EpisodeID   string `json:"episode_id"`
	DrawKey     string `json:"draw_key"`
}

// Output is the printed record.
type Output struct {
	Schema          string             `json:"schema"`
	AuthoritySHA256 string             `json:"authority_sha256"`
	CampaignID      string             `json:"campaign_id"`
	World           World              `json:"world"`
	Runtime         production.Runtime `json:"runtime"`
	// MinIOImageContract is the ARENA_MINIO_IMAGE_CONTRACT this judgment
	// ran under: the deploy parser reads it, and it enters the materialized
	// bundle digest (the stage sets it for every world).
	MinIOImageContract string           `json:"minio_image_contract"`
	Judge              string           `json:"judge"`
	Verdict            string           `json:"verdict"`
	Detail             string           `json:"detail,omitempty"`
	WorldBundle        string           `json:"world_bundle_sha256,omitempty"`
	Materialized       string           `json:"materialized_bundle_sha256,omitempty"`
	ServiceCount       int              `json:"service_count"`
	AsyncProvider      string           `json:"async_provider,omitempty"`
	SafePeakMilli      int64            `json:"safe_peak_milli_rps"`
	TargetMilli        int64            `json:"target_milli_rps"`
	TargetPeakMilli    int64            `json:"target_peak_milli_rps"`
	Family             string           `json:"fault_family"`
	ActuatorID         string           `json:"actuator_id"`
	TargetRule         string           `json:"target_rule"`
	Rung               map[string]int64 `json:"rung"`
	Order              string           `json:"order"`
	Sequence           int64            `json:"sequence,omitempty"`
	PilotCandidate     *Candidate       `json:"pilot_candidate,omitempty"`
	FamilyFacts        int              `json:"family_target_facts"`
	Eligible           []Target         `json:"eligible_targets"`
	First              *Target          `json:"first_eligible_target"`
	EpisodeID          string           `json:"episode_id,omitempty"`
	EpisodeArgs        []string         `json:"episode_deploy_args,omitempty"`
	GateAEpisodeID     string           `json:"gate_a_episode_id,omitempty"`
	GateAArgs          []string         `json:"gate_a_deploy_args,omitempty"`
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// decodeAuthority strictly decodes and validates a pilot authority (no
// unknown field; production.PilotAuthority.Validate).
func decodeAuthority(raw []byte) (production.PilotAuthority, error) {
	var a production.PilotAuthority
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return a, err
	}
	if dec.More() {
		return a, fmt.Errorf("trailing data after the authority object")
	}

	return a, a.Validate()
}

// decodeWorld reads a targets file's episode.world block or a bare world.
func decodeWorld(raw []byte) (World, error) {
	var t struct {
		Episode *struct {
			World *json.RawMessage `json:"world"`
		} `json:"episode"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return World{}, err
	}
	block := raw
	if t.Episode != nil && t.Episode.World != nil {
		block = *t.Episode.World
	}
	var w World
	dec := json.NewDecoder(bytes.NewReader(block))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return w, err
	}
	if dec.More() {
		return w, fmt.Errorf("trailing data after the world object")
	}
	if o := w.WorldOverrides; o != nil && (o.Schema != worldgen.WorldOverridesSchema || o.IsZero()) {
		// the deploy parser's rule for -world-overrides (liveworld deploy_cli.go)
		return w, fmt.Errorf("world_overrides must be a non-empty %s block", worldgen.WorldOverridesSchema)
	}

	return w, nil
}

// Plan judges one world for one family. It is the whole tool behind flag
// parsing (and what the golden test calls).
func Plan(a production.PilotAuthority, authSHA string, w World, family string, sequence int64, episodeID, gateAEpisodeID string) (Output, error) {
	ja := a.JudgeAuthority()
	var why []string
	if w.WorldSchemaVersion != ja.Contracts.WorldSchemaVersion || w.GenerationConfigVersion != ja.Contracts.GenerationConfigVersion {
		why = append(why, fmt.Sprintf("world contracts %s/%s, authority %s/%s", w.WorldSchemaVersion, w.GenerationConfigVersion,
			ja.Contracts.WorldSchemaVersion, ja.Contracts.GenerationConfigVersion))
	}
	d := ja.Deployment
	if w.ProfileName != d.ProfileName || w.ClusterCPUMilli != d.ClusterCPUMilli || w.ClusterMemoryMiB != d.ClusterMemoryMiB || w.ClusterPods != d.ClusterPods {
		why = append(why, fmt.Sprintf("world deployment %s/%d/%d/%d, authority %s/%d/%d/%d", w.ProfileName, w.ClusterCPUMilli, w.ClusterMemoryMiB, w.ClusterPods,
			d.ProfileName, d.ClusterCPUMilli, d.ClusterMemoryMiB, d.ClusterPods))
	}
	if len(why) > 0 {
		return Output{}, fmt.Errorf("the world is not judged under this authority: %v", why)
	}
	fam, ok := a.Family(family)
	if !ok {
		return Output{}, fmt.Errorf("family %s is not admitted by the authority", family)
	}
	if len(fam.Ladder) == 0 {
		return Output{}, fmt.Errorf("family %s has no predeclared rung", family)
	}
	r := production.Runtime{GeneratorSHA: w.GeneratorSHA, ArenaImageRepository: w.ArenaImageRepository, ArenaImageDigest: w.ArenaImageDigest}
	if err := r.Validate(); err != nil {
		return Output{}, err
	}
	judge := a.WorldJudge(r)
	judge.Overrides = w.WorldOverrides // nil: the unchanged judge
	j, err := judge.Judge(w.Regime, w.Seed, w.LoadProfile, episodeID)
	if err != nil {
		return Output{}, err
	}
	rung := map[string]int64{}
	for k, v := range fam.Ladder[len(fam.Ladder)-1] {
		rung[k] = v
	}
	o := Output{Schema: Schema, AuthoritySHA256: authSHA, CampaignID: a.CampaignID, World: w, Runtime: r, MinIOImageContract: os.Getenv(liveworld.EnvMinIOImageContract),
		Judge:   fmt.Sprintf("production.PilotAuthority.WorldJudge (NineFamily=%t, Compound=%t)", judge.NineFamily, judge.Compound),
		Verdict: j.Verdict, Detail: j.Detail, WorldBundle: j.WorldBundleSHA256, Materialized: j.MaterializedBundleSHA256,
		ServiceCount: j.ServiceCount, AsyncProvider: j.AsyncProvider, SafePeakMilli: j.SafePeakMilliRPS, TargetMilli: j.TargetMilliRPS,
		TargetPeakMilli: j.TargetPeakMilliRPS, Family: fam.Family, ActuatorID: fam.ActuatorID, TargetRule: fam.TargetRule, Rung: rung,
		Order:    "production.EligibleTargets order over the judge's target facts (services in name order)",
		Eligible: []Target{}}
	for _, f := range j.Targets {
		if f.Family == fam.Family {
			o.FamilyFacts++
		}
	}
	eligible := production.EligibleTargets(fam, rung, j.Targets)
	// EligibleTargets preserves the facts' order, which is sorted by
	// service; assert it so a change upstream cannot silently reorder the
	// outcome-blind "first" pick of the unkeyed order.
	if !sort.SliceIsSorted(eligible, func(x, y int) bool {
		if eligible[x].Service != eligible[y].Service {
			return eligible[x].Service < eligible[y].Service
		}
		return eligible[x].Slot < eligible[y].Slot
	}) {
		return Output{}, fmt.Errorf("eligible targets are not in service order")
	}
	if sequence > 0 {
		eligible = a.PilotTargetOrder(r, sequence, fam.Family, eligible)
		o.Sequence = sequence
		o.Order = fmt.Sprintf("production.PilotAuthority.PilotTargetOrder at sequence %d (DerivePilot's keyed target draw)", sequence)
		cid, eid, draw := a.PilotCandidateKeys(r, sequence, w.Regime, w.Seed, w.LoadProfile)
		o.PilotCandidate = &Candidate{CandidateID: cid, EpisodeID: eid, DrawKey: draw}
	}
	for _, t := range eligible {
		o.Eligible = append(o.Eligible, Target{Service: t.Service, Slot: t.Slot, ExpectedRPS: t.ExpectedRPS,
			MinCallerTimeoutMs: t.MinCallerTimeoutMs, WorstCallLatencyMs: t.WorstCallLatencyMs})
	}
	if len(o.Eligible) > 0 {
		first := o.Eligible[0]
		o.First = &first
	}
	if j.Verdict == production.VerdictEligible {
		if episodeID != "" {
			o.EpisodeID = episodeID
			es := production.EpisodeSpec(ja, r, w.Regime, w.Seed, w.LoadProfile, episodeID)
			es.WorldOverrides = w.WorldOverrides
			o.EpisodeArgs = es.Args()
		}
		if gateAEpisodeID != "" {
			o.GateAEpisodeID = gateAEpisodeID
			gs := production.EpisodeSpec(ja, r, w.Regime, w.Seed, w.LoadProfile, gateAEpisodeID)
			gs.WorldOverrides = w.WorldOverrides
			o.GateAArgs = gs.Args()
		}
	}

	return o, nil
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("factory-target", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		authPath, worldPath, family, episodeID, gateAID string
		seed, sequence                                  int64
		regime, profile, gen, repo, digest              string
	)
	fs.StringVar(&authPath, "authority", "", "pilot authority JSON (read-only)")
	fs.StringVar(&worldPath, "world", "", "targets file (episode.world) or bare world block")
	fs.StringVar(&family, "family", "BAD_DEPLOY", "fault family")
	fs.Int64Var(&seed, "seed", 0, "override: world seed")
	fs.StringVar(&regime, "regime", "", "override: regime")
	fs.StringVar(&profile, "load-profile", "", "override: load profile")
	fs.StringVar(&gen, "generator-sha", "", "override: generator SHA (40 hex)")
	fs.StringVar(&repo, "image-repository", "", "override: arena runtime image repository")
	fs.StringVar(&digest, "image-digest", "", "override: arena runtime image digest (sha256:...)")
	fs.Int64Var(&sequence, "sequence", 0, "order the targets by the pilot selector's keyed draw at this production sequence (0: service-name order)")
	fs.StringVar(&episodeID, "episode-id", "", "episode ID (the judge's static admission; adds the episode deploy args)")
	fs.StringVar(&gateAID, "gate-a-episode-id", "", "Gate-A world episode ID (adds the Gate-A deploy args)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || authPath == "" || worldPath == "" || episodeID == "" || sequence < 0 {
		fmt.Fprintln(stderr, "factory-target: -authority, -world and -episode-id are required; no positional arguments")

		return 2
	}
	raw, err := os.ReadFile(authPath)
	if err != nil {
		fmt.Fprintf(stderr, "factory-target: %v\n", err)

		return 1
	}
	sum := sha256.Sum256(raw)
	a, err := decodeAuthority(raw)
	if err != nil {
		fmt.Fprintf(stderr, "factory-target: authority: %v\n", err)

		return 1
	}
	wraw, err := os.ReadFile(worldPath)
	if err != nil {
		fmt.Fprintf(stderr, "factory-target: %v\n", err)

		return 1
	}
	w, err := decodeWorld(wraw)
	if err != nil {
		fmt.Fprintf(stderr, "factory-target: world: %v\n", err)

		return 1
	}
	if seed != 0 {
		w.Seed = seed
	}
	for _, o := range []struct {
		dst *string
		v   string
	}{{&w.Regime, regime}, {&w.LoadProfile, profile}, {&w.GeneratorSHA, gen}, {&w.ArenaImageRepository, repo}, {&w.ArenaImageDigest, digest}} {
		if o.v != "" {
			*o.dst = o.v
		}
	}
	out, err := Plan(a, hex.EncodeToString(sum[:]), w, family, sequence, episodeID, gateAID)
	if err != nil {
		fmt.Fprintf(stderr, "factory-target: %v\n", err)

		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return 1
	}

	return 0
}
