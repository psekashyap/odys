package liveworld

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"

	"github.com/psekashyap/odys/arena/internal/worldgen"
	"gopkg.in/yaml.v3"
)

func identityQualificationTrafficDecision(
	world worldgen.WorldSpec,
) qualificationTrafficDecision {
	return qualificationTrafficDecision{
		RequestedRPS:              world.Traffic.RequestsPerSecond,
		EffectiveRPS:              world.Traffic.RequestsPerSecond,
		RequestedMilliRPS:         world.Traffic.BaseMilliRPS(),
		EffectiveMilliRPS:         world.Traffic.BaseMilliRPS(),
		EffectivePeakMilliRPS:     world.Traffic.PeakMilliRPS(),
		RequestedBurstMultiplier:  world.Traffic.BurstMultiplier,
		EffectiveBurstMultiplier:  world.Traffic.BurstMultiplier,
		BaselineUtilizationTarget: world.Traffic.BaselineUtilizationTarget,
		Reason:                    "execution traffic unchanged",
	}
}

func applyQualificationTrafficPolicyToManifest(
	world worldgen.WorldSpec,
	raw []byte,
) (
	[]byte,
	qualificationTrafficDecision,
	error,
) {
	return applyTrafficPolicyToManifest(world, raw, 0)
}

// applyTrafficPolicyToManifest rewrites the deployed world's traffic
// configuration to the traffic the deployment will actually drive.
//
// With plannedRPS == 0 it is the unchanged DAY4_FINAL qualification policy:
// the generated world's own profile and rate, clamped to what its serialized
// async consumers can sustain.
//
// With plannedRPS > 0 the deployment is one Gate-B episode, whose traffic is
// an experimental control rather than a property of the generated world: the
// generator is asked for a steady arrival process at the plan's rate, and
// the SAME capacity policy then clamps that rate to the world's own safe
// peak. The world is eligible whatever that clamp yields; what the episode
// may not do is claim the planned rate was delivered, so planned, effective
// and the world's own generated traffic are all recorded (DB5-003, DB5-009).
func applyTrafficPolicyToManifest(
	world worldgen.WorldSpec,
	raw []byte,
	plannedRPS int,
) (
	[]byte,
	qualificationTrafficDecision,
	error,
) {
	source := world
	episode := plannedRPS > 0
	if episode {
		world = episodeTrafficWorld(world, plannedRPS)
	}

	decision :=
		identityQualificationTrafficDecision(
			world,
		)

	// Historical Day4A worlds have no explicit async transport
	// realization. Preserve their execution bytes exactly -- unless an
	// episode plan asked for its own traffic, which every deployed world
	// must be able to realize.
	if !episode &&
		(world.AsyncTransport == nil ||
			len(world.Queues) == 0) {
		return append(
			[]byte(nil),
			raw...,
		), decision, nil
	}

	var err error

	// An episode's planned rate is an experimental control imposed on the
	// world, so EVERY queue-bearing world is held to its serialized async
	// consumer capacity, whatever realizes its queues. A world whose queues
	// have no explicit transport record still runs them (on the legacy Redis
	// Streams path) through the same serialized consumers, and admitting the
	// planned rate there because CPU/memory capacity allowed it is what let
	// such a world be planned at 10 RPS and diverge at deploy (LD-003).
	// Qualification of a world's own traffic keeps the DAY4_FINAL rule.
	bounded := world.AsyncTransport != nil && len(world.Queues) > 0
	// An episode's planned rate is always held to the world's execution
	// capacity: serialized consumers with arrival multiplicity, and every
	// service's admission bound, which binds queue-free worlds too
	// (D6-RC-01/02).
	if episode {
		bounded = true
	}
	if episode && len(world.Queues) > 0 {
		topology, topologyErr := episodeAsyncTopology(world)
		if topologyErr != nil {
			return nil,
				qualificationTrafficDecision{},
				fmt.Errorf(
					"episode traffic eligibility: %w",
					topologyErr,
				)
		}
		decision.AsyncTopology = topology
	}

	if bounded {
		topology := decision.AsyncTopology
		decision, err =
			deriveQualificationTrafficDecision(
				world,
			)
		decision.AsyncTopology = topology

		if err != nil {
			return nil,
				qualificationTrafficDecision{},
				fmt.Errorf(
					"derive qualification traffic policy: %w",
					err,
				)
		}

		if episode && decision.rawSafePeakRPS < 1 {
			capacity := "serialized async consumer capacity"
			switch decision.LimitingCause {
			case worldgen.LimitingCauseSyncAdmission:
				capacity = "synchronous admission capacity"
			case worldgen.LimitingCauseTraceRetention:
				capacity = "trace evidence retention capacity"
			}

			return nil,
				decision,
				fmt.Errorf(
					"episode traffic eligibility: %s %d rps is below minimum executable qualification traffic 1 rps",
					capacity,
					decision.rawSafePeakRPS,
				)
		}
	}

	if episode {
		decision.EpisodePlannedRPS = plannedRPS
		decision.EpisodePlannedMilliRPS = int64(plannedRPS) * 1000
		decision.WorldRequestedRPS = source.Traffic.RequestsPerSecond
		decision.WorldRequestedMilliRPS = source.Traffic.BaseMilliRPS()
		decision.WorldProfile = source.Traffic.Profile
		decision.EffectiveProfile = steadyProfile
		if decision.EffectiveRPS < decision.RequestedRPS {
			decision.Reason =
				boundedReason("episode traffic", decision.LimitingCause)
		} else {
			decision.Reason =
				"episode traffic is within the world's capacity"
		}
	}

	if !episode &&
		decision.EffectiveRPS ==
			decision.RequestedRPS &&
		decision.EffectiveBurstMultiplier ==
			decision.RequestedBurstMultiplier {
		return append(
			[]byte(nil),
			raw...,
		), decision, nil
	}

	decoder := yaml.NewDecoder(
		bytes.NewReader(raw),
	)

	parts := make(
		[][]byte,
		0,
		2,
	)

	matched := 0

	for {
		var document yaml.Node

		err := decoder.Decode(
			&document,
		)

		if err == io.EOF {
			break
		}

		if err != nil {
			return nil,
				qualificationTrafficDecision{},
				fmt.Errorf(
					"decode traffic manifest: %w",
					err,
				)
		}

		if len(document.Content) == 0 {
			continue
		}

		root := yamlDocumentRoot(
			&document,
		)

		if root != nil &&
			yamlMappingScalar(
				root,
				"kind",
			) == "ConfigMap" {

			metadata :=
				yamlMappingValue(
					root,
					"metadata",
				)

			if metadata != nil &&
				yamlMappingScalar(
					metadata,
					"name",
				) ==
					"arena-traffic-config" {

				data :=
					yamlMappingValue(
						root,
						"data",
					)

				if data == nil {
					return nil,
						qualificationTrafficDecision{},
						fmt.Errorf(
							"arena-traffic-config has no data",
						)
				}

				trafficNode :=
					yamlMappingValue(
						data,
						"traffic.json",
					)

				if trafficNode == nil ||
					trafficNode.Kind !=
						yaml.ScalarNode {
					return nil,
						qualificationTrafficDecision{},
						fmt.Errorf(
							"arena-traffic-config traffic.json is missing",
						)
				}

				var config worldgen.TrafficConfiguration

				if err := json.Unmarshal(
					[]byte(
						trafficNode.Value,
					),
					&config,
				); err != nil {
					return nil,
						qualificationTrafficDecision{},
						fmt.Errorf(
							"decode execution traffic.json: %w",
							err,
						)
				}

				if !reflect.DeepEqual(
					config,
					source.Traffic,
				) {
					return nil,
						qualificationTrafficDecision{},
						fmt.Errorf(
							"execution traffic does not match source WorldTemplate traffic",
						)
				}

				config.RequestsPerSecond =
					decision.EffectiveRPS

				config.BurstMultiplier =
					decision.EffectiveBurstMultiplier

				if episode {
					config.Profile = steadyProfile
					// The plan's integer steady rate replaces the
					// world's own fractional rates, never sits beside
					// them.
					config.RequestsPerSecondMilli = 0
					config.BurstPeakRequestsPerSecondMilli = 0
				}

				effectiveRaw, err :=
					json.Marshal(
						config,
					)

				if err != nil {
					return nil,
						qualificationTrafficDecision{},
						fmt.Errorf(
							"encode effective traffic.json: %w",
							err,
						)
				}

				trafficNode.Value =
					string(effectiveRaw)

				matched++
			}
		}

		encoded, err :=
			yaml.Marshal(
				&document,
			)

		if err != nil {
			return nil,
				qualificationTrafficDecision{},
				fmt.Errorf(
					"encode traffic manifest: %w",
					err,
				)
		}

		parts = append(
			parts,
			encoded,
		)
	}

	if matched != 1 {
		return nil,
			qualificationTrafficDecision{},
			fmt.Errorf(
				"arena-traffic-config matches=%d want=1",
				matched,
			)
	}

	return joinManifestDocuments(
		parts,
	), decision, nil
}

