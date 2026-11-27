package liveworld

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type fakeDeployRequestExecutor struct {
	calls   int
	request deployRequest
	world   DeployedWorld
	err     error
}

func (f *fakeDeployRequestExecutor) Execute(
	_ context.Context,
	request deployRequest,
) (DeployedWorld, error) {
	f.calls++
	f.request = request
	return cloneDeployedWorld(f.world), f.err
}

func TestGate07ProductionDeployBackendParsesAndExecutesExactRequest(
	t *testing.T,
) {
	executor := &fakeDeployRequestExecutor{
		world: DeployedWorld{
			Namespace: "arena-gate07-local",
			EntryServices: []string{
				"svc-001",
			},
			ExpectedWorkloads: []string{
				"svc-001",
				"redis",
			},
		},
	}

	backend := productionDeployBackend{
		executor: executor,
	}

	world, err := backend.Deploy(
		context.Background(),
		gate07DeployCLIArgs(),
	)
	if err != nil {
		t.Fatalf(
			"Deploy: %v",
			err,
		)
	}

	if executor.calls != 1 {
		t.Fatalf(
			"executor calls=%d want 1",
			executor.calls,
		)
	}

	if !reflect.DeepEqual(
		executor.request,
		gate07DeployRequest(),
	) {
		t.Fatalf(
			"parsed request=%+v want %+v",
			executor.request,
			gate07DeployRequest(),
		)
	}

	if world.Namespace != "arena-gate07-local" {
		t.Fatalf(
			"returned namespace=%q",
			world.Namespace,
		)
	}
}

func TestGate07ProductionDeployBackendParseFailureDoesNotExecute(
	t *testing.T,
) {
	executor := &fakeDeployRequestExecutor{}

	backend := productionDeployBackend{
		executor: executor,
	}

	if _, err := backend.Deploy(
		context.Background(),
		[]string{
			"--unknown",
			"value",
		},
	); err == nil {
		t.Fatal(
			"invalid CLI unexpectedly accepted",
		)
	}

	if executor.calls != 0 {
		t.Fatalf(
			"parse failure reached executor calls=%d",
			executor.calls,
		)
	}
}

func TestGate07ProductionDeployBackendExecutorFailureReturnsZeroWorld(
	t *testing.T,
) {
	executor := &fakeDeployRequestExecutor{
		world: DeployedWorld{
			Namespace: "must-not-escape",
		},
		err: errors.New(
			"executor failure",
		),
	}

	backend := productionDeployBackend{
		executor: executor,
	}

	world, err := backend.Deploy(
		context.Background(),
		gate07DeployCLIArgs(),
	)

	if err == nil {
		t.Fatal(
			"executor failure unexpectedly accepted",
		)
	}

	if world.Namespace != "" ||
		len(world.EntryServices) != 0 ||
		len(world.ExpectedWorkloads) != 0 {
		t.Fatalf(
			"failure returned deploy truth: %+v",
			world,
		)
	}
}
