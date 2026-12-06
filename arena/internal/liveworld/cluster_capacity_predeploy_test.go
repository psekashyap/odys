package liveworld

import (
	"context"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
)

func TestA09cDeployExecutorFailsClosedWithoutClusterCapacityVerifier(
	t *testing.T,
) {
	applier := &fakeManifestApplier{}

	request := gate07DeployRequest()

	_, err := (deployExecutor{
		applier: applier,
	}).Prepare(
		context.Background(),
		request,
	)

	if err == nil {
		t.Fatal(
			"deploy without cluster capacity verifier unexpectedly succeeded",
		)
	}

	if !strings.Contains(
		err.Error(),
		"cluster capacity verifier is required",
	) {
		t.Fatalf(
			"error=%q missing fail-closed verifier requirement",
			err,
		)
	}

	if applier.calls != 0 {
		t.Fatalf(
			"deploy without verifier reached apply calls=%d want=0",
			applier.calls,
		)
	}
}

type fakeClusterCapacityVerifier struct {
	calls    int
	capacity materialize.ClusterCapacitySpec
	err      error
}

func (f *fakeClusterCapacityVerifier) Verify(
	_ context.Context,
	capacity materialize.ClusterCapacitySpec,
) error {
	f.calls++
	f.capacity = capacity
	return f.err
}

func TestA09cDeployExecutorPassesExactProfileCapacityBeforeApply(
	t *testing.T,
) {
	applier := &fakeManifestApplier{}
	verifier := &fakeClusterCapacityVerifier{}

	request := gate07DeployRequest()

	_, err := (deployExecutor{
		credentialProvisioner: d4Found001NoopCredentialProvisioner{},

		applier:          applier,
		capacityVerifier: verifier,
		artifactRecorder: &gate07WorldArtifactRecorder{},
	}).Prepare(
		context.Background(),
		request,
	)
	if err != nil {
		t.Fatalf(
			"Prepare: %v",
			err,
		)
	}

	if verifier.calls != 1 {
		t.Fatalf(
			"capacity verifier calls=%d want=1",
			verifier.calls,
		)
	}

	if verifier.capacity != request.Profile.ClusterCapacity {
		t.Fatalf(
			"verified capacity=%+v want profile=%+v",
			verifier.capacity,
			request.Profile.ClusterCapacity,
		)
	}

	if applier.calls != 1 {
		t.Fatalf(
			"apply calls=%d want=1",
			applier.calls,
		)
	}
}

func TestA09cClusterCapacityVerificationFailureBlocksApply(
	t *testing.T,
) {
	applier := &fakeManifestApplier{}
	verifier := &fakeClusterCapacityVerifier{
		err: context.DeadlineExceeded,
	}

	request := gate07DeployRequest()

	_, err := (deployExecutor{
		applier:          applier,
		capacityVerifier: verifier,
	}).Prepare(
		context.Background(),
		request,
	)

	if err == nil {
		t.Fatal(
			"failed cluster capacity verification unexpectedly deployed",
		)
	}

	if verifier.calls != 1 {
		t.Fatalf(
			"capacity verifier calls=%d want=1",
			verifier.calls,
		)
	}

	if applier.calls != 0 {
		t.Fatalf(
			"failed capacity verification reached apply calls=%d want=0",
			applier.calls,
		)
	}
}

func TestA09cMaterializationFailureDoesNotReachClusterVerifier(
	t *testing.T,
) {
	applier := &fakeManifestApplier{}
	verifier := &fakeClusterCapacityVerifier{}

	request := gate07DeployRequest()
	request.Profile.Resources.ArenaNode.CPUMilli = 0

	_, err := (deployExecutor{
		applier:          applier,
		capacityVerifier: verifier,
	}).Prepare(
		context.Background(),
		request,
	)

	if err == nil {
		t.Fatal(
			"invalid materialization profile unexpectedly deployed",
		)
	}

	if verifier.calls != 0 {
		t.Fatalf(
			"materialization failure reached verifier calls=%d want=0",
			verifier.calls,
		)
	}

	if applier.calls != 0 {
		t.Fatalf(
			"materialization failure reached apply calls=%d want=0",
			applier.calls,
		)
	}
}
