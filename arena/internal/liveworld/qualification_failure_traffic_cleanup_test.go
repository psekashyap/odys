package liveworld

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

type d4blk9TrafficCleanupBackend struct {
	*day4ATrafficLifecycleBackend
	cleanupCalls int
	cleanupErr   error
}

func (b *d4blk9TrafficCleanupBackend) CleanupTraffic(
	_ context.Context,
	_ PreparedDeployment,
) error {
	b.cleanupCalls++
	*b.events = append(
		*b.events,
		"traffic-cleanup",
	)
	return b.cleanupErr
}

func TestD4BLK9PostActivationQualificationFailureCleansTraffic(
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
			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	prepared := day4ATrafficPreparedFixture()
	prepared.trafficManifestBytes = []byte(
		"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: arena-traffic\n",
	)

	lifecycle := &day4ATrafficLifecycleBackend{
		events:   &events,
		prepared: prepared,
	}

	backend := &d4blk9TrafficCleanupBackend{
		day4ATrafficLifecycleBackend: lifecycle,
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
			// Readiness must succeed here so the run reaches traffic
			// activation; a 50 ms budget expired under CPU load before
			// activation (cleanup correctly not armed), failing the cleanup
			// assertion for the wrong reason (D9-004).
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
			"deploy succeeded despite rejected post-activation qualification; events=%v",
			events,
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

	if backend.cleanupCalls != 1 {
		t.Fatalf(
			"traffic cleanup calls=%d want 1; events=%v",
			backend.cleanupCalls,
			events,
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
		"traffic-cleanup",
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

func TestD4BLK9CleanupFailureDoesNotMaskQualificationFailure(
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
			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	prepared := day4ATrafficPreparedFixture()
	prepared.trafficManifestBytes = []byte(
		"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: arena-traffic\n",
	)

	cleanupFailure := errors.New(
		"synthetic qualification traffic cleanup failure",
	)

	lifecycle := &day4ATrafficLifecycleBackend{
		events:   &events,
		prepared: prepared,
	}

	backend := &d4blk9TrafficCleanupBackend{
		day4ATrafficLifecycleBackend: lifecycle,
		cleanupErr:                   cleanupFailure,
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
			// Readiness must succeed here so the run reaches traffic
			// activation; a 50 ms budget expired under CPU load before
			// activation (cleanup correctly not armed), failing the cleanup
			// assertion for the wrong reason (D9-004).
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
			"deploy succeeded despite qualification and cleanup failures",
		)
	}

	if backend.cleanupCalls != 1 {
		t.Fatalf(
			"cleanup calls=%d want 1; events=%v",
			backend.cleanupCalls,
			events,
		)
	}

	output := stderr.String()

	qualificationText :=
		"post-activation traffic qualification failed"

	cleanupText :=
		"qualification traffic cleanup failed"

	qualificationIndex :=
		strings.Index(
			output,
			qualificationText,
		)

	cleanupIndex :=
		strings.Index(
			output,
			cleanupText,
		)

	if qualificationIndex < 0 {
		t.Fatalf(
			"original qualification failure missing from stderr: %q",
			output,
		)
	}

	if !strings.Contains(
		output,
		"post-activation traffic unhealthy",
	) {
		t.Fatalf(
			"original qualification error detail missing from stderr: %q",
			output,
		)
	}

	if cleanupIndex < 0 {
		t.Fatalf(
			"cleanup failure missing from stderr: %q",
			output,
		)
	}

	if !strings.Contains(
		output,
		cleanupFailure.Error(),
	) {
		t.Fatalf(
			"cleanup error detail missing from stderr: %q",
			output,
		)
	}

	if qualificationIndex >= cleanupIndex {
		t.Fatalf(
			"cleanup failure masked or preceded original qualification failure: %q",
			output,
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
		"traffic-cleanup",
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
