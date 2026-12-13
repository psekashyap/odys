package liveworld

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

// deployFailure is one fatal deploy-sequence outcome: the exit code the CLI
// returns and the exact diagnostic it prints. Keeping the message with the
// code (instead of printing at the failure site) is what lets arena-ctl and
// the Gate-B live Environment share one sequence without either of them
// owning a second copy of it.
type deployFailure struct {
	code   int
	format string
	args   []any
}

func (f *deployFailure) Error() string {
	return strings.TrimRight(fmt.Sprintf(f.format, f.args...), "\n")
}

// reporter emits a diagnostic at the instant the sequence produces it. The
// fatal diagnostic must be emitted BEFORE deployWorld returns, because the
// qualification-traffic cleanup runs in a deferred call and the original contract requires
// the original failure to precede any cleanup failure
// (TestD4BLK9CleanupFailureDoesNotMaskQualificationFailure).
type reporter func(format string, args ...any)

func (report reporter) failed(format string, args ...any) *deployFailure {
	report(format, args...)

	return &deployFailure{code: 1, format: format, args: args}
}

// misconfigured is the exit-2 configuration error.
func (report reporter) misconfigured(message string) *deployFailure {
	const format = "arena-ctl deploy: configuration error: %s\n"
	report(format, message)

	return &deployFailure{code: 2, format: format, args: []any{message}}
}

// deployOutcome is a completed deploy: the prepared deployment (which binds
// the execution bundle, cluster identity and traffic decision) and the
// readiness result the world qualified with.
type deployOutcome struct {
	Prepared  PreparedDeployment
	Readiness readiness.Result
}

// deployWorld is THE deploy sequence: prepare, baseline readiness,
// traffic-ingress readiness, async qualification, traffic activation,
// complete-world readiness and post-activation traffic qualification, with
// qualification-traffic cleanup on any failure after activation.
//
// It is the unchanged original arena-ctl runDeploy body, with its
// diagnostics returned rather than printed. runDeploy prints them and
// returns the code; the live episode Environment turns the same failure into
// an error. There is exactly one implementation, so the two cannot drift.
//
// report receives the non-fatal diagnostics the sequence emits (today only
// the qualification-traffic cleanup failure, which never changes the
// outcome).
func deployWorld(
	ctx context.Context,
	args []string,
	dependencies Dependencies,
	emit reporter,
) (deployOutcome, *deployFailure) {
	var out deployOutcome

	if emit == nil {
		emit = func(string, ...any) {}
	}

	prepared, failure := prepareWorld(ctx, args, dependencies, emit)
	if failure != nil {
		return out, failure
	}
	out.Prepared = clonePreparedDeployment(prepared)

	result, failure := readyWorld(ctx, prepared, dependencies, emit)
	if failure != nil {
		return out, failure
	}
	out.Readiness = result

	return out, nil
}

// prepareWorld is the first half of the sequence: generate the world, verify
// build provenance, prepare the immutable Kind runtime image, observe
// cluster identity, verify capacity, provision MinIO credentials, record the
// private world artifact and apply the baseline manifests. It returns once
// the baseline world exists in the cluster, before anything is ready.
func prepareWorld(
	ctx context.Context,
	args []string,
	dependencies Dependencies,
	emit reporter,
) (PreparedDeployment, *deployFailure) {
	var out PreparedDeployment

	if emit == nil {
		emit = func(string, ...any) {}
	}
	report := reporter(emit)

	if dependencies.DeployBackend == nil {
		return out, report.misconfigured("deploy backend is required")
	}

	if dependencies.KubernetesChecker == nil {
		return out, report.misconfigured("Kubernetes readiness checker is required")
	}

	if dependencies.ServiceURLResolver == nil {
		return out, report.misconfigured("service URL resolver is required")
	}

	if dependencies.HTTPClient == nil {
		return out, report.misconfigured("HTTP client is required")
	}

	if err := ctx.Err(); err != nil {
		return out, report.failed("arena-ctl deploy: canceled before deployment: %v\n", err)
	}

	prepared, err := dependencies.DeployBackend.Prepare(
		ctx,
		append(
			[]string(nil),
			args...,
		),
	)
	if err != nil {
		return out, report.failed("arena-ctl deploy: baseline deployment failed: %v\n", err)
	}

	if err := validatePreparedDeployment(
		prepared,
	); err != nil {
		return out, report.failed("arena-ctl deploy: invalid prepared-deployment contract: %v\n", err)
	}

	return clonePreparedDeployment(prepared), nil
}

