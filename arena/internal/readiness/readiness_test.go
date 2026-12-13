package readiness

import (
	"context"
	"errors"
	"testing"
	"time"
)

var errSyntheticFailure = errors.New(
	"synthetic transaction failed",
)

type fakeKubernetesChecker struct {
	statuses []KubernetesStatus
	err      error

	calls int
}

func (f *fakeKubernetesChecker) Check(
	_ context.Context,
	_ string,
) (KubernetesStatus, error) {
	f.calls++

	if f.err != nil {
		return KubernetesStatus{}, f.err
	}

	if len(f.statuses) == 0 {
		return KubernetesStatus{}, nil
	}

	index := f.calls - 1
	if index >= len(f.statuses) {
		index = len(f.statuses) - 1
	}

	return f.statuses[index], nil
}

type fakeSemanticProber struct {
	errs []error

	calls int

	namespaces []string
	entries    []string
}

func (f *fakeSemanticProber) Probe(
	_ context.Context,
	namespace string,
	entryService string,
) error {
	f.calls++

	f.namespaces = append(
		f.namespaces,
		namespace,
	)

	f.entries = append(
		f.entries,
		entryService,
	)

	if len(f.errs) == 0 {
		return nil
	}

	index := f.calls - 1
	if index >= len(f.errs) {
		index = len(f.errs) - 1
	}

	return f.errs[index]
}

func gate07Options() Options {
	return Options{
		Timeout:      100 * time.Millisecond,
		PollInterval: time.Millisecond,
		ProbeTimeout: 20 * time.Millisecond,
	}
}

func fullyReadyStatus() KubernetesStatus {
	return KubernetesStatus{
		ExpectedWorkloads: 4,
		ReadyWorkloads:    4,
		FailedWorkloads:   0,
	}
}

func TestGate07RejectsInvalidInputsBeforeAnyExternalCall(
	t *testing.T,
) {
	tests := []struct {
		name      string
		namespace string
		entry     string
		options   Options
	}{
		{
			name:      "empty namespace",
			namespace: "",
			entry:     "svc-001",
			options:   gate07Options(),
		},
		{
			name:      "non arena namespace",
			namespace: "default",
			entry:     "svc-001",
			options:   gate07Options(),
		},
		{
			name:      "uppercase namespace",
			namespace: "arena-UPPER",
			entry:     "svc-001",
			options:   gate07Options(),
		},
		{
			name:      "empty entry",
			namespace: "arena-test",
			entry:     "",
			options:   gate07Options(),
		},
		{
			name:      "non service entry",
			namespace: "arena-test",
			entry:     "gateway",
			options:   gate07Options(),
		},
		{
			name:      "zero timeout",
			namespace: "arena-test",
			entry:     "svc-001",
			options: Options{
				PollInterval: time.Millisecond,
				ProbeTimeout: time.Millisecond,
			},
		},
		{
			name:      "zero poll",
			namespace: "arena-test",
			entry:     "svc-001",
			options: Options{
				Timeout:      time.Second,
				ProbeTimeout: time.Millisecond,
			},
		},
		{
			name:      "zero probe timeout",
			namespace: "arena-test",
			entry:     "svc-001",
			options: Options{
				Timeout:      time.Second,
				PollInterval: time.Millisecond,
			},
		},
		{
			name:      "probe timeout exceeds total timeout",
			namespace: "arena-test",
			entry:     "svc-001",
			options: Options{
				Timeout:      10 * time.Millisecond,
				PollInterval: time.Millisecond,
				ProbeTimeout: 20 * time.Millisecond,
			},
		},
		{
			name:      "total timeout exceeds maximum",
			namespace: "arena-test",
			entry:     "svc-001",
			options: Options{
				Timeout:      MaxReadinessTimeout + time.Second,
				PollInterval: time.Millisecond,
				ProbeTimeout: time.Millisecond,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			kube := &fakeKubernetesChecker{}
			prober := &fakeSemanticProber{}

			_, err := Wait(
				context.Background(),
				kube,
				prober,
				tc.namespace,
				tc.entry,
				tc.options,
			)

			if err == nil {
				t.Fatal(
					"invalid readiness input unexpectedly accepted",
				)
			}

			if kube.calls != 0 {
				t.Fatalf(
					"invalid input reached Kubernetes calls=%d",
					kube.calls,
				)
			}

			if prober.calls != 0 {
				t.Fatalf(
					"invalid input reached semantic probe calls=%d",
					prober.calls,
				)
			}
		})
	}
}

