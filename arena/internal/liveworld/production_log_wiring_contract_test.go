package liveworld

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type d4Found020RangeQuerier struct {
	err      error
	requests []prometheusRangeRequest
}

func (q *d4Found020RangeQuerier) QueryRange(
	_ context.Context,
	request prometheusRangeRequest,
) ([]episodeTelemetrySeries, error) {
	q.requests = append(
		q.requests,
		request,
	)

	if q.err != nil {
		return nil, q.err
	}

	return []episodeTelemetrySeries{}, nil
}

type d4Found020TelemetryRecorder struct {
	artifacts []episodeTelemetryArtifact
	err       error
}

func (r *d4Found020TelemetryRecorder) Record(
	_ context.Context,
	artifact episodeTelemetryArtifact,
) error {
	r.artifacts = append(
		r.artifacts,
		artifact,
	)

	return r.err
}

type d4Found020WiringLogCollector struct {
	lines []string
	err   error

	identities []episodeTelemetryIdentity
	starts     []time.Time
	ends       []time.Time
}

func (c *d4Found020WiringLogCollector) Collect(
	_ context.Context,
	identity episodeTelemetryIdentity,
	start time.Time,
	end time.Time,
) (episodeLogCollection, error) {
	c.identities = append(
		c.identities,
		identity,
	)

	c.starts = append(
		c.starts,
		start,
	)

	c.ends = append(
		c.ends,
		end,
	)

	if c.err != nil {
		return episodeLogCollection{}, c.err
	}

	return episodeLogCollection{Lines: append(
		[]string(nil),
		c.lines...,
	)}, nil
}

type d4Found020WiringLogRecorder struct {
	artifacts []episodeLogArtifact
	err       error
}

func (r *d4Found020WiringLogRecorder) Record(
	_ context.Context,
	artifact episodeLogArtifact,
) error {
	r.artifacts = append(
		r.artifacts,
		artifact,
	)

	return r.err
}

func d4Found020ProductionFinalizeArgs() []string {
	identity :=
		d4Found020Identity()

	start, end :=
		d4Found020EpisodeWindow()

	return []string{
		"--episode-id",
		identity.EpisodeID,

		"--world-bundle-sha256",
		identity.WorldBundleSHA256,

		"--materialized-bundle-sha256",
		identity.MaterializedBundleSHA256,

		"--execution-bundle-sha256",
		identity.ExecutionBundleSHA256,

		"--namespace",
		identity.Namespace,

		"--kubectl-context",
		identity.KubectlContext,

		"--kubernetes-cluster",
		identity.KubernetesCluster,

		"--kube-system-uid",
		identity.KubeSystemUID,

		"--start",
		start.Format(
			time.RFC3339Nano,
		),

		"--end",
		end.Format(
			time.RFC3339Nano,
		),

		"--step",
		"15s",
	}
}

func d4Found020ProductionBackend(
	telemetryQuerier *d4Found020RangeQuerier,
	telemetryRecorder *d4Found020TelemetryRecorder,
	logCollector *d4Found020WiringLogCollector,
	logRecorder *d4Found020WiringLogRecorder,
) productionEpisodeFinalizeBackend {
	return productionEpisodeFinalizeBackend{
		finalizer: episodeFinalizer{
			querier: telemetryQuerier,

			recorder: telemetryRecorder,
		},

		logFinalizer: episodeLogFinalizer{
			collector: logCollector,

			recorder: logRecorder,
		},
	}
}

