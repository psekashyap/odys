package liveworld

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type d4Found002ExecutorProvisioner struct {
	events            *[]string
	calls             int
	namespaceManifest []byte
	requirements      []minIOCredentialRequirement
	err               error
}

func (p *d4Found002ExecutorProvisioner) Provision(
	_ context.Context,
	namespaceManifest []byte,
	requirements []minIOCredentialRequirement,
) error {
	p.calls++

	if p.events != nil {
		*p.events = append(
			*p.events,
			"credentials",
		)
	}

	p.namespaceManifest = append(
		[]byte(nil),
		namespaceManifest...,
	)

	p.requirements =
		cloneMinIOCredentialRequirements(
			requirements,
		)

	return p.err
}

type d4Found002ExecutorRecorder struct {
	events   *[]string
	calls    int
	artifact controlPlaneWorldArtifact
}

func (r *d4Found002ExecutorRecorder) Record(
	_ context.Context,
	artifact controlPlaneWorldArtifact,
) error {
	r.calls++

	if r.events != nil {
		*r.events = append(
			*r.events,
			"artifact",
		)
	}

	r.artifact = artifact

	return nil
}

type d4Found002ExecutorApplier struct {
	events *[]string
	calls  [][]byte
}

func (a *d4Found002ExecutorApplier) Apply(
	_ context.Context,
	raw []byte,
) error {
	if a.events != nil {
		*a.events = append(
			*a.events,
			"baseline",
		)
	}

	a.calls = append(
		a.calls,
		append([]byte(nil), raw...),
	)

	return nil
}

func d4Found002MinIODeployRequest() deployRequest {
	request := gate07DeployRequest()

	request.EpisodeID =
		"d4found002-minio-contract"

	return request
}

