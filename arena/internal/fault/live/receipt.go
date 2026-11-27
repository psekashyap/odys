package live

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// ObserveEnvironment reads the qualification world's identity through the
// resolver's own kubectl runner: the explicit context and the cluster's
// kube-system namespace UID. No other client is used.
func (r *Resolver) ObserveEnvironment(ctx context.Context) (qualification.EnvironmentIdentity, error) {
	kubeContext := r.deps.Getenv(EnvKubeContext)
	if kubeContext == "" {
		return qualification.EnvironmentIdentity{}, fmt.Errorf("%w: %s is required", ErrNotConfigured, EnvKubeContext)
	}
	res, err := r.deps.Kubectl.Run(ctx, "get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}")
	if err != nil {
		return qualification.EnvironmentIdentity{}, errors.New("observe cluster identity failed")
	}
	env := qualification.EnvironmentIdentity{KubeContext: kubeContext, ClusterUID: strings.TrimSpace(string(res.Stdout))}

	return env, nil
}

// RecordQualification is the Gate A entry point. It runs the exact-ID
// harness for one F1-F6 actuator (RunQualification: CONTRACT_VERIFIED
// registry, QUALIFICATION_HARNESS gate, real resolver) and records a receipt
// only when every step held: the receipt is issued from the harness's own
// attestation and bound to build and the environment observed before and
// after the run. A failed, unverifiable or errored run records nothing, and
// an IMPLEMENTED_UNVERIFIED actuator can never reach this path.
func RecordQualification(ctx context.Context, actuatorID string, r *Resolver, store *qualification.Store, build qualification.BuildIdentity) (actuator.QualificationReport, error) {
	return record(ctx, actuatorID, r, store, build, func() (actuator.QualificationReport, error) {
		return RunQualification(ctx, actuatorID, r)
	})
}

// RecordProviderQualification is the Gate A entry point for one provider
// actuator (Kafka, RabbitMQ, MinIO). It runs RunProviderQualification, which
// reaches the actuator only through the provider-qualification gate with the
// operator's opt-in for that exact ID, and records a receipt under exactly
// the same rules as RecordQualification. The receipt is what promotes the
// actuator to QUALIFIED in a later episode registry.
func RecordProviderQualification(ctx context.Context, actuatorID string, optIn fault.OperatorOptIn, r *Resolver, store *qualification.Store, build qualification.BuildIdentity) (actuator.QualificationReport, error) {
	return record(ctx, actuatorID, r, store, build, func() (actuator.QualificationReport, error) {
		return RunProviderQualification(ctx, actuatorID, optIn, r)
	})
}

func record(ctx context.Context, actuatorID string, r *Resolver, store *qualification.Store, build qualification.BuildIdentity, runQualification func() (actuator.QualificationReport, error)) (actuator.QualificationReport, error) {
	before, err := r.ObserveEnvironment(ctx)
	if err != nil {
		return actuator.QualificationReport{ID: actuatorID}, err
	}
	rep, err := runQualification()
	if err != nil || !rep.Passed {
		return rep, errors.Join(err, errors.New("qualification did not pass: no receipt recorded"))
	}
	att, ok := rep.Attestation()
	if !ok {
		return rep, errors.New("qualification produced no attestation: no receipt recorded")
	}
	after, err := r.ObserveEnvironment(ctx)
	if err != nil {
		return rep, err
	}
	if after != before {
		return rep, errors.New("environment identity changed during qualification: no receipt recorded")
	}
	receipt, err := qualification.Issue(att, qualification.Binding{Build: build, Environment: before}, r.deps.Now())
	if err != nil {
		return rep, err
	}

	return rep, store.Record(receipt)
}