func TestD4Found020ProductionBackendFinalizesTelemetryAndLogsFromSameEpisode(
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

	backend :=
		d4Found020ProductionBackend(
			telemetryQuerier,
			telemetryRecorder,
			logCollector,
			logRecorder,
		)

	artifact, err :=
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

	if artifact.CaptureStatus !=
		"telemetry_complete" {

		t.Fatalf(
			"telemetry status=%q want telemetry_complete",
			artifact.CaptureStatus,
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

	logArtifact :=
		logRecorder.artifacts[0]

	if logArtifact.CaptureStatus !=
		"logs_complete" {

		t.Fatalf(
			"log status=%q want logs_complete",
			logArtifact.CaptureStatus,
		)
	}

	if artifact.Identity !=
		logArtifact.Identity {

		t.Fatal(
			"telemetry and log identities differ",
		)
	}

	if !artifact.WindowStart.Equal(
		logArtifact.WindowStart,
	) ||
		!artifact.WindowEnd.Equal(
			logArtifact.WindowEnd,
		) {

		t.Fatal(
			"telemetry and log windows differ",
		)
	}

	if len(
		logCollector.identities,
	) != 1 {

		t.Fatalf(
			"log collector identity calls=%d want 1",
			len(
				logCollector.identities,
			),
		)
	}

	if logCollector.identities[0] !=
		artifact.Identity {

		t.Fatal(
			"log collector did not receive parsed episode identity",
		)
	}

	if len(
		logCollector.starts,
	) != 1 ||
		len(
			logCollector.ends,
		) != 1 {

		t.Fatal(
			"log collector did not receive exactly one window",
		)
	}

	if !logCollector.starts[0].Equal(
		artifact.WindowStart,
	) ||
		!logCollector.ends[0].Equal(
			artifact.WindowEnd,
		) {

		t.Fatal(
			"log collector window differs from telemetry window",
		)
	}
}

func TestD4Found020ProductionBackendStillFinalizesLogsWhenTelemetryFails(
	t *testing.T,
) {
	const secret = "D4FOUND020-TELEMETRY-SECRET-MUST-NOT-LEAK"

	telemetryQuerier :=
		&d4Found020RangeQuerier{
			err: errors.New(
				secret,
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

	backend :=
		d4Found020ProductionBackend(
			telemetryQuerier,
			telemetryRecorder,
			logCollector,
			logRecorder,
		)

	artifact, err :=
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

	if err != nil &&
		strings.Contains(
			err.Error(),
			secret,
		) {

		t.Fatalf(
			"telemetry backend secret leaked: %v",
			err,
		)
	}

	if artifact.CaptureStatus !=
		"telemetry_incomplete" {

		t.Fatalf(
			"telemetry status=%q want telemetry_incomplete",
			artifact.CaptureStatus,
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

	if logRecorder.
		artifacts[0].
		CaptureStatus !=
		"logs_complete" {

		t.Fatalf(
			"log status=%q want logs_complete",
			logRecorder.
				artifacts[0].
				CaptureStatus,
		)
	}
}

func TestD4Found020ProductionBackendStillFinalizesTelemetryWhenLogsFail(
	t *testing.T,
) {
	const secret = "D4FOUND020-LOG-SECRET-MUST-NOT-LEAK"

	telemetryQuerier :=
		&d4Found020RangeQuerier{}

	telemetryRecorder :=
		&d4Found020TelemetryRecorder{}

	logCollector :=
		&d4Found020WiringLogCollector{
			err: errors.New(
				secret,
			),
		}

	logRecorder :=
		&d4Found020WiringLogRecorder{}

	backend :=
		d4Found020ProductionBackend(
			telemetryQuerier,
			telemetryRecorder,
			logCollector,
			logRecorder,
		)

	artifact, err :=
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

	if err != nil &&
		strings.Contains(
			err.Error(),
			secret,
		) {

		t.Fatalf(
			"log backend secret leaked: %v",
			err,
		)
	}

	if artifact.CaptureStatus !=
		"telemetry_complete" {

		t.Fatalf(
			"telemetry status=%q want telemetry_complete",
			artifact.CaptureStatus,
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

	if logRecorder.
		artifacts[0].
		CaptureStatus !=
		"logs_incomplete" {

		t.Fatalf(
			"log status=%q want logs_incomplete",
			logRecorder.
				artifacts[0].
				CaptureStatus,
		)
	}
}

func TestD4Found020ProductionDependenciesWireTelemetryAndLogs(
	t *testing.T,
) {
	logRoot :=
		t.TempDir()

	telemetryRoot :=
		t.TempDir()

	worldRoot :=
		t.TempDir()

	t.Setenv(
		"ARENA_KUBECTL_CONTEXT",
		"kind-arena-test",
	)

	t.Setenv(
		"ARENA_EPISODE_LOG_ROOT",
		logRoot,
	)

	t.Setenv(
		"ARENA_EPISODE_TELEMETRY_ROOT",
		telemetryRoot,
	)

	t.Setenv(
		"ARENA_WORLD_ARTIFACT_ROOT",
		worldRoot,
	)

	t.Setenv(
		"ARENA_PROMETHEUS_URL",
		"http://prometheus.test",
	)

	dependencies :=
		productionDependencies()

	if dependencies.EpisodeFinalizeBackend == nil {
		t.Fatal(
			"production episode finalize backend is nil",
		)
	}

	backend, ok :=
		dependencies.
			EpisodeFinalizeBackend.(productionEpisodeFinalizeBackend)

	if !ok {
		t.Fatalf(
			"episode finalize backend type=%T want productionEpisodeFinalizeBackend",
			dependencies.EpisodeFinalizeBackend,
		)
	}

	if backend.finalizer.querier == nil {
		t.Fatal(
			"existing telemetry querier was lost",
		)
	}

	if backend.finalizer.recorder == nil {
		t.Fatal(
			"existing telemetry recorder was lost",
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
			"telemetry root=%q want %q",
			telemetryRecorder.root,
			telemetryRoot,
		)
	}

	if backend.logFinalizer.collector == nil {
		t.Fatal(
			"production episode log collector is nil",
		)
	}

	if backend.logFinalizer.recorder == nil {
		t.Fatal(
			"production episode log recorder is nil",
		)
	}

	collector, ok :=
		backend.
			logFinalizer.
			collector.(kubectlEpisodeLogCollector)

	if !ok {
		t.Fatalf(
			"log collector type=%T want kubectlEpisodeLogCollector",
			backend.logFinalizer.collector,
		)
	}

	if collector.contextName !=
		"kind-arena-test" {

		t.Fatalf(
			"collector context=%q want kind-arena-test",
			collector.contextName,
		)
	}

	runner, ok :=
		collector.
			runner.(execKubectlRunner)

	if !ok {
		t.Fatalf(
			"log collector runner type=%T want execKubectlRunner",
			collector.runner,
		)
	}

	if runner.binary !=
		"kubectl" {

		t.Fatalf(
			"kubectl binary=%q want kubectl",
			runner.binary,
		)
	}

	if runner.contextName !=
		"kind-arena-test" {

		t.Fatalf(
			"runner context=%q want kind-arena-test",
			runner.contextName,
		)
	}

	if !runner.requireExplicitContext {
		t.Fatal(
			"log collector runner does not require explicit context",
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
			"log root=%q want %q",
			logRecorder.root,
			logRoot,
		)
	}

	if dependencies.DestroyBackend == nil {
		t.Fatal(
			"destroy backend was lost",
		)
	}

	if dependencies.DeployBackend == nil {
		t.Fatal(
			"deploy backend was lost",
		)
	}
}
