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
const episodeLogSchemaVersion = "arena.episode.logs.v2"

var ErrEpisodeLogsIncomplete = errors.New(
	"episode logs incomplete",
)

type episodeLogArtifact struct {
	SchemaVersion string `json:"schema_version"`

	// CapturePhase is which capture of the episode this is.
	CapturePhase EpisodeCapturePhase `json:"capture_phase"`

	Identity episodeTelemetryIdentity `json:"identity"`

	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`

	CaptureStatus string `json:"capture_status"`

	Reason string `json:"reason,omitempty"`

	RawLines []string `json:"raw_lines,omitempty"`

	// CollectedPods are the UIDs of the runtime pods a complete capture
	// read (F1-07).
	CollectedPods []string `json:"collected_pods,omitempty"`
}

type episodeLogCollector interface {
	Collect(
		ctx context.Context,
		identity episodeTelemetryIdentity,
		start time.Time,
		end time.Time,
	) (episodeLogCollection, error)
}

type episodeLogRecorder interface {
	Record(
		ctx context.Context,
		artifact episodeLogArtifact,
	) error
}

type fileEpisodeLogRecorder struct {
	root string
}

type episodeLogFinalizeRequest struct {
	Identity episodeTelemetryIdentity

	CapturePhase EpisodeCapturePhase

	Start time.Time
	End   time.Time
}

type episodeLogFinalizer struct {
	collector episodeLogCollector
	recorder  episodeLogRecorder
}

func validateEpisodeLogLines(
	lines []string,
) error {
	requiredStringFields :=
		[]string{
			"event",
			"service",
			"role",
			"version",
			"deploy_sha",
			"request_id",
			"trace_id",
			"span_id",
			"order_id",
			"event_id",
			"decision_id",
		}

	for index, line := range lines {
		if strings.TrimSpace(
			line,
		) == "" {
			return fmt.Errorf(
				"episode log line %d is empty",
				index,
			)
		}

		var record map[string]json.RawMessage

		if err :=
			json.Unmarshal(
				[]byte(line),
				&record,
			); err != nil {

			return fmt.Errorf(
				"episode log line %d is not a valid JSON object",
				index,
			)
		}

		if record == nil {
			return fmt.Errorf(
				"episode log line %d is not a JSON object",
				index,
			)
		}

		if _, exists :=
			record["episode_id"]; exists {

			return fmt.Errorf(
				"episode log line %d contains forbidden truth label",
				index,
			)
		}

		if _, exists :=
			record["fault_id"]; exists {

			return fmt.Errorf(
				"episode log line %d contains forbidden truth label",
				index,
			)
		}

		for _, field := range requiredStringFields {

			raw, exists :=
				record[field]

			if !exists {
				return fmt.Errorf(
					"episode log line %d is missing required field %q",
					index,
					field,
				)
			}

			var value string

			if err :=
				json.Unmarshal(
					raw,
					&value,
				); err != nil {

				return fmt.Errorf(
					"episode log line %d field %q must be a string",
					index,
					field,
				)
			}
		}
	}

	return nil
}

func (r fileEpisodeLogRecorder) Record(
	ctx context.Context,
	artifact episodeLogArtifact,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"episode log recorder context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"episode log recording canceled",
		)
	}

	if err :=
		validateEpisodeLogArtifact(
			artifact,
		); err != nil {

		return err
	}

	if r.root == "" ||
		strings.TrimSpace(
			r.root,
		) != r.root {

		return fmt.Errorf(
			"episode log artifact root is invalid",
		)
	}

	if !filepath.IsAbs(
		r.root,
	) {
		return fmt.Errorf(
			"episode log artifact root must be absolute",
		)
	}

	raw, err :=
		json.Marshal(
			artifact,
		)
	if err != nil {
		return fmt.Errorf(
			"marshal episode log artifact",
		)
	}

	episodes, err :=
		ensureEpisodeLogDirectory(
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
			"episode log recording canceled before durable write",
		)
	}

	name, err :=
		episodeArtifactName(
			artifact.Identity.EpisodeID,
			artifact.CapturePhase,
			"logs",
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
		return requireIdenticalEpisodeLogArtifact(
			episodes,
			name,
			raw,
		)
	}

	return fmt.Errorf(
		"atomically publish episode log artifact",
	)
}

func ensureEpisodeLogDirectory(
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
			"prepare episode log directory securely",
		)
	}

	return directory, nil
}

func requireIdenticalEpisodeLogArtifact(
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
			"read existing episode log artifact securely",
		)
	}

	if mode.Perm() != 0o600 {
		return fmt.Errorf(
			"existing episode log artifact has unsafe mode %#o",
			mode.Perm(),
		)
	}

	if !bytes.Equal(
		got,
		want,
	) {
		return fmt.Errorf(
			"episode log artifact identity collision",
		)
	}

	return nil
}

func validateEpisodeLogArtifact(
	artifact episodeLogArtifact,
) error {
	if artifact.SchemaVersion !=
		episodeLogSchemaVersion {

		return fmt.Errorf(
			"episode log schema version is invalid",
		)
	}

	if !validEpisodeCapturePhase(
		artifact.CapturePhase,
	) {
		return fmt.Errorf(
			"episode log capture phase is invalid",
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
			"episode log window is required",
		)
	}

	if artifact.WindowEnd.Before(
		artifact.WindowStart,
	) {
		return fmt.Errorf(
			"episode log window end precedes start",
		)
	}

	switch artifact.CaptureStatus {
	case "logs_complete":
		if artifact.Reason != "" {
			return fmt.Errorf(
				"complete episode log artifact must not carry incomplete reason",
			)
		}

		if err :=
			validateEpisodeLogLines(
				artifact.RawLines,
			); err != nil {

			return err
		}

	case "logs_incomplete":
		if artifact.Reason == "" {
			return fmt.Errorf(
				"incomplete episode log artifact requires bounded reason",
			)
		}

		if len(
			artifact.RawLines,
		) != 0 {
			return fmt.Errorf(
				"incomplete episode log artifact must not contain unqualified raw lines",
			)
		}

	default:
		return fmt.Errorf(
			"episode log capture status is invalid",
		)
	}

	return nil
}

func validateEpisodeLogFinalizeRequest(
	request episodeLogFinalizeRequest,
) error {
	if err :=
		validateEpisodeTelemetryIdentity(
			request.Identity,
		); err != nil {

		return err
	}

	if request.Start.IsZero() ||
		request.End.IsZero() {

		return fmt.Errorf(
			"episode log finalization window is required",
		)
	}

	if request.End.Before(
		request.Start,
	) {
		return fmt.Errorf(
			"episode log finalization window end precedes start",
		)
	}

	return nil
}

func (f episodeLogFinalizer) Finalize(
	ctx context.Context,
	request episodeLogFinalizeRequest,
) (episodeLogArtifact, error) {
	var empty episodeLogArtifact

	if ctx == nil {
		return empty,
			fmt.Errorf(
				"episode log finalizer context is required",
			)
	}

	if err := ctx.Err(); err != nil {
		return empty,
			fmt.Errorf(
				"episode log finalization canceled",
			)
	}

	if f.collector == nil {
		return empty,
			fmt.Errorf(
				"episode log collector is required",
			)
	}

	if f.recorder == nil {
		return empty,
			fmt.Errorf(
				"episode log recorder is required",
			)
	}

	if err :=
		validateEpisodeLogFinalizeRequest(
			request,
		); err != nil {

		return empty, err
	}

	collection, err :=
		f.collector.Collect(
			ctx,
			request.Identity,
			request.Start,
			request.End,
		)
	lines := collection.Lines

	if err != nil {
		reason := "collection_failed"
		if errors.Is(err, ErrEpisodeLogPodTurnover) {
			reason = "pod_identity_discontinuity"
		}

		artifact :=
			episodeLogArtifact{
				SchemaVersion: episodeLogSchemaVersion,

				CapturePhase: request.CapturePhase,

				Identity: request.Identity,

				WindowStart: request.Start,

				WindowEnd: request.End,

				CaptureStatus: "logs_incomplete",

				Reason: reason,
			}

		if recordErr :=
			f.recorder.Record(
				ctx,
				artifact,
			); recordErr != nil {

			return artifact,
				fmt.Errorf(
					"record incomplete episode log artifact",
				)
		}

		return artifact,
			ErrEpisodeLogsIncomplete
	}

	if err :=
		validateEpisodeLogLines(
			lines,
		); err != nil {

		artifact :=
			episodeLogArtifact{
				SchemaVersion: episodeLogSchemaVersion,

				CapturePhase: request.CapturePhase,

				Identity: request.Identity,

				WindowStart: request.Start,

				WindowEnd: request.End,

				CaptureStatus: "logs_incomplete",

				Reason: "validation_failed",
			}

		if recordErr :=
			f.recorder.Record(
				ctx,
				artifact,
			); recordErr != nil {

			return artifact,
				fmt.Errorf(
					"record invalid episode log artifact",
				)
		}

		return artifact,
			ErrEpisodeLogsIncomplete
	}

	artifact :=
		episodeLogArtifact{
			SchemaVersion: episodeLogSchemaVersion,

			CapturePhase: request.CapturePhase,

			Identity: request.Identity,

			WindowStart: request.Start,

			WindowEnd: request.End,

			CaptureStatus: "logs_complete",

			RawLines: append(
				[]string(nil),
				lines...,
			),

			CollectedPods: append(
				[]string(nil),
				collection.Pods...,
			),
		}

	if err :=
		f.recorder.Record(
			ctx,
			artifact,
		); err != nil {

		return artifact,
			fmt.Errorf(
				"record complete episode log artifact",
			)
	}

	return artifact, nil
}
