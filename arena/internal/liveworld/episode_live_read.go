package liveworld

// LIVE OBSERVATION (odys-live-v1, opt-in): a read of the episode's metric
// plane while the observation window is still open, for the Brain-safe live
// lane. It is the same request the DAY4_FINAL finalization parses (the same
// namespace-derived query, window and step) read through the same Prometheus
// range querier, and it records NOTHING: no telemetry artifact, no log
// capture, no proof. The durable, write-once captures of the episode (the
// baseline and the final observation-window capture) are untouched by it, so
// a live read can never collide with or change them.

import (
	"context"
	"fmt"
	"time"
)

// episodeLiveTelemetryReader is a finalize backend that can read the metric
// plane without recording it. Optional: the session refuses a live read
// without one.
type episodeLiveTelemetryReader interface {
	ReadLiveTelemetry(ctx context.Context, args []string) (episodeTelemetryArtifact, error)
}

var _ episodeLiveTelemetryReader = productionEpisodeFinalizeBackend{}

// ReadLiveTelemetry parses the episode-finalize arguments and reads the
// metric plane once, recording nothing.
func (b productionEpisodeFinalizeBackend) ReadLiveTelemetry(ctx context.Context, args []string) (episodeTelemetryArtifact, error) {
	request, err := parseEpisodeFinalizeRequest(args)
	if err != nil {
		return episodeTelemetryArtifact{}, fmt.Errorf("parse live telemetry request")
	}

	return b.finalizer.readLive(ctx, request)
}

// readLive is Finalize's validation and Factory-step read without the
// recorder and without the Brain-step read.
func (f episodeFinalizer) readLive(ctx context.Context, request episodeFinalizeRequest) (episodeTelemetryArtifact, error) {
	var empty episodeTelemetryArtifact
	if ctx == nil || ctx.Err() != nil {
		return empty, fmt.Errorf("live telemetry read canceled")
	}
	if f.querier == nil {
		return empty, fmt.Errorf("Prometheus range querier is required")
	}
	if err := validateEpisodeTelemetryIdentity(request.Identity); err != nil {
		return empty, err
	}
	if request.Query == "" || request.Start.IsZero() || request.End.IsZero() || !request.End.After(request.Start) || request.Step <= 0 {
		return empty, fmt.Errorf("live telemetry request is invalid")
	}
	series, err := f.querier.QueryRange(ctx, prometheusRangeRequest{
		Query: request.Query, Start: request.Start, End: request.End, Step: request.Step,
	})
	artifact := episodeTelemetryArtifact{
		SchemaVersion: episodeTelemetrySchemaVersion,
		CapturePhase:  request.CapturePhase,
		Identity:      request.Identity,
		WindowStart:   request.Start.UTC(),
		WindowEnd:     request.End.UTC(),
		Query:         request.Query,
	}
	if err != nil {
		// raw Prometheus/transport errors do not cross this boundary
		artifact.CaptureStatus, artifact.IncompleteReason = "telemetry_incomplete", "query_failed"

		return artifact, fmt.Errorf("%w: live query failed", ErrTelemetryIncomplete)
	}
	artifact.CaptureStatus, artifact.Series = "telemetry_complete", cloneEpisodeTelemetrySeries(series)

	return artifact, nil
}

// LiveMetrics reads the metric plane of [start, end] at step while the
// episode runs. It records nothing (see the file comment). The capture phase
// in the arguments is the observation window's, only so the request parses
// exactly as the final capture's does; nothing is written under it.
func (s *EpisodeSession) LiveMetrics(ctx context.Context, start, end time.Time, step time.Duration) (EpisodeMetrics, error) {
	if !s.deployed {
		return EpisodeMetrics{}, ErrEpisodeNotDeployed
	}
	reader, ok := s.deps.EpisodeFinalizeBackend.(episodeLiveTelemetryReader)
	if !ok {
		return EpisodeMetrics{}, fmt.Errorf("%w: finalize backend has no live read", ErrEpisodeSession)
	}
	telemetry, err := reader.ReadLiveTelemetry(ctx, s.telemetryArgs(EpisodeCaptureFinal, start, end, step))
	if err != nil {
		return EpisodeMetrics{}, err
	}

	return episodeMetricsFromTelemetry(telemetry), nil
}

