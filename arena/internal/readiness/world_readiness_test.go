package readiness

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type worldTestKubernetesChecker struct {
	statuses []KubernetesStatus

	calls int
}

func (c *worldTestKubernetesChecker) Check(
	_ context.Context,
	_ string,
) (KubernetesStatus, error) {
	c.calls++

	if len(c.statuses) == 0 {
		return KubernetesStatus{
			ExpectedWorkloads: 1,
			ReadyWorkloads:    1,
		}, nil
	}

	index := c.calls - 1
	if index >= len(c.statuses) {
		index = len(c.statuses) - 1
	}

	return c.statuses[index], nil
}

type worldTestSemanticProber struct {
	results map[string][]error

	calls []string
}

func (p *worldTestSemanticProber) Probe(
	_ context.Context,
	_ string,
	entryService string,
) error {
	p.calls = append(
		p.calls,
		entryService,
	)

	results := p.results[entryService]

	if len(results) == 0 {
		return nil
	}

	result := results[0]

	if len(results) > 1 {
		p.results[entryService] = results[1:]
	}

	return result
}

func TestGate07WaitWorldRequiresEveryComponentEntryToSucceed(
	t *testing.T,
) {
	kube := &worldTestKubernetesChecker{
		statuses: []KubernetesStatus{
			{
				ExpectedWorkloads: 8,
				ReadyWorkloads:    8,
			},
		},
	}

	prober := &worldTestSemanticProber{
		results: map[string][]error{
			"svc-011": {nil},
			"svc-037": {nil},
			"svc-052": {nil},
		},
	}

	result, err := WaitWorld(
		context.Background(),
		kube,
		prober,
		"arena-multi",
		[]string{
			"svc-011",
			"svc-037",
			"svc-052",
		},
		Options{
			Timeout:      50 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 10 * time.Millisecond,
		},
	)
	if err != nil {
		t.Fatalf(
			"WaitWorld: %v",
			err,
		)
	}

	if !result.KubernetesReady {
		t.Fatal(
			"whole-world Kubernetes readiness not reported",
		)
	}

	if !result.SemanticReady {
		t.Fatal(
			"all component entries succeeded but semantic readiness is false",
		)
	}

	wantCalls := []string{
		"svc-011",
		"svc-037",
		"svc-052",
	}

	if !reflect.DeepEqual(
		prober.calls,
		wantCalls,
	) {
		t.Fatalf(
			"semantic calls=%v want exact %v",
			prober.calls,
			wantCalls,
		)
	}

	if !reflect.DeepEqual(
		result.EntryServices,
		wantCalls,
	) {
		t.Fatalf(
			"qualified entries=%v want exact %v",
			result.EntryServices,
			wantCalls,
		)
	}
}

