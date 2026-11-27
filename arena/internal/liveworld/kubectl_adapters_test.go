package liveworld

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

var (
	errKubectlRunner = errors.New(
		"kubectl runner failure",
	)

	errPortForward = errors.New(
		"port-forward failure",
	)
)

type fakeKubectlRunner struct {
	stdout []byte
	stderr []byte
	err    error

	// routes answers the Service route query (D6-PCR-03); an empty
	// list by default.
	routes []byte

	calls [][]string
}

func (f *fakeKubectlRunner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	f.calls = append(
		f.calls,
		append(
			[]string(nil),
			args...,
		),
	)

	if len(args) > 1 &&
		args[1] == "services,endpointslices" &&
		f.err == nil {
		routes := f.routes
		if len(routes) == 0 {
			routes = []byte(`{"items":[]}`)
		}

		return kubectlResult{Stdout: append([]byte(nil), routes...)}, nil
	}

	return kubectlResult{
		Stdout: append(
			[]byte(nil),
			f.stdout...,
		),
		Stderr: append(
			[]byte(nil),
			f.stderr...,
		),
	}, f.err
}

func deployedWorldForKubectlTest(
	workloads ...string,
) DeployedWorld {
	return DeployedWorld{
		Namespace:     "arena-kubectl",
		EntryServices: []string{"svc-001"},

		ExpectedWorkloads: append(
			[]string(nil),
			workloads...,
		),
	}
}

func TestGate07KubectlCheckerUsesExactNamespaceAndDeploymentQuery(
	t *testing.T,
) {
	runner := &fakeKubectlRunner{
		stdout: []byte(`
{
  "items": [
    {
      "metadata": {
        "name": "svc-001",
        "generation": 1
      },
      "spec": {
        "replicas": 1
      },
      "status": {
        "observedGeneration": 1,
        "readyReplicas": 1,
        "updatedReplicas": 1,
        "availableReplicas": 1
      }
    }
  ]
}
`),
		routes: []byte(`{"items":[
  {"kind":"Service","metadata":{"name":"svc-001"},"spec":{"type":"ClusterIP","selector":{"app.kubernetes.io/name":"svc-001"}}},
  {"kind":"EndpointSlice","metadata":{"name":"svc-001-x7k2p","labels":{"kubernetes.io/service-name":"svc-001"}},
   "endpoints":[{"addresses":["10.244.1.9"],"conditions":{"ready":true}}]}
]}`),
	}

	checker := kubectlWorldChecker{
		runner: runner,
	}

	status, err := checker.CheckWorld(
		context.Background(),
		deployedWorldForKubectlTest(
			"svc-001",
		),
	)
	if err != nil {
		t.Fatalf(
			"CheckWorld: %v",
			err,
		)
	}

	wantArgs := []string{
		"get",
		"deployments",
		"--namespace",
		"arena-kubectl",
		"--output",
		"json",
	}

	// D6-PCR-03: the deployment query, then exactly one Service route
	// query in the same namespace.
	wantRouteArgs := []string{
		"get",
		"services,endpointslices",
		"--namespace",
		"arena-kubectl",
		"--output",
		"json",
	}

	if len(runner.calls) != 2 {
		t.Fatalf(
			"kubectl calls=%d want 2",
			len(runner.calls),
		)
	}

	if !reflect.DeepEqual(
		runner.calls[0],
		wantArgs,
	) {
		t.Fatalf(
			"kubectl args=%v want exact %v",
			runner.calls[0],
			wantArgs,
		)
	}

	if !reflect.DeepEqual(
		runner.calls[1],
		wantRouteArgs,
	) {
		t.Fatalf(
			"kubectl route args=%v want exact %v",
			runner.calls[1],
			wantRouteArgs,
		)
	}

	if status != (readiness.KubernetesStatus{
		ExpectedWorkloads: 1,
		ReadyWorkloads:    1,
		FailedWorkloads:   0,
		RoutesVerified:    true,
		ExpectedRoutes:    1,
		RoutableRoutes:    1,
	}) {
		t.Fatalf(
			"status=%+v",
			status,
		)
	}
}

