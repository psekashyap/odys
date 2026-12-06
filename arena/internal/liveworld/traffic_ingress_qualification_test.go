package liveworld

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

type day4AR37IngressResolver struct {
	backendURL string
	ingressURL string
	resolved   *[]string
}

func (r day4AR37IngressResolver) Resolve(
	_ context.Context,
	_ string,
	service string,
) (string, func(), error) {
	*r.resolved = append(
		*r.resolved,
		service,
	)

	switch service {
	case "svc-010":
		return r.backendURL, func() {}, nil
	case "svc-000":
		return r.ingressURL, func() {}, nil
	default:
		return "", nil, fmt.Errorf(
			"unexpected semantic target %q",
			service,
		)
	}
}

func TestDay4AUnhealthyTrafficIngressBlocksActivation(
	t *testing.T,
) {
	events := []string{}
	resolved := []string{}

	backendServer := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			events = append(
				events,
				"backend-semantic",
			)
			writer.WriteHeader(http.StatusOK)
		}),
	)
	defer backendServer.Close()

	ingressServer := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			events = append(
				events,
				"ingress-semantic",
			)
			writer.WriteHeader(
				http.StatusServiceUnavailable,
			)
		}),
	)
	defer ingressServer.Close()

	prepared := PreparedDeployment{
		BaselineWorld: DeployedWorld{
			Namespace: "arena-day4a-r37-ingress",
			EntryServices: []string{
				"svc-010",
			},
			ExpectedWorkloads: []string{
				"svc-000",
				"svc-010",
			},
		},
		CompleteWorld: DeployedWorld{
			Namespace: "arena-day4a-r37-ingress",
			EntryServices: []string{
				"svc-010",
			},
			ExpectedWorkloads: []string{
				"arena-traffic",
				"svc-000",
				"svc-010",
			},
		},
		trafficIngress: []string{
			"svc-000",
		},
	}

	backend := &day4ATrafficLifecycleBackend{
		events:   &events,
		prepared: prepared,
	}

	deps := Dependencies{
		DeployBackend: backend,
		KubernetesChecker: &day4ATrafficLifecycleChecker{
			events: &events,
		},
		ServiceURLResolver: day4AR37IngressResolver{
			backendURL: backendServer.URL,
			ingressURL: ingressServer.URL,
			resolved:   &resolved,
		},
		HTTPClient: backendServer.Client(),
		ReadinessOptions: readiness.Options{
			// The intended refusal is the unhealthy ingress (backend responses),
			// not a readiness timeout; a 30 ms budget expired at BASELINE
			// readiness under load, failing for the wrong reason (D9-013b).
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
			"--test-sentinel",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code == 0 {
		t.Fatalf(
			"deploy succeeded without rejecting unhealthy traffic ingress; resolved=%v events=%v stdout=%q",
			resolved,
			events,
			stdout.String(),
		)
	}

	if backend.activationCalls != 0 {
		t.Fatalf(
			"traffic activated before ingress qualification; activation calls=%d resolved=%v events=%v",
			backend.activationCalls,
			resolved,
			events,
		)
	}

	foundIngress := false
	for _, service := range resolved {
		if service == "svc-000" {
			foundIngress = true
			break
		}
	}

	if !foundIngress {
		t.Fatalf(
			"traffic ingress svc-000 was never semantically qualified; resolved=%v events=%v stderr=%q",
			resolved,
			events,
			stderr.String(),
		)
	}
}
