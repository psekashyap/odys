package liveworld

import (
	"context"
	"fmt"
)

type deployRequestExecutor interface {
	Execute(
		ctx context.Context,
		request deployRequest,
	) (DeployedWorld, error)
}

type phasedDeployRequestExecutor interface {
	Prepare(
		ctx context.Context,
		request deployRequest,
	) (PreparedDeployment, error)

	ActivateTraffic(
		ctx context.Context,
		prepared PreparedDeployment,
	) error
}

type productionDeployBackend struct {
	executor       deployRequestExecutor
	trafficCleaner manifestDeleter
}

// Deploy is retained only for focused legacy Gate07 tests.
// Production runDeploy uses Prepare + ActivateTraffic.
func (b productionDeployBackend) Deploy(
	ctx context.Context,
	args []string,
) (DeployedWorld, error) {
	if ctx == nil {
		return DeployedWorld{}, fmt.Errorf(
			"deploy context is required",
		)
	}

	if b.executor == nil {
		return DeployedWorld{}, fmt.Errorf(
			"deploy executor is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return DeployedWorld{}, fmt.Errorf(
			"deploy canceled before argument parsing: %w",
			err,
		)
	}

	request, err := parseDeployRequest(
		append(
			[]string(nil),
			args...,
		),
	)
	if err != nil {
		return DeployedWorld{}, fmt.Errorf(
			"parse deploy request: %w",
			err,
		)
	}

	world, err := b.executor.Execute(
		ctx,
		request,
	)
	if err != nil {
		return DeployedWorld{}, fmt.Errorf(
			"execute deploy request: %w",
			err,
		)
	}

	return cloneDeployedWorld(
		world,
	), nil
}

func (b productionDeployBackend) Prepare(
	ctx context.Context,
	args []string,
) (PreparedDeployment, error) {
	if ctx == nil {
		return PreparedDeployment{}, fmt.Errorf(
			"deploy context is required",
		)
	}

	if b.executor == nil {
		return PreparedDeployment{}, fmt.Errorf(
			"deploy executor is required",
		)
	}

	phased, ok := b.executor.(phasedDeployRequestExecutor)
	if !ok {
		return PreparedDeployment{}, fmt.Errorf(
			"phased deploy executor is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"deploy canceled before argument parsing: %w",
			err,
		)
	}

	request, err := parseDeployRequest(
		append(
			[]string(nil),
			args...,
		),
	)
	if err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"parse deploy request: %w",
			err,
		)
	}

	prepared, err := phased.Prepare(
		ctx,
		request,
	)
	if err != nil {
		return PreparedDeployment{}, fmt.Errorf(
			"prepare deploy request: %w",
			err,
		)
	}

	return clonePreparedDeployment(
		prepared,
	), nil
}

func (b productionDeployBackend) ActivateTraffic(
	ctx context.Context,
	prepared PreparedDeployment,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"traffic activation context is required",
		)
	}

	if b.executor == nil {
		return fmt.Errorf(
			"deploy executor is required",
		)
	}

	phased, ok := b.executor.(phasedDeployRequestExecutor)
	if !ok {
		return fmt.Errorf(
			"phased deploy executor is required",
		)
	}

	if err := phased.ActivateTraffic(
		ctx,
		clonePreparedDeployment(
			prepared,
		),
	); err != nil {
		return fmt.Errorf(
			"activate traffic: %w",
			err,
		)
	}

	return nil
}

func (b productionDeployBackend) CleanupTraffic(
	ctx context.Context,
	prepared PreparedDeployment,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"traffic cleanup context is required",
		)
	}

	if b.trafficCleaner == nil {
		return fmt.Errorf(
			"traffic manifest cleaner is required",
		)
	}

	if len(prepared.trafficManifestBytes) == 0 {
		return nil
	}

	if err := b.trafficCleaner.Delete(
		ctx,
		prepared.trafficManifestBytes,
	); err != nil {
		return fmt.Errorf(
			"delete qualification traffic: %w",
			err,
		)
	}

	return nil
}
