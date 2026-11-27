// Package liveworld is the production live-world control plane: world
// generation and materialization, immutable Kind runtime-image preparation,
// build-provenance verification, kubectl apply, cluster identity and
// capacity, semantic readiness, async and traffic qualification, Prometheus
// range collection, episode log collection, trace readback and namespace
// destroy.
//
// It is the ONE implementation of each of those capabilities. cmd/arena-ctl
// is a thin CLI over Run; the Gate-B live episode Environment
// (internal/liveenv) drives the same exported entry points. Neither holds a
// second Kubernetes client, kubectl abstraction, Prometheus client, deploy
// executor, traffic implementation, destroy implementation or qualification
// machinery.
//
// This package was extracted verbatim from cmd/arena-ctl package main at
// DAY4_FINAL; every identifier and every Day-4 regression test moved with it
// unchanged.
package liveworld

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/psekashyap/odys/arena/internal/readiness"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type DeployedWorld struct {
	Namespace string

	EntryServices []string

	// ExpectedWorkloads is deploy truth, not Kubernetes discovery.
	// The readiness checker must account for this exact set.
	ExpectedWorkloads []string
}

type asyncExpectation struct {
	Provider        string
	Queue           string
	Consumer        string
	Producer        string
	BackingResource string
	// Noise is the queue's known traffic, from which post-activation
	// qualification derives its sustained-divergence noise floor (D6-RC-04).
	Noise queueNoiseModel
}

type PreparedDeployment struct {
	BaselineWorld     DeployedWorld
	CompleteWorld     DeployedWorld
	trafficIngress    []string
	asyncExpectations []asyncExpectation

	// baselineManifestBytes and trafficManifestBytes are the exact
	// execution-private byte streams bound by executionBundleSHA256.
	// They are deliberately not exposed through observation/deploy truth.
	baselineManifestBytes []byte
	trafficManifestBytes  []byte

	executionBundleSHA256 string
	clusterIdentity       kubernetesClusterIdentity
	trafficDecision       qualificationTrafficDecision

	// episodeWorld is the world identity the executor already derived while
	// preparing. It is carried here so an episode never regenerates the
	// world to learn its own identity; it is deploy truth, not Brain-visible
	// observation.
	episodeWorld EpisodeWorldIdentity

	// generatedWorld is the world spec of the bundle that was actually
	// generated and materialized: evaluator-private, never Brain-visible.
	generatedWorld worldgen.WorldSpec
}

type DeployBackend interface {
	Prepare(
		ctx context.Context,
		args []string,
	) (PreparedDeployment, error)

	ActivateTraffic(
		ctx context.Context,
		prepared PreparedDeployment,
	) error
}

type AsyncQualificationVerifier interface {
	Verify(
		ctx context.Context,
		prepared PreparedDeployment,
	) error
}

type TrafficQualificationVerifier interface {
	Verify(
		ctx context.Context,
		prepared PreparedDeployment,
	) error
}

type WorldKubernetesChecker interface {
	CheckWorld(
		ctx context.Context,
		world DeployedWorld,
	) (readiness.KubernetesStatus, error)
}

type Dependencies struct {
	DeployBackend          DeployBackend
	DestroyBackend         DestroyBackend
	EpisodeFinalizeBackend EpisodeFinalizeBackend
	AsyncVerifier          AsyncQualificationVerifier
	TrafficVerifier        TrafficQualificationVerifier

	KubernetesChecker WorldKubernetesChecker

	// KubernetesObserver reads the raw arena-owned Kubernetes objects of an
	// episode namespace for the Kubernetes observation plane. It shares the
	// checker's kubectl runner and explicit context.
	KubernetesObserver episodeKubernetesObserver

	ServiceURLResolver readiness.ServiceURLResolver

	// DatastoreAddresses reads the cluster IP of a world datastore's
	// Service, read-only, for experiment tooling that must reach the world's
	// own datastore (the F-PG-LOCK-CONTENTION hold). Optional: nil means an
	// episode cannot resolve datastore addresses.
	DatastoreAddresses datastoreAddressResolver

	// portForward is the SAME kubectl port-forward starter the
	// ServiceURLResolver is built on. The resolver binds the entry-service
	// port for semantic readiness; episode collection needs another port on
	// another Service (the trace sink), so the starter itself is carried
	// here rather than a second forwarding mechanism being introduced.
	portForward portForwardStarter

	// logStreamer runs the long-lived read-only kubectl commands of the
	// continuous episode log capture (pod watch, log follows), with the
	// same binary and explicit context as the read runner. Optional: nil
	// means an episode cannot capture its log plane continuously.
	logStreamer kubectlStreamer

	// logDiagnosticsRoot is where the continuous log capture's operator
	// diagnostics are written (ARENA_EPISODE_LOG_ROOT). Optional.
	logDiagnosticsRoot string

	// resourceReader is the shared read-only kubectl runner the Factory-v4
	// episode CPU/memory sampler reads the kubelet resource-metrics
	// endpoints and the namespace's pods with. Optional: nil means an
	// episode cannot sample CPU/memory.
	resourceReader kubectlRunner

	HTTPClient *http.Client

	ReadinessOptions readiness.Options
}

