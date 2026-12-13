package episodeharness

import (
	"context"
	"errors"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodestore"
)

// Cleanup runs the RunEnvelope of a finalized ARCHIVED episode, separately
// from the episode: ARCHIVED -> DESTROYING -> DESTROYED -> COMPLETE, or
// FAILED_CLEANUP when destroy fails. Every step is recorded durably by the
// episode store before the next; the sealed episode and its archive are never
// touched, so a failed cleanup never changes episode validity.
//
// It returns the final envelope record and, on FAILED_CLEANUP, the destroy
// error.
func Cleanup(ctx context.Context, store *episodestore.LocalStore, sealed episode.SealedEpisode, destroy func(context.Context) error) (episodestore.EnvelopeRecord, error) {
	env, err := episode.NewRunEnvelope(sealed)
	if err != nil {
		return episodestore.EnvelopeRecord{}, err
	}
	rec, err := store.BeginEnvelope(ctx, env)
	if err != nil {
		return rec, err
	}
	step := func(to episode.EnvelopeState) error {
		if err := env.Advance(to); err != nil {
			return err
		}
		next, err := store.AdvanceEnvelope(ctx, rec.EpisodeID, rec.Version, to)
		if err != nil {
			return err
		}
		rec = next

		return nil
	}

	if err := step(episode.EnvelopeDestroying); err != nil {
		return rec, err
	}
	if destroyErr := destroy(ctx); destroyErr != nil {
		if err := step(episode.EnvelopeFailedCleanup); err != nil {
			return rec, errors.Join(destroyErr, err)
		}

		return rec, fmt.Errorf("episodeharness: cleanup FAILED_CLEANUP: %w", destroyErr)
	}
	if err := step(episode.EnvelopeDestroyed); err != nil {
		return rec, err
	}

	return rec, step(episode.EnvelopeComplete)
}
