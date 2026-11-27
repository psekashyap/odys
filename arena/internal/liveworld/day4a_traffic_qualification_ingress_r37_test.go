package liveworld

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type day4AZeroDLQTrafficRunner struct {
	calls [][]string
}

func (r *day4AZeroDLQTrafficRunner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	call := append(
		[]string(nil),
		args...,
	)
	r.calls = append(r.calls, call)

	if reflect.DeepEqual(
		call,
		[]string{
			"get",
			"pods",
			"-n",
			"arena-phased",
			"-l",
			"app.kubernetes.io/name=ds-002",
			"--output",
			"json",
		},
	) {
		return kubectlResult{
			Stdout: []byte(`{
				"items": [{
					"metadata": {"name": "ds-002-pod"},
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

	if reflect.DeepEqual(
		call,
		[]string{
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
	) {
		return kubectlResult{
			Stdout: []byte("0\n"),
		}, nil
	}

	if len(call) >= 9 &&
		call[len(call)-2] == "XLEN" &&
		call[len(call)-1] == "queue-001" {

		return kubectlResult{
			Stdout: []byte("100\n"),
		}, nil
	}

	if len(call) >= 10 &&
		call[len(call)-3] == "XINFO" &&
		call[len(call)-2] == "GROUPS" &&
		call[len(call)-1] == "queue-001" {
		return kubectlResult{
			Stdout: []byte(
				"name\nsvc-017\n" +
					"consumers\n1\n" +
					"pending\n1\n" +
					"last-delivered-id\n100-0\n" +
					"entries-read\n100\n" +
					"lag\n0\n",
			),
		}, nil
	}

	return kubectlResult{}, fmt.Errorf(
		"unexpected kubectl call: %v",
		call,
	)
}

type day4AFailingIngressProber struct {
	calls []string
}

func (p *day4AFailingIngressProber) Probe(
	_ context.Context,
	namespace string,
	entryService string,
) error {
	p.calls = append(
		p.calls,
		namespace+"/"+entryService,
	)

	return fmt.Errorf(
		"synthetic ingress failure",
	)
}

func TestDay4ATrafficQualificationRejectsUnhealthyIngress(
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

	runner := &day4AZeroDLQTrafficRunner{}
	prober := &day4AFailingIngressProber{}

	err := (kubectlTrafficQualificationVerifier{
		runner: runner,
		prober: prober,
	}).Verify(
		context.Background(),
		prepared,
	)

	if err == nil {
		t.Fatal(
			"traffic qualification accepted unhealthy ingress",
		)
	}

	if !strings.Contains(
		err.Error(),
		"traffic ingress svc-000",
	) {
		t.Fatalf(
			"traffic qualification error=%q want ingress-specific evidence",
			err.Error(),
		)
	}

	if !reflect.DeepEqual(
		prober.calls,
		[]string{
			"arena-phased/svc-000",
		},
	) {
		t.Fatalf(
			"ingress probe calls=%v want [arena-phased/svc-000]",
			prober.calls,
		)
	}
}
