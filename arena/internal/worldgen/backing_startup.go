package worldgen

import "time"

// StartupProbeBudget is the startup probe a rendered backing workload carries
// (renderRabbitMQDeployment, renderKafkaDeployment, renderMinIODeployment):
// Kubernetes lets the container start for InitialDelaySeconds +
// PeriodSeconds x FailureThreshold before it restarts it. A qualification that
// needs the backing pod usable must wait at least that long
// (liveworld.backingReadinessWindow). TestBackingStartupProbesMatchRender
// pins these values to the rendered manifests.
type StartupProbeBudget struct {
	InitialDelaySeconds int
	PeriodSeconds       int
	FailureThreshold    int
}

// Allowance is how long Kubernetes lets the container start.
func (b StartupProbeBudget) Allowance() time.Duration {
	return time.Duration(b.InitialDelaySeconds+b.PeriodSeconds*b.FailureThreshold) * time.Second
}

// BackingStartupProbes maps an async provider (and minio) to the startup probe
// of its rendered deployment. redis_streams and postgres render no probe:
// their allowance is zero.
var BackingStartupProbes = map[string]StartupProbeBudget{
	"rabbitmq": {PeriodSeconds: 2, FailureThreshold: 30},
	"kafka":    {PeriodSeconds: 2, FailureThreshold: 45},
	"minio":    {PeriodSeconds: 2, FailureThreshold: 30},
}

// BackingStartupAllowance is the startup allowance of a provider's rendered
// workload (zero when it renders no startup probe).
func BackingStartupAllowance(provider string) time.Duration {
	return BackingStartupProbes[provider].Allowance()
}
