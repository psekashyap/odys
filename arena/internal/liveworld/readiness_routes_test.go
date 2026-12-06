package liveworld

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

// D6-PCR-03: the first semantic /work probe is a real request that crosses
// the world's call graph and async queues. In G9 it ran as soon as every
// Deployment reported Ready; a consumer's continuation call to the
// just-readied svc-059 failed at transport level, the probe-induced message
// was dead-lettered, and RabbitMQ async qualification then rejected the
// world for the DLQ entry the harness itself had produced.
//
// These tests drive the production readiness path (kubectlWorldChecker
// through boundWorldKubernetesChecker into readiness.WaitWorld) with only
// pre-existing options, so they also run against the old implementation,
// which probes before routes exist.

type d6pcRouteRunner struct {
	mu sync.Mutex

	services []string
	// lateService gets its first ready endpoint at deployment check
	// number routeReadyAt (1-based); never when routeReadyAt is 0.
	lateService  string
	routeReadyAt int

	deploymentChecks int
	routeChecks      int
}

func (r *d6pcRouteRunner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(args) < 2 || args[0] != "get" {
		return kubectlResult{}, fmt.Errorf("unexpected D6-PCR-03 kubectl call: %v", args)
	}

	switch args[1] {
	case "deployments":
		r.deploymentChecks++

		items := make([]string, 0, len(r.services))

		for _, name := range r.services {
			items = append(items, fmt.Sprintf(
				`{"metadata":{"name":%q,"generation":1},"spec":{"replicas":1},`+
					`"status":{"observedGeneration":1,"readyReplicas":1,"updatedReplicas":1,"availableReplicas":1}}`,
				name,
			))
		}

		return kubectlResult{Stdout: []byte(`{"items":[` + strings.Join(items, ",") + `]}`)}, nil

	case "services,endpointslices":
		r.routeChecks++

		var items []string

		for _, name := range r.services {
			items = append(items, fmt.Sprintf(
				`{"kind":"Service","metadata":{"name":%q},"spec":{"type":"ClusterIP","selector":{"app.kubernetes.io/name":%q}}}`,
				name, name,
			))

			ready := name != r.lateService ||
				(r.routeReadyAt > 0 && r.deploymentChecks >= r.routeReadyAt)

			items = append(items, fmt.Sprintf(
				`{"kind":"EndpointSlice","metadata":{"name":"%s-abcde","labels":{"kubernetes.io/service-name":%q}},`+
					`"endpoints":[{"addresses":["10.244.1.82"],"conditions":{"ready":%t}}]}`,
				name, name, ready,
			))
		}

		return kubectlResult{Stdout: []byte(`{"kind":"List","items":[` + strings.Join(items, ",") + `]}`)}, nil
	}

	return kubectlResult{}, fmt.Errorf("unexpected D6-PCR-03 kubectl call: %v", args)
}

// d6pcRouteProber records the deployment-check count at every probe.
type d6pcRouteProber struct {
	runner *d6pcRouteRunner
	probes []int
}

func (p *d6pcRouteProber) Probe(
	_ context.Context,
	_ string,
	_ string,
) error {
	p.runner.mu.Lock()
	defer p.runner.mu.Unlock()

	p.probes = append(p.probes, p.runner.deploymentChecks)

	return nil
}

func d6pcRouteWorld() DeployedWorld {
	return DeployedWorld{
		Namespace:         "arena-ep-d6pcr03",
		EntryServices:     []string{"svc-034"},
		ExpectedWorkloads: []string{"svc-034", "svc-045", "svc-054", "svc-059"},
	}
}

func d6pcWaitRoutes(
	runner *d6pcRouteRunner,
	prober *d6pcRouteProber,
	timeout time.Duration,
) (readiness.Result, error) {
	world := d6pcRouteWorld()

	return readiness.WaitWorld(
		context.Background(),
		boundWorldKubernetesChecker{
			checker: kubectlWorldChecker{runner: runner},
			world:   world,
		},
		prober,
		world.Namespace,
		world.EntryServices,
		readiness.Options{
			Timeout:      timeout,
			PollInterval: 5 * time.Millisecond,
			ProbeTimeout: timeout / 2,
		},
	)
}

