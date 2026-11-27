package readiness

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
)

const (
	MaxReadinessTimeout = 4 * time.Minute
)

var (
	namespacePattern = regexp.MustCompile(
		`^arena-[a-z0-9-]+$`,
	)

	entryServicePattern = regexp.MustCompile(
		`^svc-[0-9]{3}$`,
	)

	ErrReadinessTimeout = errors.New(
		"world readiness verification timed out",
	)
)

type KubernetesStatus struct {
	ExpectedWorkloads int
	ReadyWorkloads    int
	FailedWorkloads   int

	// RoutesVerified reports that the checker inspected Service routing.
	// ExpectedRoutes is the number of Services the world must route through
	// and RoutableRoutes how many of them have at least one ready endpoint.
	// A Ready Deployment is not yet a reachable one: the first semantic
	// probe is a real request across the world's call graph, so it is only
	// sent once every route has a ready endpoint (D6-PCR-03).
	RoutesVerified bool
	ExpectedRoutes int
	RoutableRoutes int
}

type KubernetesChecker interface {
	Check(
		ctx context.Context,
		namespace string,
	) (KubernetesStatus, error)
}

type SemanticProber interface {
	Probe(
		ctx context.Context,
		namespace string,
		entryService string,
	) error
}

type Options struct {
	Timeout      time.Duration
	PollInterval time.Duration
	ProbeTimeout time.Duration

	// RouteSettle is how long the world must be continuously Kubernetes-
	// and route-ready before the first semantic probe. A ready endpoint is
	// observable in the API before every node's service proxy has
	// programmed it; this small explicit settle covers that propagation.
	// Zero disables it.
	RouteSettle time.Duration
}

type Result struct {
	KubernetesReady bool
	SemanticReady   bool
	EntryService    string
	EntryServices   []string
}

func (o Options) validate() error {
	if o.Timeout <= 0 {
		return fmt.Errorf(
			"readiness timeout must be positive",
		)
	}

	if o.Timeout > MaxReadinessTimeout {
		return fmt.Errorf(
			"readiness timeout %s exceeds maximum %s",
			o.Timeout,
			MaxReadinessTimeout,
		)
	}

	if o.PollInterval <= 0 {
		return fmt.Errorf(
			"readiness poll interval must be positive",
		)
	}

	if o.PollInterval > o.Timeout {
		return fmt.Errorf(
			"readiness poll interval %s exceeds timeout %s",
			o.PollInterval,
			o.Timeout,
		)
	}

	if o.ProbeTimeout <= 0 {
		return fmt.Errorf(
			"semantic probe timeout must be positive",
		)
	}

	if o.ProbeTimeout > o.Timeout {
		return fmt.Errorf(
			"semantic probe timeout %s exceeds readiness timeout %s",
			o.ProbeTimeout,
			o.Timeout,
		)
	}

	if o.RouteSettle < 0 {
		return fmt.Errorf(
			"route settle must not be negative",
		)
	}

	if o.RouteSettle >= o.Timeout {
		return fmt.Errorf(
			"route settle %s must be shorter than readiness timeout %s",
			o.RouteSettle,
			o.Timeout,
		)
	}

	return nil
}