// readyWorld is the second half: baseline readiness, traffic-ingress
// readiness, async qualification, traffic activation, complete-world
// readiness and post-activation traffic qualification. It returns once every
// workload of the complete world is ready, and cleans up the qualification
// traffic if anything after activation fails.
func readyWorld(
	ctx context.Context,
	prepared PreparedDeployment,
	dependencies Dependencies,
	emit reporter,
) (readiness.Result, *deployFailure) {
	var out readiness.Result

	if emit == nil {
		emit = func(string, ...any) {}
	}
	report := reporter(emit)

	semanticProber := readiness.HTTPProber{
		Client:   dependencies.HTTPClient,
		Resolver: dependencies.ServiceURLResolver,
	}

	qualify := func(
		world DeployedWorld,
	) (readiness.Result, error) {
		kubernetesChecker := boundWorldKubernetesChecker{
			checker: dependencies.KubernetesChecker,
			world: cloneDeployedWorld(
				world,
			),
		}

		return readiness.WaitWorld(
			ctx,
			kubernetesChecker,
			semanticProber,
			world.Namespace,
			world.EntryServices,
			dependencies.ReadinessOptions,
		)
	}

	if err := ctx.Err(); err != nil {
		return out, report.failed("arena-ctl deploy: canceled before baseline readiness qualification: %v\n", err)
	}

	baselineResult, err := qualify(
		prepared.BaselineWorld,
	)
	if err != nil {
		return out, report.failed(
			"arena-ctl deploy: baseline readiness qualification failed for namespace %s: %v\n",
			prepared.BaselineWorld.Namespace,
			err,
		)
	}

	if !baselineResult.KubernetesReady ||
		!baselineResult.SemanticReady {
		return out, report.failed(
			"arena-ctl deploy: baseline readiness returned incomplete qualification for namespace %s\n",
			prepared.BaselineWorld.Namespace,
		)
	}

	if len(prepared.trafficIngress) > 0 {
		ingressWorld := cloneDeployedWorld(
			prepared.BaselineWorld,
		)
		ingressWorld.EntryServices = append(
			[]string(nil),
			prepared.trafficIngress...,
		)

		if err := ctx.Err(); err != nil {
			return out, report.failed("arena-ctl deploy: canceled before traffic-ingress qualification: %v\n", err)
		}

		ingressResult, err := qualify(
			ingressWorld,
		)
		if err != nil {
			return out, report.failed(
				"arena-ctl deploy: traffic-ingress qualification failed for namespace %s: %v\n",
				prepared.BaselineWorld.Namespace,
				err,
			)
		}

		if !ingressResult.KubernetesReady ||
			!ingressResult.SemanticReady {
			return out, report.failed(
				"arena-ctl deploy: traffic-ingress qualification returned incomplete qualification for namespace %s\n",
				prepared.BaselineWorld.Namespace,
			)
		}
	}

	if len(prepared.asyncExpectations) > 0 &&
		dependencies.AsyncVerifier == nil {
		return out, report.failed(
			"arena-ctl deploy: async qualification verifier is required for namespace %s\n",
			prepared.BaselineWorld.Namespace,
		)
	}

	if dependencies.AsyncVerifier != nil {
		if err := dependencies.AsyncVerifier.Verify(
			ctx,
			clonePreparedDeployment(prepared),
		); err != nil {
			return out, report.failed(
				"arena-ctl deploy: async qualification failed for namespace %s: %v\n",
				prepared.BaselineWorld.Namespace,
				err,
			)
		}
	}

	if len(prepared.trafficManifestBytes) > 0 &&
		dependencies.TrafficVerifier == nil {
		return out, report.failed("arena-ctl deploy: traffic phase requires TrafficVerifier\n")
	}

	if err := ctx.Err(); err != nil {
		return out, report.failed("arena-ctl deploy: canceled before traffic activation: %v\n", err)
	}

	if err := dependencies.DeployBackend.ActivateTraffic(
		ctx,
		clonePreparedDeployment(
			prepared,
		),
	); err != nil {
		return out, report.failed(
			"arena-ctl deploy: traffic activation failed for namespace %s: %v\n",
			prepared.CompleteWorld.Namespace,
			err,
		)
	}

	trafficCleanupRequired :=
		len(prepared.trafficManifestBytes) > 0

	defer func() {
		if !trafficCleanupRequired {
			return
		}

		if cleanupErr :=
			cleanupTrafficAfterActivationFailure(
				dependencies.DeployBackend,
				prepared,
			); cleanupErr != nil {

			emit(
				"arena-ctl deploy: qualification traffic cleanup failed for namespace %s: %v\n",
				prepared.CompleteWorld.Namespace,
				cleanupErr,
			)
		}
	}()

	finalResult := baselineResult

	if !sameDeployedWorld(
		prepared.BaselineWorld,
		prepared.CompleteWorld,
	) {
		if err := ctx.Err(); err != nil {
			return out, report.failed("arena-ctl deploy: canceled before complete-world readiness qualification: %v\n", err)
		}

		finalResult, err = qualify(
			prepared.CompleteWorld,
		)
		if err != nil {
			return out, report.failed(
				"arena-ctl deploy: complete-world readiness qualification failed for namespace %s: %v\n",
				prepared.CompleteWorld.Namespace,
				err,
			)
		}

		if !finalResult.KubernetesReady ||
			!finalResult.SemanticReady {
			return out, report.failed(
				"arena-ctl deploy: complete-world readiness returned incomplete qualification for namespace %s\n",
				prepared.CompleteWorld.Namespace,
			)
		}
	}

	if dependencies.TrafficVerifier != nil {
		if err := ctx.Err(); err != nil {
			return out, report.failed("arena-ctl deploy: canceled before post-activation traffic qualification: %v\n", err)
		}

		if err := dependencies.TrafficVerifier.Verify(
			ctx,
			clonePreparedDeployment(
				prepared,
			),
		); err != nil {
			return out, report.failed(
				"arena-ctl deploy: post-activation traffic qualification failed for namespace %s: %v\n",
				prepared.CompleteWorld.Namespace,
				err,
			)
		}
	}

	trafficCleanupRequired = false

	return finalResult, nil
}

// runDeploy is the CLI shell over deployWorld: it prints what the sequence
// reports and maps the failure to an exit code. It holds no deploy step of
// its own.
func runDeploy(
	ctx context.Context,
	args []string,
	dependencies Dependencies,
	stdout io.Writer,
	stderr io.Writer,
) int {
	outcome, failure := deployWorld(
		ctx,
		args,
		dependencies,
		func(format string, args ...any) {
			_, _ = fmt.Fprintf(stderr, format, args...)
		},
	)
	if failure != nil {
		// deployWorld already reported it, in sequence order.
		return failure.code
	}

	_, _ = fmt.Fprintf(
		stdout,
		"arena-ctl deploy: namespace %s ready via entries %s\n",
		outcome.Prepared.CompleteWorld.Namespace,
		strings.Join(
			outcome.Readiness.EntryServices,
			",",
		),
	)

	return 0
}