// No semantic request may be sent until every expected Service routes to a
// ready endpoint (here svc-059, the G9 continuation target, is last).
func TestD6PCR03NoProbeBeforeAllRoutesReady(t *testing.T) {
	runner := &d6pcRouteRunner{
		services:     d6pcRouteWorld().ExpectedWorkloads,
		lateService:  "svc-059",
		routeReadyAt: 4,
	}
	prober := &d6pcRouteProber{runner: runner}

	result, err := d6pcWaitRoutes(runner, prober, 5*time.Second)
	if err != nil {
		t.Fatalf("readiness with routes settling at check 4 failed: %v", err)
	}

	if !result.KubernetesReady || !result.SemanticReady {
		t.Fatalf("readiness result=%+v want Kubernetes and semantic ready", result)
	}

	if len(prober.probes) == 0 {
		t.Fatal("no semantic probe was sent after routes became ready")
	}

	if first := prober.probes[0]; first < runner.routeReadyAt {
		t.Fatalf("first semantic probe sent at deployment check %d, before svc-059 had a ready endpoint (check %d)",
			first, runner.routeReadyAt)
	}
}

// A Service that never obtains a ready endpoint fails closed with a bounded
// readiness timeout and no semantic request.
func TestD6PCR03ServiceWithoutEndpointFailsClosed(t *testing.T) {
	runner := &d6pcRouteRunner{
		services:    d6pcRouteWorld().ExpectedWorkloads,
		lateService: "svc-059",
	}
	prober := &d6pcRouteProber{runner: runner}

	started := time.Now()

	_, err := d6pcWaitRoutes(runner, prober, 300*time.Millisecond)
	if err == nil {
		t.Fatal("readiness succeeded although svc-059 never had a ready endpoint")
	}

	if !errors.Is(err, readiness.ErrReadinessTimeout) {
		t.Fatalf("error=%v want readiness timeout", err)
	}

	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("readiness failure took %s; want bounded by its 300ms window", elapsed)
	}

	if len(prober.probes) != 0 {
		t.Fatalf("semantic probes=%v sent without a routable svc-059", prober.probes)
	}
}

// A DLQ entry found by async qualification exists before traffic
// activation, so no traffic generator produced it: it is reported as a
// pre-traffic (harness-phase) dead-letter, and still fails.
func TestD6PCR03AsyncQualificationAttributesPreTrafficDLQ(t *testing.T) {
	runner := &r6DBRabbitRunner{
		queueOutputs: [][]byte{
			[]byte("queue-001\t1\t0\t0\nqueue-001.dlq\t0\t1\t0\n"),
		},
	}

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      50 * time.Millisecond,
		pollInterval: time.Millisecond,
	}).Verify(context.Background(), r6DBRabbitPrepared())

	if err == nil {
		t.Fatal("non-zero RabbitMQ DLQ was accepted")
	}

	for _, want := range []string{"pre-traffic dead-letter", "queue queue-001 RabbitMQ DLQ depth=1"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error=%q lacks %q", err, want)
		}
	}
}

// A dead-letter observed while the traffic generator is running is a genuine
// workload failure and is reported exactly as before.
func TestD6PCR03TrafficPhaseDLQUnchanged(t *testing.T) {
	runner := &r6DBRabbitRunner{
		queueOutputs: [][]byte{
			[]byte("queue-001\t1\t0\t0\nqueue-001.dlq\t0\t2\t0\n"),
		},
	}

	err := (kubectlTrafficQualificationVerifier{
		runner:       runner,
		prober:       &r6DBMustNotProbe{},
		sampleCount:  3,
		pollInterval: time.Millisecond,
	}).Verify(context.Background(), r6DBRabbitPrepared())

	const want = "RabbitMQ queue queue-001 failed at sample 1: queue queue-001 RabbitMQ DLQ depth=2"

	if err == nil || err.Error() != want {
		t.Fatalf("traffic-phase DLQ error=%v want exactly %q", err, want)
	}
}
