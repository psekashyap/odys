package liveworld

import (
	"context"
	"fmt"
	"time"
)

const postActivationTrafficCleanupTimeout = 30 * time.Second

type manifestDeleter interface {
	Delete(
		ctx context.Context,
		manifest []byte,
	) error
}

type trafficCleanupBackend interface {
	CleanupTraffic(
		ctx context.Context,
		prepared PreparedDeployment,
	) error
}

func cleanupTrafficAfterActivationFailure(
	backend DeployBackend,
	prepared PreparedDeployment,
) error {
	cleaner, ok := backend.(trafficCleanupBackend)
	if !ok {
		return fmt.Errorf(
			"deploy backend does not support qualification traffic cleanup",
		)
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		postActivationTrafficCleanupTimeout,
	)
	defer cancel()

	if err := cleaner.CleanupTraffic(
		ctx,
		clonePreparedDeployment(prepared),
	); err != nil {
		return fmt.Errorf(
			"cleanup qualification traffic: %w",
			err,
		)
	}

	return nil
}