// applyLoadProfileTrafficPolicyToManifest is the traffic policy of a
// Factory-v4 load-profile episode: the generator drives the world's own
// requested healthy load profile -- its shape (steady or bursty), rate and
// burst multiplier -- exactly as generated. The same execution capacity
// model as every other episode is applied first, but it never clamps: a
// profile whose peak the world's safe envelope does not admit is refused
// (worldgen.ErrLoadProfileCapacityNotAdmitted) before any workload exists,
// so a requested profile is never silently rewritten and then claimed.
func applyLoadProfileTrafficPolicyToManifest(
	world worldgen.WorldSpec,
	raw []byte,
) (
	[]byte,
	qualificationTrafficDecision,
	error,
) {
	req := world.LoadProfile
	if req == nil || world.GenerationConfigVersion != worldgen.GenerationConfigVersion {
		return nil, qualificationTrafficDecision{}, fmt.Errorf(
			"episode load-profile traffic needs a generation config %s world with a requested load profile",
			worldgen.GenerationConfigVersion,
		)
	}
	if _, err := worldgen.CheckLoadProfileCapacity(world); err != nil {
		return nil, qualificationTrafficDecision{}, fmt.Errorf(
			"episode load-profile traffic: %w", err,
		)
	}
	wantPeak := int64(0)
	if req.Shape == "bursty" {
		wantPeak = req.TargetPeakMilliRPS
	}
	if world.Traffic.Profile != req.Shape ||
		world.Traffic.RequestsPerSecond != 0 ||
		world.Traffic.RequestsPerSecondMilli != req.TargetMilliRPS ||
		world.Traffic.BurstPeakRequestsPerSecondMilli != wantPeak ||
		world.Traffic.BurstMultiplier != req.BurstMultiplier {
		return nil, qualificationTrafficDecision{}, fmt.Errorf(
			"world traffic is not its requested load profile %s", req.Profile,
		)
	}

	decision, err := deriveQualificationTrafficDecision(world)
	if err != nil {
		return nil, qualificationTrafficDecision{}, fmt.Errorf(
			"derive qualification traffic policy: %w", err,
		)
	}
	// The policy and the preflight read one capacity model; a policy that
	// would still clamp is refused rather than interpreted.
	if decision.EffectiveMilliRPS != req.TargetMilliRPS ||
		decision.EffectivePeakMilliRPS != req.TargetPeakMilliRPS ||
		decision.EffectiveBurstMultiplier != req.BurstMultiplier {
		return nil, qualificationTrafficDecision{}, fmt.Errorf(
			"episode load-profile traffic: %w: the policy would drive %d..%d milli-rps for a requested %d..%d milli-rps",
			worldgen.ErrLoadProfileCapacityNotAdmitted,
			decision.EffectiveMilliRPS, decision.EffectivePeakMilliRPS, req.TargetMilliRPS, req.TargetPeakMilliRPS,
		)
	}
	if len(world.Queues) > 0 {
		topology, err := episodeAsyncTopology(world)
		if err != nil {
			return nil, qualificationTrafficDecision{}, fmt.Errorf(
				"episode traffic eligibility: %w", err,
			)
		}
		decision.AsyncTopology = topology
	}

	deployed, err := manifestTrafficConfiguration(raw)
	if err != nil {
		return nil, qualificationTrafficDecision{}, err
	}
	if !reflect.DeepEqual(deployed, world.Traffic) {
		return nil, qualificationTrafficDecision{}, fmt.Errorf(
			"execution traffic does not match the world's requested load profile traffic",
		)
	}

	decision.EpisodePlannedMilliRPS = req.TargetMilliRPS
	decision.EpisodeLoadProfile = string(req.Profile)
	recorded := *req
	decision.EpisodeLoadRequest = &recorded
	decision.WorldRequestedMilliRPS = world.Traffic.RequestsPerSecondMilli
	decision.WorldProfile = world.Traffic.Profile
	decision.EffectiveProfile = req.Shape
	decision.Reason = "episode traffic is the world's requested healthy load profile, admitted by its execution capacity"

	return append([]byte(nil), raw...), decision, nil
}

