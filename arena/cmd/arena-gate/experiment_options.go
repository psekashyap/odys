package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// V2 WP1: explicit experiment options (episodeharness.ExperimentOptions),
// sealed by digest. Unset: the scenario is today's, byte for byte.
const (
	EnvV2ExperimentOptions       = "ARENA_V2_EXPERIMENT_OPTIONS"
	EnvV2ExperimentOptionsSHA256 = "ARENA_V2_EXPERIMENT_OPTIONS_SHA256"
	// EnvV2WorldOverridesSHA256 is the I5 world_overrides_sha256 (review
	// MINOR-4): the sha256 of the canonical JSON of the episode config's
	// world_overrides. Required with experiment options whenever the
	// world carries overrides; verified whenever set.
	EnvV2WorldOverridesSHA256 = "ARENA_V2_WORLD_OVERRIDES_SHA256"
)

// checkWorldOverridesPin verifies the I5 world_overrides_sha256 pin.
func checkWorldOverridesPin(o *worldgen.WorldOverrides, pin string, optioned bool) error {
	switch {
	case pin == "" && optioned && o != nil:
		return fmt.Errorf("world overrides under experiment options need their %s pin", EnvV2WorldOverridesSHA256)
	case pin == "":
		return nil
	case o == nil:
		return fmt.Errorf("%s is set but the episode world carries no overrides", EnvV2WorldOverridesSHA256)
	}
	got, err := o.CanonicalSHA256()
	if err != nil {
		return err
	}
	if got != pin {
		return fmt.Errorf("world overrides sha256 %s, pinned %q", got, pin)
	}

	return nil
}

// applyExperimentOptions reads the sealed options file (its sha256 must be
// the pinned one), strictly decodes it and returns the scenario under it
// (ExperimentVersion). The world's targeted load (the episode config's
// world_overrides) must be exactly the options', and no fault target may be
// replica-overridden.
//
// Every Factory-v4 context (production slot, targeted canary AND campaign
// sampling: factoryContext is frun != nil, release review r1 m-1) is
// refused: no Factory-v4 authority seals the options, and a campaign
// context verified the un-optioned scenario (a reviewed authority change is
// required first). In the V2 (non-factory) context the scenario's front
// door becomes the world's own Factory-v4 load-profile plan, derived from
// the episode world bundle (v2FrontDoor), before the options apply.
func applyExperimentOptions(sc episodeharness.Scenario, cfg live.Config, factoryContext bool, getenv func(string) string) (episodeharness.Scenario, string, error) {
	path, want := getenv(EnvV2ExperimentOptions), getenv(EnvV2ExperimentOptionsSHA256)
	var overrides *worldgen.WorldOverrides
	if cfg.Episode != nil {
		overrides = cfg.Episode.World.WorldOverrides
	}
	if err := checkWorldOverridesPin(overrides, getenv(EnvV2WorldOverridesSHA256), path != ""); err != nil {
		return sc, "", err
	}
	if path == "" {
		if want != "" {
			return sc, "", fmt.Errorf("%s without %s", EnvV2ExperimentOptionsSHA256, EnvV2ExperimentOptions)
		}
		if overrides != nil && len(overrides.TargetedLoad) > 0 {
			return sc, "", fmt.Errorf("the episode world drives targeted load that no experiment options record")
		}

		return sc, "", checkReplicaTargets(sc, overrides)
	}
	if factoryContext {
		return sc, "", fmt.Errorf("V2 experiment options are not sealed by any Factory-v4 context authority (production / canary / campaign); refused")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return sc, "", err
	}
	sum := sha256.Sum256(raw)
	got := hex.EncodeToString(sum[:])
	if got != want {
		return sc, "", fmt.Errorf("experiment options sha256 %s, pinned %q", got, want)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var o episodeharness.ExperimentOptions
	if err := dec.Decode(&o); err != nil {
		return sc, "", fmt.Errorf("experiment options are not one strict object: %v", err)
	}
	if tok, err := dec.Token(); err != io.EOF {
		return sc, "", fmt.Errorf("experiment options carry trailing data (%v %v)", tok, err)
	}
	var world []worldgen.TargetedStream
	if overrides != nil {
		world = overrides.TargetedLoad
	}
	if !reflect.DeepEqual(append([]worldgen.TargetedStream{}, world...), append([]worldgen.TargetedStream{}, o.TargetedLoad...)) {
		return sc, "", fmt.Errorf("the world's targeted load %+v is not the options' %+v", world, o.TargetedLoad)
	}
	front, err := v2FrontDoor(sc, cfg)
	if err != nil {
		return sc, "", err
	}
	out, err := front.WithExperimentOptions(o)
	if err != nil {
		return sc, "", err
	}
	if err := checkMaxInflight(out, cfg); err != nil {
		return sc, "", err
	}

	return out, got, checkReplicaTargets(out, overrides)
}

// v2FrontDoor is the V2-context front door of an optioned scenario: the
// plan the episode world's own Factory-v4 load profile derives (the world
// bundle generated in-process, its load-profile capacity admitted, exactly
// as prepareFactoryV4 does), applied as a Factory-v4 healthy (E1) or fault
// overlay (E2, independent E3: WithFactoryLoadTraffic). A scenario already
// under exactly that plan is kept; any other traffic, and an E4/E5 (no
// reviewed load-profile overlay), is refused.
func v2FrontDoor(sc episodeharness.Scenario, cfg live.Config) (episodeharness.Scenario, error) {
	if cfg.Episode == nil {
		return sc, live.ErrNoEpisodeConfig
	}
	bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		return sc, fmt.Errorf("episode world generation: %w", err)
	}
	if _, err := worldgen.CheckLoadProfileCapacity(bundle.World); err != nil {
		return sc, fmt.Errorf("episode world load profile: %w", err)
	}
	if bundle.World.LoadProfile == nil {
		return sc, fmt.Errorf("the episode world has no load profile")
	}
	plan, err := bundle.World.LoadProfile.TrafficProfile()
	if err != nil {
		return sc, fmt.Errorf("episode world load profile has no traffic plan: %w", err)
	}
	switch {
	case sc.Plan.Traffic == plan:
		return sc, nil
	case sc.Version != episodeharness.Version:
		return sc, fmt.Errorf("scenario %s v%d traffic %+v is not the world's load-profile plan %+v", sc.ID, sc.Version, sc.Plan.Traffic, plan)
	case sc.ID == episodeharness.E1:
		return sc.WithHealthyLoadTraffic(plan)
	case sc.ID == episodeharness.E2 || sc.ID == episodeharness.E3:
		return sc.WithFactoryLoadTraffic(plan)
	default:
		return sc, fmt.Errorf("scenario %s has no load-profile front-door overlay; V2 experiment options apply to E1, E2 and the independent E3", sc.ID)
	}
}