type boundWorldKubernetesChecker struct {
	checker WorldKubernetesChecker
	world   DeployedWorld
}

func (b boundWorldKubernetesChecker) Check(
	ctx context.Context,
	namespace string,
) (readiness.KubernetesStatus, error) {
	if namespace != b.world.Namespace {
		return readiness.KubernetesStatus{}, fmt.Errorf(
			"readiness namespace %q does not match deployed world namespace %q",
			namespace,
			b.world.Namespace,
		)
	}

	world := cloneDeployedWorld(
		b.world,
	)

	status, err := b.checker.CheckWorld(
		ctx,
		world,
	)
	if err != nil {
		return readiness.KubernetesStatus{}, err
	}

	expected := len(
		b.world.ExpectedWorkloads,
	)

	if status.ExpectedWorkloads != expected {
		return readiness.KubernetesStatus{}, fmt.Errorf(
			"Kubernetes checker reported expected workload cardinality %d; deployed world requires %d",
			status.ExpectedWorkloads,
			expected,
		)
	}

	// A deployed world is only ready when its Service routes are: the
	// first semantic probe must never race endpoint propagation
	// (D6-PCR-03). A checker that did not inspect routes fails closed.
	if !status.RoutesVerified {
		return readiness.KubernetesStatus{}, fmt.Errorf(
			"Kubernetes checker did not verify Service routes for namespace %s",
			b.world.Namespace,
		)
	}

	return status, nil
}

func cloneDeployedWorld(
	world DeployedWorld,
) DeployedWorld {
	cloned := world

	cloned.EntryServices = append(
		[]string(nil),
		world.EntryServices...,
	)

	cloned.ExpectedWorkloads = append(
		[]string(nil),
		world.ExpectedWorkloads...,
	)

	return cloned
}

func clonePreparedDeployment(
	prepared PreparedDeployment,
) PreparedDeployment {
	return PreparedDeployment{
		BaselineWorld: cloneDeployedWorld(
			prepared.BaselineWorld,
		),
		CompleteWorld: cloneDeployedWorld(
			prepared.CompleteWorld,
		),
		trafficIngress: append(
			[]string(nil),
			prepared.trafficIngress...,
		),
		asyncExpectations: append(
			[]asyncExpectation(nil),
			prepared.asyncExpectations...,
		),
		baselineManifestBytes: append(
			[]byte(nil),
			prepared.baselineManifestBytes...,
		),
		trafficManifestBytes: append(
			[]byte(nil),
			prepared.trafficManifestBytes...,
		),
		executionBundleSHA256: prepared.executionBundleSHA256,
		episodeWorld:          prepared.episodeWorld.clone(),
		clusterIdentity:       prepared.clusterIdentity,
		trafficDecision:       prepared.trafficDecision,
		// The generated world is never mutated after Generate; the one
		// reader, EpisodeSession.EvaluatorWorld, deep-copies it (D7-FV4-011:
		// dropping it here handed the DQ sidecar an empty world).
		generatedWorld: prepared.generatedWorld,
	}
}

func equalStringSlices(
	left []string,
	right []string,
) bool {
	if len(left) != len(right) {
		return false
	}

	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}

	return true
}

func sameDeployedWorld(
	left DeployedWorld,
	right DeployedWorld,
) bool {
	return left.Namespace == right.Namespace &&
		equalStringSlices(
			left.EntryServices,
			right.EntryServices,
		) &&
		equalStringSlices(
			left.ExpectedWorkloads,
			right.ExpectedWorkloads,
		)
}

