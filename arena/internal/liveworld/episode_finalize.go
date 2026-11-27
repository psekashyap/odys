package liveworld

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrTelemetryIncomplete = errors.New(
	"episode telemetry incomplete",
)

type episodeFinalizeRequest struct {
	Identity episodeTelemetryIdentity

	// CapturePhase is which capture of the episode is being finalized.
	CapturePhase EpisodeCapturePhase

	Query string

	Start time.Time
	End   time.Time

	Step time.Duration

	// DUAL-CADENCE CANDIDATE (episode_dual_cadence.go). BrainStep > 0 asks
	// the observation-window capture to be read once at BrainStep from
	// Start - BrainPreroll and thinned to the Step instants for the Factory
	// plane; zero (every caller before it, and the baseline) is the 72427b7
	// Step read exactly. BrainAttemptsQuery and FreshnessQuery are the
	// Brain-only reads on the same grid.
	BrainStep          time.Duration
	BrainPreroll       time.Duration
	BrainAttemptsQuery string
	FreshnessQuery     string
}

type episodeFinalizer struct {
	querier  prometheusRangeQuerier
	recorder episodeTelemetryRecorder

	// R2 M1 (episode_dual_cadence.go): the Brain-step read bounds; zero is
	// the default. They never apply to the Factory Step read.
	brainRead, brainBudget time.Duration
}

func (f episodeFinalizer) Finalize(
	ctx context.Context,
	request episodeFinalizeRequest,
) (episodeTelemetryArtifact, error) {
	var empty episodeTelemetryArtifact

	if ctx == nil {
		return empty, fmt.Errorf(
			"episode finalization context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return empty, fmt.Errorf(
			"episode finalization canceled",
		)
	}

	if f.querier == nil {
		return empty, fmt.Errorf(
			"Prometheus range querier is required",
		)
	}

	if f.recorder == nil {
		return empty, fmt.Errorf(
			"episode telemetry recorder is required",
		)
	}

	if err :=
		validateEpisodeTelemetryIdentity(
			request.Identity,
		); err != nil {

		return empty, err
	}

	if strings.TrimSpace(
		request.Query,
	) != request.Query ||
		request.Query == "" {

		return empty, fmt.Errorf(
			"episode telemetry query is required",
		)
	}

	if request.Start.IsZero() ||
		request.End.IsZero() ||
		request.End.Before(
			request.Start,
		) {

		return empty, fmt.Errorf(
			"episode telemetry capture window is invalid",
		)
	}

	if request.Step <= 0 {
		return empty, fmt.Errorf(
			"episode telemetry capture step must be positive",
		)
	}

	if !validEpisodeCapturePhase(request.CapturePhase) {
		return empty, fmt.Errorf(
			"episode telemetry capture phase is invalid",
		)
	}

	artifact := episodeTelemetryArtifact{
		SchemaVersion: episodeTelemetrySchemaVersion,

		CapturePhase: request.CapturePhase,

		Identity: request.Identity,

		WindowStart: request.Start.UTC(),

		WindowEnd: request.End.UTC(),

		Query: request.Query,
	}

	rangeRequest := prometheusRangeRequest{
		Query: request.Query,

		Start: request.Start,

		End: request.End,

		Step: request.Step,
	}

	var (
		series []episodeTelemetrySeries
		err    error
	)
	// A querier that reports its read records how the window was read
	// (chunks, bytes, the failure if any) in the artifact (D6-PR-01).
	// DUAL-CADENCE EXACT-STAGE: this is the 72427b7 read, always; the
	// Brain plane is read only after the Factory artifact is recorded.
	if withStats, ok := f.querier.(prometheusRangeStatsQuerier); ok {
		series, artifact.Read, err = withStats.QueryRangeWithStats(ctx, rangeRequest)
	} else {
		series, err = f.querier.QueryRange(ctx, rangeRequest)
	}
	if err != nil {
		artifact.CaptureStatus =
			"telemetry_incomplete"

		artifact.IncompleteReason =
			"query_failed"

		artifact.Series = nil

		if recordErr :=
			f.recorder.Record(
				ctx,
				artifact,
			); recordErr != nil {

			return artifact, fmt.Errorf(
				"%w: record incomplete telemetry status failed",
				ErrTelemetryIncomplete,
			)
		}

		// Raw Prometheus/transport errors intentionally do not
		// cross the episode-finalization boundary.
		return artifact, fmt.Errorf(
			"%w: query failed",
			ErrTelemetryIncomplete,
		)
	}

	artifact.CaptureStatus =
		"telemetry_complete"

	artifact.Series =
		cloneEpisodeTelemetrySeries(
			series,
		)

	if err :=
		f.recorder.Record(
			ctx,
			artifact,
		); err != nil {

		return artifact, fmt.Errorf(
			"record complete episode telemetry failed",
		)
	}

	// DUAL-CADENCE EXACT-STAGE: the recorded Factory artifact above is the
	// 72427b7 artifact byte for byte; the Brain plane is handed back
	// in-process only, and only if its read thins to exactly that plane.
	if request.brainCaptureRequested() {
		artifact.brain, artifact.brainStatus = f.readBrainPlane(ctx, request, artifact.Series)
	} else {
		artifact.brainStatus = request.brainUnreadStatus()
	}

	return artifact, nil
}

func cloneEpisodeTelemetrySeries(
	values []episodeTelemetrySeries,
) []episodeTelemetrySeries {
	if values == nil {
		return nil
	}

	cloned := make(
		[]episodeTelemetrySeries,
		len(values),
	)

	for index, series := range values {

		labels := make(
			map[string]string,
			len(series.Labels),
		)

		for name, value := range series.Labels {

			labels[name] = value
		}

		cloned[index] =
			episodeTelemetrySeries{
				Labels: labels,

				Samples: append(
					[]episodeTelemetrySample(nil),
					series.Samples...,
				),
			}
	}

	return cloned
}
