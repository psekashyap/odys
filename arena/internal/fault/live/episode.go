package live

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// EnvEpisodeJournal and EnvEpisodeArchive name the durable roots a Gate-B
// run owns: the control-state journal the fault controller writes ahead to,
// and the local episode archive.
const (
	EnvEpisodeJournal = "ARENA_EPISODE_JOURNAL_DIR"
	EnvEpisodeArchive = "ARENA_EPISODE_ARCHIVE_DIR"
)

// EpisodeConfig is the operator's Gate-B episode configuration. It is an
// optional section of the same targets file Gate A uses, so one file
// describes one cluster.
//
// It is execution configuration, never episode truth: nothing here is
// Brain-visible, and naming a fault here does not qualify it. Selection
// still goes through the unchanged EPISODE_PLAN gate, which admits QUALIFIED
// actuators only.
type EpisodeConfig struct {
	// World is the episode world to generate and deploy.
	World EpisodeWorld `json:"world"`
	// Faults binds an exact actuator ID to its real target for a scenario.
	Faults map[string]EpisodeFaultBinding `json:"faults,omitempty"`
}

// EpisodeWorld is the world one Gate-B episode deploys. It mirrors the
// arena-ctl deploy flags: the episode ID is supplied per run, never here, so
// a config can never pin an episode identity.
type EpisodeWorld struct {
	Seed                    int64  `json:"seed"`
	Regime                  string `json:"regime"`
	GeneratorSHA            string `json:"generator_sha"`
	WorldSchemaVersion      string `json:"world_schema_version"`
	GenerationConfigVersion string `json:"generation_config_version"`
	// LoadProfile is the requested deterministic healthy load profile
	// (generation config v4); required, with no default.
	LoadProfile          string `json:"load_profile"`
	ProfileName          string `json:"profile_name"`
	ArenaImageRepository string `json:"arena_image_repository"`
	ArenaImageDigest     string `json:"arena_image_digest"`
	ClusterCPUMilli      int    `json:"cluster_cpu_milli"`
	ClusterMemoryMiB     int    `json:"cluster_memory_mib"`
	ClusterPods          int    `json:"cluster_pods"`
	// WorldOverrides (V2, WP1) are the experiment contract's sealed world
	// inputs (worldgen.WorldOverrides). Absent: today's world and bytes.
	WorldOverrides *worldgen.WorldOverrides `json:"world_overrides,omitempty"`
}

// Spec renders the world as the liveworld episode spec for one episode ID.
// The trace plane is always on: an Arena episode observes four planes.
// Spec is the episode's deploy spec. steadyRPS is the plan's steady arrival
// rate: an episode's traffic is its plan's, and the world's own async
// capacity clamps it (DB5-003, DB5-009).
func (w EpisodeWorld) Spec(episodeID string, steadyRPS int) liveworld.EpisodeSpec {
	return liveworld.EpisodeSpec{
		Seed:                    w.Seed,
		Regime:                  w.Regime,
		GeneratorSHA:            w.GeneratorSHA,
		WorldSchemaVersion:      w.WorldSchemaVersion,
		GenerationConfigVersion: w.GenerationConfigVersion,
		LoadProfile:             w.LoadProfile,
		EpisodeID:               episodeID,
		ProfileName:             w.ProfileName,
		ArenaImageRepository:    w.ArenaImageRepository,
		ArenaImageDigest:        w.ArenaImageDigest,
		ClusterCPUMilli:         w.ClusterCPUMilli,
		ClusterMemoryMiB:        w.ClusterMemoryMiB,
		ClusterPods:             w.ClusterPods,
		TraceSink:               true,
		SteadyRPS:               steadyRPS,
		WorldOverrides:          w.WorldOverrides,
	}
}

// LoadProfileSpec is the episode's deploy spec for a Factory-v4 healthy
// load-profile episode: the world's generator drives the world's own
// requested load profile exactly (steady or burst-shaped), and the deploy
// refuses it before any workload if the world's capacity does not admit it.
func (w EpisodeWorld) LoadProfileSpec(episodeID string) liveworld.EpisodeSpec {
	spec := w.Spec(episodeID, 0)
	spec.LoadProfileTraffic = true

	return spec
}

// GenerationInput is the world's generation input, for an in-process
// capacity preflight before anything touches a cluster. The trace plane is
// execution-only and never changes the generated WorldSpec.
func (w EpisodeWorld) GenerationInput() worldgen.GenerationInput {
	return worldgen.GenerationInput{
		Seed:                    w.Seed,
		Regime:                  w.Regime,
		GeneratorSHA:            w.GeneratorSHA,
		WorldSchemaVersion:      w.WorldSchemaVersion,
		GenerationConfigVersion: w.GenerationConfigVersion,
		LoadProfile:             worldgen.HealthyLoadProfile(w.LoadProfile),
		TraceSink:               true,
		Overrides:               w.WorldOverrides,
	}
}