func TestGate07KubectlCheckerMissingExpectedDeploymentCannotDisappearFromDenominator(
	t *testing.T,
) {
	runner := &fakeKubectlRunner{
		stdout: []byte(`
{
  "items": [
    {
      "metadata": {
        "name": "svc-001",
        "generation": 3
      },
      "spec": {
        "replicas": 1
      },
      "status": {
        "observedGeneration": 3,
        "readyReplicas": 1,
        "updatedReplicas": 1,
        "availableReplicas": 1
      }
    },
    {
      "metadata": {
        "name": "redis",
        "generation": 1
      },
      "spec": {
        "replicas": 1
      },
      "status": {
        "observedGeneration": 1,
        "readyReplicas": 1,
        "updatedReplicas": 1,
        "availableReplicas": 1
      }
    }
  ]
}
`),
	}

	checker := kubectlWorldChecker{
		runner: runner,
	}

	status, err := checker.CheckWorld(
		context.Background(),
		deployedWorldForKubectlTest(
			"svc-001",
			"redis",
			"postgres",
		),
	)
	if err != nil {
		t.Fatalf(
			"CheckWorld: %v",
			err,
		)
	}

	if status.ExpectedWorkloads != 3 {
		t.Fatalf(
			"expected denominator=%d want 3",
			status.ExpectedWorkloads,
		)
	}

	if status.ReadyWorkloads != 2 {
		t.Fatalf(
			"ready=%d want 2",
			status.ReadyWorkloads,
		)
	}

	if status.FailedWorkloads != 1 {
		t.Fatalf(
			"missing expected workload failures=%d want 1",
			status.FailedWorkloads,
		)
	}
}

func TestGate07KubectlCheckerIgnoresUnrelatedExtraDeployments(
	t *testing.T,
) {
	runner := &fakeKubectlRunner{
		stdout: []byte(`
{
  "items": [
    {
      "metadata": {
        "name": "svc-001",
        "generation": 1
      },
      "spec": {
        "replicas": 1
      },
      "status": {
        "observedGeneration": 1,
        "readyReplicas": 1,
        "updatedReplicas": 1,
        "availableReplicas": 1
      }
    },
    {
      "metadata": {
        "name": "not-part-of-world",
        "generation": 1
      },
      "spec": {
        "replicas": 1
      },
      "status": {
        "observedGeneration": 1,
        "readyReplicas": 1,
        "updatedReplicas": 1,
        "availableReplicas": 1
      }
    }
  ]
}
`),
	}

	checker := kubectlWorldChecker{
		runner: runner,
	}

	status, err := checker.CheckWorld(
		context.Background(),
		deployedWorldForKubectlTest(
			"svc-001",
		),
	)
	if err != nil {
		t.Fatalf(
			"CheckWorld: %v",
			err,
		)
	}

	if status.ExpectedWorkloads != 1 ||
		status.ReadyWorkloads != 1 ||
		status.FailedWorkloads != 0 {
		t.Fatalf(
			"extra deployment changed world denominator/status: %+v",
			status,
		)
	}
}

