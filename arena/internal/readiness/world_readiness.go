package readiness

import (
	"context"
	"fmt"
)

type worldSemanticProber struct {
	prober  SemanticProber
	entries []string
}

func (p worldSemanticProber) Probe(
	ctx context.Context,
	namespace string,
	_ string,
) error {
	for _, entryService := range p.entries {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf(
				"world semantic qualification canceled before entry %s: %w",
				entryService,
				err,
			)
		}

		if err := p.prober.Probe(
			ctx,
			namespace,
			entryService,
		); err != nil {
			return fmt.Errorf(
				"semantic qualification failed for entry %s: %w",
				entryService,
				err,
			)
		}
	}

	return nil
}

func WaitWorld(
	ctx context.Context,
	kubernetes KubernetesChecker,
	prober SemanticProber,
	namespace string,
	entryServices []string,
	options Options,
) (Result, error) {
	if len(entryServices) == 0 {
		return Result{}, fmt.Errorf(
			"at least one entry service is required",
		)
	}

	entries := append(
		[]string(nil),
		entryServices...,
	)

	seen := make(
		map[string]struct{},
		len(entries),
	)

	for _, entryService := range entries {
		if !entryServicePattern.MatchString(
			entryService,
		) {
			return Result{}, fmt.Errorf(
				"invalid entry service %q",
				entryService,
			)
		}

		if _, exists := seen[entryService]; exists {
			return Result{}, fmt.Errorf(
				"duplicate entry service %q",
				entryService,
			)
		}

		seen[entryService] = struct{}{}
	}

	result, err := Wait(
		ctx,
		kubernetes,
		worldSemanticProber{
			prober:  prober,
			entries: entries,
		},
		namespace,
		entries[0],
		options,
	)

	result.EntryServices = append(
		[]string(nil),
		entries...,
	)

	return result, err
}