func TestGate07PreCanceledContextMakesZeroExternalCalls(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(
		context.Background(),
	)
	cancel()

	kube := &fakeKubernetesChecker{}
	prober := &fakeSemanticProber{}

	_, err := Wait(
		ctx,
		kube,
		prober,
		"arena-canceled",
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

	if kube.calls != 0 ||
		prober.calls != 0 {
		t.Fatalf(
			"pre-canceled readiness made external calls: kube=%d probe=%d",
			kube.calls,
			prober.calls,
		)
	}
}

func TestGate07SemanticProbeNeverRunsBeforeWholeWorldKubernetesReady(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			{
				ExpectedWorkloads: 4,
				ReadyWorkloads:    2,
			},
			{
				ExpectedWorkloads: 4,
				ReadyWorkloads:    3,
			},
			fullyReadyStatus(),
		},
	}

	prober := &fakeSemanticProber{}

	result, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-episode",
		"svc-001",
		gate07Options(),
	)
	if err != nil {
		t.Fatalf(
			"wait for honest readiness: %v",
			err,
		)
	}

	if kube.calls < 3 {
		t.Fatalf(
			"Kubernetes checks=%d want at least 3",
			kube.calls,
		)
	}

	if prober.calls != 1 {
		t.Fatalf(
			"semantic probes=%d want exactly 1 after whole-world readiness",
			prober.calls,
		)
	}

	if !result.KubernetesReady ||
		!result.SemanticReady {
		t.Fatalf(
			"result=%+v want both readiness planes true",
			result,
		)
	}
}

func TestGate07PartialWorldNeverQualifiesAsKubernetesReady(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			{
				ExpectedWorkloads: 8,
				ReadyWorkloads:    7,
			},
		},
	}

	prober := &fakeSemanticProber{}

	result, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-partial",
		"svc-001",
		Options{
			Timeout:      15 * time.Millisecond,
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

	if result.KubernetesReady {
		t.Fatal(
			"partial world incorrectly qualified Kubernetes-ready",
		)
	}

	if prober.calls != 0 {
		t.Fatalf(
			"partial world reached semantic probes=%d want 0",
			prober.calls,
		)
	}
}

func TestGate07FailedWorkloadBlocksSemanticQualification(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			{
				ExpectedWorkloads: 4,
				ReadyWorkloads:    4,
				FailedWorkloads:   1,
			},
		},
	}

	prober := &fakeSemanticProber{}

	_, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-failed",
		"svc-001",
		Options{
			Timeout:      15 * time.Millisecond,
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

	if prober.calls != 0 {
		t.Fatalf(
			"failed workload reached semantic probes=%d want 0",
			prober.calls,
		)
	}
}

func TestGate07ReadyEndpointsAloneAreNotWorldReadiness(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			fullyReadyStatus(),
		},
	}

	prober := &fakeSemanticProber{
		errs: []error{
			errSyntheticFailure,
		},
	}

	result, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-false-ready",
		"svc-001",
		Options{
			Timeout:      15 * time.Millisecond,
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

	if !result.KubernetesReady {
		t.Fatal(
			"expected Kubernetes plane to have reached readiness",
		)
	}

	if result.SemanticReady {
		t.Fatal(
			"failed synthetic transaction incorrectly marked semantic-ready",
		)
	}

	if prober.calls == 0 {
		t.Fatal(
			"Kubernetes-ready world was never semantically probed",
		)
	}
}

func TestGate07SemanticFailureMayRecoverWithinBoundedWindow(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			fullyReadyStatus(),
		},
	}

	prober := &fakeSemanticProber{
		errs: []error{
			errSyntheticFailure,
			errSyntheticFailure,
			nil,
		},
	}

	result, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-recovers",
		"svc-002",
		gate07Options(),
	)
	if err != nil {
		t.Fatalf(
			"semantic recovery within readiness window: %v",
			err,
		)
	}

	if prober.calls != 3 {
		t.Fatalf(
			"semantic probes=%d want 3",
			prober.calls,
		)
	}

	if !result.KubernetesReady ||
		!result.SemanticReady {
		t.Fatalf(
			"result=%+v want both readiness planes true",
			result,
		)
	}

	if result.EntryService != "svc-002" {
		t.Fatalf(
			"result entry=%q want svc-002",
			result.EntryService,
		)
	}
}

