package liveworld

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type d4Found021ProofRecorder struct {
	artifacts []episodeProofArtifact
	err       error
}

func (r *d4Found021ProofRecorder) Record(
	_ context.Context,
	artifact episodeProofArtifact,
) error {
	r.artifacts = append(
		r.artifacts,
		artifact,
	)

	return r.err
}

func TestD4Found021ProductionBackendWritesCompleteTerminalProof(
	t *testing.T,
) {
	telemetryQuerier :=
		&d4Found020RangeQuerier{}

	telemetryRecorder :=
		&d4Found020TelemetryRecorder{}

	logCollector :=
		&d4Found020WiringLogCollector{
			lines: []string{
				d4Found020RawLine(
					"request_complete",
				),
			},
		}

	logRecorder :=
		&d4Found020WiringLogRecorder{}

	proofRecorder :=
		&d4Found021ProofRecorder{}

	backend :=
		d4Found020ProductionBackend(
			telemetryQuerier,
			telemetryRecorder,
			logCollector,
			logRecorder,
		)

	backend.proofRecorder =
		proofRecorder

	telemetryArtifact, err :=
		backend.Finalize(
			context.Background(),
			d4Found020ProductionFinalizeArgs(),
		)

	if err != nil {
		t.Fatalf(
			"Finalize: %v",
			err,
		)
	}

	if len(
		proofRecorder.artifacts,
	) != 1 {
		t.Fatalf(
			"proof artifacts=%d want 1",
			len(
				proofRecorder.artifacts,
			),
		)
	}

	proof :=
		proofRecorder.artifacts[0]

	if proof.Identity !=
		telemetryArtifact.Identity {

		t.Fatal(
			"terminal proof identity differs from finalized episode identity",
		)
	}

	if !proof.WindowStart.Equal(
		telemetryArtifact.WindowStart,
	) ||
		!proof.WindowEnd.Equal(
			telemetryArtifact.WindowEnd,
		) {

		t.Fatal(
			"terminal proof window differs from finalized episode window",
		)
	}

	if proof.TelemetryStatus !=
		"telemetry_complete" {

		t.Fatalf(
			"telemetry status=%q want telemetry_complete",
			proof.TelemetryStatus,
		)
	}

	if proof.LogsStatus !=
		"logs_complete" {

		t.Fatalf(
			"logs status=%q want logs_complete",
			proof.LogsStatus,
		)
	}

	if proof.TerminalStatus !=
		"episode_complete" {

		t.Fatalf(
			"terminal status=%q want episode_complete",
			proof.TerminalStatus,
		)
	}

	if err :=
		validateEpisodeProofArtifact(
			proof,
		); err != nil {

		t.Fatalf(
			"recorded terminal proof invalid: %v",
			err,
		)
	}
}

func TestD4Found021ProductionBackendWritesIncompleteProofWhenTelemetryFails(
	t *testing.T,
) {
	telemetryQuerier :=
		&d4Found020RangeQuerier{
			err: errors.New(
				"private telemetry failure",
			),
		}

	telemetryRecorder :=
		&d4Found020TelemetryRecorder{}

	logCollector :=
		&d4Found020WiringLogCollector{
			lines: []string{
				d4Found020RawLine(
					"request_complete",
				),
			},
		}

	logRecorder :=
		&d4Found020WiringLogRecorder{}

	proofRecorder :=
		&d4Found021ProofRecorder{}

	backend :=
		d4Found020ProductionBackend(
			telemetryQuerier,
			telemetryRecorder,
			logCollector,
			logRecorder,
		)

	backend.proofRecorder =
		proofRecorder

	_, err :=
		backend.Finalize(
			context.Background(),
			d4Found020ProductionFinalizeArgs(),
		)

	if !errors.Is(
		err,
		ErrTelemetryIncomplete,
	) {
		t.Fatalf(
			"error=%v want ErrTelemetryIncomplete",
			err,
		)
	}

	if len(
		proofRecorder.artifacts,
	) != 1 {
		t.Fatalf(
			"proof artifacts=%d want 1",
			len(
				proofRecorder.artifacts,
			),
		)
	}

	proof :=
		proofRecorder.artifacts[0]

	if proof.TelemetryStatus !=
		"telemetry_incomplete" {

		t.Fatalf(
			"telemetry status=%q want telemetry_incomplete",
			proof.TelemetryStatus,
		)
	}

	if proof.LogsStatus !=
		"logs_complete" {

		t.Fatalf(
			"logs status=%q want logs_complete",
			proof.LogsStatus,
		)
	}

	if proof.TerminalStatus !=
		"episode_incomplete" {

		t.Fatalf(
			"terminal status=%q want episode_incomplete",
			proof.TerminalStatus,
		)
	}

	if err :=
		validateEpisodeProofArtifact(
			proof,
		); err != nil {

		t.Fatalf(
			"recorded incomplete proof invalid: %v",
			err,
		)
	}
}

