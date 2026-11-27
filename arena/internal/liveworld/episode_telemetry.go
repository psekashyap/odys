package liveworld

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/safefs"
)

// v2 adds capture_phase: one episode records a baseline capture and a
// final capture, and they are distinct artifacts (DB5-002).
// v3 adds the optional read record (D6-PR-01).
const episodeTelemetrySchemaVersion = "arena.episode.telemetry.v3"

var episodeTelemetryIDPattern = regexp.MustCompile(
	`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`,
)

type episodeTelemetryIdentity struct {
	EpisodeID string `json:"episode_id"`

	WorldBundleSHA256 string `json:"world_bundle_sha256"`

	MaterializedBundleSHA256 string `json:"materialized_bundle_sha256"`

	ExecutionBundleSHA256 string `json:"execution_bundle_sha256"`

	Namespace string `json:"namespace"`

	KubectlContext string `json:"kubectl_context"`

	KubernetesCluster string `json:"kubernetes_cluster"`

	KubeSystemUID string `json:"kube_system_uid"`
}

type episodeTelemetrySample struct {
	// Timestamp is the exact JSON-number lexical representation
	// returned by Prometheus.
	Timestamp string `json:"timestamp"`

	// Value is the exact Prometheus sample-value string.
	Value string `json:"value"`
}

type episodeTelemetrySeries struct {
	Labels map[string]string `json:"labels"`

	Samples []episodeTelemetrySample `json:"samples"`
}