func TestGate07SemanticProbeTargetsOnlyRequestedEntryService(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			fullyReadyStatus(),
		},
	}

	prober := &fakeSemanticProber{}

	_, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-target",
		"svc-017",
		gate07Options(),
	)
	if err != nil {
		t.Fatalf(
			"wait readiness: %v",
			err,
		)
	}

	if prober.calls != 1 {
		t.Fatalf(
			"probe calls=%d want 1",
			prober.calls,
		)
	}

	if len(prober.namespaces) != 1 ||
		prober.namespaces[0] != "arena-target" {
		t.Fatalf(
			"probe namespaces=%v want arena-target",
			prober.namespaces,
		)
	}

	if len(prober.entries) != 1 ||
		prober.entries[0] != "svc-017" {
		t.Fatalf(
			"probe entries=%v want svc-017",
			prober.entries,
		)
	}
}

func TestGate07SyntheticProbeReceivesItsOwnBoundedDeadline(
	t *testing.T,
) {
	kube := &fakeKubernetesChecker{
		statuses: []KubernetesStatus{
			fullyReadyStatus(),
		},
	}

	prober := &deadlineSemanticProber{
		maxWindow: 25 * time.Millisecond,
	}

	options := Options{
		Timeout:      100 * time.Millisecond,
		PollInterval: time.Millisecond,
		ProbeTimeout: 20 * time.Millisecond,
	}

	_, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-deadline",
		"svc-001",
		options,
	)
	if err != nil {
		t.Fatalf(
			"bounded semantic probe: %v",
			err,
		)
	}

	if prober.calls != 1 {
		t.Fatalf(
			"deadline probe calls=%d want 1",
			prober.calls,
		)
	}
}

type deadlineSemanticProber struct {
	maxWindow time.Duration
	calls     int
}

func (p *deadlineSemanticProber) Probe(
	ctx context.Context,
	_ string,
	_ string,
) error {
	p.calls++

	deadline, ok := ctx.Deadline()
	if !ok {
		return errors.New(
			"semantic probe received no deadline",
		)
	}

	remaining := time.Until(
		deadline,
	)

	if remaining <= 0 {
		return errors.New(
			"semantic probe deadline already expired",
		)
	}

	if remaining > p.maxWindow {
		return errors.New(
			"semantic probe deadline exceeds bounded probe window",
		)
	}

	return nil
}

func TestGate07KubernetesCheckerFailureIsNotReportedAsReady(
	t *testing.T,
) {
	kubeErr := errors.New(
		"Kubernetes readiness lookup failed",
	)

	kube := &fakeKubernetesChecker{
		err: kubeErr,
	}

	prober := &fakeSemanticProber{}

	result, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-kube-error",
		"svc-001",
		gate07Options(),
	)

	if !errors.Is(
		err,
		kubeErr,
	) {
		t.Fatalf(
			"error=%v want wrapped Kubernetes checker failure",
			err,
		)
	}

	if result.KubernetesReady ||
		result.SemanticReady {
		t.Fatalf(
			"checker failure returned readiness result=%+v",
			result,
		)
	}

	if prober.calls != 0 {
		t.Fatalf(
			"Kubernetes checker failure reached semantic probe calls=%d",
			prober.calls,
		)
	}
}

func TestGate07KubernetesStatusCannotClaimImpossibleCounts(
	t *testing.T,
) {
	statuses := []KubernetesStatus{
		{},
		{
			ExpectedWorkloads: -1,
		},
		{
			ExpectedWorkloads: 4,
			ReadyWorkloads:    -1,
		},
		{
			ExpectedWorkloads: 4,
			FailedWorkloads:   -1,
		},
		{
			ExpectedWorkloads: 4,
			ReadyWorkloads:    5,
		},
	}

	for _, status := range statuses {
		kube := &fakeKubernetesChecker{
			statuses: []KubernetesStatus{
				status,
			},
		}

		prober := &fakeSemanticProber{}

		_, err := Wait(
			context.Background(),
			kube,
			prober,
			"arena-invalid-status",
			"svc-001",
			gate07Options(),
		)

		if err == nil {
			t.Fatalf(
				"impossible Kubernetes status unexpectedly accepted: %+v",
				status,
			)
		}

		if prober.calls != 0 {
			t.Fatalf(
				"impossible Kubernetes status reached semantic probe: %+v",
				status,
			)
		}
	}
}