// checkExperimentRun refuses an optioned run this binary cannot carry: a
// catalogue load-tier variant (its label claims a tier the load-profile
// front door does not drive), or a declared budget whose in-run-context
// part exceeds arena-gate's own run timeout (it would be cut short, never
// stretched). The class-S total is the scenario's own bound (checkExperiment).
func checkExperimentRun(sc episodeharness.Scenario, lbl label, runTimeout time.Duration) error {
	if lbl.requiredLoadRPS > 0 {
		return fmt.Errorf("catalogue load-tier variant (%d rps) keeps its tier; V2 experiment options replace the front door", lbl.requiredLoadRPS)
	}
	b, ok := sc.ExperimentBudget()
	if !ok {
		return fmt.Errorf("an optioned scenario carries no experiment timing")
	}
	if b.InRunContext > runTimeout {
		return fmt.Errorf("declared run-context budget %s (deploy + warm + baseline + span) exceeds the run timeout %s", b.InRunContext, runTimeout)
	}

	return nil
}

// checkReplicaTargets refuses a replica override on any fault target (the
// live provider seam binds the sole Ready pod of a single-replica target).
func checkReplicaTargets(sc episodeharness.Scenario, o *worldgen.WorldOverrides) error {
	services := make([]string, 0, len(sc.Faults))
	for _, f := range sc.Faults {
		services = append(services, f.Target.Service)
	}

	return o.CheckFaultTargets(services...)
}

// factoryContext is the m-1 predicate: every Factory-v4 context (production
// slot, targeted canary, campaign sampling) refuses V2 experiment options.
func factoryContext(frun *factoryRun) bool { return frun != nil }

// checkMaxInflight is delta-2 review R-2: arena-gate recomputes the world's
// maximum in-flight duration from the generated world (worldgen edges carry
// TimeoutMs, RetryCount, BackoffMs and Parallel) for the scenario's fault
// targets, and refuses a declared recovery_anchor.max_inflight_s above it.
func checkMaxInflight(sc episodeharness.Scenario, cfg live.Config) error {
	if sc.Experiment == nil || sc.Experiment.RecoveryAnchor == nil {
		return nil
	}
	bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		return fmt.Errorf("episode world generation: %w", err)
	}
	targets := make([]string, 0, len(sc.Faults))
	for _, f := range sc.Faults {
		targets = append(targets, f.Target.Service)
	}
	own, err := worldgen.MaxInflight(bundle.World, targets)
	if err != nil {
		return err
	}
	if declared := sc.Experiment.RecoveryAnchor.MaxInflightS; declared > own.Seconds()+1e-9 {
		return fmt.Errorf("recovery_anchor.max_inflight_s %g s exceeds the world's own bound %g s (recomputed from the generated world)", declared, own.Seconds())
	}

	return nil
}
