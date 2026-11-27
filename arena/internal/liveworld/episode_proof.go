package liveworld

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/safefs"
)

// v2 adds capture_phase (DB5-002).
const episodeProofSchemaVersion = "arena.episode.proof.v2"

type episodeProofArtifact struct {
	SchemaVersion string `json:"schema_version"`

	// CapturePhase is which capture of the episode this proof terminates.
	CapturePhase EpisodeCapturePhase `json:"capture_phase"`

	Identity episodeTelemetryIdentity `json:"identity"`

	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`

	TelemetryStatus string `json:"telemetry_status"`
	LogsStatus      string `json:"logs_status"`
	TerminalStatus  string `json:"terminal_status"`
}

type episodeProofRecorder interface {
	Record(
		ctx context.Context,
		artifact episodeProofArtifact,
	) error
}

type fileEpisodeProofRecorder struct {
	root string
}

func (r fileEpisodeProofRecorder) Record(
	ctx context.Context,
	artifact episodeProofArtifact,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"episode proof recorder context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"episode proof recording canceled",
		)
	}

	if err :=
		validateEpisodeProofArtifact(
			artifact,
		); err != nil {
		return err
	}

	if r.root == "" ||
		strings.TrimSpace(r.root) != r.root {
		return fmt.Errorf(
			"episode proof artifact root is invalid",
		)
	}

	if !filepath.IsAbs(r.root) {
		return fmt.Errorf(
			"episode proof artifact root must be absolute",
		)
	}

	raw, err :=
		json.Marshal(artifact)
	if err != nil {
		return fmt.Errorf(
			"marshal episode proof artifact",
		)
	}

	episodes, err :=
		ensureEpisodeProofDirectory(
			r.root,
		)
	if err != nil {
		return err
	}

	defer func() {
		_ = episodes.Close()
	}()

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"episode proof recording canceled before durable write",
		)
	}

	name, err :=
		episodeArtifactName(
			artifact.Identity.EpisodeID,
			artifact.CapturePhase,
			"proof",
		)
	if err != nil {
		return err
	}

	err =
		safefs.AtomicCreate(
			episodes,
			name,
			raw,
			0o600,
			-1,
			-1,
		)

	if err == nil {
		return nil
	}

	if errors.Is(
		err,
		safefs.ErrDestinationExists,
	) {
		return requireIdenticalEpisodeProofArtifact(
			episodes,
			name,
			raw,
		)
	}

	return fmt.Errorf(
		"atomically publish episode proof artifact",
	)
}

func ensureEpisodeProofDirectory(
	root string,
) (*os.File, error) {
	episodes :=
		filepath.Join(
			root,
			"episodes",
		)

	directory, err :=
		safefs.EnsureDirectory(
			episodes,
			0o700,
			-1,
			-1,
			false,
		)

	if err != nil {
		return nil, fmt.Errorf(
			"prepare episode proof directory securely",
		)
	}

	return directory, nil
}

func requireIdenticalEpisodeProofArtifact(
	directory *os.File,
	name string,
	want []byte,
) error {
	got, mode, err :=
		safefs.ReadRegularFile(
			directory,
			name,
		)

	if err != nil {
		return fmt.Errorf(
			"read existing episode proof artifact securely",
		)
	}

	if mode.Perm() != 0o600 {
		return fmt.Errorf(
			"existing episode proof artifact has unsafe mode %#o",
			mode.Perm(),
		)
	}

	if !bytes.Equal(
		got,
		want,
	) {
		return fmt.Errorf(
			"episode proof artifact identity collision",
		)
	}

	return nil
}

func validateEpisodeProofArtifact(
	artifact episodeProofArtifact,
) error {
	if artifact.SchemaVersion !=
		episodeProofSchemaVersion {
		return fmt.Errorf(
			"episode proof schema version is invalid",
		)
	}

	if !validEpisodeCapturePhase(
		artifact.CapturePhase,
	) {
		return fmt.Errorf(
			"episode proof capture phase is invalid",
		)
	}

	if err :=
		validateEpisodeTelemetryIdentity(
			artifact.Identity,
		); err != nil {
		return err
	}

	if artifact.WindowStart.IsZero() ||
		artifact.WindowEnd.IsZero() {
		return fmt.Errorf(
			"episode proof window is required",
		)
	}

	if artifact.WindowEnd.Before(
		artifact.WindowStart,
	) {
		return fmt.Errorf(
			"episode proof window end precedes start",
		)
	}

	switch artifact.TelemetryStatus {
	case "telemetry_complete",
		"telemetry_incomplete":
	default:
		return fmt.Errorf(
			"episode proof telemetry status is invalid",
		)
	}

	switch artifact.LogsStatus {
	case "logs_complete",
		"logs_incomplete":
	default:
		return fmt.Errorf(
			"episode proof logs status is invalid",
		)
	}

	bothComplete :=
		artifact.TelemetryStatus ==
			"telemetry_complete" &&
			artifact.LogsStatus ==
				"logs_complete"

	if bothComplete {
		if artifact.TerminalStatus !=
			"episode_complete" {
			return fmt.Errorf(
				"complete episode evidence requires episode_complete terminal status",
			)
		}

		return nil
	}

	if artifact.TerminalStatus !=
		"episode_incomplete" {
		return fmt.Errorf(
			"incomplete episode evidence requires episode_incomplete terminal status",
		)
	}

	return nil
}