func (s KubernetesStatus) validate() error {
	if s.ExpectedWorkloads <= 0 {
		return fmt.Errorf(
			"expected workloads must be positive",
		)
	}

	if s.ReadyWorkloads < 0 {
		return fmt.Errorf(
			"ready workloads must not be negative",
		)
	}

	if s.FailedWorkloads < 0 {
		return fmt.Errorf(
			"failed workloads must not be negative",
		)
	}

	if s.ReadyWorkloads > s.ExpectedWorkloads {
		return fmt.Errorf(
			"ready workloads %d exceed expected workloads %d",
			s.ReadyWorkloads,
			s.ExpectedWorkloads,
		)
	}

	if s.FailedWorkloads > s.ExpectedWorkloads {
		return fmt.Errorf(
			"failed workloads %d exceed expected workloads %d",
			s.FailedWorkloads,
			s.ExpectedWorkloads,
		)
	}

	if s.ExpectedRoutes < 0 || s.RoutableRoutes < 0 {
		return fmt.Errorf(
			"route counts must not be negative",
		)
	}

	if s.RoutableRoutes > s.ExpectedRoutes {
		return fmt.Errorf(
			"routable routes %d exceed expected routes %d",
			s.RoutableRoutes,
			s.ExpectedRoutes,
		)
	}

	if !s.RoutesVerified &&
		(s.ExpectedRoutes != 0 || s.RoutableRoutes != 0) {
		return fmt.Errorf(
			"route counts reported without route verification",
		)
	}

	return nil
}

func (s KubernetesStatus) fullyReady() bool {
	return s.ExpectedWorkloads > 0 &&
		s.ReadyWorkloads == s.ExpectedWorkloads &&
		s.FailedWorkloads == 0 &&
		s.RoutableRoutes == s.ExpectedRoutes
}

