package destroy

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
)

const (
	OwnershipLabel = "arena.aiops/owned"
	OwnershipValue = "true"

	MaxDestroyTimeout = 2 * time.Minute
)

var (
	NamespacePattern = regexp.MustCompile(
		`^arena-[a-z0-9-]+$`,
	)

	ErrNotFound = errors.New(
		"namespace not found",
	)

	ErrVerificationTimeout = errors.New(
		"namespace disappearance verification timed out",
	)
)

type Namespace struct {
	Name       string
	Labels     map[string]string
	Finalizers []string
}

type NamespaceClient interface {
	GetNamespace(
		ctx context.Context,
		name string,
	) (Namespace, error)

	DeleteNamespace(
		ctx context.Context,
		name string,
	) error
}

type Options struct {
	Timeout      time.Duration
	PollInterval time.Duration
	// ActionLockPath, when set, is the ODYS store's STOP/action lock
	// (ActionLockEnv): held from the ownership read through the delete
	// request, never during the wait for the namespace to disappear.
	ActionLockPath string
	// ActionLockWait bounds the wait for it (zero: ActionLockWait).
	ActionLockWait time.Duration
}

type Result struct {
	DeleteRequested bool
	VerifiedGone    bool
	AlreadyAbsent   bool
	// ActionLock is "" (no lock path), "HELD" or "NOT_HELD: <why>".
	ActionLock string
}

func (o Options) validate() error {
	if o.Timeout <= 0 {
		return fmt.Errorf(
			"destroy timeout must be positive",
		)
	}

	if o.Timeout > MaxDestroyTimeout {
		return fmt.Errorf(
			"destroy timeout %s exceeds maximum %s",
			o.Timeout,
			MaxDestroyTimeout,
		)
	}

	if o.PollInterval <= 0 {
		return fmt.Errorf(
			"destroy poll interval must be positive",
		)
	}

	if o.PollInterval > o.Timeout {
		return fmt.Errorf(
			"destroy poll interval %s exceeds timeout %s",
			o.PollInterval,
			o.Timeout,
		)
	}

	return nil
}

func validateNamespace(
	name string,
) error {
	if !NamespacePattern.MatchString(
		name,
	) {
		return fmt.Errorf(
			"namespace %q does not match containment pattern %s",
			name,
			NamespacePattern.String(),
		)
	}

	return nil
}

func Destroy(
	ctx context.Context,
	client NamespaceClient,
	name string,
	options Options,
) (Result, error) {
	var result Result

	// All local validation happens before the Kubernetes client is touched.
	if err := validateNamespace(
		name,
	); err != nil {
		return result, err
	}

	if err := options.validate(); err != nil {
		return result, fmt.Errorf(
			"validate destroy options: %w",
			err,
		)
	}

	if client == nil {
		return result, fmt.Errorf(
			"namespace client is required",
		)
	}

	if ctx == nil {
		return result, fmt.Errorf(
			"context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return result, fmt.Errorf(
			"destroy namespace %s canceled before ownership lookup: %w",
			name,
			err,
		)
	}

	release := func() {}
	if options.ActionLockPath != "" {
		wait := options.ActionLockWait
		if wait <= 0 {
			wait = ActionLockWait
		}

		release, result.ActionLock = acquireActionLock(
			ctx,
			options.ActionLockPath,
			wait,
		)
	}

	released := false
	unlock := func() {
		if !released {
			released = true
			release()
		}
	}
	defer unlock()

	namespace, err := client.GetNamespace(
		ctx,
		name,
	)
	if err != nil {
		if errors.Is(
			err,
			ErrNotFound,
		) {
			result.AlreadyAbsent = true
			result.VerifiedGone = true

			return result, nil
		}

		return result, fmt.Errorf(
			"read namespace %s before destroy: %w",
			name,
			err,
		)
	}

	if namespace.Name != name {
		return result, fmt.Errorf(
			"namespace lookup returned unexpected identity %q for target %q",
			namespace.Name,
			name,
		)
	}

	if namespace.Labels == nil ||
		namespace.Labels[OwnershipLabel] != OwnershipValue {
		return result, fmt.Errorf(
			"namespace %s does not carry required ownership label %s=%s",
			name,
			OwnershipLabel,
			OwnershipValue,
		)
	}

	// Ownership verification and mutation are deliberately separated by
	// another cancellation check. A client may ignore context cancellation,
	// so Destroy itself must fail closed before requesting mutation.
	if err := ctx.Err(); err != nil {
		return result, fmt.Errorf(
			"destroy namespace %s canceled before delete: %w",
			name,
			err,
		)
	}

	// Exactly one delete request is permitted.
	// There is intentionally no finalizer-removal capability.
	err = client.DeleteNamespace(
		ctx,
		name,
	)

	result.DeleteRequested = true

	unlock() // the release is requested; waiting for it to finish needs no lock

	if err != nil &&
		!errors.Is(
			err,
			ErrNotFound,
		) {
		return result, fmt.Errorf(
			"request namespace deletion for %s: %w",
			name,
			err,
		)
	}

	if err := verifyGone(
		ctx,
		client,
		name,
		options,
	); err != nil {
		return result, err
	}

	result.VerifiedGone = true

	return result, nil
}

func verifyGone(
	ctx context.Context,
	client NamespaceClient,
	name string,
	options Options,
) error {
	// Verify immediately before sleeping. This makes ordinary successful
	// deletion and delete/NotFound races complete without unnecessary delay.
	gone, err := namespaceGone(
		ctx,
		client,
		name,
	)
	if err != nil {
		return err
	}

	if gone {
		return nil
	}

	timer := time.NewTimer(
		options.Timeout,
	)
	defer timer.Stop()

	ticker := time.NewTicker(
		options.PollInterval,
	)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf(
				"verify namespace %s disappearance: %w",
				name,
				ctx.Err(),
			)

		case <-timer.C:
			return fmt.Errorf(
				"%w: namespace %s remained present after %s",
				ErrVerificationTimeout,
				name,
				options.Timeout,
			)

		case <-ticker.C:
			gone, err := namespaceGone(
				ctx,
				client,
				name,
			)
			if err != nil {
				return err
			}

			if gone {
				return nil
			}
		}
	}
}

func namespaceGone(
	ctx context.Context,
	client NamespaceClient,
	name string,
) (bool, error) {
	namespace, err := client.GetNamespace(
		ctx,
		name,
	)

	if err != nil {
		if errors.Is(
			err,
			ErrNotFound,
		) {
			return true, nil
		}

		return false, fmt.Errorf(
			"verify namespace %s disappearance: %w",
			name,
			err,
		)
	}

	if namespace.Name != name {
		return false, fmt.Errorf(
			"namespace verification returned unexpected identity %q for target %q",
			namespace.Name,
			name,
		)
	}

	return false, nil
}
