package destroy

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeNamespaceClient struct {
	mu sync.Mutex

	namespace *Namespace

	deleteCalls int
	getCalls    int

	disappearAfterDelete bool
	keepTerminating      bool
}

func (f *fakeNamespaceClient) GetNamespace(
	_ context.Context,
	name string,
) (Namespace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.getCalls++

	if f.namespace == nil ||
		f.namespace.Name != name {
		return Namespace{}, ErrNotFound
	}

	if f.deleteCalls > 0 &&
		f.disappearAfterDelete &&
		!f.keepTerminating {
		return Namespace{}, ErrNotFound
	}

	return *f.namespace, nil
}

func (f *fakeNamespaceClient) DeleteNamespace(
	_ context.Context,
	name string,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.namespace == nil ||
		f.namespace.Name != name {
		return ErrNotFound
	}

	f.deleteCalls++

	return nil
}

func gate06OwnedNamespace(
	name string,
) *Namespace {
	return &Namespace{
		Name: name,
		Labels: map[string]string{
			OwnershipLabel: OwnershipValue,
		},
	}
}

func gate06Options() Options {
	return Options{
		Timeout:      250 * time.Millisecond,
		PollInterval: time.Millisecond,
	}
}

func TestGate06RejectsNamespaceOutsideArenaPatternBeforeLookup(
	t *testing.T,
) {
	invalid := []string{
		"",
		"arena",
		"prod",
		"default",
		"kube-system",
		"arena_prod",
		"arena/evil",
		"arena-../prod",
		"prefix-arena-test",
		"ARENA-test",
	}

	for _, name := range invalid {
		t.Run(name, func(t *testing.T) {
			client := &fakeNamespaceClient{
				namespace: gate06OwnedNamespace(
					"arena-safe",
				),
			}

			_, err := Destroy(
				context.Background(),
				client,
				name,
				gate06Options(),
			)

			if err == nil {
				t.Fatalf(
					"unsafe namespace %q unexpectedly accepted",
					name,
				)
			}

			if client.getCalls != 0 {
				t.Fatalf(
					"unsafe namespace %q reached Kubernetes lookup",
					name,
				)
			}

			if client.deleteCalls != 0 {
				t.Fatalf(
					"unsafe namespace %q reached delete",
					name,
				)
			}
		})
	}
}

func TestGate06RequiresOwnershipLabelBeforeDelete(
	t *testing.T,
) {
	tests := []struct {
		name   string
		labels map[string]string
	}{
		{
			name:   "missing labels",
			labels: nil,
		},
		{
			name: "missing ownership label",
			labels: map[string]string{
				"app": "arena",
			},
		},
		{
			name: "false ownership label",
			labels: map[string]string{
				OwnershipLabel: "false",
			},
		},
		{
			name: "lookalike ownership label",
			labels: map[string]string{
				"arena.aiops/owner": OwnershipValue,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeNamespaceClient{
				namespace: &Namespace{
					Name:   "arena-owned-check",
					Labels: tc.labels,
				},
			}

			_, err := Destroy(
				context.Background(),
				client,
				"arena-owned-check",
				gate06Options(),
			)

			if err == nil {
				t.Fatal(
					"namespace without exact ownership label unexpectedly deleted",
				)
			}

			if client.deleteCalls != 0 {
				t.Fatalf(
					"delete calls=%d want 0",
					client.deleteCalls,
				)
			}
		})
	}
}

func TestGate06DeletesOwnedArenaNamespaceAndVerifiesGone(
	t *testing.T,
) {
	client := &fakeNamespaceClient{
		namespace: gate06OwnedNamespace(
			"arena-episode-001",
		),
		disappearAfterDelete: true,
	}

	result, err := Destroy(
		context.Background(),
		client,
		"arena-episode-001",
		gate06Options(),
	)
	if err != nil {
		t.Fatalf(
			"destroy owned Arena namespace: %v",
			err,
		)
	}

	if !result.DeleteRequested {
		t.Fatal(
			"destroy did not record delete request",
		)
	}

	if !result.VerifiedGone {
		t.Fatal(
			"destroy returned success without verifying namespace disappearance",
		)
	}

	if result.AlreadyAbsent {
		t.Fatal(
			"existing namespace incorrectly marked already absent",
		)
	}

	if client.deleteCalls != 1 {
		t.Fatalf(
			"delete calls=%d want exactly 1",
			client.deleteCalls,
		)
	}

	if client.getCalls < 2 {
		t.Fatalf(
			"get calls=%d want initial ownership read + disappearance verification",
			client.getCalls,
		)
	}
}

