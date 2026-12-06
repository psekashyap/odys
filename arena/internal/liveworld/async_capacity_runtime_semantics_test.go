package liveworld

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// D6 regression contract:
//
// Timeout, retry count and retry backoff are failure ceilings.
// They are not mandatory healthy execution duration.
//
// Reuse the established LD-003 traffic topology so the execution manifest
// and WorldTemplate traffic remain identical. Add exactly one ordinary
// generated-style synchronous continuation from the queue consumer.

func d6AsyncHealthyCapacityWorld() worldgen.WorldSpec {
	world := ld003World(nil, true, false)

	world.Services = append(
		world.Services,
		worldgen.ServiceSpec{
			Name: "svc-002",
			Work: worldgen.WorkloadProfile{
				CPUMilliseconds: 5,
			},
			MaxConcurrent: 64,
			ShedLoadAbove: 0.85,
		},
	)

	world.Edges = append(
		world.Edges,
		worldgen.EdgeSpec{
			From:         "svc-001",
			To:           "svc-002",
			Kind:         "sync",
			TimeoutMs:    1000,
			RetryCount:   1,
			BackoffMs:    10,
			Parallel:     false,
			Required:     true,
			PayloadBytes: 128,
		},
	)

	return world
}

func d6AsyncDecision(
	world worldgen.WorldSpec,
	planned int,
) (
	qualificationTrafficDecision,
	error,
) {
	_, decision, err :=
		applyTrafficPolicyToManifest(
			world,
			k6CExecutionTrafficFixture(),
			planned,
		)

	return decision, err
}

func TestD6AsyncHealthyCapacityGeneratedTimeoutCeilingDoesNotMakeOneRPSImpossible(
	t *testing.T,
) {
	world := d6AsyncHealthyCapacityWorld()

	decision, err := d6AsyncDecision(
		world,
		1,
	)

	if err != nil {
		t.Fatalf(
			"D6_SEMANTIC_RED generated healthy continuation rejected: %v",
			err,
		)
	}

	if decision.SafePeakRPS < 1 {
		t.Fatalf(
			"D6_SEMANTIC_RED generated healthy continuation safe peak=%d want >=1",
			decision.SafePeakRPS,
		)
	}
}

func TestD6AsyncHealthyCapacityTimeoutCeilingDoesNotChangeHealthyRate(
	t *testing.T,
) {
	shortCeiling := d6AsyncHealthyCapacityWorld()
	longCeiling := d6AsyncHealthyCapacityWorld()

	shortCeiling.Edges[len(shortCeiling.Edges)-1].TimeoutMs = 50
	longCeiling.Edges[len(longCeiling.Edges)-1].TimeoutMs = 1000

	shortDecision, shortErr :=
		d6AsyncDecision(
			shortCeiling,
			1,
		)

	longDecision, longErr :=
		d6AsyncDecision(
			longCeiling,
			1,
		)

	if shortErr != nil || longErr != nil {
		t.Fatalf(
			"D6_SEMANTIC_RED timeout ceiling changed executability: short_err=%v long_err=%v",
			shortErr,
			longErr,
		)
	}

	if shortDecision.SafePeakRPS !=
		longDecision.SafePeakRPS {

		t.Fatalf(
			"D6_SEMANTIC_RED healthy capacity changed with timeout ceiling: short=%d long=%d",
			shortDecision.SafePeakRPS,
			longDecision.SafePeakRPS,
		)
	}
}

func TestD6AsyncHealthyCapacityFailureRetryPolicyDoesNotChangeHealthyRate(
	t *testing.T,
) {
	noRetry := d6AsyncHealthyCapacityWorld()
	withRetries := d6AsyncHealthyCapacityWorld()

	noRetryEdge :=
		&noRetry.Edges[len(noRetry.Edges)-1]

	noRetryEdge.TimeoutMs = 50
	noRetryEdge.RetryCount = 0
	noRetryEdge.BackoffMs = 0

	withRetryEdge :=
		&withRetries.Edges[len(withRetries.Edges)-1]

	withRetryEdge.TimeoutMs = 50
	withRetryEdge.RetryCount = 3
	withRetryEdge.BackoffMs = 25

	noRetryDecision, noRetryErr :=
		d6AsyncDecision(
			noRetry,
			1,
		)

	withRetriesDecision, withRetriesErr :=
		d6AsyncDecision(
			withRetries,
			1,
		)

	if noRetryErr != nil ||
		withRetriesErr != nil {

		t.Fatalf(
			"D6_SEMANTIC_RED retry policy changed executability: no_retry_err=%v retries_err=%v",
			noRetryErr,
			withRetriesErr,
		)
	}

	if noRetryDecision.SafePeakRPS !=
		withRetriesDecision.SafePeakRPS {

		t.Fatalf(
			"D6_SEMANTIC_RED healthy capacity changed with retry policy: no_retry=%d retries=%d",
			noRetryDecision.SafePeakRPS,
			withRetriesDecision.SafePeakRPS,
		)
	}
}

