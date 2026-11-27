package liveworld

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

func TestDay4ATrafficQualificationFailsClosedWhenVerifierMissing(
	t *testing.T,
) {
	events := []string{}

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			events = append(
				events,
				"semantic",
			)
			writer.WriteHeader(http.StatusOK)
		}),
	)
	defer server.Close()

	prepared := day4ATrafficPreparedFixture()
	prepared.trafficIngress = append(
		[]string(nil),
		prepared.BaselineWorld.EntryServices...,
	)
	prepared.trafficManifestBytes = []byte(
		"test-only-traffic-manifest",
	)

	backend := &day4ATrafficLifecycleBackend{
		events:   &events,
		prepared: prepared,
	}

	deps := Dependencies{
		DeployBackend: backend,
		// TrafficVerifier deliberately nil.
		KubernetesChecker: &day4ATrafficLifecycleChecker{
			events: &events,
		},
		ServiceURLResolver: day4ATrafficLifecycleResolver{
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
			"--test-sentinel",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code == 0 {
		t.Fatalf(
			"deploy succeeded with traffic but no TrafficVerifier; activation calls=%d events=%v stdout=%q",
			backend.activationCalls,
			events,
			stdout.String(),
		)
	}

	if backend.activationCalls != 0 {
		t.Fatalf(
			"traffic activated before fail-closed verifier check; activation calls=%d events=%v",
			backend.activationCalls,
			events,
		)
	}

	if strings.Contains(
		stdout.String(),
		"ready via entries",
	) {
		t.Fatalf(
			"READY printed with no TrafficVerifier: %q",
			stdout.String(),
		)
	}
}