func validatePreparedDeployment(
	prepared PreparedDeployment,
) error {
	if err := validateDeployedWorld(
		prepared.BaselineWorld,
	); err != nil {
		return fmt.Errorf(
			"baseline world: %w",
			err,
		)
	}

	if err := validateDeployedWorld(
		prepared.CompleteWorld,
	); err != nil {
		return fmt.Errorf(
			"complete world: %w",
			err,
		)
	}

	if prepared.BaselineWorld.Namespace !=
		prepared.CompleteWorld.Namespace {
		return fmt.Errorf(
			"baseline and complete namespaces differ",
		)
	}

	if !equalStringSlices(
		prepared.BaselineWorld.EntryServices,
		prepared.CompleteWorld.EntryServices,
	) {
		return fmt.Errorf(
			"baseline and complete entry services differ",
		)
	}

	complete := make(
		map[string]struct{},
		len(prepared.CompleteWorld.ExpectedWorkloads),
	)

	for _, workload := range prepared.CompleteWorld.ExpectedWorkloads {
		complete[workload] = struct{}{}
	}

	for _, workload := range prepared.BaselineWorld.ExpectedWorkloads {
		if _, exists := complete[workload]; !exists {
			return fmt.Errorf(
				"baseline workload %q absent from complete world",
				workload,
			)
		}
	}

	return nil
}

func validatePreparedExecutionBinding(
	prepared PreparedDeployment,
) error {
	if len(prepared.baselineManifestBytes) == 0 {
		return fmt.Errorf(
			"baseline manifest stream is required",
		)
	}

	if prepared.executionBundleSHA256 == "" {
		return fmt.Errorf(
			"execution bundle SHA-256 is required",
		)
	}

	actualExecutionSHA := executionBundleSHA256(
		prepared.baselineManifestBytes,
		prepared.trafficManifestBytes,
	)

	if actualExecutionSHA != prepared.executionBundleSHA256 {
		return fmt.Errorf(
			"prepared deployment execution bundle SHA-256 mismatch",
		)
	}

	if err := validateOptionalKubernetesClusterIdentity(
		prepared.clusterIdentity,
	); err != nil {
		return fmt.Errorf(
			"prepared Kubernetes cluster identity: %w",
			err,
		)
	}

	return nil
}

func validateDeployedWorld(
	world DeployedWorld,
) error {
	if len(world.ExpectedWorkloads) == 0 {
		return fmt.Errorf(
			"deployed world contains no expected workloads",
		)
	}

	if len(world.EntryServices) == 0 {
		return fmt.Errorf(
			"deployed world contains no entry services",
		)
	}

	workloads := make(
		map[string]struct{},
		len(world.ExpectedWorkloads),
	)

	for _, workload := range world.ExpectedWorkloads {
		if workload == "" ||
			strings.TrimSpace(workload) != workload {
			return fmt.Errorf(
				"expected workload identity is empty or malformed",
			)
		}

		if _, exists := workloads[workload]; exists {
			return fmt.Errorf(
				"duplicate expected workload identity %q",
				workload,
			)
		}

		workloads[workload] = struct{}{}
	}

	entries := make(
		map[string]struct{},
		len(world.EntryServices),
	)

	for _, entry := range world.EntryServices {
		if _, exists := entries[entry]; exists {
			return fmt.Errorf(
				"duplicate entry service identity %q",
				entry,
			)
		}

		entries[entry] = struct{}{}

		if _, exists := workloads[entry]; !exists {
			return fmt.Errorf(
				"entry service %q is absent from expected workload set",
				entry,
			)
		}
	}

	return nil
}

func commandNames() []string {
	return []string{
		"generate",
		"validate",
		"deploy",
		"destroy",
	}
}

func run(
	ctx context.Context,
	args []string,
	dependencies Dependencies,
	stdout io.Writer,
	stderr io.Writer,
) int {
	if stdout == nil {
		stdout = io.Discard
	}

	if stderr == nil {
		stderr = io.Discard
	}

	if ctx == nil {
		_, _ = fmt.Fprintln(
			stderr,
			"arena-ctl: context is required",
		)

		return 2
	}

	if len(args) == 0 {
		printUsage(
			stderr,
		)

		return 2
	}

	switch args[0] {
	case "deploy":
		return runDeploy(
			ctx,
			args[1:],
			dependencies,
			stdout,
			stderr,
		)

	case "destroy":
		return runDestroy(
			ctx,
			args[1:],
			dependencies,
			stdout,
			stderr,
		)

	case "episode-finalize":
		return runEpisodeFinalize(
			ctx,
			args[1:],
			dependencies,
			stdout,
			stderr,
		)

	case "generate",
		"validate":
		_, _ = fmt.Fprintf(
			stderr,
			"arena-ctl %s: command wiring not implemented yet\n",
			args[0],
		)

		return 2

	default:
		_, _ = fmt.Fprintf(
			stderr,
			"arena-ctl: unknown command %q\n",
			args[0],
		)

		printUsage(
			stderr,
		)

		return 2
	}
}

func printUsage(
	writer io.Writer,
) {
	_, _ = fmt.Fprintf(
		writer,
		"usage: arena-ctl <%s>\n",
		strings.Join(
			commandNames(),
			"|",
		),
	)
}