type episodeTelemetryArtifact struct {
	SchemaVersion string `json:"schema_version"`

	// CapturePhase is which capture of the episode this is: the
	// pre-OBSERVING baseline or the observation-window final capture.
	CapturePhase EpisodeCapturePhase `json:"capture_phase"`

	Identity episodeTelemetryIdentity `json:"identity"`

	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`

	Query string `json:"query,omitempty"`

	CaptureStatus string `json:"capture_status"`

	IncompleteReason string `json:"incomplete_reason,omitempty"`

	Series []episodeTelemetrySeries `json:"series,omitempty"`

	// Read records how the window was read from Prometheus: chunks, bytes
	// and, when incomplete, the bounded failure class. No metric data.
	Read *prometheusRangeStats `json:"read,omitempty"`

	// brain is the DUAL-CADENCE Brain-plane capture, handed back in-process
	// only (unexported, so the recorder never writes it): nil on the 72427b7
	// read.
	brain *episodeBrainCapture
	// brainStatus is why a requested Brain plane is absent (nil brain), handed
	// back in-process only like brain: "" when none was requested or when
	// brain is set.
	brainStatus brainview.Plane5sStatus
}

type episodeTelemetryRecorder interface {
	Record(
		ctx context.Context,
		artifact episodeTelemetryArtifact,
	) error
}

type fileEpisodeTelemetryRecorder struct {
	root string
}

func (r fileEpisodeTelemetryRecorder) Record(
	ctx context.Context,
	artifact episodeTelemetryArtifact,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"telemetry recorder context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"telemetry recording canceled",
		)
	}

	if err :=
		validateEpisodeTelemetryArtifact(
			artifact,
		); err != nil {

		return err
	}

	if r.root == "" ||
		strings.TrimSpace(r.root) !=
			r.root {

		return fmt.Errorf(
			"episode telemetry artifact root is invalid",
		)
	}

	if !filepath.IsAbs(
		r.root,
	) {
		return fmt.Errorf(
			"episode telemetry artifact root must be absolute",
		)
	}

	raw, err :=
		json.Marshal(
			artifact,
		)
	if err != nil {
		return fmt.Errorf(
			"marshal episode telemetry artifact",
		)
	}

	episodes, err :=
		ensureEpisodeTelemetryDirectory(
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
			"telemetry recording canceled before durable write",
		)
	}

	name, err :=
		episodeArtifactName(
			artifact.Identity.EpisodeID,
			artifact.CapturePhase,
			"telemetry",
		)
	if err != nil {
		return err
	}

	err = safefs.AtomicCreate(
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
		return requireIdenticalEpisodeTelemetryArtifact(
			episodes,
			name,
			raw,
		)
	}

	return fmt.Errorf(
		"atomically publish episode telemetry artifact",
	)
}

func ensureEpisodeTelemetryDirectory(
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
			"prepare episode telemetry directory securely",
		)
	}

	return directory, nil
}

func requireIdenticalEpisodeTelemetryArtifact(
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
			"read existing episode telemetry artifact securely",
		)
	}

	if mode.Perm() != 0o600 {
		return fmt.Errorf(
			"existing episode telemetry artifact has unsafe mode %#o",
			mode.Perm(),
		)
	}

	if !bytes.Equal(
		got,
		want,
	) {
		return fmt.Errorf(
			"episode telemetry artifact identity collision",
		)
	}

	return nil
}

func validateEpisodeTelemetryArtifact(
	artifact episodeTelemetryArtifact,
) error {
	if artifact.SchemaVersion !=
		episodeTelemetrySchemaVersion {

		return fmt.Errorf(
			"episode telemetry schema version is invalid",
		)
	}

	if !validEpisodeCapturePhase(
		artifact.CapturePhase,
	) {
		return fmt.Errorf(
			"episode telemetry capture phase is invalid",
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
			"episode telemetry window is required",
		)
	}

	if artifact.WindowEnd.Before(
		artifact.WindowStart,
	) {
		return fmt.Errorf(
			"episode telemetry window end precedes start",
		)
	}

	switch artifact.CaptureStatus {
	case "telemetry_complete":
		if artifact.IncompleteReason != "" {
			return fmt.Errorf(
				"complete telemetry artifact must not carry incomplete reason",
			)
		}

	case "telemetry_incomplete":
		if artifact.IncompleteReason == "" {
			return fmt.Errorf(
				"incomplete telemetry artifact requires bounded reason",
			)
		}

		if len(artifact.Series) != 0 {
			return fmt.Errorf(
				"incomplete telemetry artifact must not contain unqualified series",
			)
		}

	default:
		return fmt.Errorf(
			"episode telemetry capture status is invalid",
		)
	}

	for _, series := range artifact.Series {

		if series.Labels == nil {
			return fmt.Errorf(
				"episode telemetry series labels are required",
			)
		}

		for name := range series.Labels {
			if name == "" {
				return fmt.Errorf(
					"episode telemetry label name is empty",
				)
			}
		}

		for _, sample := range series.Samples {

			if err :=
				validateFiniteNumericString(
					sample.Timestamp,
				); err != nil {

				return fmt.Errorf(
					"episode telemetry sample timestamp is invalid",
				)
			}

			if err :=
				validateFiniteNumericString(
					sample.Value,
				); err != nil {

				return fmt.Errorf(
					"episode telemetry sample value is invalid",
				)
			}
		}
	}

	return nil
}

func validateEpisodeTelemetryIdentity(
	identity episodeTelemetryIdentity,
) error {
	if !episodeTelemetryIDPattern.MatchString(
		identity.EpisodeID,
	) {
		return fmt.Errorf(
			"episode telemetry episode ID is invalid",
		)
	}

	for name, value := range map[string]string{
		"world bundle SHA-256": identity.WorldBundleSHA256,

		"materialized bundle SHA-256": identity.MaterializedBundleSHA256,

		"execution bundle SHA-256": identity.ExecutionBundleSHA256,
	} {
		if err :=
			validateEpisodeTelemetrySHA256(
				value,
			); err != nil {

			return fmt.Errorf(
				"%s is invalid",
				name,
			)
		}
	}

	required := map[string]string{
		"namespace": identity.Namespace,

		"kubectl context": identity.KubectlContext,

		"Kubernetes cluster": identity.KubernetesCluster,

		"kube-system UID": identity.KubeSystemUID,
	}

	for name, value := range required {

		if value == "" ||
			strings.TrimSpace(value) !=
				value {

			return fmt.Errorf(
				"episode telemetry %s is invalid",
				name,
			)
		}
	}

	return nil
}

func validateEpisodeTelemetrySHA256(
	value string,
) error {
	if len(value) != 64 ||
		value != strings.ToLower(
			value,
		) {

		return fmt.Errorf(
			"SHA-256 must contain 64 lowercase hexadecimal characters",
		)
	}

	decoded, err :=
		hex.DecodeString(
			value,
		)
	if err != nil ||
		len(decoded) != 32 {

		return fmt.Errorf(
			"SHA-256 must contain 64 lowercase hexadecimal characters",
		)
	}

	return nil
}
