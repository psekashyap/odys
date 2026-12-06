package liveworld

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

// D6-PCR-03 route-readiness contract and pre-traffic DLQ attribution.

func TestD6PCR03RouteCountingFailsClosed(t *testing.T) {
	runner := &fakeKubectlRunner{
		stdout: []byte(`{"items":[
  {"metadata":{"name":"svc-001","generation":1},"spec":{"replicas":1},
   "status":{"observedGeneration":1,"readyReplicas":1,"updatedReplicas":1,"availableReplicas":1}},
  {"metadata":{"name":"svc-002","generation":1},"spec":{"replicas":1},
   "status":{"observedGeneration":1,"readyReplicas":1,"updatedReplicas":1,"availableReplicas":1}},
  {"metadata":{"name":"svc-003","generation":1},"spec":{"replicas":1},
   "status":{"observedGeneration":1,"readyReplicas":1,"updatedReplicas":1,"availableReplicas":1}},
  {"metadata":{"name":"ds-001","generation":1},"spec":{"replicas":1},
   "status":{"observedGeneration":1,"readyReplicas":1,"updatedReplicas":1,"availableReplicas":1}}
]}`),
		// svc-001 routes; svc-002's only endpoint is terminating; ds-001's
		// readiness is unknown (nil); svc-003 has no Service at all; the
		// ExternalName Service is not a route.
		routes: []byte(`{"items":[
  {"kind":"Service","metadata":{"name":"svc-001"},"spec":{"type":"ClusterIP","selector":{"app":"svc-001"}}},
  {"kind":"Service","metadata":{"name":"svc-002"},"spec":{"type":"ClusterIP","selector":{"app":"svc-002"}}},
  {"kind":"Service","metadata":{"name":"ds-001"},"spec":{"type":"ClusterIP","selector":{"app":"ds-001"}}},
  {"kind":"Service","metadata":{"name":"external"},"spec":{"type":"ExternalName"}},
  {"kind":"EndpointSlice","metadata":{"name":"a","labels":{"kubernetes.io/service-name":"svc-001"}},
   "endpoints":[{"conditions":{"ready":true}}]},
  {"kind":"EndpointSlice","metadata":{"name":"b","labels":{"kubernetes.io/service-name":"svc-002"}},
   "endpoints":[{"conditions":{"ready":true,"terminating":true}}]},
  {"kind":"EndpointSlice","metadata":{"name":"c","labels":{"kubernetes.io/service-name":"ds-001"}},
   "endpoints":[{"conditions":{}}]}
]}`),
	}

	status, err := kubectlWorldChecker{runner: runner}.CheckWorld(
		context.Background(),
		deployedWorldForKubectlTest("svc-001", "svc-002", "svc-003", "ds-001"),
	)
	if err != nil {
		t.Fatalf("CheckWorld: %v", err)
	}

	if !status.RoutesVerified || status.ExpectedRoutes != 4 || status.RoutableRoutes != 1 {
		t.Fatalf("status=%+v want 4 routes with only svc-001 routable", status)
	}

	runner.routes = []byte(`{"items":[{"kind":"Ingress","metadata":{"name":"x"}}]}`)

	if _, err := (kubectlWorldChecker{runner: runner}).CheckWorld(
		context.Background(),
		deployedWorldForKubectlTest("svc-001"),
	); err == nil || !strings.Contains(err.Error(), "unexpected kind") {
		t.Fatalf("unexpected route kind accepted: %v", err)
	}
}

type d6pcStaticChecker struct {
	status readiness.KubernetesStatus
}

func (c d6pcStaticChecker) CheckWorld(context.Context, DeployedWorld) (readiness.KubernetesStatus, error) {
	return c.status, nil
}

func TestD6PCR03CheckerWithoutRouteVerificationFailsClosed(t *testing.T) {
	world := d6pcRouteWorld()

	_, err := boundWorldKubernetesChecker{
		checker: d6pcStaticChecker{status: readiness.KubernetesStatus{
			ExpectedWorkloads: len(world.ExpectedWorkloads),
			ReadyWorkloads:    len(world.ExpectedWorkloads),
		}},
		world: world,
	}.Check(context.Background(), world.Namespace)

	if err == nil || !strings.Contains(err.Error(), "did not verify Service routes") {
		t.Fatalf("error=%v want route-verification refusal", err)
	}
}

func TestD6PCR03ProductionRouteSettle(t *testing.T) {
	options := productionDependencies().ReadinessOptions

	if options.RouteSettle != 3*time.Second || options.RouteSettle < options.PollInterval {
		t.Fatalf("production RouteSettle=%s PollInterval=%s; want 3s spanning several polls", options.RouteSettle, options.PollInterval)
	}
}

func TestD6PCR03PreTrafficDLQIsAttributedForEveryProvider(t *testing.T) {
	rabbit := &r6DBRabbitRunner{
		queueOutputs: [][]byte{[]byte("queue-001\t1\t0\t0\nqueue-001.dlq\t0\t1\t0\n")},
	}

	rabbitErr := (kubectlAsyncQualificationVerifier{
		runner: rabbit, timeout: 50 * time.Millisecond, pollInterval: time.Millisecond,
	}).Verify(context.Background(), r6DBRabbitPrepared())

	queues := cp9Queues()
	kafka := &cp9KafkaRunner{world: func(int) cp9KafkaWorld {
		world := cp9HealthyWorld(queues)
		world.topics = append(world.topics, queues[1].queue+".dlq")

		return world
	}}

	kafkaErr := cp9Verifier(kafka, 5*time.Second).Verify(context.Background(), cp9Prepared(queues))

	for name, err := range map[string]error{"rabbitmq": rabbitErr, "kafka": kafkaErr} {
		if !errors.Is(err, ErrPreTrafficDeadLetter) || !errors.Is(err, errDeadLetterObserved) {
			t.Fatalf("%s pre-traffic DLQ error=%v is not attributed to the harness phase", name, err)
		}
	}
}

func TestD6PCR03TrafficPhaseDLQIsNotPreTraffic(t *testing.T) {
	runner := &r6DBRabbitRunner{
		queueOutputs: [][]byte{[]byte("queue-001\t1\t0\t0\nqueue-001.dlq\t0\t2\t0\n")},
	}

	err := (kubectlTrafficQualificationVerifier{
		runner: runner, prober: &r6DBMustNotProbe{}, sampleCount: 3, pollInterval: time.Millisecond,
	}).Verify(context.Background(), r6DBRabbitPrepared())

	if !errors.Is(err, errDeadLetterObserved) || errors.Is(err, ErrPreTrafficDeadLetter) {
		t.Fatalf("traffic-phase DLQ error=%v must be a workload DLQ, not a pre-traffic one", err)
	}
}
