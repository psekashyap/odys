package main

import (
	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodestore"
)

// brainSafeOutput is the whole Brain-safe surface. It holds the archived
// BrainView and nothing else.
type brainSafeOutput struct {
	Mode      string              `json:"mode"`
	EpisodeID string              `json:"episode_id"`
	BrainView brainview.BrainView `json:"brain_view"`
}

// inspectBrainSafe opens through the episode-store Brain-safe reader only.
func inspectBrainSafe(store *episodestore.LocalStore, id string) (brainSafeOutput, error) {
	a, err := store.OpenBrain(id)
	if err != nil {
		return brainSafeOutput{}, err
	}

	return brainSafeOutput{Mode: "brain-safe", EpisodeID: id, BrainView: a.BrainView()}, nil
}