func TestD4Found021ProductionBackendWritesIncompleteProofWhenLogsFail(
	t *testing.T,
) {
	telemetryQuerier :=
		&d4Found020RangeQuerier{}

	telemetryRecorder :=
		&d4Found020TelemetryRecorder{}

	logCollector :=
		&d4Found020WiringLogCollector{
			err: errors.New(
				"private log failure",
			),
		}

	logRecorder :=
		&d4Found020WiringLogRecorder{}

	proofRecorder :=
		&d4Found021ProofRecorder{}

	backend :=
		d4Found020ProductionBackend(
			telemetryQuerier,
			telemetryRecorder,
			logCollector,
			logRecorder,
		)

	backend.proofRecorder =
		proofRecorder

	_, err :=
		backend.Finalize(
			context.Background(),
			d4Found020ProductionFinalizeArgs(),
		)

	if !errors.Is(
		err,
		ErrEpisodeLogsIncomplete,
	) {
		t.Fatalf(
			"error=%v want ErrEpisodeLogsIncomplete",
			err,
		)
	}

	if len(
		proofRecorder.artifacts,
	) != 1 {
		t.Fatalf(
			"proof artifacts=%d want 1",
			len(
				proofRecorder.artifacts,
			),
		)
	}

	proof :=
		proofRecorder.artifacts[0]

	if proof.TelemetryStatus !=
		"telemetry_complete" {

		t.Fatalf(
			"telemetry status=%q want telemetry_complete",
			proof.TelemetryStatus,
		)
	}

	if proof.LogsStatus !=
		"logs_incomplete" {

		t.Fatalf(
			"logs status=%q want logs_incomplete",
			proof.LogsStatus,
		)
	}

	if proof.TerminalStatus !=
		"episode_incomplete" {

		t.Fatalf(
			"terminal status=%q want episode_incomplete",
			proof.TerminalStatus,
		)
	}

	if err :=
		validateEpisodeProofArtifact(
			proof,
		); err != nil {

		t.Fatalf(
			"recorded incomplete proof invalid: %v",
			err,
		)
	}
}

func TestD4Found021ProductionBackendWritesIncompleteProofWhenBothLanesFail(
	t *testing.T,
) {
	telemetryQuerier :=
		&d4Found020RangeQuerier{
			err: errors.New(
				"private telemetry failure",
			),
		}

	telemetryRecorder :=
		&d4Found020TelemetryRecorder{}

	logCollector :=
		&d4Found020WiringLogCollector{
			err: errors.New(
				"private log failure",
			),
		}

	logRecorder :=
		&d4Found020WiringLogRecorder{}

	proofRecorder :=
		&d4Found021ProofRecorder{}

	backend :=
		d4Found020ProductionBackend(
			telemetryQuerier,
			telemetryRecorder,
			logCollector,
			logRecorder,
		)

	backend.proofRecorder =
		proofRecorder

	_, err :=
		backend.Finalize(
			context.Background(),
			d4Found020ProductionFinalizeArgs(),
		)

	if !errors.Is(
		err,
		ErrTelemetryIncomplete,
	) {
		t.Fatalf(
			"error=%v does not contain ErrTelemetryIncomplete",
			err,
		)
	}

	if !errors.Is(
		err,
		ErrEpisodeLogsIncomplete,
	) {
		t.Fatalf(
			"error=%v does not contain ErrEpisodeLogsIncomplete",
			err,
		)
	}

	if len(
		proofRecorder.artifacts,
	) != 1 {
		t.Fatalf(
			"proof artifacts=%d want 1",
			len(
				proofRecorder.artifacts,
			),
		)
	}

	proof :=
		proofRecorder.artifacts[0]

	if proof.TelemetryStatus !=
		"telemetry_incomplete" {

		t.Fatalf(
			"telemetry status=%q want telemetry_incomplete",
			proof.TelemetryStatus,
		)
	}

	if proof.LogsStatus !=
		"logs_incomplete" {

		t.Fatalf(
			"logs status=%q want logs_incomplete",
			proof.LogsStatus,
		)
	}

	if proof.TerminalStatus !=
		"episode_incomplete" {

		t.Fatalf(
			"terminal status=%q want episode_incomplete",
			proof.TerminalStatus,
		)
	}

	if err :=
		validateEpisodeProofArtifact(
			proof,
		); err != nil {

		t.Fatalf(
			"recorded incomplete proof invalid: %v",
			err,
		)
	}
}

