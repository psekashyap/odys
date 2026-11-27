package liveworld

import (
	"encoding/json"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// StaticAdmission is what the deploy path decides about one episode world
// before it contacts any cluster: the same deploy request parse, world
// generation, deployment profile, materialization (which refuses a world
// whose requested CPU, memory or pods exceed the declared cluster's safe
// limit) and deploy plan (which refuses an inadmissible load profile) that
// deployExecutor.Prepare runs, without the cluster identity, capacity,
// build provenance or image steps.
type StaticAdmission struct {
	Namespace                string `json:"namespace"`
	WorldBundleSHA256        string `json:"world_bundle_sha256"`
	MaterializedBundleSHA256 string `json:"materialized_bundle_sha256"`
	RequestedCPUMilli        int    `json:"requested_cpu_milli"`
	RequestedMemoryMiB       int    `json:"requested_memory_mib"`
	RequestedPods            int    `json:"requested_pods"`
	SafeCPUMilli             int    `json:"safe_cpu_milli"`
	SafeMemoryMiB            int    `json:"safe_memory_mib"`
	SafePods                 int    `json:"safe_pods"`
}

// StaticAdmission runs the episode spec's cluster-free deploy admission. It
// reads and writes nothing outside memory.
func (s EpisodeSpec) StaticAdmission() (StaticAdmission, error) {
	request, err := parseDeployRequest(s.Args())
	if err != nil {
		return StaticAdmission{}, fmt.Errorf("%w: %v", ErrEpisodeSpec, err)
	}
	bundle, err := worldgen.Generate(request.GenerationInput)
	if err != nil {
		return StaticAdmission{}, fmt.Errorf("generate world: %w", err)
	}
	profile, err := effectiveDeploymentProfileForWorld(bundle.World, request.Profile)
	if err != nil {
		return StaticAdmission{}, fmt.Errorf("resolve deployment profile for generated world: %w", err)
	}
	materialized, err := materialize.Materialize(bundle, request.EpisodeID, profile)
	if err != nil {
		return StaticAdmission{}, fmt.Errorf("materialize world: %w", err)
	}
	if _, err := buildEpisodeDeployPlanForTraffic(bundle, materialized, episodeTraffic{
		SteadyRPS:   request.EpisodeSteadyRPS,
		LoadProfile: request.EpisodeLoadProfileTraffic,
	}); err != nil {
		return StaticAdmission{}, fmt.Errorf("build deploy plan: %w", err)
	}

	var report struct {
		Requested struct {
			CPUMilli  int `json:"cpu_milli"`
			MemoryMiB int `json:"memory_mib"`
			Pods      int `json:"pods"`
		} `json:"requested"`
		SafeLimit struct {
			CPUMilli  int `json:"cpu_milli"`
			MemoryMiB int `json:"memory_mib"`
			Pods      int `json:"pods"`
		} `json:"safe_limit"`
		WithinCapacity bool `json:"within_capacity"`
	}
	if err := json.Unmarshal(materialized.Files["private/cluster_capacity.json"], &report); err != nil || !report.WithinCapacity {
		return StaticAdmission{}, fmt.Errorf("materialized cluster capacity report unusable or not within capacity: %v", err)
	}

	return StaticAdmission{
		Namespace:                materialized.Namespace,
		WorldBundleSHA256:        bundle.WorldBundleSHA256,
		MaterializedBundleSHA256: materialized.MaterializedBundleSHA256,
		RequestedCPUMilli:        report.Requested.CPUMilli,
		RequestedMemoryMiB:       report.Requested.MemoryMiB,
		RequestedPods:            report.Requested.Pods,
		SafeCPUMilli:             report.SafeLimit.CPUMilli,
		SafeMemoryMiB:            report.SafeLimit.MemoryMiB,
		SafePods:                 report.SafeLimit.Pods,
	}, nil
}