// manifestTrafficConfiguration reads the one arena-traffic-config
// traffic.json of a traffic manifest.
func manifestTrafficConfiguration(raw []byte) (worldgen.TrafficConfiguration, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	var found []worldgen.TrafficConfiguration
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if err == io.EOF {
			break
		}
		if err != nil {
			return worldgen.TrafficConfiguration{}, fmt.Errorf("decode traffic manifest: %w", err)
		}
		root := yamlDocumentRoot(&document)
		if root == nil || yamlMappingScalar(root, "kind") != "ConfigMap" ||
			yamlMappingScalar(yamlMappingValue(root, "metadata"), "name") != "arena-traffic-config" {
			continue
		}
		node := yamlMappingValue(yamlMappingValue(root, "data"), "traffic.json")
		if node == nil || node.Kind != yaml.ScalarNode {
			return worldgen.TrafficConfiguration{}, fmt.Errorf("arena-traffic-config traffic.json is missing")
		}
		var config worldgen.TrafficConfiguration
		if err := json.Unmarshal([]byte(node.Value), &config); err != nil {
			return worldgen.TrafficConfiguration{}, fmt.Errorf("decode execution traffic.json: %w", err)
		}
		found = append(found, config)
	}
	if len(found) != 1 {
		return worldgen.TrafficConfiguration{}, fmt.Errorf("arena-traffic-config matches=%d want=1", len(found))
	}

	return found[0], nil
}

func yamlDocumentRoot(
	document *yaml.Node,
) *yaml.Node {
	if document == nil {
		return nil
	}

	if document.Kind ==
		yaml.DocumentNode {
		if len(document.Content) != 1 {
			return nil
		}

		return document.Content[0]
	}

	return document
}

func yamlMappingValue(
	node *yaml.Node,
	key string,
) *yaml.Node {
	if node == nil ||
		node.Kind != yaml.MappingNode {
		return nil
	}

	for index := 0; index+1 < len(node.Content); index += 2 {

		if node.Content[index].Value ==
			key {
			return node.Content[index+1]
		}
	}

	return nil
}

func yamlMappingScalar(
	node *yaml.Node,
	key string,
) string {
	value :=
		yamlMappingValue(
			node,
			key,
		)

	if value == nil ||
		value.Kind != yaml.ScalarNode {
		return ""
	}

	return value.Value
}