func TestGate07WaitWorldCannotQualifyWhenLaterComponentEntryFails(
	t *testing.T,
) {
	errComponent := errors.New(
		"component semantic failure",
	)

	kube := &worldTestKubernetesChecker{}

	prober := &worldTestSemanticProber{
		results: map[string][]error{
			"svc-011": {
				nil,
				nil,
				nil,
				nil,
			},
			"svc-037": {
				errComponent,
				errComponent,
				errComponent,
				errComponent,
			},
		},
	}

	result, err := WaitWorld(
		context.Background(),
		kube,
		prober,
		"arena-component-failure",
		[]string{
			"svc-011",
			"svc-037",
		},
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

	if result.SemanticReady {
		t.Fatal(
			"one failed component entry still qualified whole-world semantics",
		)
	}

	for _, entry := range prober.calls {
		if entry != "svc-011" &&
			entry != "svc-037" {
			t.Fatalf(
				"unexpected entry probed: %q",
				entry,
			)
		}
	}
}

func TestGate07WaitWorldRetriesFromFirstEntryAfterAnyComponentFailure(
	t *testing.T,
) {
	errTransient := errors.New(
		"transient component failure",
	)

	kube := &worldTestKubernetesChecker{}

	prober := &worldTestSemanticProber{
		results: map[string][]error{
			"svc-011": {
				nil,
				nil,
			},

			"svc-037": {
				errTransient,
				nil,
			},
		},
	}

	result, err := WaitWorld(
		context.Background(),
		kube,
		prober,
		"arena-retry-world",
		[]string{
			"svc-011",
			"svc-037",
		},
		Options{
			// D9-029: asserts the retry order, not a deadline; 50 ms expired under load.
			Timeout:      5 * time.Second,
			PollInterval: time.Millisecond,
			ProbeTimeout: time.Second,
		},
	)
	if err != nil {
		t.Fatalf(
			"WaitWorld: %v",
			err,
		)
	}

	want := []string{
		"svc-011",
		"svc-037",
		"svc-011",
		"svc-037",
	}

	if !reflect.DeepEqual(
		prober.calls,
		want,
	) {
		t.Fatalf(
			"semantic retry sequence=%v want coherent cycle %v",
			prober.calls,
			want,
		)
	}

	if kube.calls < 2 {
		t.Fatalf(
			"Kubernetes readiness checks=%d want fresh check before retry cycle",
			kube.calls,
		)
	}

	if !result.SemanticReady {
		t.Fatal(
			"recovered multi-entry world did not qualify",
		)
	}
}

func TestGate07WaitWorldRejectsInvalidEntrySetBeforeExternalCalls(
	t *testing.T,
) {
	tests := []struct {
		name    string
		entries []string
	}{
		{
			name:    "empty",
			entries: nil,
		},
		{
			name: "duplicate",
			entries: []string{
				"svc-001",
				"svc-001",
			},
		},
		{
			name: "malformed",
			entries: []string{
				"svc-001",
				"orders",
			},
		},
	}

	for _, tc := range tests {
		t.Run(
			tc.name,
			func(t *testing.T) {
				kube := &worldTestKubernetesChecker{}

				prober := &worldTestSemanticProber{}

				_, err := WaitWorld(
					context.Background(),
					kube,
					prober,
					"arena-invalid-entries",
					tc.entries,
					Options{
						Timeout:      20 * time.Millisecond,
						PollInterval: time.Millisecond,
						ProbeTimeout: 5 * time.Millisecond,
					},
				)

				if err == nil {
					t.Fatal(
						"invalid entry set unexpectedly accepted",
					)
				}

				if kube.calls != 0 {
					t.Fatalf(
						"invalid entries reached Kubernetes calls=%d want 0",
						kube.calls,
					)
				}

				if len(prober.calls) != 0 {
					t.Fatalf(
						"invalid entries reached semantic probes=%v",
						prober.calls,
					)
				}
			},
		)
	}
}

func TestGate07WaitWorldPreservesCallerEntryOrder(
	t *testing.T,
) {
	kube := &worldTestKubernetesChecker{}

	prober := &worldTestSemanticProber{}

	entries := []string{
		"svc-099",
		"svc-003",
		"svc-041",
	}

	_, err := WaitWorld(
		context.Background(),
		kube,
		prober,
		"arena-order",
		entries,
		Options{
			Timeout:      50 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 10 * time.Millisecond,
		},
	)
	if err != nil {
		t.Fatalf(
			"WaitWorld: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		prober.calls,
		entries,
	) {
		t.Fatalf(
			"entry order=%v want deterministic input order %v",
			prober.calls,
			entries,
		)
	}
}

func TestGate07SingleEntryWaitRemainsCompatible(
	t *testing.T,
) {
	kube := &worldTestKubernetesChecker{}

	prober := &worldTestSemanticProber{}

	result, err := Wait(
		context.Background(),
		kube,
		prober,
		"arena-single-compatible",
		"svc-007",
		Options{
			Timeout:      50 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 10 * time.Millisecond,
		},
	)
	if err != nil {
		t.Fatalf(
			"legacy Wait: %v",
			err,
		)
	}

	if result.EntryService != "svc-007" {
		t.Fatalf(
			"legacy EntryService=%q want svc-007",
			result.EntryService,
		)
	}
}