func TestD6AsyncCapacityStillRejectsGenuinelySubminimumConsumerWork(
	t *testing.T,
) {
	world := ld003World(nil, true, false)

	// Remove synchronous continuation cost entirely: keep only the
	// producer's async edge that realizes queue-001 (removing it would
	// remove the queue's arrivals, not its continuation cost).
	// The consumer's own deterministic work alone is deliberately
	// too expensive to sustain one record per second at utilization 0.35.
	world.Edges = world.Edges[:1]

	for i := range world.Services {
		if world.Services[i].Name == "svc-001" {
			world.Services[i].Work.CPUMilliseconds = 400
		}
	}

	_, err := d6AsyncDecision(
		world,
		1,
	)

	if err == nil {
		t.Fatal(
			"genuinely subminimum consumer work was admitted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"below minimum executable qualification traffic 1 rps",
	) {
		t.Fatalf(
			"wrong genuine-subminimum rejection: %v",
			err,
		)
	}
}

// D6 datastore-budget regression contract:
//
// Queue consumer capacity must include deterministic datastore occupancy that
// Server.Continue actually executes. The frozen generated runtime contract is:
//
//   postgres: query 1 ms + update 0 ms
//   redis:    GET 1 ms + healthy miss penalty 2 ms
//   minio:    SET 1 ms + GET 1 ms
//
// Since generation config v3 the documented runtime overhead is added
// (worldgen/runtime_overhead.go; legacy Redis Streams here): 2 ms per
// consumed record, 2 ms per sync hop, and +54 ms per MinIO execution
// (D6-RC-03). queue-001 receives one record per entry request (its
// producer is the entry service), so arrival multiplicity is 1.
//
// CacheAside capacity uses the worst healthy branch: Redis miss plus the
// existing synchronous origin path. Fault-injected datastore latency is not
// part of healthy qualification capacity.

func d6SetServiceDatastore(
	t *testing.T,
	world *worldgen.WorldSpec,
	serviceName string,
	ref string,
) {
	t.Helper()

	for i := range world.Services {
		if world.Services[i].Name != serviceName {
			continue
		}

		world.Services[i].Datastores =
			[]string{ref}

		return
	}

	t.Fatalf(
		"D6_DATASTORE_RED service %q is missing",
		serviceName,
	)
}

func TestD6AsyncCapacityIncludesConsumerPostgresDatastoreCost(
	t *testing.T,
) {
	world := d6AsyncHealthyCapacityWorld()

	world.Datastores = append(
		world.Datastores,
		worldgen.DatastoreResourceSpec{
			Name:     "ds-d6-pg",
			Kind:     "postgres",
			Services: []string{"svc-001"},
		},
	)

	d6SetServiceDatastore(
		t,
		&world,
		"svc-001",
		"ds-d6-pg",
	)

	decision, err := d6AsyncDecision(
		world,
		1,
	)
	if err != nil {
		t.Fatalf(
			"D6_DATASTORE_RED postgres datastore made healthy world ineligible: %v",
			err,
		)
	}

	// record 2 + consumer work 5 + postgres 1 + hop 2 + target work 5
	// = 15 ms. floor(1000 * 0.35 / 15) = 23 RPS.
	if decision.SafePeakRPS != 23 {
		t.Fatalf(
			"D6_DATASTORE_RED postgres safe peak=%d want 23",
			decision.SafePeakRPS,
		)
	}
}

func TestD6AsyncCapacityIncludesSyncTargetMinIODatastoreCost(
	t *testing.T,
) {
	world := d6AsyncHealthyCapacityWorld()

	world.Datastores = append(
		world.Datastores,
		worldgen.DatastoreResourceSpec{
			Name:     "ds-d6-minio",
			Kind:     "minio",
			Services: []string{"svc-002"},
		},
	)

	d6SetServiceDatastore(
		t,
		&world,
		"svc-002",
		"ds-d6-minio",
	)

	decision, err := d6AsyncDecision(
		world,
		1,
	)
	if err != nil {
		t.Fatalf(
			"D6_DATASTORE_RED minio datastore made healthy world ineligible: %v",
			err,
		)
	}

	// record 2 + consumer work 5 + hop 2 + target work 5
	// + minio SET/GET 2 + MinIO overhead 54 = 70 ms.
	// floor(1000 * 0.35 / 70) = 5 RPS.
	if decision.SafePeakRPS != 5 {
		t.Fatalf(
			"D6_DATASTORE_RED minio safe peak=%d want 5",
			decision.SafePeakRPS,
		)
	}
}

func TestD6AsyncCapacityCacheAsideUsesWorstHealthyMissBranch(
	t *testing.T,
) {
	world := d6AsyncHealthyCapacityWorld()

	d6SetServiceDatastore(
		t,
		&world,
		"svc-001",
		"ds-redis",
	)

	world.MotifInstances = append(
		world.MotifInstances,
		worldgen.MotifInstance{
			ID:        "motif-d6-cache",
			Kind:      "CacheAside",
			Actors:    []string{"svc-001", "svc-002"},
			Resources: []string{"ds-redis"},
		},
	)

	decision, err := d6AsyncDecision(
		world,
		1,
	)
	if err != nil {
		t.Fatalf(
			"D6_DATASTORE_RED cache-aside healthy world ineligible: %v",
			err,
		)
	}

	// Worst healthy cache branch:
	// record 2 + consumer work 5 + Redis GET 1 + miss penalty 2
	// + hop 2 + origin work 5 = 17 ms. floor(1000 * 0.35 / 17) = 20 RPS.
	if decision.SafePeakRPS != 20 {
		t.Fatalf(
			"D6_DATASTORE_RED cache-aside safe peak=%d want 20",
			decision.SafePeakRPS,
		)
	}
}