// LIVE BRAIN_5S PLANE (odys-live-v1): the live read at the Brain step. It is
// the dual-cadence read of the final capture (readBrainPlane: one 5 s read of
// the same selector from start - preroll, kept only if thinning it to the
// Factory Step instants reproduces the Factory Step read just taken, then the
// attempts family and the RC-2 scrape timestamps), over a window that is still
// open, and it records NOTHING either. A Brain plane that cannot be read is
// handed back empty with its Plane5sStatus; the Factory Step plane is the
// readLive one whatever happens to the Brain plane.

// episodeLiveDualReader is a finalize backend that can read both planes live.
type episodeLiveDualReader interface {
	ReadLiveTelemetryDualCadence(ctx context.Context, args []string) (episodeTelemetryArtifact, error)
}

var _ episodeLiveDualReader = productionEpisodeFinalizeBackend{}

// ReadLiveTelemetryDualCadence parses the arguments (with the Brain-step
// flags) and reads both planes once, recording nothing.
func (b productionEpisodeFinalizeBackend) ReadLiveTelemetryDualCadence(ctx context.Context, args []string) (episodeTelemetryArtifact, error) {
	request, err := parseEpisodeFinalizeRequest(args)
	if err != nil {
		return episodeTelemetryArtifact{}, fmt.Errorf("parse live telemetry request")
	}

	return b.finalizer.readLiveDual(ctx, request)
}

// Live Brain-plane bounds: a live window's views wait for its Brain-step
// reads, so they get tighter bounds than the final capture's (45 s / 60 s).
// A read cut by them drops only that window's BRAIN_5S view (READ_TIMEOUT);
// the Factory-step view is then written at most liveBrainPlaneBudget late.
const (
	liveBrainReadTimeout = 10 * time.Second
	liveBrainPlaneBudget = 15 * time.Second
)

// liveBounds is the finalizer with the live Brain-plane bounds (a tighter
// bound already set, by a test, is kept).
func (f episodeFinalizer) liveBounds() episodeFinalizer {
	if f.brainRead <= 0 || f.brainRead > liveBrainReadTimeout {
		f.brainRead = liveBrainReadTimeout
	}
	if f.brainBudget <= 0 || f.brainBudget > liveBrainPlaneBudget {
		f.brainBudget = liveBrainPlaneBudget
	}

	return f
}

func (f episodeFinalizer) readLiveDual(ctx context.Context, request episodeFinalizeRequest) (episodeTelemetryArtifact, error) {
	artifact, err := f.readLive(ctx, request)
	if err != nil {
		return artifact, err
	}
	if request.brainCaptureRequested() {
		artifact.brain, artifact.brainStatus = f.liveBounds().readBrainPlane(ctx, request, artifact.Series)
	} else {
		artifact.brainStatus = request.brainUnreadStatus()
	}

	return artifact, nil
}

// LiveMetricsDualCadence is LiveMetrics with the live BRAIN_5S plane beside
// the Factory Step plane (nil only when the backend recorded neither).
func (s *EpisodeSession) LiveMetricsDualCadence(
	ctx context.Context,
	start, end time.Time,
	step, brainStep, preroll time.Duration,
) (EpisodeMetrics, *EpisodeBrainMetrics, error) {
	if !s.deployed {
		return EpisodeMetrics{}, nil, ErrEpisodeNotDeployed
	}
	reader, ok := s.deps.EpisodeFinalizeBackend.(episodeLiveDualReader)
	if !ok {
		return EpisodeMetrics{}, nil, fmt.Errorf("%w: finalize backend has no live dual-cadence read", ErrEpisodeSession)
	}
	args := append(s.telemetryArgs(EpisodeCaptureFinal, start, end, step), brainTelemetryArgs(brainStep, preroll)...)
	telemetry, err := reader.ReadLiveTelemetryDualCadence(ctx, args)
	if err != nil {
		return EpisodeMetrics{}, nil, err
	}

	return episodeMetricsFromTelemetry(telemetry), brainPlaneOf(telemetry), nil
}
