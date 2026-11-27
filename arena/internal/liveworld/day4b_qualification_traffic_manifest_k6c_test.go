package liveworld

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
	"gopkg.in/yaml.v3"
)

func k6CExecutionTrafficFixture() []byte {
	return []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: arena-traffic-config
  namespace: arena-k6c-test
data:
  traffic.json: |
    {"profile":"ramp","baseline_utilization_target":0.35,"entry_services":["svc-000"],"requests_per_second":25,"burst_multiplier":1.75}
`)
}

func k6CHeavyAsyncTrafficWorld() worldgen.WorldSpec {
	return worldgen.WorldSpec{
		Traffic: worldgen.TrafficConfiguration{
			Profile:                   "ramp",
			BaselineUtilizationTarget: 0.35,
			EntryServices:             []string{"svc-000"},
			RequestsPerSecond:         25,
			BurstMultiplier:           1.75,
		},
		AsyncTransport: &worldgen.AsyncTransportRealization{
			Provider: "kafka",
		},
		Services: []worldgen.ServiceSpec{
			{
				Name: "svc-000",
				Work: worldgen.WorkloadProfile{
					CPUMilliseconds: 1,
				},
				MaxConcurrent: 64,
				ShedLoadAbove: 0.85,
			},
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
		// The entry reaches the producer, and the producer's edge IS the
		// queue, as in a generated world: queue-003 receives one record per
		// entry request (a queue with no async edge receives nothing at
		// runtime; since generation config v3 capacity counts real
		// arrivals, D6-RC-01).
		Edges: []worldgen.EdgeSpec{
			{
				From:       "svc-000",
				To:         "svc-002",
				Kind:       "sync",
				TimeoutMs:  1000,
				RetryCount: 1,
				BackoffMs:  10,
			},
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
}

func decodeK6CExecutionTraffic(
	t *testing.T,
	raw []byte,
) worldgen.TrafficConfiguration {
	t.Helper()

	var document yaml.Node

	if err := yaml.Unmarshal(
		raw,
		&document,
	); err != nil {
		t.Fatalf(
			"decode execution manifest: %v",
			err,
		)
	}

	root := yamlDocumentRoot(
		&document,
	)

	data := yamlMappingValue(
		root,
		"data",
	)

	if data == nil {
		t.Fatal(
			"execution traffic ConfigMap has no data",
		)
	}

	trafficNode := yamlMappingValue(
		data,
		"traffic.json",
	)

	if trafficNode == nil {
		t.Fatal(
			"execution traffic.json missing",
		)
	}

	var config worldgen.TrafficConfiguration

	if err := json.Unmarshal(
		[]byte(trafficNode.Value),
		&config,
	); err != nil {
		t.Fatalf(
			"decode execution traffic.json: %v",
			err,
		)
	}

	return config
}

func TestB09K6CQualificationTrafficManifestPreservesDay4ABytes(
	t *testing.T,
) {
	t.Parallel()

	raw := k6CExecutionTrafficFixture()

	world := k6CHeavyAsyncTrafficWorld()

	// Historical Day4A representation has no explicit
	// async transport realization.
	world.AsyncTransport = nil

	got, _, err :=
		applyQualificationTrafficPolicyToManifest(
			world,
			raw,
		)

	if err != nil {
		t.Fatalf(
			"apply historical traffic policy: %v",
			err,
		)
	}

	if !bytes.Equal(
		got,
		raw,
	) {
		t.Fatal(
			"historical Day4A traffic manifest bytes changed",
		)
	}
}

func TestB09K6CQualificationTrafficManifestCapsOnlyExecutionCopy(
	t *testing.T,
) {
	t.Parallel()

	raw := k6CExecutionTrafficFixture()

	world := k6CHeavyAsyncTrafficWorld()

	sourceBefore := world.Traffic

	got, decision, err :=
		applyQualificationTrafficPolicyToManifest(
			world,
			raw,
		)

	if err != nil {
		t.Fatalf(
			"apply Day4B qualification traffic policy: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		world.Traffic,
		sourceBefore,
	) {
		t.Fatalf(
			"source WorldTemplate traffic mutated: got=%#v want=%#v",
			world.Traffic,
			sourceBefore,
		)
	}

	if bytes.Equal(
		got,
		raw,
	) {
		t.Fatal(
			"heavy Day4B execution manifest was not bounded",
		)
	}

	effective :=
		decodeK6CExecutionTraffic(
			t,
			got,
		)

	if effective.RequestsPerSecond != 1 {
		t.Fatalf(
			"effective execution RPS=%d want=1",
			effective.RequestsPerSecond,
		)
	}

	if effective.BurstMultiplier != 1 {
		t.Fatalf(
			"effective execution burst=%v want=1",
			effective.BurstMultiplier,
		)
	}

	if effective.BaselineUtilizationTarget != 0.35 {
		t.Fatalf(
			"baseline target=%v want=0.35",
			effective.BaselineUtilizationTarget,
		)
	}

	if !reflect.DeepEqual(
		effective.EntryServices,
		[]string{"svc-000"},
	) {
		t.Fatalf(
			"entry services=%v want=[svc-000]",
			effective.EntryServices,
		)
	}

	if decision.RequestedRPS != 25 ||
		decision.EffectiveRPS != 1 {
		t.Fatalf(
			"traffic decision requested=%d effective=%d want 25/1",
			decision.RequestedRPS,
			decision.EffectiveRPS,
		)
	}

	if decision.LimitingQueue != "queue-003" ||
		decision.LimitingService != "svc-017" {
		t.Fatalf(
			"limiter=%s/%s want queue-003/svc-017",
			decision.LimitingQueue,
			decision.LimitingService,
		)
	}
}
