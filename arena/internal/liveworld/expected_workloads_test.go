package liveworld

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

type recordingWorldChecker struct {
	calls int

	worlds []DeployedWorld

	status readiness.KubernetesStatus
}

func (c *recordingWorldChecker) CheckWorld(
	_ context.Context,
	world DeployedWorld,
) (readiness.KubernetesStatus, error) {
	c.calls++

	c.worlds = append(
		c.worlds,
		world,
	)

	return c.status, nil
}

func TestGate07DeployBindsExactExpectedWorkloadSetIntoChecker(
	t *testing.T,
) {
	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	expected := []string{
		"svc-001",
		"svc-002",
		"redis",
		"postgres",
		"otel-collector",
		"arena-traffic",
	}

	checker := &recordingWorldChecker{
		status: readiness.KubernetesStatus{
			// The production checker always verifies Service routes (D6-PCR-03).
			RoutesVerified:    true,
			ExpectedWorkloads: len(expected),
			ReadyWorkloads:    len(expected),
			FailedWorkloads:   0,
		},
	}

	deps := Dependencies{
		DeployBackend: &fakeDeployBackend{
			world: DeployedWorld{
				Namespace:         "arena-expected",
				EntryServices:     []string{"svc-001"},
				ExpectedWorkloads: expected,
			},
		},

		KubernetesChecker: checker,

		ServiceURLResolver: &fakeDeployResolver{
			baseURL: server.URL,
		},

		HTTPClient: server.Client(),

		ReadinessOptions: readiness.Options{
			Timeout:      5 * time.Second,
			PollInterval: time.Millisecond,
			ProbeTimeout: 500 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code != 0 {
		t.Fatalf(
			"deploy exit=%d stderr=%q",
			code,
			stderr.String(),
		)
	}

	if checker.calls != 1 {
		t.Fatalf(
			"world checker calls=%d want 1",
			checker.calls,
		)
	}

	if len(checker.worlds) != 1 {
		t.Fatalf(
			"world checker captured=%d worlds want 1",
			len(checker.worlds),
		)
	}

	got := checker.worlds[0]

	if got.Namespace != "arena-expected" {
		t.Fatalf(
			"checker namespace=%q want arena-expected",
			got.Namespace,
		)
	}

	if !reflect.DeepEqual(
		got.EntryServices,
		[]string{"svc-001"},
	) {
		t.Fatalf(
			"checker entries=%v want [svc-001]",
			got.EntryServices,
		)
	}

	if !reflect.DeepEqual(
		got.ExpectedWorkloads,
		expected,
	) {
		t.Fatalf(
			"checker expected workloads=%v want exact %v",
			got.ExpectedWorkloads,
			expected,
		)
	}
}

func TestGate07DeployRejectsMissingExpectedWorkloadSetBeforeReadiness(
	t *testing.T,
) {
	httpCalls := 0

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			httpCalls++

			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	checker := &recordingWorldChecker{
		status: readiness.KubernetesStatus{
			// The production checker always verifies Service routes (D6-PCR-03).
			RoutesVerified:    true,
			ExpectedWorkloads: 1,
			ReadyWorkloads:    1,
		},
	}

	deps := Dependencies{
		DeployBackend: &fakeDeployBackend{
			world: DeployedWorld{
				Namespace:     "arena-missing-set",
				EntryServices: []string{"svc-001"},
			},
		},

		KubernetesChecker: checker,

		ServiceURLResolver: &fakeDeployResolver{
			baseURL: server.URL,
		},

		HTTPClient: server.Client(),

		ReadinessOptions: readiness.Options{
			Timeout:      20 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 5 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code == 0 {
		t.Fatalf(
			"deploy without expected workload set unexpectedly succeeded; stdout=%q",
			stdout.String(),
		)
	}

	if checker.calls != 0 {
		t.Fatalf(
			"missing expected workload set reached Kubernetes checker calls=%d want 0",
			checker.calls,
		)
	}

	if httpCalls != 0 {
		t.Fatalf(
			"missing expected workload set reached semantic HTTP calls=%d want 0",
			httpCalls,
		)
	}
}

func TestGate07DeployRejectsDuplicateExpectedWorkloads(
	t *testing.T,
) {
	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	checker := &recordingWorldChecker{
		status: readiness.KubernetesStatus{
			// The production checker always verifies Service routes (D6-PCR-03).
			RoutesVerified:    true,
			ExpectedWorkloads: 2,
			ReadyWorkloads:    2,
		},
	}

	deps := Dependencies{
		DeployBackend: &fakeDeployBackend{
			world: DeployedWorld{
				Namespace:     "arena-duplicate",
				EntryServices: []string{"svc-001"},

				ExpectedWorkloads: []string{
					"svc-001",
					"svc-001",
				},
			},
		},

		KubernetesChecker: checker,

		ServiceURLResolver: &fakeDeployResolver{
			baseURL: server.URL,
		},

		HTTPClient: server.Client(),

		ReadinessOptions: readiness.Options{
			Timeout:      20 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 5 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code == 0 {
		t.Fatal(
			"duplicate expected workload identities unexpectedly accepted",
		)
	}

	if checker.calls != 0 {
		t.Fatalf(
			"duplicate expected workload set reached checker calls=%d want 0",
			checker.calls,
		)
	}
}

func TestGate07DeployCheckerCannotShrinkExpectedCardinality(
	t *testing.T,
) {
	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	expected := []string{
		"svc-001",
		"svc-002",
		"redis",
	}

	checker := &recordingWorldChecker{
		// Hostile checker claims only two workloads were expected,
		// even though deployment truth says three.
		status: readiness.KubernetesStatus{
			// The production checker always verifies Service routes (D6-PCR-03).
			RoutesVerified:    true,
			ExpectedWorkloads: 2,
			ReadyWorkloads:    2,
		},
	}

	deps := Dependencies{
		DeployBackend: &fakeDeployBackend{
			world: DeployedWorld{
				Namespace:         "arena-shrink",
				EntryServices:     []string{"svc-001"},
				ExpectedWorkloads: expected,
			},
		},

		KubernetesChecker: checker,

		ServiceURLResolver: &fakeDeployResolver{
			baseURL: server.URL,
		},

		HTTPClient: server.Client(),

		ReadinessOptions: readiness.Options{
			Timeout:      20 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 5 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code == 0 {
		t.Fatal(
			"checker shrinking expected workload cardinality unexpectedly qualified deploy",
		)
	}
}
