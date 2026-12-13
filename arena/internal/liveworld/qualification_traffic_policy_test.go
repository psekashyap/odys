package liveworld

import (
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestB09K6CQualificationTrafficBoundsHeavyAsyncConsumer(
	t *testing.T,
) {
	t.Parallel()

	world := worldgen.WorldSpec{
		Traffic: worldgen.TrafficConfiguration{
			BaselineUtilizationTarget: 0.35,
			EntryServices:             []string{"svc-002"},
			RequestsPerSecond:         25,
			BurstMultiplier:           1.75,
		},
		Services: []worldgen.ServiceSpec{
			{
				Name: "svc-002",
				Work: worldgen.WorkloadProfile{
					CPUMilliseconds: 1,
				},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
			{
				Name: "svc-017",
				Work: worldgen.WorkloadProfile{
					CPUMilliseconds: 3,
				},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
			{
				Name: "svc-019",
				Work: worldgen.WorkloadProfile{
					CPUMilliseconds: 70,
				},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
			{
				Name: "svc-004",
				Work: worldgen.WorkloadProfile{
					CPUMilliseconds: 70,
				},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
			{
				Name: "svc-021",
				Work: worldgen.WorkloadProfile{
					CPUMilliseconds: 70,
				},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
			{
				Name: "svc-018",
				Work: worldgen.WorkloadProfile{
					CPUMilliseconds: 70,
				},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
			{
				Name: "svc-012",
				Work: worldgen.WorkloadProfile{
					CPUMilliseconds: 70,
				},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
		},
		Queues: []worldgen.QueueSpec{
			{
				Name:     "queue-003",
				Producer: "svc-002",
				Consumer: "svc-017",
			},
		},
		// The producer is the entry and its edge IS the queue: one record
		// per entry request (the capacity model counts real arrivals).
		Edges: []worldgen.EdgeSpec{
			{
				From:  "svc-002",
				To:    "svc-017",
				Kind:  "async",
				Queue: "queue-003",
			},
			{
				From:       "svc-017",
				To:         "svc-019",
				Kind:       "sync",
				TimeoutMs:  1000,
				RetryCount: 1,
				BackoffMs:  10,
			},
			{
				From:       "svc-017",
				To:         "svc-004",
				Kind:       "sync",
				TimeoutMs:  1000,
				RetryCount: 1,
				BackoffMs:  10,
			},
			{
				From:       "svc-017",
				To:         "svc-021",
				Kind:       "sync",
				TimeoutMs:  1000,
				RetryCount: 1,
				BackoffMs:  10,
			},
			{
				From:       "svc-017",
				To:         "svc-018",
				Kind:       "sync",
				TimeoutMs:  1000,
				RetryCount: 1,
				BackoffMs:  10,
			},
			{
				From:       "svc-017",
				To:         "svc-012",
				Kind:       "sync",
				TimeoutMs:  1000,
				RetryCount: 1,
				BackoffMs:  10,
			},
		},
	}

	originalTraffic := world.Traffic

	decision, err :=
		deriveQualificationTrafficDecision(
			world,
		)

	if err != nil {
		t.Fatalf(
			"derive qualification traffic decision: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		world.Traffic,
		originalTraffic,
	) {
		t.Fatalf(
			"source WorldTemplate traffic mutated: got=%#v want=%#v",
			world.Traffic,
			originalTraffic,
		)
	}

	if decision.RequestedRPS != 25 {
		t.Fatalf(
			"requested RPS=%d want=25",
			decision.RequestedRPS,
		)
	}

	if decision.EffectiveRPS != 1 {
		t.Fatalf(
			"effective RPS=%d want=1",
			decision.EffectiveRPS,
		)
	}

	if decision.EffectiveBurstMultiplier != 1 {
		t.Fatalf(
			"effective burst=%v want=1",
			decision.EffectiveBurstMultiplier,
		)
	}

	if decision.LimitingQueue != "queue-003" {
		t.Fatalf(
			"limiting queue=%q want queue-003",
			decision.LimitingQueue,
		)
	}

	if decision.LimitingService != "svc-017" {
		t.Fatalf(
			"limiting service=%q want svc-017",
			decision.LimitingService,
		)
	}

	// Legacy Redis Streams record 2 + consumer work 3 + five sync
	// continuations of (hop 2 + target 70) = 365 ms.
	if decision.RecordBudgetMilliseconds != 365 {
		t.Fatalf(
			"record budget=%d want=365",
			decision.RecordBudgetMilliseconds,
		)
	}

	if decision.SafePeakRPS != 1 {
		t.Fatalf(
			"safe peak RPS=%d want=1",
			decision.SafePeakRPS,
		)
	}
}

func TestB09K6CQualificationTrafficLeavesSafeWorldUnchanged(
	t *testing.T,
) {
	t.Parallel()

	world := worldgen.WorldSpec{
		Traffic: worldgen.TrafficConfiguration{
			BaselineUtilizationTarget: 0.35,
			EntryServices:             []string{"svc-017"},
			RequestsPerSecond:         25,
			BurstMultiplier:           1.75,
		},
		Services: []worldgen.ServiceSpec{
			{
				Name:          "svc-017",
				Work:          worldgen.WorkloadProfile{CPUMilliseconds: 1},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
			{
				Name: "svc-020",
				Work: worldgen.WorkloadProfile{
					CPUMilliseconds: 2,
				},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
		},
		Queues: []worldgen.QueueSpec{
			{
				Name:     "queue-004",
				Producer: "svc-017",
				Consumer: "svc-020",
			},
		},
		Edges: []worldgen.EdgeSpec{
			{From: "svc-017", To: "svc-020", Kind: "async", Queue: "queue-004"},
		},
	}

	decision, err :=
		deriveQualificationTrafficDecision(
			world,
		)

	if err != nil {
		t.Fatalf(
			"derive qualification traffic decision: %v",
			err,
		)
	}

	if decision.EffectiveRPS != 25 {
		t.Fatalf(
			"effective RPS=%d want=25",
			decision.EffectiveRPS,
		)
	}

	if decision.EffectiveBurstMultiplier != 1.75 {
		t.Fatalf(
			"effective burst=%v want=1.75",
			decision.EffectiveBurstMultiplier,
		)
	}

	if decision.Reason !=
		"requested traffic is within qualification capacity" {
		t.Fatalf(
			"reason=%q",
			decision.Reason,
		)
	}
}
