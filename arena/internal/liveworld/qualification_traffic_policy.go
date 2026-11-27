package liveworld

import (
	"fmt"
	"math"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type qualificationTrafficDecision struct {
	RequestedRPS int
	EffectiveRPS int
	// RequestedMilliRPS / EffectiveMilliRPS / EffectivePeakMilliRPS are the
	// same rates exactly, in thousandths of a request per second, for every
	// world. A fractional (generation config v4) world has ONLY these: its
	// integer fields stay 0 rather than hold a rounded copy.
	RequestedMilliRPS     int64
	EffectiveMilliRPS     int64
	EffectivePeakMilliRPS int64
	// SafePeakMilliRPS is the world's exact fractional safe peak.
	SafePeakMilliRPS int64
	// EpisodePlannedRPS is the steady rate an episode plan asked this world
	// to drive, zero when the world drives its own generated traffic. With
	// it set, RequestedRPS is that planned rate (the input to the capacity
	// policy) and the world's own generated rate and shape are recorded
	// separately, so planned, requested, effective and generated are never
	// confused for one another (DB5-003, DB5-009).
	EpisodePlannedRPS int `json:",omitempty"`
	// EpisodePlannedMilliRPS is the planned rate exactly; a load-profile
	// episode's plan is its fractional target and has only this.
	EpisodePlannedMilliRPS int64 `json:",omitempty"`
	// WorldRequestedRPS and WorldProfile are the generated world's own
	// traffic, kept for the record when an episode plan replaced them.
	WorldRequestedRPS      int    `json:",omitempty"`
	WorldRequestedMilliRPS int64  `json:",omitempty"`
	WorldProfile           string `json:",omitempty"`
	// EpisodeLoadProfile is the Factory-v4 healthy load profile an
	// episode's traffic executes exactly (applyLoadProfileTrafficPolicy-
	// ToManifest); empty for a steady-rate or world-own deployment.
	EpisodeLoadProfile string `json:",omitempty"`
	// EpisodeLoadRequest is that profile's complete derived request, as
	// the world records it.
	EpisodeLoadRequest *worldgen.LoadProfileRequest `json:",omitempty"`
	// EffectiveProfile is the arrival shape the deployed generator runs.
	EffectiveProfile          string `json:",omitempty"`
	RequestedBurstMultiplier  float64
	EffectiveBurstMultiplier  float64
	BaselineUtilizationTarget float64
	LimitingService           string
	LimitingQueue             string
	RecordBudgetMilliseconds  int64
	SafePeakRPS               int
	// LimitingCause names the bound that set SafePeakRPS:
	// worldgen.LimitingCauseAsyncQueue or worldgen.LimitingCauseSyncAdmission
	// (D6-RC-01/02). ArrivalMultiplicity is the limiting queue's records
	// per entry request. PredictedUtilization is the most utilized
	// resource at EffectiveRPS -- a serialized consumer's utilization or a
	// service's in-flight share of its admission capacity -- from the same
	// request amplification model the generator enforces.
	LimitingCause        string  `json:",omitempty"`
	ArrivalMultiplicity  float64 `json:",omitempty"`
	PredictedUtilization float64 `json:",omitempty"`
	// rawSafePeakRPS is capacity before the executable 1-RPS floor.
	rawSafePeakRPS int
	Reason         string
	// AsyncTopology names what realizes an episode world's queues
	// (episodeAsyncTopology); empty for a queue-free world and for
	// qualification of a world's own traffic.
	AsyncTopology string `json:",omitempty"`
}

// Async topology classes of a queue-bearing episode world (LD-003).
const (
	asyncTopologyLegacyRedisStreams = "legacy_redis_streams"
	asyncTopologyRedisStreams       = "redis_streams"
	asyncTopologyRabbitMQ           = "rabbitmq"
	asyncTopologyKafka              = "kafka"
)

// episodeAsyncTopology classifies what realizes a queue-bearing world's
// queues and refuses a topology with no realizable transport path: a queue
// the deployed world could not carry at all cannot be given any rate.
//
// None of the providers' capacity specs carries a rate: RabbitMQ and Kafka
// capacity are structural (connections, channels, partitions, consumer
// concurrency) and are validated when the world is generated. The rate a
// queue-bearing world can sustain is bounded, for every provider, by its
// serialized consumers' continuation budget, which
// deriveQualificationTrafficDecision computes.
func episodeAsyncTopology(world worldgen.WorldSpec) (string, error) {
	if len(world.Queues) == 0 {
		return "", nil
	}

	if world.AsyncTransport == nil {
		redis := make(map[string]bool, len(world.Datastores))
		for _, resource := range world.Datastores {
			if resource.Kind == "redis" {
				redis[resource.Name] = true
			}
		}
		for _, queue := range world.Queues {
			if !redis[queue.BackingResource] {
				return "", fmt.Errorf(
					"queue %q has no realizable transport: no async transport and backing resource %q is not a redis datastore",
					queue.Name,
					queue.BackingResource,
				)
			}
		}

		return asyncTopologyLegacyRedisStreams, nil
	}

	// The realized/logical queue set equality of an explicit transport is
	// enforced when the world is generated and rendered.
	switch world.AsyncTransport.Provider {
	case "redis_streams":
		return asyncTopologyRedisStreams, nil
	case "rabbitmq":
		return asyncTopologyRabbitMQ, nil
	case "kafka":
		return asyncTopologyKafka, nil
	default:
		return "", fmt.Errorf(
			"async transport provider %q is not supported",
			world.AsyncTransport.Provider,
		)
	}
}

// steadyProfile is the only arrival shape an episode plan realizes: a
// constant-rate plan (trafficprofile LOW/NORMAL/HIGH_SAFE) is a steady
// arrival process, and the generated world's own ramp/bursty/diurnal shapes
// are not one. An episode therefore deploys its world's generator in
// "steady" and records that it did (DB5-009).
const steadyProfile = EpisodeTrafficSteadyProfile

// episodeTrafficWorld returns the world whose traffic is the episode plan's:
// the same world, with its generator asked for a steady arrival process at
// the planned rate. Everything else, including the async-consumer capacity
// the policy below clamps against, is the generated world's own.
func episodeTrafficWorld(
	world worldgen.WorldSpec,
	plannedRPS int,
) worldgen.WorldSpec {
	world.Traffic.Profile = steadyProfile
	world.Traffic.RequestsPerSecond = plannedRPS
	// A steady-rate plan is an integer rate: the world's own fractional
	// load-profile rates are replaced, never kept beside it.
	world.Traffic.RequestsPerSecondMilli = 0
	world.Traffic.BurstPeakRequestsPerSecondMilli = 0
	// A steady arrival process has no burst window; the multiplier stays at
	// its floor so the capacity policy compares the planned rate itself
	// against the world's safe peak.
	world.Traffic.BurstMultiplier = 1

	return world
}

func deriveQualificationTrafficDecision(
	world worldgen.WorldSpec,
) (
	qualificationTrafficDecision,
	error,
) {
	traffic := world.Traffic

	decision := qualificationTrafficDecision{
		RequestedRPS:              traffic.RequestsPerSecond,
		EffectiveRPS:              traffic.RequestsPerSecond,
		RequestedMilliRPS:         traffic.BaseMilliRPS(),
		EffectiveMilliRPS:         traffic.BaseMilliRPS(),
		EffectivePeakMilliRPS:     traffic.PeakMilliRPS(),
		RequestedBurstMultiplier:  traffic.BurstMultiplier,
		EffectiveBurstMultiplier:  traffic.BurstMultiplier,
		BaselineUtilizationTarget: traffic.BaselineUtilizationTarget,
		Reason:                    "requested traffic is within qualification capacity",
	}

	if traffic.Fractional() {
		if traffic.RequestsPerSecond != 0 || traffic.RequestsPerSecondMilli < 1 {
			return qualificationTrafficDecision{},
				fmt.Errorf(
					"qualification traffic must carry exactly one positive rate representation",
				)
		}
	} else if traffic.RequestsPerSecond < 1 {
		return qualificationTrafficDecision{},
			fmt.Errorf(
				"qualification traffic requests_per_second must be > 0",
			)
	}

	if traffic.BurstMultiplier < 1 {
		return qualificationTrafficDecision{},
			fmt.Errorf(
				"qualification traffic burst_multiplier must be >= 1",
			)
	}

	if traffic.BaselineUtilizationTarget <= 0 ||
		traffic.BaselineUtilizationTarget > 1 {
		return qualificationTrafficDecision{},
			fmt.Errorf(
				"qualification traffic baseline utilization must be in (0,1]",
			)
	}

	// Every bounded world is held to the shared request amplification
	// model: serialized consumers see ArrivalMultiplicity records per entry
	// request (never one), and every service's in-flight HTTP work must
	// stay within its admission capacity.
	capacity, err :=
		worldgen.EvaluateWorldExecutionCapacity(
			world,
		)
	if err != nil {
		return qualificationTrafficDecision{},
			fmt.Errorf(
				"qualification execution capacity: %w",
				err,
			)
	}

	if len(world.Queues) > 0 && !capacity.Async.HasQueues {
		return qualificationTrafficDecision{},
			fmt.Errorf(
				"qualification async execution capacity lost queue identity",
			)
	}

	decision.LimitingCause = capacity.LimitingCause
	switch capacity.LimitingCause {
	case worldgen.LimitingCauseAsyncQueue:
		decision.LimitingService = capacity.Async.LimitingService
		decision.LimitingQueue = capacity.Async.LimitingQueue
	case worldgen.LimitingCauseSyncAdmission:
		decision.LimitingService = capacity.SyncLimitingService
	}
	decision.RecordBudgetMilliseconds =
		capacity.Async.RecordBudgetMilliseconds
	decision.ArrivalMultiplicity =
		capacity.Async.ArrivalMultiplicity
	decision.SafePeakRPS =
		capacity.SafePeakRPS
	decision.rawSafePeakRPS =
		capacity.RawSafePeakRPS
	decision.SafePeakMilliRPS =
		capacity.SafePeakMilliRPS

	// Fractional traffic is a Factory-v4 load profile derived from this
	// very capacity: it is admitted exactly or refused, never clamped and
	// then described as the requested rate.
	if traffic.Fractional() {
		if decision.EffectivePeakMilliRPS > capacity.SafePeakMilliRPS || capacity.RawSafePeakRPS < 1 {
			return qualificationTrafficDecision{},
				fmt.Errorf(
					"%w: fractional traffic peaks at %d milli-rps, above the world's safe peak %d milli-rps; it is refused, never clamped",
					worldgen.ErrLoadProfileCapacityNotAdmitted,
					decision.EffectivePeakMilliRPS,
					capacity.SafePeakMilliRPS,
				)
		}
		decision.PredictedUtilization =
			predictedUtilization(capacity, world, decision.EffectiveMilliRPS)

		return decision, nil
	}

	safePeak := capacity.SafePeakRPS

	requestedPeak := int(
		math.Ceil(
			float64(
				traffic.RequestsPerSecond,
			) * traffic.BurstMultiplier,
		),
	)

	if requestedPeak <= safePeak {
		decision.PredictedUtilization =
			predictedUtilization(capacity, world, decision.EffectiveMilliRPS)

		return decision, nil
	}

	effectiveRPS := traffic.RequestsPerSecond

	if effectiveRPS > safePeak {
		effectiveRPS = safePeak
	}

	if effectiveRPS < 1 {
		effectiveRPS = 1
	}

	effectiveBurst := traffic.BurstMultiplier

	maxBurstForEffectiveRPS :=
		float64(safePeak) /
			float64(effectiveRPS)

	if maxBurstForEffectiveRPS < 1 {
		maxBurstForEffectiveRPS = 1
	}

	if effectiveBurst > maxBurstForEffectiveRPS {
		effectiveBurst =
			maxBurstForEffectiveRPS
	}

	decision.EffectiveRPS =
		effectiveRPS
	decision.EffectiveMilliRPS =
		int64(effectiveRPS) * 1000

	decision.EffectiveBurstMultiplier =
		effectiveBurst
	decision.EffectivePeakMilliRPS =
		int64(math.Ceil(float64(effectiveRPS)*effectiveBurst)) * 1000

	decision.Reason = boundedReason("qualification traffic", capacity.LimitingCause)
	decision.PredictedUtilization =
		predictedUtilization(capacity, world, decision.EffectiveMilliRPS)

	return decision, nil
}

// boundedReason is the policy's account of which capacity bounded a rate.
func boundedReason(subject string, cause string) string {
	if cause == worldgen.LimitingCauseSyncAdmission {
		return subject + " bounded by synchronous admission capacity"
	}
	if cause == worldgen.LimitingCauseTraceRetention {
		return subject + " bounded by trace evidence retention capacity"
	}

	return subject + " bounded by serialized async consumer continuation capacity"
}

// predictedUtilization is the most utilized resource at rate: the largest
// serialized-consumer utilization (rate * m_q * s_q / 1000) or service
// in-flight share of its admission capacity (rate * m_s * L_s / 1000 /
// (shed * max_concurrent)). Both are comparable to the baseline target.
func predictedUtilization(
	capacity worldgen.ExecutionCapacityReport,
	world worldgen.WorldSpec,
	rateMilli int64,
) float64 {
	rate := float64(rateMilli) / 1000
	worst := 0.0
	for _, q := range capacity.Async.Queues {
		if u := rate * q.UtilizationPerRPS; u > worst {
			worst = u
		}
	}
	if capacity.SyncAdmissionLimit > 0 && world.Traffic.BaselineUtilizationTarget > 0 {
		// SyncAdmissionLimit = util * shed * max_concurrent of the limiting
		// service; its in-flight share of shed * max_concurrent is
		// rate * perRPS / (SyncAdmissionLimit / util).
		capacityShare := capacity.SyncAdmissionLimit / world.Traffic.BaselineUtilizationTarget
		if u := rate * capacity.SyncInflightPerRPS / capacityShare; u > worst {
			worst = u
		}
	}

	return worst
}
