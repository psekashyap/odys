package destroy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var (
	errHostileGet    = errors.New("hostile get failure")
	errHostileDelete = errors.New("hostile delete failure")
	errHostileVerify = errors.New("hostile verification failure")
)

func TestGate06PreCanceledContextCannotReachDelete(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(
		context.Background(),
	)
	cancel()

	client := &fakeNamespaceClient{
		namespace: gate06OwnedNamespace(
			"arena-canceled",
		),
		disappearAfterDelete: true,
	}

	_, err := Destroy(
		ctx,
		client,
		"arena-canceled",
		gate06Options(),
	)

	if err == nil {
		t.Fatal(
			"pre-canceled context unexpectedly permitted destroy",
		)
	}

	if client.deleteCalls != 0 {
		t.Fatalf(
			"pre-canceled context reached delete calls=%d want 0",
			client.deleteCalls,
		)
	}
}

func TestGate06CancellationDuringOwnershipGetCannotReachDelete(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(
		context.Background(),
	)

	client := &cancelDuringGetClient{
		namespace: *gate06OwnedNamespace(
			"arena-cancel-during-get",
		),
		cancel: cancel,
	}

	_, err := Destroy(
		ctx,
		client,
		"arena-cancel-during-get",
		gate06Options(),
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

	if client.getCalls != 1 {
		t.Fatalf(
			"ownership GET calls=%d want 1",
			client.getCalls,
		)
	}

	if client.deleteCalls != 0 {
		t.Fatalf(
			"cancellation during ownership GET reached delete calls=%d want 0",
			client.deleteCalls,
		)
	}
}

type cancelDuringGetClient struct {
	namespace Namespace
	cancel    context.CancelFunc

	getCalls    int
	deleteCalls int
}

func (c *cancelDuringGetClient) GetNamespace(
	_ context.Context,
	_ string,
) (Namespace, error) {
	c.getCalls++

	c.cancel()

	return c.namespace, nil
}

func (c *cancelDuringGetClient) DeleteNamespace(
	_ context.Context,
	_ string,
) error {
	c.deleteCalls++

	return nil
}

func TestGate06InitialGetFailureCannotReachDelete(
	t *testing.T,
) {
	client := &initialGetFailureClient{
		err: errHostileGet,
	}

	_, err := Destroy(
		context.Background(),
		client,
		"arena-get-failure",
		gate06Options(),
	)

	if !errors.Is(
		err,
		errHostileGet,
	) {
		t.Fatalf(
			"error=%v want wrapped hostile GET failure",
			err,
		)
	}

	if client.deleteCalls != 0 {
		t.Fatalf(
			"GET failure reached delete calls=%d want 0",
			client.deleteCalls,
		)
	}
}

type initialGetFailureClient struct {
	err         error
	getCalls    int
	deleteCalls int
}

func (c *initialGetFailureClient) GetNamespace(
	_ context.Context,
	_ string,
) (Namespace, error) {
	c.getCalls++

	return Namespace{}, c.err
}

func (c *initialGetFailureClient) DeleteNamespace(
	_ context.Context,
	_ string,
) error {
	c.deleteCalls++

	return nil
}

func TestGate06DeleteFailureDoesNotRetryDelete(
	t *testing.T,
) {
	client := &deleteFailureClient{
		namespace: gate06OwnedNamespace(
			"arena-delete-failure",
		),
		err: errHostileDelete,
	}

	result, err := Destroy(
		context.Background(),
		client,
		"arena-delete-failure",
		gate06Options(),
	)

	if !errors.Is(
		err,
		errHostileDelete,
	) {
		t.Fatalf(
			"error=%v want wrapped hostile DELETE failure",
			err,
		)
	}

	if !result.DeleteRequested {
		t.Fatal(
			"result should record attempted delete",
		)
	}

	if result.VerifiedGone {
		t.Fatal(
			"failed DELETE unexpectedly reported namespace gone",
		)
	}

	if client.deleteCalls != 1 {
		t.Fatalf(
			"delete failure triggered calls=%d want exactly 1",
			client.deleteCalls,
		)
	}

	if client.getCalls != 1 {
		t.Fatalf(
			"delete failure should stop after ownership GET; gets=%d",
			client.getCalls,
		)
	}
}

type deleteFailureClient struct {
	namespace *Namespace
	err       error

	getCalls    int
	deleteCalls int
}

func (c *deleteFailureClient) GetNamespace(
	_ context.Context,
	name string,
) (Namespace, error) {
	c.getCalls++

	if c.namespace == nil ||
		c.namespace.Name != name {
		return Namespace{}, ErrNotFound
	}

	return *c.namespace, nil
}

func (c *deleteFailureClient) DeleteNamespace(
	_ context.Context,
	_ string,
) error {
	c.deleteCalls++

	return c.err
}

func TestGate06WrongNamespaceIdentityCannotReachDelete(
	t *testing.T,
) {
	client := &wrongIdentityClient{
		returned: Namespace{
			Name: "arena-someone-else",
			Labels: map[string]string{
				OwnershipLabel: OwnershipValue,
			},
		},
	}

	_, err := Destroy(
		context.Background(),
		client,
		"arena-target",
		gate06Options(),
	)

	if err == nil {
		t.Fatal(
			"wrong namespace identity unexpectedly accepted",
		)
	}

	if client.deleteCalls != 0 {
		t.Fatalf(
			"wrong namespace identity reached delete calls=%d want 0",
			client.deleteCalls,
		)
	}
}

type wrongIdentityClient struct {
	returned Namespace

	getCalls    int
	deleteCalls int
}

func (c *wrongIdentityClient) GetNamespace(
	_ context.Context,
	_ string,
) (Namespace, error) {
	c.getCalls++

	return c.returned, nil
}

func (c *wrongIdentityClient) DeleteNamespace(
	_ context.Context,
	_ string,
) error {
	c.deleteCalls++

	return nil
}

func TestGate06VerificationGetFailureDoesNotIssueSecondDelete(
	t *testing.T,
) {
	client := &verificationFailureClient{
		namespace: gate06OwnedNamespace(
			"arena-verify-failure",
		),
	}

	result, err := Destroy(
		context.Background(),
		client,
		"arena-verify-failure",
		gate06Options(),
	)

	if !errors.Is(
		err,
		errHostileVerify,
	) {
		t.Fatalf(
			"error=%v want wrapped verification failure",
			err,
		)
	}

	if !result.DeleteRequested {
		t.Fatal(
			"delete should have been requested before verification failure",
		)
	}

	if result.VerifiedGone {
		t.Fatal(
			"verification failure unexpectedly reported gone",
		)
	}

	if client.deleteCalls != 1 {
		t.Fatalf(
			"verification failure triggered delete calls=%d want exactly 1",
			client.deleteCalls,
		)
	}
}

type verificationFailureClient struct {
	namespace *Namespace

	getCalls    int
	deleteCalls int
}

func (c *verificationFailureClient) GetNamespace(
	_ context.Context,
	name string,
) (Namespace, error) {
	c.getCalls++

	if c.getCalls == 1 {
		return *c.namespace, nil
	}

	return Namespace{}, errHostileVerify
}

func (c *verificationFailureClient) DeleteNamespace(
	_ context.Context,
	_ string,
) error {
	c.deleteCalls++

	return nil
}

func TestGate06ProlongedTerminationNeverCreatesDeleteStorm(
	t *testing.T,
) {
	client := &fakeNamespaceClient{
		namespace: gate06OwnedNamespace(
			"arena-prolonged",
		),
		keepTerminating: true,
	}

	result, err := Destroy(
		context.Background(),
		client,
		"arena-prolonged",
		Options{
			Timeout:      15 * time.Millisecond,
			PollInterval: time.Millisecond,
		},
	)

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
			"delete request not recorded",
		)
	}

	if client.deleteCalls != 1 {
		t.Fatalf(
			"prolonged termination caused delete storm calls=%d want 1",
			client.deleteCalls,
		)
	}

	if client.getCalls < 2 {
		t.Fatalf(
			"verification did not poll; get calls=%d",
			client.getCalls,
		)
	}
}

func TestGate06OperationalErrorsDoNotLeakNamespaceMetadata(
	t *testing.T,
) {
	secret := "do-not-leak-this-label-value"

	client := &metadataErrorClient{
		namespace: Namespace{
			Name: "arena-error-safety",
			Labels: map[string]string{
				OwnershipLabel: OwnershipValue,
				"private":      secret,
			},
		},
	}

	_, err := Destroy(
		context.Background(),
		client,
		"arena-error-safety",
		gate06Options(),
	)

	if err == nil {
		t.Fatal(
			"expected hostile delete error",
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatal(
			"destroy error leaked namespace metadata",
		)
	}
}

type metadataErrorClient struct {
	namespace Namespace
}

func (c *metadataErrorClient) GetNamespace(
	_ context.Context,
	_ string,
) (Namespace, error) {
	return c.namespace, nil
}

func (c *metadataErrorClient) DeleteNamespace(
	_ context.Context,
	_ string,
) error {
	return errors.New(
		"simulated Kubernetes delete failure",
	)
}
