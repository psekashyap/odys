package liveworld

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

type day4ARejectingTrafficVerifier struct {
	calls  int
	events *[]string
}

func (v *day4ARejectingTrafficVerifier) Verify(
	_ context.Context,
	_ PreparedDeployment,
) error {
	v.calls++
	*v.events = append(
		*v.events,
		"traffic-qualification",
	)

	return fmt.Errorf(
		"post-activation traffic unhealthy",
	)
}

func TestDay4APostActivationQualificationBlocksReady(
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

	backend := &day4ATrafficLifecycleBackend{
		events:   &events,
		prepared: day4ATrafficPreparedFixture(),
	}

	trafficVerifier := &day4ARejectingTrafficVerifier{
		events: &events,
	}

	deps := Dependencies{
		DeployBackend:   backend,
		TrafficVerifier: trafficVerifier,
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
			"deploy succeeded despite rejected post-activation qualification; verifier calls=%d events=%v stdout=%q",
			trafficVerifier.calls,
			events,
			stdout.String(),
		)
	}

	if backend.activationCalls != 1 {
		t.Fatalf(
			"traffic activation calls=%d want 1; events=%v",
			backend.activationCalls,
			events,
		)
	}

	if trafficVerifier.calls != 1 {
		t.Fatalf(
			"traffic verifier calls=%d want 1; events=%v",
			trafficVerifier.calls,
			events,
		)
	}

	if strings.Contains(
		stdout.String(),
		"ready via entries",
	) {
		t.Fatalf(
			"READY printed despite rejected post-activation qualification: %q",
			stdout.String(),
		)
	}

	want := []string{
		"baseline-apply",
		"kube-baseline",
		"semantic",
		"traffic-apply",
		"kube-complete",
		"semantic",
		"traffic-qualification",
	}

	if !reflect.DeepEqual(
		events,
		want,
	) {
		t.Fatalf(
			"lifecycle=%v\nwant=%v",
			events,
			want,
		)
	}
}
