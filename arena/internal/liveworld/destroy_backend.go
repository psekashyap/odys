package liveworld

import (
	"context"
	"time"

	"github.com/psekashyap/odys/arena/internal/destroy"
)

type productionDestroyBackend struct {
	client  destroy.NamespaceClient
	options destroy.Options
}

func newProductionDestroyBackend(
	client destroy.NamespaceClient,
) productionDestroyBackend {
	return productionDestroyBackend{
		client: client,
		options: destroy.Options{
			Timeout:      destroy.MaxDestroyTimeout,
			PollInterval: time.Second,
		},
	}
}

func (b productionDestroyBackend) Destroy(
	ctx context.Context,
	namespace string,
) (DestroyResult, error) {
	result, err := destroy.Destroy(
		ctx,
		b.client,
		namespace,
		b.options,
	)

	mapped := DestroyResult{
		DeleteRequested: result.DeleteRequested,
		VerifiedGone:    result.VerifiedGone,
		AlreadyAbsent:   result.AlreadyAbsent,
	}

	if err != nil {
		return mapped, err
	}

	return mapped, nil
}