// EpisodeFaultBinding is one scenario fault's real target.
type EpisodeFaultBinding struct {
	// Ref is the opaque provider target. It must also be a declared target.
	Ref provider.Ref `json:"ref"`
	// Service is the world service the fault acts on. It is evaluator truth.
	Service string `json:"service"`
	// Slot is the service-local slot (cN/qN/dN) the fault acts on, when the
	// actuator is slot-scoped.
	Slot string `json:"slot,omitempty"`
	// Params override the actuator's parameters. Each must be declared by
	// the actuator and inside its bounds.
	Params map[string]int64 `json:"params,omitempty"`
}

var (
	episodeServicePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	episodeSlotPattern    = regexp.MustCompile(`^[cqd][0-9]{1,3}$`)
)

// ErrNoEpisodeConfig reports a targets file with no episode section.
var ErrNoEpisodeConfig = errors.New("live: the configuration has no episode section")

// EpisodeBinding resolves one scenario fault into its evaluator target and
// parameters. It never invents a target: an unbound or unknown fault is an
// error, so a Gate-B run can never quietly point a fault somewhere else.
func (c Config) EpisodeBinding(actuatorID string) (evaluator.FaultTarget, map[string]int64, error) {
	if c.Episode == nil {
		return evaluator.FaultTarget{}, nil, ErrNoEpisodeConfig
	}
	b, ok := c.Episode.Faults[actuatorID]
	if !ok {
		return evaluator.FaultTarget{}, nil, fmt.Errorf("%w: no episode binding for %s", ErrNotConfigured, actuatorID)
	}
	target, ok := c.Targets[b.Ref]
	if !ok {
		return evaluator.FaultTarget{}, nil, fmt.Errorf("episode binding %s: unknown target %q", actuatorID, b.Ref)
	}
	params := make(map[string]int64, len(b.Params))
	for k, v := range b.Params {
		params[k] = v
	}

	return evaluator.FaultTarget{
		Service:      b.Service,
		Slot:         b.Slot,
		ProviderKind: target.Kind,
		ProviderRef:  b.Ref,
	}, params, nil
}

func (e *EpisodeConfig) validate(targets map[provider.Ref]Target) error {
	if e == nil {
		return nil
	}
	if err := e.World.validate(); err != nil {
		return fmt.Errorf("episode world: %w", err)
	}
	for id, b := range e.Faults {
		if id == "" {
			return errors.New("episode fault binding has no actuator id")
		}
		if err := provider.ValidateRef(b.Ref); err != nil {
			return fmt.Errorf("episode fault %s: %w", id, err)
		}
		t, ok := targets[b.Ref]
		if !ok {
			return fmt.Errorf("episode fault %s: unknown target %q", id, b.Ref)
		}
		if !episodeServicePattern.MatchString(b.Service) {
			return fmt.Errorf("episode fault %s: service must be a world service name", id)
		}
		if b.Slot != "" && !episodeSlotPattern.MatchString(b.Slot) {
			return fmt.Errorf("episode fault %s: slot must be a local slot cN, qN or dN", id)
		}
		// A fixed target names objects outside the episode world, so an
		// episode fault bound to one would act on, and be scored by,
		// something the episode never deployed.
		if t.Scope != ScopeEpisode {
			return fmt.Errorf("episode fault %s: target %q is not episode-scoped", id, b.Ref)
		}
		// The evaluator truth (Service, Slot) and the actuated target are
		// one identity, so the truth can never name a different service
		// than the one the fault acts on.
		if b.Service != t.Deployment {
			return fmt.Errorf("episode fault %s: binding service %q differs from target service %q", id, b.Service, t.Deployment)
		}
		if b.Slot != t.Slot {
			return fmt.Errorf("episode fault %s: binding slot %q differs from target slot %q", id, b.Slot, t.Slot)
		}
	}

	return nil
}

func (w EpisodeWorld) validate() error {
	for name, value := range map[string]string{
		"regime":                    w.Regime,
		"generator_sha":             w.GeneratorSHA,
		"world_schema_version":      w.WorldSchemaVersion,
		"generation_config_version": w.GenerationConfigVersion,
		"load_profile":              w.LoadProfile,
		"profile_name":              w.ProfileName,
		"arena_image_repository":    w.ArenaImageRepository,
		"arena_image_digest":        w.ArenaImageDigest,
	} {
		if value == "" || strings.TrimSpace(value) != value {
			return fmt.Errorf("%s is required", name)
		}
	}
	// A Gate-B world must be labelled with the generation semantics this
	// binary actually generates: runtime control and the contention
	// workload are v2 behaviour, and a v1 label would claim a world identity
	// the episode does not have.
	if w.GenerationConfigVersion != worldgen.GenerationConfigVersion {
		return fmt.Errorf("generation_config_version must be %s (the generation semantics of this binary), got %q",
			worldgen.GenerationConfigVersion, w.GenerationConfigVersion)
	}
	if err := worldgen.CheckLoadProfile(worldgen.HealthyLoadProfile(w.LoadProfile)); err != nil {
		return fmt.Errorf("load_profile: %w", err)
	}
	for name, value := range map[string]int{
		"cluster_cpu_milli":  w.ClusterCPUMilli,
		"cluster_memory_mib": w.ClusterMemoryMiB,
		"cluster_pods":       w.ClusterPods,
	} {
		if value <= 0 {
			return fmt.Errorf("%s must be > 0", name)
		}
	}

	return nil
}
