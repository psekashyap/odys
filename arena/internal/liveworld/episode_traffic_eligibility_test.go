package liveworld

import (
	"bytes"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// LD-003: an episode's planned rate must be bounded by the world's async
// topology, not admitted because generic CPU/memory capacity allowed it.
// Fixtures are semantic topology classes, never seed ids.

// ld003World is a world with one entry service and, when consumer is
// non-empty, one queue consumed by it. heavy gives the consumer five
// serialized synchronous continuations to real 70 ms target services.
// Consumer work is 5 ms, so deterministic healthy record work is
// 5 + (5 * 70) = 355 ms. At baseline utilization 0.35 that is genuinely
// below one executable RPS. Timeout/retry fields remain failure policy,
// not healthy execution duration. light gives it 5 ms and no continuations.
func ld003World(transport *worldgen.AsyncTransportRealization, queue bool, heavy bool) worldgen.WorldSpec {
	world := worldgen.WorldSpec{
		Traffic: worldgen.TrafficConfiguration{
			Profile:                   "ramp",
			BaselineUtilizationTarget: 0.35,
			EntryServices:             []string{"svc-000"},
			RequestsPerSecond:         25,
			BurstMultiplier:           1.75,
		},
		AsyncTransport: transport,
		Services: []worldgen.ServiceSpec{
			{Name: "svc-000", Work: worldgen.WorkloadProfile{CPUMilliseconds: 5}, MaxConcurrent: 64, ShedLoadAbove: 0.85},
			{Name: "svc-001", Work: worldgen.WorkloadProfile{CPUMilliseconds: 5}, MaxConcurrent: 64, ShedLoadAbove: 0.85},
		},
		Datastores: []worldgen.DatastoreResourceSpec{
			{Name: "ds-redis", Kind: "redis", Services: []string{"svc-000", "svc-001"}},
		},
		Edges: []worldgen.EdgeSpec{
			{From: "svc-000", To: "svc-001", Kind: "sync", TimeoutMs: 1000},
		},
	}
	if !queue {
		return world
	}

	world.Queues = []worldgen.QueueSpec{{
		Name: "queue-001", Producer: "svc-000", Consumer: "svc-001", BackingResource: "ds-redis",
	}}
	// As in a generated world, the producer's edge IS the queue: svc-000
	// publishes one record per request instead of calling svc-001. (A queue
	// with no async edge receives nothing at runtime; since generation
	// config v3 the capacity model counts real arrivals, D6-RC-01.)
	world.Edges[0].Kind = "async"
	world.Edges[0].Queue = "queue-001"
	if heavy {
		targets := []string{
			"svc-a",
			"svc-b",
			"svc-c",
			"svc-d",
			"svc-e",
		}

		for _, name := range targets {
			world.Services = append(
				world.Services,
				worldgen.ServiceSpec{
					Name: name,
					Work: worldgen.WorkloadProfile{
						CPUMilliseconds: 70,
					},
					MaxConcurrent: 64,
					ShedLoadAbove: 0.85,
				},
			)
		}

		for _, to := range targets {
			world.Edges = append(
				world.Edges,
				worldgen.EdgeSpec{
					From:       "svc-001",
					To:         to,
					Kind:       "sync",
					TimeoutMs:  1000,
					RetryCount: 1,
					BackoffMs:  10,
				},
			)
		}
	}

	return world
}

func ld003OneRPSWorld(
	transport *worldgen.AsyncTransportRealization,
) worldgen.WorldSpec {
	world := ld003World(transport, true, false)
	for i := range world.Services {
		if world.Services[i].Name == "svc-001" {
			world.Services[i].Work.CPUMilliseconds = 300
		}
	}
	return world
}

func kafkaTransport() *worldgen.AsyncTransportRealization {
	return &worldgen.AsyncTransportRealization{Provider: "kafka", ResourceName: "kafka", Queues: []string{"queue-001"}}
}

func rabbitTransport() *worldgen.AsyncTransportRealization {
	return &worldgen.AsyncTransportRealization{Provider: "rabbitmq", ResourceName: "rabbitmq", Queues: []string{"queue-001"}}
}

func ld003PlanError(world worldgen.WorldSpec, planned int) error {
	_, _, err := applyTrafficPolicyToManifest(
		world,
		k6CExecutionTrafficFixture(),
		planned,
	)
	return err
}

func ld003Plan(t *testing.T, world worldgen.WorldSpec, planned int) qualificationTrafficDecision {
	t.Helper()
	_, decision, err := applyTrafficPolicyToManifest(world, k6CExecutionTrafficFixture(), planned)
	if err != nil {
		t.Fatalf("apply planned=%d: %v", planned, err)
	}

	return decision
}

// Required test 1: a queue-bearing world with no explicit async transport
// (its queues run on the legacy Redis Streams path) whose serialized
// consumer cannot sustain the plan is clamped, not admitted at 10/20 RPS.
func TestLD003QueueWorldWithoutExplicitTransportIsClamped(t *testing.T) {
	t.Parallel()

	world := ld003World(nil, true, true)
	for _, planned := range []int{10, 20} {
		err := ld003PlanError(world, planned)
		if err == nil ||
			!strings.Contains(err.Error(), "below minimum executable qualification traffic 1 rps") {
			t.Fatalf("planned=%d err=%v want subminimum rejection", planned, err)
		}
	}

	// A queue with no realizable transport at all is refused outright.
	unrealizable := ld003World(nil, true, false)
	unrealizable.Datastores = nil
	if _, _, err := applyTrafficPolicyToManifest(unrealizable, k6CExecutionTrafficFixture(), 10); err == nil ||
		!strings.Contains(err.Error(), "no realizable transport") {
		t.Fatalf("err=%v want the unrealizable queue topology refused", err)
	}
}

// Required tests 2 and 3: Kafka- and RabbitMQ-backed topologies are bounded
// by the same serialized-consumer capacity semantics: a heavy consumer
// clamps, a light one keeps the planned rate.
func TestLD003ProviderBackedTopologiesFollowConsumerCapacity(t *testing.T) {
	t.Parallel()

	for name, transport := range map[string]func() *worldgen.AsyncTransportRealization{
		asyncTopologyKafka:    kafkaTransport,
		asyncTopologyRabbitMQ: rabbitTransport,
	} {
		heavyErr := ld003PlanError(ld003World(transport(), true, true), 10)
		if heavyErr == nil ||
			!strings.Contains(heavyErr.Error(), "below minimum executable qualification traffic 1 rps") {
			t.Errorf("%s heavy err=%v want subminimum rejection", name, heavyErr)
		}
		for _, planned := range []int{10, 20} {
			light := ld003Plan(t, ld003World(transport(), true, false), planned)
			if light.EffectiveRPS != planned || light.AsyncTopology != name || light.SafePeakRPS < planned {
				t.Errorf("%s light planned=%d: effective=%d safe peak=%d topology=%q",
					name, planned, light.EffectiveRPS, light.SafePeakRPS, light.AsyncTopology)
			}
		}
	}
}

// Required test 4: an ordinary queue-free world keeps the planned rate.
func TestLD003QueueFreeWorldKeepsHighRates(t *testing.T) {
	t.Parallel()

	for _, planned := range []int{10, 20} {
		d := ld003Plan(t, ld003World(nil, false, false), planned)
		if d.EffectiveRPS != planned || d.AsyncTopology != "" {
			t.Fatalf("planned=%d effective=%d topology=%q", planned, d.EffectiveRPS, d.AsyncTopology)
		}
		if d.Reason != "episode traffic is within the world's capacity" {
			t.Fatalf("reason=%q", d.Reason)
		}
	}
}

// Required test 5: resource capacity alone cannot override async
// incapability. The same services, datastores and edges are admitted at
// 10 RPS without the queue; adding the queue its consumer cannot drain is
// what clamps it, whatever capacity the rest of the world has.
func TestLD003ResourceCapacityCannotOverrideAsyncIncapability(t *testing.T) {
	t.Parallel()

	withoutQueue := ld003World(nil, false, true)
	withQueue := ld003World(nil, true, true)
	for i := range withQueue.Services {
		// Generous work budget on the unrelated entry service changes nothing.
		// The five continuation targets remain at their deterministic 70 ms
		// healthy cost because that work is part of async drain capacity.
		if withQueue.Services[i].Name == "svc-000" {
			withQueue.Services[i].Work.CPUMilliseconds = 1
		}
	}

	if d := ld003Plan(t, withoutQueue, 10); d.EffectiveRPS != 10 {
		t.Fatalf("queue-free control effective=%d want 10", d.EffectiveRPS)
	}
	if err := ld003PlanError(withQueue, 10); err == nil ||
		!strings.Contains(err.Error(), "below minimum executable qualification traffic 1 rps") {
		t.Fatalf("subminimum queue world admitted: %v", err)
	}
}

// Required test 6: safe low rates are not rejected, and qualification of a
// world's own traffic (no plan) keeps its DAY4_FINAL behaviour byte-for-byte.
func TestLD003SafeLowRatesAndQualificationAreUnchanged(t *testing.T) {
	t.Parallel()

	for _, planned := range []int{1, 5} {
		for name, world := range map[string]worldgen.WorldSpec{
			"legacy light": ld003World(nil, true, false),
			"kafka light":  ld003World(kafkaTransport(), true, false),
			"rabbit light": ld003World(rabbitTransport(), true, false),
			"queue-free":   ld003World(nil, false, false),
		} {
			if d := ld003Plan(t, world, planned); d.EffectiveRPS != planned {
				t.Errorf("%s planned=%d effective=%d", name, planned, d.EffectiveRPS)
			}
		}
	}
	if err := ld003PlanError(ld003World(nil, true, true), 1); err == nil ||
		!strings.Contains(err.Error(), "below minimum executable qualification traffic 1 rps") {
		t.Errorf("subminimum legacy world at 1 RPS admitted: %v", err)
	}

	for name, world := range map[string]worldgen.WorldSpec{
		"legacy":   ld003OneRPSWorld(nil),
		"kafka":    ld003OneRPSWorld(kafkaTransport()),
		"rabbitmq": ld003OneRPSWorld(rabbitTransport()),
	} {
		d := ld003Plan(t, world, 1)
		if d.EffectiveRPS != 1 || d.SafePeakRPS != 1 {
			t.Errorf("%s genuine 1-RPS world effective=%d safe=%d",
				name, d.EffectiveRPS, d.SafePeakRPS)
		}
	}

	raw := k6CExecutionTrafficFixture()
	out, d, err := applyTrafficPolicyToManifest(ld003World(nil, true, true), raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, raw) || d.AsyncTopology != "" || d.EffectiveRPS != 25 {
		t.Fatalf("qualification of a transport-less world changed: effective=%d topology=%q", d.EffectiveRPS, d.AsyncTopology)
	}
}
