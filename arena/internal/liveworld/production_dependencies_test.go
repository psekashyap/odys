package liveworld

import (
	"github.com/psekashyap/odys/arena/internal/readiness"
	"testing"
	"time"
)

func TestGate07ProductionDependenciesWireRealLocalAdapters(
	t *testing.T,
) {
	deps := productionDependencies()

	backend, ok := deps.DeployBackend.(productionDeployBackend)
	if !ok {
		t.Fatalf(
			"DeployBackend=%T want productionDeployBackend",
			deps.DeployBackend,
		)
	}

	executor, ok := backend.executor.(deployExecutor)
	if !ok {
		t.Fatalf(
			"backend executor=%T want deployExecutor",
			backend.executor,
		)
	}

	applier, ok := executor.applier.(kubectlManifestApplier)
	if !ok {
		t.Fatalf(
			"executor applier=%T want kubectlManifestApplier",
			executor.applier,
		)
	}

	if _, ok := applier.runner.(execKubectlStdinRunner); !ok {
		t.Fatalf(
			"apply runner=%T want execKubectlStdinRunner",
			applier.runner,
		)
	}

	verifier, ok := executor.capacityVerifier.(kubectlClusterCapacityVerifier)
	if !ok {
		t.Fatalf(
			"executor capacityVerifier=%T want kubectlClusterCapacityVerifier",
			executor.capacityVerifier,
		)
	}

	verifierRunner, ok := verifier.runner.(execKubectlRunner)
	if !ok {
		t.Fatalf(
			"capacity verifier runner=%T want execKubectlRunner",
			verifier.runner,
		)
	}

	if verifierRunner.binary != "kubectl" {
		t.Fatalf(
			"capacity verifier binary=%q want kubectl",
			verifierRunner.binary,
		)
	}

	checker, ok := deps.KubernetesChecker.(kubectlWorldChecker)
	if !ok {
		t.Fatalf(
			"KubernetesChecker=%T want kubectlWorldChecker",
			deps.KubernetesChecker,
		)
	}

	if _, ok := checker.runner.(execKubectlRunner); !ok {
		t.Fatalf(
			"checker runner=%T want execKubectlRunner",
			checker.runner,
		)
	}

	resolver, ok := deps.ServiceURLResolver.(kubectlServiceURLResolver)
	if !ok {
		t.Fatalf(
			"ServiceURLResolver=%T want kubectlServiceURLResolver",
			deps.ServiceURLResolver,
		)
	}

	if _, ok := resolver.starter.(kubectlPortForwardStarter); !ok {
		t.Fatalf(
			"resolver starter=%T want kubectlPortForwardStarter",
			resolver.starter,
		)
	}

	if deps.HTTPClient == nil {
		t.Fatal(
			"production HTTP client is nil",
		)
	}

	if deps.ReadinessOptions.Timeout != 4*time.Minute {
		t.Fatalf(
			"readiness timeout=%v want exactly 4m",
			deps.ReadinessOptions.Timeout,
		)
	}

	if deps.ReadinessOptions.ProbeTimeout <= 0 {
		t.Fatalf(
			"probe timeout=%v want >0",
			deps.ReadinessOptions.ProbeTimeout,
		)
	}

	if deps.ReadinessOptions.PollInterval <= 0 {
		t.Fatalf(
			"poll interval=%v want >0",
			deps.ReadinessOptions.PollInterval,
		)
	}
}

func TestDay4AProductionDependenciesWireAsyncQualificationVerifier(
	t *testing.T,
) {
	t.Parallel()

	deps := productionDependencies()

	if deps.AsyncVerifier == nil {
		t.Fatal(
			"production AsyncVerifier is nil",
		)
	}
}

func TestDay4AProductionDependenciesWireTrafficQualificationVerifier(
	t *testing.T,
) {
	t.Parallel()

	deps := productionDependencies()

	if deps.TrafficVerifier == nil {
		t.Fatal(
			"production TrafficVerifier is nil",
		)
	}
}

func TestDay4AProductionTrafficVerifierCarriesSemanticProber(
	t *testing.T,
) {
	t.Parallel()

	deps := productionDependencies()

	verifier, ok := deps.TrafficVerifier.(kubectlTrafficQualificationVerifier)
	if !ok {
		t.Fatalf(
			"TrafficVerifier=%T want kubectlTrafficQualificationVerifier",
			deps.TrafficVerifier,
		)
	}

	if verifier.prober == nil {
		t.Fatal(
			"production TrafficVerifier semantic prober is nil",
		)
	}

	if _, ok := verifier.prober.(readiness.HTTPProber); !ok {
		t.Fatalf(
			"production traffic semantic prober=%T want readiness.HTTPProber",
			verifier.prober,
		)
	}
}
