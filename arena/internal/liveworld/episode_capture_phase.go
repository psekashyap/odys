package liveworld

import (
	"encoding/hex"
	"fmt"
)

// EpisodeCapturePhase names which capture of one episode an artifact holds.
//
// An episode collects the same planes twice: once before OBSERVING opens (the
// BASELINE readback that proves every plane answers) and once across the
// observation window itself (the FINAL capture the archive is built from).
// Both captures belong to the same episode id, so without a phase they
// resolve to the same durable artifact path: the final capture then collides
// with the baseline's bytes, its write-once recorder refuses it, and the
// metric and log planes are reported MISSING although both were collected
// (DB5-002).
//
// The phase is part of every episode artifact's identity: it is written into
// the artifact and it selects the artifact's file name, so a reader can tell
// the two captures apart and neither can overwrite or be mistaken for the
// other.
type EpisodeCapturePhase string

const (
	// EpisodeCaptureBaseline is the pre-OBSERVING baseline readback.
	EpisodeCaptureBaseline EpisodeCapturePhase = "baseline"
	// EpisodeCaptureFinal is the observation-window capture. It is the
	// default, and it is what arena-ctl episode-finalize records.
	EpisodeCaptureFinal EpisodeCapturePhase = "final"
)

// validEpisodeCapturePhase reports whether a phase is one of the two, and is
// the fail-closed check every artifact writer applies before a durable write.
func validEpisodeCapturePhase(p EpisodeCapturePhase) bool {
	return p == EpisodeCaptureBaseline || p == EpisodeCaptureFinal
}

// episodeArtifactName is the deterministic artifact file name of one capture.
// Episode identity is hex encoded as a complete field and capture phase is a
// separate field. No valid episode ID can therefore be mistaken for a phase
// suffix, and the encoding cannot introduce a path separator.
func episodeArtifactName(
	episodeID string,
	phase EpisodeCapturePhase,
	suffix string,
) (string, error) {
	if !episodeTelemetryIDPattern.MatchString(episodeID) {
		return "", fmt.Errorf(
			"episode artifact episode ID is invalid",
		)
	}

	if !validEpisodeCapturePhase(phase) {
		return "", fmt.Errorf(
			"episode artifact capture phase is invalid",
		)
	}

	return "episode-" + hex.EncodeToString([]byte(episodeID)) +
		"-phase-" + string(phase) + "-" + suffix + ".json", nil
}
