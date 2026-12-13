package liveworld

import (
	"bytes"
	"fmt"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// EpisodeWorldIdentity is the identity of the world one episode deployed:
// the seed and digests the evaluator seals its truth with, the namespace the
// episode lives in, and the private per-service slot -> target mapping.
//
// It is EVALUATOR-class, not Brain-visible. It is derived once, inside the
// deploy executor, from the bundle that was actually generated and
// materialized; nothing regenerates a world to recover it.
type EpisodeWorldIdentity struct {
	Seed                     int64
	GeneratorSHA             string
	WorldBundleSHA256        string
	WorldTruthSHA256         string
	MaterializedBundleSHA256 string
	Namespace                string
	Slots                    map[string]config.SlotGroundTruth
	// ContentionReachable is, per PostgreSQL datastore, whether a
	// structurally viable path of the world's own admitted traffic reaches
	// an ordinary contention-row update of it (worldgen.ContentionReachable).
	// It is static eligibility only, never a rate.
	ContentionReachable map[string]bool
}

func (i EpisodeWorldIdentity) clone() EpisodeWorldIdentity {
	out := i
	if i.ContentionReachable != nil {
		out.ContentionReachable = make(map[string]bool, len(i.ContentionReachable))
		for ds, ok := range i.ContentionReachable {
			out.ContentionReachable[ds] = ok
		}
	}
	if i.Slots == nil {
		return out
	}
	out.Slots = make(map[string]config.SlotGroundTruth, len(i.Slots))
	for service, truth := range i.Slots {
		out.Slots[service] = truth
	}

	return out
}

// Valid reports whether the identity is complete enough to seal a truth with.
func (i EpisodeWorldIdentity) Valid() bool {
	return i.GeneratorSHA != "" &&
		i.WorldBundleSHA256 != "" &&
		i.WorldTruthSHA256 != "" &&
		i.MaterializedBundleSHA256 != "" &&
		i.Namespace != "" &&
		len(i.Slots) > 0
}

// deriveEpisodeWorldIdentity reads the identity out of the generated bundle
// and the materialization result the executor produced.
func deriveEpisodeWorldIdentity(
	bundle worldgen.Bundle,
	materialized materialize.Result,
) (EpisodeWorldIdentity, error) {
	truthSHA, err := worldgen.PrivateTruthSHA256(
		bundle.Files,
	)
	if err != nil {
		return EpisodeWorldIdentity{}, fmt.Errorf(
			"derive world private truth digest: %w",
			err,
		)
	}

	slots, err := worldSlotGroundTruth(
		bundle.Files,
	)
	if err != nil {
		return EpisodeWorldIdentity{}, err
	}

	return EpisodeWorldIdentity{
		Seed:                     bundle.World.Seed,
		GeneratorSHA:             bundle.World.GeneratorSHA,
		WorldBundleSHA256:        bundle.WorldBundleSHA256,
		WorldTruthSHA256:         truthSHA,
		MaterializedBundleSHA256: materialized.MaterializedBundleSHA256,
		Namespace:                materialized.Namespace,
		Slots:                    slots,
	}, nil
}

// worldSlotGroundTruth assigns each generated service config its slots with
// the same deterministic assignment the runtime uses, and keeps the ground
// truth. This is the private slot -> target mapping: it belongs to the
// evaluator truth only.
func worldSlotGroundTruth(
	files map[string][]byte,
) (map[string]config.SlotGroundTruth, error) {
	paths := make(
		[]string,
		0,
		len(files),
	)

	for path := range files {
		if strings.HasPrefix(path, "configs/") &&
			strings.HasSuffix(path, ".yaml") {
			paths = append(paths, path)
		}
	}

	sort.Strings(paths)

	if len(paths) == 0 {
		return nil, fmt.Errorf(
			"world bundle carries no service configs",
		)
	}

	out := make(
		map[string]config.SlotGroundTruth,
		len(paths),
	)

	for _, path := range paths {
		cfg, err := config.Load(
			bytes.NewReader(
				files[path],
			),
		)
		if err != nil {
			return nil, fmt.Errorf(
				"load generated config %s for slot ground truth: %w",
				path,
				err,
			)
		}

		if cfg.Service.Name == "" {
			return nil, fmt.Errorf(
				"generated config %s has no service name",
				path,
			)
		}

		if _, exists := out[cfg.Service.Name]; exists {
			return nil, fmt.Errorf(
				"duplicate generated service %q",
				cfg.Service.Name,
			)
		}

		out[cfg.Service.Name] =
			config.AssignSlots(cfg).GroundTruth()
	}

	return out, nil
}