func TestD4Found021ProductionBackendFailsClosedWhenProofRecordingFails(
	t *testing.T,
) {
	const secret = "D4FOUND021-PROOF-RECORDER-SECRET-MUST-NOT-LEAK"

	telemetryQuerier :=
		&d4Found020RangeQuerier{}

	telemetryRecorder :=
		&d4Found020TelemetryRecorder{}

	logCollector :=
		&d4Found020WiringLogCollector{
			lines: []string{
				d4Found020RawLine(
					"request_complete",
				),
			},
		}

	logRecorder :=
		&d4Found020WiringLogRecorder{}

	proofRecorder :=
		&d4Found021ProofRecorder{
			err: errors.New(
				secret,
			),
		}

	backend :=
		d4Found020ProductionBackend(
			telemetryQuerier,
			telemetryRecorder,
			logCollector,
			logRecorder,
		)

	backend.proofRecorder =
		proofRecorder

	_, err :=
		backend.Finalize(
			context.Background(),
			d4Found020ProductionFinalizeArgs(),
		)

	if err == nil {
		t.Fatal(
			"Finalize succeeded despite terminal proof recording failure",
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatalf(
			"proof recorder backend detail leaked: %v",
			err,
		)
	}

	if len(
		telemetryRecorder.artifacts,
	) != 1 {
		t.Fatalf(
			"telemetry artifacts=%d want 1",
			len(
				telemetryRecorder.artifacts,
			),
		)
	}

	if len(
		logRecorder.artifacts,
	) != 1 {
		t.Fatalf(
			"log artifacts=%d want 1",
			len(
				logRecorder.artifacts,
			),
		)
	}

	if len(
		proofRecorder.artifacts,
	) != 1 {
		t.Fatalf(
			"proof attempts=%d want 1",
			len(
				proofRecorder.artifacts,
			),
		)
	}

	proof :=
		proofRecorder.artifacts[0]

	if proof.TelemetryStatus !=
		"telemetry_complete" ||
		proof.LogsStatus !=
			"logs_complete" ||
		proof.TerminalStatus !=
			"episode_complete" {

		t.Fatalf(
			"attempted proof has unexpected state: telemetry=%q logs=%q terminal=%q",
			proof.TelemetryStatus,
			proof.LogsStatus,
			proof.TerminalStatus,
		)
	}
}

func TestD4Found021ProductionDependenciesWireTerminalProofRecorder(
	t *testing.T,
) {
	const contextName = "kind-d4found021-proof"

	telemetryRoot :=
		t.TempDir()

	logRoot :=
		t.TempDir()

	proofRoot :=
		t.TempDir()

	t.Setenv(
		"ARENA_KUBECTL_CONTEXT",
		contextName,
	)

	t.Setenv(
		"ARENA_EPISODE_TELEMETRY_ROOT",
		telemetryRoot,
	)

	t.Setenv(
		"ARENA_EPISODE_LOG_ROOT",
		logRoot,
	)

	t.Setenv(
		"ARENA_EPISODE_PROOF_ROOT",
		proofRoot,
	)

	dependencies :=
		productionDependencies()

	backend, ok :=
		dependencies.
			EpisodeFinalizeBackend.(productionEpisodeFinalizeBackend)

	if !ok {
		t.Fatalf(
			"EpisodeFinalizeBackend type=%T want productionEpisodeFinalizeBackend",
			dependencies.EpisodeFinalizeBackend,
		)
	}

	proofRecorder, ok :=
		backend.
			proofRecorder.(fileEpisodeProofRecorder)

	if !ok {
		t.Fatalf(
			"proof recorder type=%T want fileEpisodeProofRecorder",
			backend.proofRecorder,
		)
	}

	if proofRecorder.root !=
		proofRoot {

		t.Fatalf(
			"proof recorder root=%q want %q",
			proofRecorder.root,
			proofRoot,
		)
	}

	telemetryRecorder, ok :=
		backend.
			finalizer.
			recorder.(fileEpisodeTelemetryRecorder)

	if !ok {
		t.Fatalf(
			"telemetry recorder type=%T want fileEpisodeTelemetryRecorder",
			backend.finalizer.recorder,
		)
	}

	if telemetryRecorder.root !=
		telemetryRoot {

		t.Fatalf(
			"telemetry recorder root=%q want %q",
			telemetryRecorder.root,
			telemetryRoot,
		)
	}

	logRecorder, ok :=
		backend.
			logFinalizer.
			recorder.(fileEpisodeLogRecorder)

	if !ok {
		t.Fatalf(
			"log recorder type=%T want fileEpisodeLogRecorder",
			backend.logFinalizer.recorder,
		)
	}

	if logRecorder.root !=
		logRoot {

		t.Fatalf(
			"log recorder root=%q want %q",
			logRecorder.root,
			logRoot,
		)
	}

	logCollector, ok :=
		backend.
			logFinalizer.
			collector.(kubectlEpisodeLogCollector)

	if !ok {
		t.Fatalf(
			"log collector type=%T want kubectlEpisodeLogCollector",
			backend.logFinalizer.collector,
		)
	}

	if logCollector.contextName !=
		contextName {

		t.Fatalf(
			"log collector context=%q want %q",
			logCollector.contextName,
			contextName,
		)
	}
}
