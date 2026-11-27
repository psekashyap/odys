package liveworld

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type day4ATrafficQualificationRunner struct {
	calls [][]string
}

func (r *day4ATrafficQualificationRunner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	call := append(
		[]string(nil),
		args...,
	)
	r.calls = append(
		r.calls,
		call,
	)

	wantPods := []string{
		"get",
		"pods",
		"-n",
		"arena-phased",
		"-l",
		"app.kubernetes.io/name=ds-002",
		"--output",
		"json",
	}

	if reflect.DeepEqual(
		call,
		wantPods,
	) {
		return kubectlResult{
			Stdout: []byte(`{
				"items": [{
					"metadata": {
						"name": "ds-002-pod"
					},
					"status": {
						"phase": "Running",
						"containerStatuses": [{
							"name": "redis",
							"ready": true
						}]
					}
				}]
			}`),
		}, nil
	}

	wantDLQ := []string{
		"exec",
		"-n",
		"arena-phased",
		"ds-002-pod",
		"--",
		"redis-cli",
		"--raw",
		"XLEN",
		"queue-001.dlq",
	}

	if reflect.DeepEqual(
		call,
		wantDLQ,
	) {
		return kubectlResult{
			Stdout: []byte("9\n"),
		}, nil
	}

	return kubectlResult{}, fmt.Errorf(
		"unexpected kubectl call: %v",
		call,
	)
}

type day4AMustNotProbeDLQIngress struct {
	calls int
}

func (p *day4AMustNotProbeDLQIngress) Probe(
	_ context.Context,
	_ string,
	_ string,
) error {
	p.calls++
	return fmt.Errorf(
		"ingress probe must not run after non-zero DLQ is observed",
	)
}

func TestDay4ATrafficQualificationRejectsNonzeroDLQ(
	t *testing.T,
) {
	t.Parallel()

	prepared := day4ATrafficPreparedFixture()
	prepared.trafficManifestBytes = []byte(
		"test-only-traffic-manifest",
	)
	prepared.trafficIngress = []string{
		"svc-000",
	}
	prepared.asyncExpectations = []asyncExpectation{
		{
			Queue:           "queue-001",
			Consumer:        "svc-017",
			BackingResource: "ds-002",
		},
	}

	runner := &day4ATrafficQualificationRunner{}
	prober := &day4AMustNotProbeDLQIngress{}

	err := (kubectlTrafficQualificationVerifier{
		runner: runner,
		prober: prober,
	}).Verify(
		context.Background(),
		prepared,
	)

	if err == nil {
		t.Fatal(
			"traffic qualification accepted non-zero DLQ",
		)
	}

	if !strings.Contains(
		err.Error(),
		"queue queue-001 DLQ length=9",
	) {
		t.Fatalf(
			"traffic qualification error=%q want DLQ evidence",
			err.Error(),
		)
	}

	if prober.calls != 0 {
		t.Fatalf(
			"ingress prober calls=%d want 0; non-zero DLQ must reject first",
			prober.calls,
		)
	}

	wantCalls := [][]string{
		{
			"get",
			"pods",
			"-n",
			"arena-phased",
			"-l",
			"app.kubernetes.io/name=ds-002",
			"--output",
			"json",
		},
		{
			"exec",
			"-n",
			"arena-phased",
			"ds-002-pod",
			"--",
			"redis-cli",
			"--raw",
			"XLEN",
			"queue-001.dlq",
		},
	}

	if !reflect.DeepEqual(
		runner.calls,
		wantCalls,
	) {
		t.Fatalf(
			"kubectl calls=%v\nwant=%v",
			runner.calls,
			wantCalls,
		)
	}
}
