package server

import (
	"context"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/datastore"
)

type DatastoreResultExecutor interface {
	ExecuteWithResult(
		context.Context,
		int,
		[]config.DatastoreOp,
	) (datastore.ExecutionResult, error)
}

func (s *Server) executeEndpointDatastore(
	ctx context.Context,
	endpointIndex int,
	ep config.EndpointConfig,
) (datastore.ExecutionResult, error) {
	if len(ep.Datastore) == 0 {
		return datastore.ExecutionResult{}, nil
	}

	if ep.Cache == nil {
		return datastore.ExecutionResult{},
			s.deps.Datastore.Execute(
				ctx,
				endpointIndex,
				ep.Datastore,
			)
	}

	detailed, ok :=
		s.deps.Datastore.(DatastoreResultExecutor)

	if !ok {
		return datastore.ExecutionResult{},
			fmt.Errorf(
				"cache endpoint requires result-capable datastore executor",
			)
	}

	return detailed.ExecuteWithResult(
		ctx,
		endpointIndex,
		ep.Datastore,
	)
}

func cacheOriginSkipIndex(
	ep config.EndpointConfig,
	result datastore.ExecutionResult,
) (int, error) {
	if ep.Cache == nil {
		return -1, nil
	}

	var found *bool

	for _, opResult := range result.Ops {
		if opResult.Ref !=
			ep.Cache.Datastore ||
			opResult.Op != "get" {
			continue
		}

		if found != nil {
			return -1, fmt.Errorf(
				"multiple cache lookup results for datastore %q",
				ep.Cache.Datastore,
			)
		}

		found = opResult.Found
	}

	if found == nil {
		return -1, fmt.Errorf(
			"cache lookup result missing for datastore %q",
			ep.Cache.Datastore,
		)
	}

	// MISS executes the normal origin path.
	if !*found {
		return -1, nil
	}

	originIndex := -1

	for callIndex, call := range ep.Calls {
		if call.Kind != "sync" ||
			call.Target != ep.Cache.Origin {
			continue
		}

		if originIndex >= 0 {
			return -1, fmt.Errorf(
				"multiple sync origin calls for %q",
				ep.Cache.Origin,
			)
		}

		originIndex = callIndex
	}

	if originIndex < 0 {
		return -1, fmt.Errorf(
			"cache origin call %q is missing",
			ep.Cache.Origin,
		)
	}

	return originIndex, nil
}