func TestD4Found002ExecutorRecordsProvisionsThenApplies(
	t *testing.T,
) {
	t.Parallel()

	events := []string{}

	applier := &d4Found002ExecutorApplier{
		events: &events,
	}

	provisioner :=
		&d4Found002ExecutorProvisioner{
			events: &events,
		}

	recorder := &d4Found002ExecutorRecorder{
		events: &events,
	}

	executor := deployExecutor{
		applier:               applier,
		capacityVerifier:      &fakeClusterCapacityVerifier{},
		artifactRecorder:      recorder,
		credentialProvisioner: provisioner,
	}

	_, err := executor.Prepare(
		context.Background(),
		d4Found002MinIODeployRequest(),
	)
	if err != nil {
		t.Fatalf(
			"Prepare: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		events,
		[]string{
			"artifact",
			"credentials",
			"baseline",
		},
	) {
		t.Fatalf(
			"execution order=%v",
			events,
		)
	}

	if provisioner.calls != 1 {
		t.Fatalf(
			"credential provision calls=%d want=1",
			provisioner.calls,
		)
	}

	if len(provisioner.requirements) == 0 {
		t.Fatal(
			"MinIO world produced no credential requirements",
		)
	}

	if !bytes.Contains(
		provisioner.namespaceManifest,
		[]byte("kind: Namespace"),
	) {
		t.Fatal(
			"provisioner did not receive materialized namespace manifest",
		)
	}

	if len(
		recorder.artifact.
			MinIOCredentialRequirements,
	) == 0 {
		t.Fatal(
			"artifact omitted MinIO credential contract",
		)
	}

	if !reflect.DeepEqual(
		recorder.artifact.
			MinIOCredentialRequirements,
		provisioner.requirements,
	) {
		t.Fatalf(
			"artifact requirements=%+v provisioned=%+v",
			recorder.artifact.
				MinIOCredentialRequirements,
			provisioner.requirements,
		)
	}

	wantSHA, err :=
		minIOCredentialContractSHA256(
			provisioner.requirements,
		)
	if err != nil {
		t.Fatalf(
			"contract SHA: %v",
			err,
		)
	}

	if recorder.artifact.
		MinIOCredentialContractSHA256 !=
		wantSHA {
		t.Fatalf(
			"contract SHA=%s want=%s",
			recorder.artifact.
				MinIOCredentialContractSHA256,
			wantSHA,
		)
	}
}

func TestD4Found002ProvisionFailureBlocksBaselineApplyAndDoesNotLeak(
	t *testing.T,
) {
	t.Parallel()

	marker :=
		"DO-NOT-LEAK-MINIO-CREDENTIAL-DIAGNOSTIC"

	events := []string{}

	applier := &d4Found002ExecutorApplier{
		events: &events,
	}

	provisioner :=
		&d4Found002ExecutorProvisioner{
			events: &events,
			err:    errors.New(marker),
		}

	recorder := &d4Found002ExecutorRecorder{
		events: &events,
	}

	_, err := (deployExecutor{
		applier:               applier,
		capacityVerifier:      &fakeClusterCapacityVerifier{},
		artifactRecorder:      recorder,
		credentialProvisioner: provisioner,
	}).Prepare(
		context.Background(),
		d4Found002MinIODeployRequest(),
	)

	if err == nil {
		t.Fatal(
			"credential provisioning failure unexpectedly accepted",
		)
	}

	if strings.Contains(
		err.Error(),
		marker,
	) {
		t.Fatal(
			"credential provisioner error detail leaked",
		)
	}

	if len(applier.calls) != 0 {
		t.Fatalf(
			"failed credential provisioning reached baseline apply calls=%d",
			len(applier.calls),
		)
	}

	if !reflect.DeepEqual(
		events,
		[]string{
			"artifact",
			"credentials",
		},
	) {
		t.Fatalf(
			"failure execution order=%v",
			events,
		)
	}
}

func TestD4Found002MinIOWorldFailsClosedWithoutProvisioner(
	t *testing.T,
) {
	t.Parallel()

	applier :=
		&d4Found002ExecutorApplier{}

	recorder :=
		&d4Found002ExecutorRecorder{}

	_, err := (deployExecutor{
		applier:          applier,
		capacityVerifier: &fakeClusterCapacityVerifier{},
		artifactRecorder: recorder,
	}).Prepare(
		context.Background(),
		d4Found002MinIODeployRequest(),
	)

	if err == nil {
		t.Fatal(
			"MinIO deployment without credential provisioner unexpectedly accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"MinIO credential provisioner is required",
	) {
		t.Fatalf(
			"unexpected error: %v",
			err,
		)
	}

	if recorder.calls != 0 {
		t.Fatal(
			"missing credential provisioner reached artifact recording",
		)
	}

	if len(applier.calls) != 0 {
		t.Fatal(
			"missing credential provisioner reached baseline apply",
		)
	}
}

func TestD4Found002ProductionDependenciesBindExplicitContext(
	t *testing.T,
) {
	t.Setenv(
		"ARENA_KUBECTL_CONTEXT",
		"kind-d4found002",
	)

	deps := productionDependencies()

	backend, ok :=
		deps.DeployBackend.(productionDeployBackend)
	if !ok {
		t.Fatalf(
			"DeployBackend=%T",
			deps.DeployBackend,
		)
	}

	executor, ok :=
		backend.executor.(deployExecutor)
	if !ok {
		t.Fatalf(
			"executor=%T",
			backend.executor,
		)
	}

	applier, ok :=
		executor.applier.(kubectlManifestApplier)
	if !ok {
		t.Fatalf(
			"applier=%T",
			executor.applier,
		)
	}

	applyRunner, ok :=
		applier.runner.(execKubectlStdinRunner)
	if !ok {
		t.Fatalf(
			"apply runner=%T",
			applier.runner,
		)
	}

	if applyRunner.contextName !=
		"kind-d4found002" ||
		!applyRunner.requireExplicitContext {
		t.Fatalf(
			"apply runner context=%q required=%v",
			applyRunner.contextName,
			applyRunner.
				requireExplicitContext,
		)
	}

	verifier, ok :=
		executor.capacityVerifier.(kubectlClusterCapacityVerifier)
	if !ok {
		t.Fatalf(
			"capacity verifier=%T",
			executor.capacityVerifier,
		)
	}

	readRunner, ok :=
		verifier.runner.(execKubectlRunner)
	if !ok {
		t.Fatalf(
			"read runner=%T",
			verifier.runner,
		)
	}

	if readRunner.contextName !=
		"kind-d4found002" ||
		!readRunner.requireExplicitContext {
		t.Fatalf(
			"read runner context=%q required=%v",
			readRunner.contextName,
			readRunner.
				requireExplicitContext,
		)
	}

	provisioner, ok :=
		executor.credentialProvisioner.(kubectlMinIOCredentialProvisioner)
	if !ok {
		t.Fatalf(
			"credential provisioner=%T",
			executor.
				credentialProvisioner,
		)
	}

	provisionReadRunner, ok :=
		provisioner.reader.(execKubectlRunner)
	if !ok {
		t.Fatalf(
			"credential reader=%T",
			provisioner.reader,
		)
	}

	if provisionReadRunner.contextName !=
		"kind-d4found002" ||
		!provisionReadRunner.
			requireExplicitContext {
		t.Fatalf(
			"credential reader context=%q required=%v",
			provisionReadRunner.contextName,
			provisionReadRunner.
				requireExplicitContext,
		)
	}

	provisionCreateRunner, ok :=
		provisioner.creator.(execKubectlStdinRunner)
	if !ok {
		t.Fatalf(
			"credential creator=%T",
			provisioner.creator,
		)
	}

	if provisionCreateRunner.contextName !=
		"kind-d4found002" ||
		!provisionCreateRunner.
			requireExplicitContext {
		t.Fatalf(
			"credential creator context=%q required=%v",
			provisionCreateRunner.contextName,
			provisionCreateRunner.
				requireExplicitContext,
		)
	}
}

func TestD4Found002RunnerInjectsContextArgument(
	t *testing.T,
) {
	t.Parallel()

	readResult, err := (execKubectlRunner{
		binary:                 "/bin/echo",
		contextName:            "kind-d4found002",
		requireExplicitContext: true,
	}).Run(
		context.Background(),
		"get",
		"pods",
	)
	if err != nil {
		t.Fatalf(
			"read runner: %v",
			err,
		)
	}

	if strings.TrimSpace(
		string(readResult.Stdout),
	) != "--context kind-d4found002 get pods" {
		t.Fatalf(
			"read runner argv=%q",
			string(readResult.Stdout),
		)
	}

	stdinResult, err :=
		(execKubectlStdinRunner{
			binary:                 "/bin/echo",
			contextName:            "kind-d4found002",
			requireExplicitContext: true,
		}).RunWithStdin(
			context.Background(),
			[]byte(
				"credential-data-must-stay-stdin",
			),
			"create",
			"-f",
			"-",
		)
	if err != nil {
		t.Fatalf(
			"stdin runner: %v",
			err,
		)
	}

	if strings.TrimSpace(
		string(stdinResult.Stdout),
	) !=
		"--context kind-d4found002 create -f -" {
		t.Fatalf(
			"stdin runner argv=%q",
			string(stdinResult.Stdout),
		)
	}

	if strings.Contains(
		string(stdinResult.Stdout),
		"credential-data-must-stay-stdin",
	) {
		t.Fatal(
			"stdin content leaked into argv",
		)
	}
}
