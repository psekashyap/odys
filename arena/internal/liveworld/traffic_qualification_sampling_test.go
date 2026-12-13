package liveworld

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

type day4AScriptedIngressProber struct {
	calls []string
}

func (p *day4AScriptedIngressProber) Probe(
	_ context.Context,
	namespace string,
	entryService string,
) error {
	p.calls = append(
		p.calls,
		namespace+"/"+entryService,
	)

	switch len(p.calls) {
	case 1:
		return nil
	case 2:
		return fmt.Errorf(
			"second-sample ingress failure",
		)
	default:
		return fmt.Errorf(
			"unexpected extra ingress sample",
		)
	}
}

func TestDay4ATrafficQualificationObservesMultipleIngressSamples(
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
	prober := &day4AScriptedIngressProber{}

	err := (kubectlTrafficQualificationVerifier{
		runner:       runner,
		prober:       prober,
		sampleCount:  6,
		pollInterval: time.Millisecond,
	}).Verify(
		context.Background(),
		prepared,
	)

	if err == nil {
		t.Fatal(
			"traffic qualification accepted failure in later ingress sample",
		)
	}

	if !strings.Contains(
		err.Error(),
		"traffic ingress svc-000",
	) {
		t.Fatalf(
			"traffic qualification error=%q want later ingress failure evidence",
			err.Error(),
		)
	}

	wantCalls := []string{
		"arena-phased/svc-000",
		"arena-phased/svc-000",
	}

	if !reflect.DeepEqual(
		prober.calls,
		wantCalls,
	) {
		t.Fatalf(
			"ingress probe calls=%v want=%v",
			prober.calls,
			wantCalls,
		)
	}
}
