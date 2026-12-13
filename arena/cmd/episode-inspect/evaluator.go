package main

import (
	"encoding/json"

	"github.com/psekashyap/odys/arena/internal/episodestore"
)

// evaluatorOutput is the privileged surface, limited to what the episode
// store's EvaluatorArchive exposes. Truth and outcome are the canonical evaluator bytes as
// archived; observations are the opaque raw plane captures (base64).
type evaluatorOutput struct {
	Mode          string                `json:"mode"`
	EpisodeID     string                `json:"episode_id"`
	Meta          episodestore.Meta     `json:"meta"`
	ArchiveSHA256 string                `json:"archive_sha256"`
	Manifest      episodestore.Manifest `json:"manifest"`
	TruthSeal     string                `json:"truth_seal"`
	Truth         json.RawMessage       `json:"truth"`
	Outcome       json.RawMessage       `json:"outcome"`
	BrainView     json.RawMessage       `json:"brain_view"`
	Observations  evaluatorPlanes       `json:"observations"`
}

type evaluatorPlanes struct {
	Logs       []byte `json:"logs,omitempty"`
	Metrics    []byte `json:"metrics,omitempty"`
	Traces     []byte `json:"traces,omitempty"`
	Kubernetes []byte `json:"kubernetes,omitempty"`
}

// inspectEvaluator opens through the privileged episode-store evaluator reader.
func inspectEvaluator(store *episodestore.LocalStore, id string) (evaluatorOutput, error) {
	a, err := store.OpenEvaluator(id)
	if err != nil {
		return evaluatorOutput{}, err
	}
	plane := func(p episodestore.Plane) []byte {
		b, _ := a.Observation(p)

		return b
	}

	return evaluatorOutput{
		Mode:          "evaluator",
		EpisodeID:     id,
		Meta:          a.Meta(),
		ArchiveSHA256: a.ArchiveSHA256(),
		Manifest:      a.Manifest(),
		TruthSeal:     a.TruthSeal().String(),
		Truth:         json.RawMessage(a.Truth().Canonical()),
		Outcome:       json.RawMessage(a.OutcomeJSON()),
		BrainView:     json.RawMessage(a.BrainViewJSON()),
		Observations: evaluatorPlanes{
			Logs:       plane(episodestore.PlaneLogs),
			Metrics:    plane(episodestore.PlaneMetrics),
			Traces:     plane(episodestore.PlaneTraces),
			Kubernetes: plane(episodestore.PlaneKubernetes),
		},
	}, nil
}