func TestGate07KubectlCheckerRequiresObservedUpdatedAvailableAndReadyReplicas(
	t *testing.T,
) {
	tests := []struct {
		name   string
		status string
	}{
		{
			name: "stale observed generation",
			status: `
"observedGeneration": 4,
"readyReplicas": 1,
"updatedReplicas": 1,
"availableReplicas": 1
`,
		},
		{
			name: "not ready",
			status: `
"observedGeneration": 5,
"readyReplicas": 0,
"updatedReplicas": 1,
"availableReplicas": 1
`,
		},
		{
			name: "old replica still serving",
			status: `
"observedGeneration": 5,
"readyReplicas": 1,
"updatedReplicas": 0,
"availableReplicas": 1
`,
		},
		{
			name: "not available",
			status: `
"observedGeneration": 5,
"readyReplicas": 1,
"updatedReplicas": 1,
"availableReplicas": 0
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeKubectlRunner{
				stdout: []byte(`
{
  "items": [
    {
      "metadata": {
        "name": "svc-001",
        "generation": 5
      },
      "spec": {
        "replicas": 1
      },
      "status": {
` + tc.status + `
      }
    }
  ]
}
`),
			}

			checker := kubectlWorldChecker{
				runner: runner,
			}

			status, err := checker.CheckWorld(
				context.Background(),
				deployedWorldForKubectlTest(
					"svc-001",
				),
			)
			if err != nil {
				t.Fatalf(
					"CheckWorld: %v",
					err,
				)
			}

			if status.ReadyWorkloads != 0 {
				t.Fatalf(
					"not-fully-converged deployment reported ready: %+v",
					status,
				)
			}
		})
	}
}

func TestGate07KubectlCheckerCountsExplicitReplicaFailure(
	t *testing.T,
) {
	runner := &fakeKubectlRunner{
		stdout: []byte(`
{
  "items": [
    {
      "metadata": {
        "name": "svc-001",
        "generation": 2
      },
      "spec": {
        "replicas": 1
      },
      "status": {
        "observedGeneration": 2,
        "readyReplicas": 0,
        "updatedReplicas": 0,
        "availableReplicas": 0,
        "conditions": [
          {
            "type": "ReplicaFailure",
            "status": "True"
          }
        ]
      }
    }
  ]
}
`),
	}

	checker := kubectlWorldChecker{
		runner: runner,
	}

	status, err := checker.CheckWorld(
		context.Background(),
		deployedWorldForKubectlTest(
			"svc-001",
		),
	)
	if err != nil {
		t.Fatalf(
			"CheckWorld: %v",
			err,
		)
	}

	if status.ReadyWorkloads != 0 {
		t.Fatalf(
			"ReplicaFailure deployment reported ready: %+v",
			status,
		)
	}

	if status.FailedWorkloads != 1 {
		t.Fatalf(
			"ReplicaFailure count=%d want 1",
			status.FailedWorkloads,
		)
	}
}

func TestGate07KubectlCheckerRejectsMalformedKubernetesJSON(
	t *testing.T,
) {
	runner := &fakeKubectlRunner{
		stdout: []byte(
			`{"items":[`,
		),
	}

	checker := kubectlWorldChecker{
		runner: runner,
	}

	_, err := checker.CheckWorld(
		context.Background(),
		deployedWorldForKubectlTest(
			"svc-001",
		),
	)

	if err == nil {
		t.Fatal(
			"malformed Kubernetes JSON unexpectedly accepted",
		)
	}
}

func TestGate07KubectlCheckerPropagatesKubectlFailureWithoutLeakingStderr(
	t *testing.T,
) {
	secret := "private-token-do-not-leak"

	runner := &fakeKubectlRunner{
		stderr: []byte(
			"kubectl says " + secret,
		),

		err: errKubectlRunner,
	}

	checker := kubectlWorldChecker{
		runner: runner,
	}

	_, err := checker.CheckWorld(
		context.Background(),
		deployedWorldForKubectlTest(
			"svc-001",
		),
	)

	if !errors.Is(
		err,
		errKubectlRunner,
	) {
		t.Fatalf(
			"error=%v want wrapped kubectl runner failure",
			err,
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatal(
			"kubectl readiness error leaked stderr contents",
		)
	}
}

type fakePortForwardStarter struct {
	baseURL string
	err     error

	calls int

	namespaces []string
	services   []string
	ports      []int
}

func (f *fakePortForwardStarter) Start(
	_ context.Context,
	namespace string,
	service string,
	remotePort int,
) (string, func(), error) {
	f.calls++

	f.namespaces = append(
		f.namespaces,
		namespace,
	)

	f.services = append(
		f.services,
		service,
	)

	f.ports = append(
		f.ports,
		remotePort,
	)

	if f.err != nil {
		return "", nil, f.err
	}

	return f.baseURL, func() {}, nil
}

func TestGate07KubectlResolverPortForwardsExactEntryServiceOn8080(
	t *testing.T,
) {
	starter := &fakePortForwardStarter{
		baseURL: "http://127.0.0.1:49152",
	}

	resolver := kubectlServiceURLResolver{
		starter: starter,
	}

	got, _, err := resolver.Resolve(
		context.Background(),
		"arena-forward",
		"svc-042",
	)
	if err != nil {
		t.Fatalf(
			"Resolve: %v",
			err,
		)
	}

	if got != "http://127.0.0.1:49152" {
		t.Fatalf(
			"resolved URL=%q",
			got,
		)
	}

	if starter.calls != 1 {
		t.Fatalf(
			"port-forward starts=%d want 1",
			starter.calls,
		)
	}

	if !reflect.DeepEqual(
		starter.namespaces,
		[]string{
			"arena-forward",
		},
	) {
		t.Fatalf(
			"namespaces=%v",
			starter.namespaces,
		)
	}

	if !reflect.DeepEqual(
		starter.services,
		[]string{
			"svc-042",
		},
	) {
		t.Fatalf(
			"services=%v",
			starter.services,
		)
	}

	if !reflect.DeepEqual(
		starter.ports,
		[]int{
			8080,
		},
	) {
		t.Fatalf(
			"remote ports=%v want 8080",
			starter.ports,
		)
	}
}

func TestGate07KubectlResolverPropagatesPortForwardFailure(
	t *testing.T,
) {
	starter := &fakePortForwardStarter{
		err: errPortForward,
	}

	resolver := kubectlServiceURLResolver{
		starter: starter,
	}

	_, _, err := resolver.Resolve(
		context.Background(),
		"arena-forward-failure",
		"svc-001",
	)

	if !errors.Is(
		err,
		errPortForward,
	) {
		t.Fatalf(
			"error=%v want wrapped port-forward failure",
			err,
		)
	}
}
