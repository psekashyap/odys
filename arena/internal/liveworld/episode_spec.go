package liveworld

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ErrEpisodeSpec reports an unusable episode deployment spec.
var ErrEpisodeSpec = errors.New("liveworld: invalid episode spec")

// EpisodeSpec is one episode's world. It is the typed form of the arena-ctl
// deploy flags, and Args renders exactly those flags: the live Environment
// deploys through the same parseDeployRequest, deployExecutor and backend as
// the CLI, with no second request builder.
type EpisodeSpec struct {
	Seed                    int64
	Regime                  string
	GeneratorSHA            string
	WorldSchemaVersion      string
	GenerationConfigVersion string
	// LoadProfile is the requested deterministic healthy load profile of
	// the world (generation config v4).
	LoadProfile          string
	EpisodeID            string
	ProfileName          string
	ArenaImageRepository string
	ArenaImageDigest     string
	ClusterCPUMilli      int
	ClusterMemoryMiB     int
	ClusterPods          int
	// TraceSink deploys the episode-scoped trace plane. A Gate-B episode
	// needs it, because the trace plane is one of the four frozen
	// observation planes.
	TraceSink bool
	// SteadyRPS is the steady arrival rate the episode plan asks this
	// world's generator to drive. An episode always sets it: its traffic is
	// the plan's, not the generated world's own shape and rate, and the
	// world's async capacity then clamps it (DB5-003, DB5-009).
	SteadyRPS int
	// LoadProfileTraffic makes the episode's traffic the world's own
	// requested Factory-v4 healthy load profile, steady or burst-shaped,
	// executed exactly as requested: refused before any workload when the
	// world's capacity does not admit it, never clamped. It excludes
	// SteadyRPS.
	LoadProfileTraffic bool
	// WorldOverrides are a V2 experiment contract's sealed world inputs
	// (worldgen.WorldOverrides: replicas, lock_timeout_ms, targeted load).
	// Nil renders no flag: today's arguments and today's world.
	WorldOverrides *worldgen.WorldOverrides
}

// Args renders the spec as arena-ctl deploy arguments.
func (s EpisodeSpec) Args() []string {
	args := []string{
		"-seed", strconv.FormatInt(s.Seed, 10),
		"-regime", s.Regime,
		"-generator-sha", s.GeneratorSHA,
		"-world-schema-version", s.WorldSchemaVersion,
		"-generation-config-version", s.GenerationConfigVersion,
		"-load-profile", s.LoadProfile,
		"-episode-id", s.EpisodeID,
		"-profile-name", s.ProfileName,
		"-arena-image-repository", s.ArenaImageRepository,
		"-arena-image-digest", s.ArenaImageDigest,
		"-cluster-cpu-milli", strconv.Itoa(s.ClusterCPUMilli),
		"-cluster-memory-mib", strconv.Itoa(s.ClusterMemoryMiB),
		"-cluster-pods", strconv.Itoa(s.ClusterPods),
	}
	if s.TraceSink {
		args = append(args, "-trace-sink")
	}
	if s.SteadyRPS > 0 {
		args = append(args, "-episode-steady-rps", strconv.Itoa(s.SteadyRPS))
	}
	if s.LoadProfileTraffic {
		args = append(args, "-episode-load-profile-traffic")
	}
	if s.WorldOverrides != nil {
		raw, err := json.Marshal(s.WorldOverrides)
		if err != nil {
			raw = []byte("!unencodable")
		}
		args = append(args, "-world-overrides", string(raw))
	}

	return args
}

// Validate rejects a spec the deploy parser would reject, before anything
// touches a cluster. It deliberately re-uses the parser itself rather than
// restating its rules.
func (s EpisodeSpec) Validate() error {
	if _, err := parseDeployRequest(s.Args()); err != nil {
		return fmt.Errorf("%w: %v", ErrEpisodeSpec, err)
	}

	return nil
}
