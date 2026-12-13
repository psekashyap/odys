package readiness

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGate07CancellationDuringKubernetesCheckCannotReachSemanticProbe(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(
		context.Background(),
	)

	kube := &cancelDuringKubernetesCheck{
		cancel: cancel,
	}

	prober := &fakeSemanticProber{}

	result, err := Wait(
		ctx,
		kube,
		prober,
		"arena-cancel-kube",
		"svc-001",
		gate07Options(),
	)

	if !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatalf(
			"error=%v want wrapped context.Canceled",
			err,
		)
	}

	if prober.calls != 0 {
		t.Fatalf(
			"cancellation during Kubernetes check reached semantic probe calls=%d want 0",
			prober.calls,
		)
	}

	if result.SemanticReady {
		t.Fatal(
			"canceled readiness incorrectly reported semantic-ready",
		)
	}
}

type cancelDuringKubernetesCheck struct {
	cancel context.CancelFunc
	calls  int
}

func (c *cancelDuringKubernetesCheck) Check(
	_ context.Context,
	_ string,
) (KubernetesStatus, error) {
	c.calls++
	c.cancel()

	// Hostile adapter ignores the canceled context and returns
	// an otherwise-valid successful status.
	return fullyReadyStatus(), nil
}

func TestGate07CancellationDuringSuccessfulSemanticProbeCannotReportReady(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(
		context.Background(),
	)

	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			fullyReadyStatus(),
		},
	}

	prober := &cancelAndSucceedSemanticProber{
		cancel: cancel,
	}

	result, err := Wait(
		ctx,
		kube,
		prober,
		"arena-cancel-probe",
		"svc-001",
		gate07Options(),
	)

	if !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatalf(
			"error=%v want wrapped context.Canceled",
			err,
		)
	}

	if prober.calls != 1 {
		t.Fatalf(
			"semantic probe calls=%d want 1",
			prober.calls,
		)
	}

	if result.SemanticReady {
		t.Fatal(
			"semantic probe canceled during execution still reported ready",
		)
	}
}

type cancelAndSucceedSemanticProber struct {
	cancel context.CancelFunc
	calls  int
}

func (p *cancelAndSucceedSemanticProber) Probe(
	_ context.Context,
	_ string,
	_ string,
) error {
	p.calls++
	p.cancel()

	// Hostile adapter ignores cancellation and claims success.
	return nil
}

func TestGate07SemanticRetryRequiresFreshKubernetesReadiness(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			fullyReadyStatus(),
			{
				ExpectedWorkloads: 4,
				ReadyWorkloads:    3,
				FailedWorkloads:   0,
			},
			fullyReadyStatus(),
		},
	}

	prober := &fakeSemanticProber{
		errs: []error{
			errSyntheticFailure,
			nil,
		},
	}

	result, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-revalidate",
		"svc-004",
		gate07Options(),
	)
	if err != nil {
		t.Fatalf(
			"readiness after Kubernetes revalidation: %v",
			err,
		)
	}

	if kube.calls < 3 {
		t.Fatalf(
			"Kubernetes checks=%d want at least 3",
			kube.calls,
		)
	}

	if prober.calls != 2 {
		t.Fatalf(
			"semantic probes=%d want exactly 2",
			prober.calls,
		)
	}

	if !result.KubernetesReady ||
		!result.SemanticReady {
		t.Fatalf(
			"final readiness result=%+v want both true",
			result,
		)
	}
}

func TestGate07ExpiredProbeDeadlineCannotAcceptProbeSuccess(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			fullyReadyStatus(),
		},
	}

	prober := &slowSuccessSemanticProber{
		delay: 10 * time.Millisecond,
	}

	result, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-probe-expired",
		"svc-001",
		Options{
			Timeout:      40 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 5 * time.Millisecond,
		},
	)

	if !errors.Is(
		err,
		ErrReadinessTimeout,
	) {
		t.Fatalf(
			"error=%v want ErrReadinessTimeout",
			err,
		)
	}

	if result.SemanticReady {
		t.Fatal(
			"success returned after semantic probe deadline incorrectly qualified readiness",
		)
	}

	if prober.calls < 1 {
		t.Fatal(
			"semantic probe was never exercised",
		)
	}
}

func TestGate07ExpiredOverallDeadlineCannotAcceptProbeSuccess(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			fullyReadyStatus(),
		},
	}

	prober := &slowSuccessSemanticProber{
		delay: 15 * time.Millisecond,
	}

	result, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-expired",
		"svc-001",
		Options{
			Timeout:      5 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 5 * time.Millisecond,
		},
	)

	if !errors.Is(
		err,
		ErrReadinessTimeout,
	) {
		t.Fatalf(
			"error=%v want ErrReadinessTimeout",
			err,
		)
	}

	if result.SemanticReady {
		t.Fatal(
			"probe success returned after total deadline incorrectly qualified readiness",
		)
	}
}

type slowSuccessSemanticProber struct {
	delay time.Duration
	calls int
}

func (p *slowSuccessSemanticProber) Probe(
	_ context.Context,
	_ string,
	_ string,
) error {
	p.calls++

	// Deliberately ignore the supplied deadline.
	time.Sleep(
		p.delay,
	)

	return nil
}