func TestGate06AlreadyAbsentIsIdempotentSuccess(
	t *testing.T,
) {
	client := &fakeNamespaceClient{}

	result, err := Destroy(
		context.Background(),
		client,
		"arena-already-gone",
		gate06Options(),
	)
	if err != nil {
		t.Fatalf(
			"destroy already-absent namespace: %v",
			err,
		)
	}

	if !result.AlreadyAbsent {
		t.Fatal(
			"already-absent namespace not reported idempotently",
		)
	}

	if !result.VerifiedGone {
		t.Fatal(
			"already-absent namespace should be verified gone",
		)
	}

	if result.DeleteRequested {
		t.Fatal(
			"already-absent namespace unexpectedly received delete request",
		)
	}

	if client.deleteCalls != 0 {
		t.Fatalf(
			"delete calls=%d want 0",
			client.deleteCalls,
		)
	}
}

func TestGate06RepeatedDestroyIsIdempotent(
	t *testing.T,
) {
	client := &fakeNamespaceClient{
		namespace: gate06OwnedNamespace(
			"arena-repeat",
		),
		disappearAfterDelete: true,
	}

	first, err := Destroy(
		context.Background(),
		client,
		"arena-repeat",
		gate06Options(),
	)
	if err != nil {
		t.Fatalf(
			"first destroy: %v",
			err,
		)
	}

	if !first.VerifiedGone ||
		!first.DeleteRequested {
		t.Fatalf(
			"first result=%+v",
			first,
		)
	}

	second, err := Destroy(
		context.Background(),
		client,
		"arena-repeat",
		gate06Options(),
	)
	if err != nil {
		t.Fatalf(
			"second destroy: %v",
			err,
		)
	}

	if !second.AlreadyAbsent ||
		!second.VerifiedGone {
		t.Fatalf(
			"second idempotent result=%+v",
			second,
		)
	}

	if client.deleteCalls != 1 {
		t.Fatalf(
			"repeated destroy delete calls=%d want exactly 1 total",
			client.deleteCalls,
		)
	}
}

func TestGate06FinalizerBlockedNamespaceTimesOutWithoutUnsafeMutation(
	t *testing.T,
) {
	client := &fakeNamespaceClient{
		namespace: &Namespace{
			Name: "arena-finalizer",
			Labels: map[string]string{
				OwnershipLabel: OwnershipValue,
			},
			Finalizers: []string{
				"example.invalid/protect",
			},
		},
		keepTerminating: true,
	}

	options := Options{
		Timeout:      20 * time.Millisecond,
		PollInterval: time.Millisecond,
	}

	result, err := Destroy(
		context.Background(),
		client,
		"arena-finalizer",
		options,
	)

	if err == nil {
		t.Fatal(
			"finalizer-blocked namespace unexpectedly reported successful destruction",
		)
	}

	if !errors.Is(
		err,
		ErrVerificationTimeout,
	) {
		t.Fatalf(
			"error=%v want ErrVerificationTimeout",
			err,
		)
	}

	if !result.DeleteRequested {
		t.Fatal(
			"delete should have been requested before bounded verification timeout",
		)
	}

	if result.VerifiedGone {
		t.Fatal(
			"finalizer-blocked namespace incorrectly reported gone",
		)
	}

	if client.deleteCalls != 1 {
		t.Fatalf(
			"delete calls=%d want exactly 1; no delete storm",
			client.deleteCalls,
		)
	}
}

func TestGate06DestroyOptionsMustBeExplicitlyBounded(
	t *testing.T,
) {
	tests := []Options{
		{},
		{
			Timeout:      0,
			PollInterval: time.Millisecond,
		},
		{
			Timeout:      -time.Second,
			PollInterval: time.Millisecond,
		},
		{
			Timeout:      time.Second,
			PollInterval: 0,
		},
		{
			Timeout:      time.Second,
			PollInterval: -time.Millisecond,
		},
		{
			Timeout:      MaxDestroyTimeout + time.Second,
			PollInterval: time.Millisecond,
		},
	}

	for _, options := range tests {
		client := &fakeNamespaceClient{}

		_, err := Destroy(
			context.Background(),
			client,
			"arena-bounds",
			options,
		)

		if err == nil {
			t.Fatalf(
				"unbounded/invalid options unexpectedly accepted: %+v",
				options,
			)
		}

		if client.getCalls != 0 ||
			client.deleteCalls != 0 {
			t.Fatalf(
				"invalid options caused Kubernetes calls: gets=%d deletes=%d",
				client.getCalls,
				client.deleteCalls,
			)
		}
	}
}