func Wait(
	ctx context.Context,
	kubernetes KubernetesChecker,
	prober SemanticProber,
	namespace string,
	entryService string,
	options Options,
) (Result, error) {
	result := Result{
		EntryService: entryService,
	}

	// Everything below this point can lead to an external call,
	// so all static validation is intentionally completed first.
	if !namespacePattern.MatchString(
		namespace,
	) {
		return result, fmt.Errorf(
			"namespace %q is not a valid Arena namespace",
			namespace,
		)
	}

	if !entryServicePattern.MatchString(
		entryService,
	) {
		return result, fmt.Errorf(
			"entry service %q does not match Arena service identity format",
			entryService,
		)
	}

	if err := options.validate(); err != nil {
		return result, fmt.Errorf(
			"validate readiness options: %w",
			err,
		)
	}

	if kubernetes == nil {
		return result, fmt.Errorf(
			"Kubernetes readiness checker is required",
		)
	}

	if prober == nil {
		return result, fmt.Errorf(
			"semantic prober is required",
		)
	}

	if ctx == nil {
		return result, fmt.Errorf(
			"context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return result, fmt.Errorf(
			"readiness canceled before first external check: %w",
			err,
		)
	}

	readinessContext, cancel := context.WithTimeout(
		ctx,
		options.Timeout,
	)
	defer cancel()

	// readySince is when the current unbroken run of fully-ready
	// (workloads and routes) checks began; zero while not ready.
	var readySince time.Time

	for {
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf(
				"readiness canceled: %w",
				err,
			)
		}

		status, err := kubernetes.Check(
			readinessContext,
			namespace,
		)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return result, fmt.Errorf(
					"readiness canceled during Kubernetes check: %w",
					ctxErr,
				)
			}

			if deadlineReached(readinessContext) {
				return result, readinessTimeout(
					namespace,
				)
			}

			return result, fmt.Errorf(
				"check Kubernetes readiness for %s: %w",
				namespace,
				err,
			)
		}

		// A checker may ignore its context and return stale success.
		// Never consume that success after cancellation or expiry.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return result, fmt.Errorf(
				"readiness canceled during Kubernetes check: %w",
				ctxErr,
			)
		}

		if deadlineReached(readinessContext) {
			return result, readinessTimeout(
				namespace,
			)
		}

		if err := status.validate(); err != nil {
			return result, fmt.Errorf(
				"invalid Kubernetes readiness status for %s: %w",
				namespace,
				err,
			)
		}

		result.KubernetesReady =
			status.fullyReady()

		if !result.KubernetesReady {
			readySince = time.Time{}
		} else if readySince.IsZero() {
			readySince = time.Now()
		}

		// The first semantic probe waits until the world has been
		// continuously ready for RouteSettle (D6-PCR-03).
		settling := result.KubernetesReady &&
			time.Since(readySince) < options.RouteSettle

		if !result.KubernetesReady || settling {
			result.SemanticReady = false

			if err := waitForNextAttempt(
				ctx,
				readinessContext,
				options.PollInterval,
			); err != nil {
				if errors.Is(
					err,
					context.DeadlineExceeded,
				) {
					return result, readinessTimeout(
						namespace,
					)
				}

				return result, fmt.Errorf(
					"readiness canceled while waiting: %w",
					err,
				)
			}

			continue
		}

		// Kubernetes readiness is necessary but never sufficient.
		// Every semantic attempt receives a shorter deadline than
		// the overall world-readiness window.
		probeContext, probeCancel := context.WithTimeout(
			readinessContext,
			options.ProbeTimeout,
		)

		probeErr := prober.Probe(
			probeContext,
			namespace,
			entryService,
		)

		// Capture the probe deadline state before canceling our own child
		// context; calling probeCancel first would make Err report our
		// cleanup cancellation rather than an actual expired deadline.
		probeContextErr := probeContext.Err()
		probeDeadlineExceeded := deadlineReached(
			probeContext,
		)

		probeCancel()

		// A prober may ignore cancellation/deadlines and return nil.
		// Parent cancellation and total-window expiry always win.
		if err := ctx.Err(); err != nil {
			result.SemanticReady = false

			return result, fmt.Errorf(
				"readiness canceled during semantic probe: %w",
				err,
			)
		}

		if deadlineReached(readinessContext) {
			result.SemanticReady = false

			return result, readinessTimeout(
				namespace,
			)
		}

		// Expiry of the shorter probe window invalidates even a nil
		// adapter result. Treat that attempt as semantic failure and
		// permit retry only inside the total readiness window.
		if probeDeadlineExceeded {
			probeErr = context.DeadlineExceeded
		} else if probeContextErr != nil {
			probeErr = probeContextErr
		}

		if probeErr == nil {
			result.SemanticReady = true

			return result, nil
		}

		result.SemanticReady = false

		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf(
				"readiness canceled during semantic probe: %w",
				err,
			)
		}

		if deadlineReached(readinessContext) {
			return result, readinessTimeout(
				namespace,
			)
		}

		// A semantic failure can be transient during startup.
		// Retry only inside the bounded total readiness window.
		if err := waitForNextAttempt(
			ctx,
			readinessContext,
			options.PollInterval,
		); err != nil {
			if errors.Is(
				err,
				context.DeadlineExceeded,
			) {
				return result, readinessTimeout(
					namespace,
				)
			}

			return result, fmt.Errorf(
				"readiness canceled while waiting after semantic failure: %w",
				err,
			)
		}
	}
}

func deadlineReached(
	ctx context.Context,
) bool {
	if errors.Is(
		ctx.Err(),
		context.DeadlineExceeded,
	) {
		return true
	}

	deadline, ok := ctx.Deadline()
	if !ok {
		return false
	}

	// Context deadline notification is timer-driven and can be scheduled
	// slightly after the actual deadline timestamp. Readiness qualification
	// is based on the deadline itself, not when that notification happens.
	return !time.Now().Before(
		deadline,
	)
}

func waitForNextAttempt(
	parent context.Context,
	bounded context.Context,
	delay time.Duration,
) error {
	timer := time.NewTimer(
		delay,
	)
	defer timer.Stop()

	select {
	case <-parent.Done():
		return parent.Err()

	case <-bounded.Done():
		return bounded.Err()

	case <-timer.C:
		if deadlineReached(
			bounded,
		) {
			return context.DeadlineExceeded
		}

		return nil
	}
}

func readinessTimeout(
	namespace string,
) error {
	return fmt.Errorf(
		"%w: namespace %s did not achieve Kubernetes plus semantic readiness",
		ErrReadinessTimeout,
		namespace,
	)
}