func TestGate06DeleteNotFoundRaceIsIdempotent(
	t *testing.T,
) {
	client := &deleteNotFoundRaceClient{
		namespace: gate06OwnedNamespace(
			"arena-delete-race",
		),
	}

	result, err := Destroy(
		context.Background(),
		client,
		"arena-delete-race",
		gate06Options(),
	)
	if err != nil {
		t.Fatalf(
			"destroy delete/not-found race: %v",
			err,
		)
	}

	if !result.VerifiedGone {
		t.Fatal(
			"delete/not-found race did not verify namespace gone",
		)
	}

	if client.deleteCalls != 1 {
		t.Fatalf(
			"delete calls=%d want 1",
			client.deleteCalls,
		)
	}
}

type deleteNotFoundRaceClient struct {
	namespace   *Namespace
	deleteCalls int
	getCalls    int
}

func (f *deleteNotFoundRaceClient) GetNamespace(
	_ context.Context,
	name string,
) (Namespace, error) {
	f.getCalls++

	if f.namespace == nil ||
		f.namespace.Name != name {
		return Namespace{}, ErrNotFound
	}

	return *f.namespace, nil
}

func (f *deleteNotFoundRaceClient) DeleteNamespace(
	_ context.Context,
	name string,
) error {
	f.deleteCalls++
	f.namespace = nil

	return ErrNotFound
}

func TestGate06OwnershipCheckIsExactNotSubstringBased(
	t *testing.T,
) {
	client := &fakeNamespaceClient{
		namespace: &Namespace{
			Name: "arena-label",
			Labels: map[string]string{
				OwnershipLabel: "true-but-not-really",
			},
		},
	}

	_, err := Destroy(
		context.Background(),
		client,
		"arena-label",
		gate06Options(),
	)

	if err == nil {
		t.Fatal(
			"substring-like ownership value unexpectedly accepted",
		)
	}

	if client.deleteCalls != 0 {
		t.Fatal(
			"ownership mismatch reached delete",
		)
	}
}

func TestGate06NamespaceValidationMatchesFrozenContainmentPattern(
	t *testing.T,
) {
	valid := []string{
		"arena-a",
		"arena-123",
		"arena-a-b-c",
		"arena-0",
	}

	for _, name := range valid {
		if !NamespacePattern.MatchString(
			name,
		) {
			t.Fatalf(
				"frozen valid namespace %q rejected by %s",
				name,
				NamespacePattern.String(),
			)
		}
	}

	if got := NamespacePattern.String(); got !=
		`^arena-[a-z0-9-]+$` {
		t.Fatalf(
			"namespace containment regex=%q want frozen %q",
			got,
			`^arena-[a-z0-9-]+$`,
		)
	}
}

func TestGate06TimeoutErrorNamesNamespaceWithoutLeakingLabels(
	t *testing.T,
) {
	secret := "private-evaluator-data"

	client := &fakeNamespaceClient{
		namespace: &Namespace{
			Name: "arena-timeout",
			Labels: map[string]string{
				OwnershipLabel: OwnershipValue,
				"private":      secret,
			},
			Finalizers: []string{
				"example.invalid/protect",
			},
		},
		keepTerminating: true,
	}

	_, err := Destroy(
		context.Background(),
		client,
		"arena-timeout",
		Options{
			Timeout:      10 * time.Millisecond,
			PollInterval: time.Millisecond,
		},
	)

	if err == nil {
		t.Fatal(
			"expected bounded timeout",
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatal(
			"destroy error leaked namespace label contents",
		)
	}

	if !strings.Contains(
		err.Error(),
		"arena-timeout",
	) {
		t.Fatalf(
			"destroy timeout error=%q does not identify target namespace",
			err,
		)
	}
}
