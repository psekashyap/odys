package liveworld

// DUAL-CADENCE CANDIDATE (not activated).
//
// The observation-window capture can be read once at the Brain step (5 s)
// from one bounded pre-roll before the window start. The Factory plane is
// then that capture THINNED to the 72427b7 instants start + k*Step (k >= 0):
// a Prometheus range query evaluates every step instant independently (the
// latest sample at or before it within the lookback), and the chunked reader
// cuts chunks on the request's own grid, so those points are exactly the
// points a Step query from start returns. Thinning keeps a subset of real
// step points; it never interpolates or resamples. The Brain plane is the
// full capture plus two Brain-only reads on the same grid: the families the
// BRAIN_5S profile adds (downstream_attempts_total) and the RC-2 scrape
// timestamps.
//
// A Brain-plane read that fails never changes the Factory plane.
//
// EXACT-STAGE variant (child branch of the candidate): the Factory plane is
// NOT the thinned capture; it is the 72427b7 Step read itself, issued first
// and recorded unchanged, so the sealed stage file is byte-identical to a
// 72427b7 capture (no D3 transport difference). The Brain-step read follows
// and is kept only when thinning it reproduces the recorded Factory plane
// exactly. Cost: one extra Step read of the selector per episode.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// EpisodeBrainMetrics is the BRAIN_5S metric plane of one window: the full
// Brain-step capture from MetricsFrom, with the attempts family and, when
// the read succeeded, the scrape-timestamp series.
type EpisodeBrainMetrics struct {
	Step        time.Duration
	MetricsFrom time.Time
	Series      []EpisodeMetricSeries
	// FreshnessQuery is set only when the RC-2 scrape-timestamp read
	// succeeded; without it a consumer must treat freshness as unverified.
	FreshnessQuery string
	Query          string
	AttemptsQuery  string
	// Status is "" for a read Brain plane. Otherwise the plane is absent
	// (no series) and Status says why (brainview.Plane5sStatus).
	Status brainview.Plane5sStatus
}

// MetricInput is the Brain plane as brainview raw input (always a complete
// read: an incomplete Brain read yields no Brain plane at all).
func (m EpisodeBrainMetrics) MetricInput() brainview.MetricInput {
	return EpisodeMetrics{Complete: true, Series: m.Series}.MetricInput()
}

// episodeBrainCapture is what the finalizer hands back in-process with the
// Factory artifact. It is never written by the telemetry recorder: the
// Factory's run/telemetry/episodes records stay the 72427b7 Factory plane.
type episodeBrainCapture struct {
	step           time.Duration
	metricsFrom    time.Time
	query          string
	attemptsQuery  string
	freshnessQuery string
	series         []episodeTelemetrySeries
}

// R2 M1: the time bounds of the Brain-step reads (the Factory Step read has
// none of its own, exactly as on 72427b7).
//
// Evidence (lab-local Prometheus behind the runner's port-forward):
//   - the sealed 72427b7 final Step reads of the 14 lab episodes of
//     2026-11-14/15 (1.1-2.8 MB, 38k-95k samples, one chunk each) were
//     recorded 0.26-0.74 s after window end, read, decoded and written
//     included: at least ~3.7 MB/s, ~128k samples/s;
//   - the real 5 s reads of the largest lab episode (2,065 series): the
//     selector 7.9 MB, the attempts read 0.18 MB, the freshness read
//     0.14 MB (closure prom-capture); its raw record is 15 MB;
//   - the largest supported world (150 services) reads 9.46 MB / 328,741
//     samples at 15 s, so ~1 M samples (~31 MB) at 5 s with the pre-roll.
//     Over 8 MiB the chunked reader first asks for the whole window and
//     halves on oversize, so that read is 7 requests (3 oversize, each cut
//     after 8 MiB + 1 by the client): ~56 MB on the wire and three full
//     evaluations in Prometheus. The arena reader alone (offline,
//     zz_r2_m1_timing_tool_test.go, synthetic server on the same host):
//     2,065 series / 306k samples 1.5 s in 1 request; 6,709 series / 993k
//     samples 7.1 s in 7 requests; at the slowest observed lab transfer
//     rate the ~56 MB alone is ~15 s;
//   - the read contract's ceiling (4,000,000 samples) took 85 s offline in
//     167 requests: it is NOT covered;
//   - the largest world the generator makes is 200 services (large_dense,
//     docs/SCALE.md): series grow with services, so its window is ~4/3 of
//     the 150-service one, ~1.33 M samples (~41 MB) at 5 s, ~9.5 s for the
//     reader offline and, halving from the whole window down to 8 MiB
//     chunks, ~15 requests and ~100 MB on the wire, ~27 s at the slowest
//     observed lab transfer rate.
//
// So each read gets 60 s: ~2x the estimated 200-service world (reader,
// transfer and repeated evaluation), >25x the largest lab episode.
// READ_TIMEOUT is expected above roughly 2.5 M samples per window, which
// only drops the Brain plane. The whole Brain plane gets 75 s: the
// selector's bound plus 15 s for the two sub-0.2 MB Brain-only reads. The
// worst case a stalled Prometheus can add to an episode is therefore 75 s,
// against a FACTORY run context of episode_max_s - 5 min (3599 s policy:
// ~55 min) whose lab episodes took 18.6-21.6 min end to end (cleanup
// included).
const (
	defaultBrainReadTimeout = 60 * time.Second
	defaultBrainPlaneBudget = 75 * time.Second
)

// brainReadTimeout is the bound of one Brain-step read (zero: the default;
// tests shorten it).
func (f episodeFinalizer) brainReadTimeout() time.Duration {
	if f.brainRead > 0 {
		return f.brainRead
	}

	return defaultBrainReadTimeout
}

// brainPlaneBudget is the bound of all Brain-step reads of one capture.
func (f episodeFinalizer) brainPlaneBudget() time.Duration {
	if f.brainBudget > 0 {
		return f.brainBudget
	}

	return defaultBrainPlaneBudget
}

// brainCaptureRequested reports whether a request asks for the dual-cadence
// read, and whether its grid admits exact thinning: the Brain step must
// divide both the Factory step and the pre-roll, and the pre-roll must stay
// within brainview.MaxMetricPreroll.
func (r episodeFinalizeRequest) brainCaptureRequested() bool {
	if r.BrainStep <= 0 || r.CapturePhase != EpisodeCaptureFinal {
		return false
	}
	if r.Step%r.BrainStep != 0 || r.BrainPreroll < 0 || r.BrainPreroll%r.BrainStep != 0 ||
		r.BrainPreroll > brainview.MaxMetricPreroll {
		return false
	}
	// Prometheus evaluates instants in milliseconds.
	return r.BrainStep%time.Millisecond == 0 && r.Step%time.Millisecond == 0
}

// brainUnreadStatus is the Brain-plane status of a request that does not
// take the dual-cadence read: NOT_READ when one was asked for (the grid does
// not admit exact thinning, or it is not the final capture), "" otherwise.
func (r episodeFinalizeRequest) brainUnreadStatus() brainview.Plane5sStatus {
	if r.BrainStep > 0 {
		return brainview.Plane5sNotRead
	}

	return ""
}

// readBrainPlane is the dual-cadence Brain read (EXACT-STAGE variant): the
// Factory plane has already been read by the 72427b7 Step read and recorded.
// The Brain-step read of the same selector from Start - BrainPreroll is kept
// only if thinning it to the Step instants reproduces that Factory plane
// exactly (an in-episode E1 check); any failure or mismatch only drops the
// Brain plane, and status says why (THIN_MISMATCH for a mismatch). Its
// transport statistics are not written to the Factory artifact.
//
// R2 M1: every Brain-step read has its own deadline (brainReadTimeout) and
// all of them together one overall budget (brainPlaneBudget), both derived
// from the capture context, so STOP still cancels them at once. A read cut
// by either bound drops only the Brain plane with READ_TIMEOUT (a cancelled
// capture context is READ_FAILED, never a timeout). The Factory Step read
// before this call, and the shared HTTP client, have no new bound: the
// 15 s path is the 72427b7 one.
func (f episodeFinalizer) readBrainPlane(
	ctx context.Context,
	request episodeFinalizeRequest,
	factory []episodeTelemetrySeries,
) (*episodeBrainCapture, brainview.Plane5sStatus) {
	budget, cancelBudget := context.WithTimeout(ctx, f.brainPlaneBudget())
	defer cancelBudget()
	from := request.Start.Add(-request.BrainPreroll)
	query := func(q string) ([]episodeTelemetrySeries, brainview.Plane5sStatus) {
		rctx, cancelRead := context.WithTimeout(budget, f.brainReadTimeout())
		defer cancelRead()
		req := prometheusRangeRequest{Query: q, Start: from, End: request.End, Step: request.BrainStep}
		var (
			series []episodeTelemetrySeries
			err    error
		)
		if withStats, ok := f.querier.(prometheusRangeStatsQuerier); ok {
			series, _, err = withStats.QueryRangeWithStats(rctx, req)
		} else {
			series, err = f.querier.QueryRange(rctx, req)
		}
		switch {
		case err == nil:
			return series, ""
		case ctx.Err() == nil && rctx.Err() != nil:
			// Our own bound fired, not the capture's (STOP, run timeout).
			return nil, brainview.Plane5sReadTimeout
		default:
			return nil, brainview.Plane5sReadFailed
		}
	}

	raw, status := query(request.Query)
	if status != "" {
		return nil, status
	}
	thinned, err1 := json.Marshal(thinEpisodeTelemetrySeries(raw, request.Start, request.Step))
	want, err2 := json.Marshal(factory)
	if err1 != nil || err2 != nil || !bytes.Equal(thinned, want) {
		return nil, brainview.Plane5sThinMismatch
	}
	if request.BrainAttemptsQuery == "" {
		return nil, brainview.Plane5sNotRead
	}
	attempts, status := query(request.BrainAttemptsQuery)
	if status != "" {
		return nil, status
	}
	brain := &episodeBrainCapture{
		step:          request.BrainStep,
		metricsFrom:   from.UTC(),
		query:         request.Query,
		attemptsQuery: request.BrainAttemptsQuery,
		series:        append(cloneEpisodeTelemetrySeries(raw), cloneEpisodeTelemetrySeries(attempts)...),
	}
	if request.FreshnessQuery != "" {
		// RC-2: its failure (a timeout included) never fails the capture;
		// the plane then carries no freshness series and no FreshnessQuery,
		// so a consumer treats freshness as unverified.
		if fresh, status := query(request.FreshnessQuery); status == "" {
			brain.series = append(brain.series, cloneEpisodeTelemetrySeries(fresh)...)
			brain.freshnessQuery = request.FreshnessQuery
		}
	}

	return brain, ""
}

// thinEpisodeTelemetrySeries keeps, of a capture on a finer grid, exactly
// the samples at start + k*step (k >= 0), selected by timestamp in
// Prometheus' integer milliseconds, and drops a series left with none (a
// step query from start would not have returned it). Order, labels and
// lexical sample values are kept.
func thinEpisodeTelemetrySeries(series []episodeTelemetrySeries, start time.Time, step time.Duration) []episodeTelemetrySeries {
	startMS := start.UnixMilli()
	stepMS := step.Milliseconds()
	out := make([]episodeTelemetrySeries, 0, len(series))
	for _, s := range series {
		var kept []episodeTelemetrySample
		for _, sample := range s.Samples {
			ms, ok := prometheusTimestampMillis(sample.Timestamp)
			if !ok || ms < startMS || (ms-startMS)%stepMS != 0 {
				continue
			}
			kept = append(kept, sample)
		}
		if len(kept) == 0 {
			continue
		}
		labels := make(map[string]string, len(s.Labels))
		for k, v := range s.Labels {
			labels[k] = v
		}
		out = append(out, episodeTelemetrySeries{Labels: labels, Samples: kept})
	}

	return out
}

// prometheusTimestampMillis parses a Prometheus sample timestamp (decimal
// seconds, at most millisecond precision) to exact integer milliseconds. A
// value that is not an exact millisecond is refused, never rounded.
func prometheusTimestampMillis(ts string) (int64, bool) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(ts))
	if !ok || strings.ContainsAny(ts, "eE/") {
		return 0, false
	}
	r.Mul(r, big.NewRat(1000, 1))
	if !r.IsInt() || !r.Num().IsInt64() {
		return 0, false
	}

	return r.Num().Int64(), true
}

// thinnedRangeStats is the read record of the thinned Factory plane (used
// only by the E1 checks in the EXACT-STAGE variant). The
// content fields (series, samples, grid instants) describe the thinned
// content exactly as a Step read's would; the transport fields (chunks,
// splits, bytes) are the real Brain-step read's, never invented.
func thinnedRangeStats(raw *prometheusRangeStats, factory []episodeTelemetrySeries, start, end time.Time, step time.Duration) *prometheusRangeStats {
	if raw == nil {
		return nil
	}
	stats := *raw
	stats.Series = len(factory)
	stats.Samples = 0
	for _, s := range factory {
		stats.Samples += len(s.Samples)
	}
	stats.GridInstants = int(end.Sub(start)/step) + 1

	return &stats
}

// brainMetrics converts the in-process Brain capture.
func (c *episodeBrainCapture) brainMetrics() *EpisodeBrainMetrics {
	if c == nil {
		return nil
	}
	m := episodeMetricsFromTelemetry(episodeTelemetryArtifact{CaptureStatus: "telemetry_complete", Series: c.series})

	return &EpisodeBrainMetrics{
		Step:           c.step,
		MetricsFrom:    c.metricsFrom,
		Series:         m.Series,
		FreshnessQuery: c.freshnessQuery,
		Query:          c.query,
		AttemptsQuery:  c.attemptsQuery,
	}
}

// brainPlaneOf is the Brain plane of a dual-cadence finalization: the read
// plane, or an empty plane whose Status says why it is absent; nil only when
// the finalizer recorded neither.
func brainPlaneOf(t episodeTelemetryArtifact) *EpisodeBrainMetrics {
	if t.brain != nil {
		return t.brain.brainMetrics()
	}
	if t.brainStatus != "" {
		return &EpisodeBrainMetrics{Status: t.brainStatus}
	}

	return nil
}

// boundedBrainAttemptsQuery selects, in one namespace, exactly the series
// the BRAIN_5S profile adds to the Factory catalogue.
func boundedBrainAttemptsQuery(namespace string) string {
	return fmt.Sprintf(`{namespace="%s",__name__=~"%s"}`, namespace, strings.Join(brainview.Brain5sAddedSeriesNames(), "|"))
}

// brainTelemetryArgs are the dual-cadence flags appended to one window's
// episode-finalize arguments.
func brainTelemetryArgs(step, preroll time.Duration) []string {
	return []string{
		"-brain-step", step.String(),
		"-brain-preroll", preroll.String(),
	}
}

// CollectTelemetryDualCadence is CollectTelemetry for the observation
// window with the dual-cadence read: the returned EpisodeMetrics is the
// 72427b7 Factory plane (thinned), and the Brain plane is returned beside it
// (without series and with a Status when it could not be read; the Factory
// plane is unaffected).
func (s *EpisodeSession) CollectTelemetryDualCadence(
	ctx context.Context,
	phase EpisodeCapturePhase,
	start time.Time,
	end time.Time,
	step time.Duration,
	brainStep time.Duration,
	preroll time.Duration,
) (EpisodeMetrics, *EpisodeBrainMetrics, EpisodeLogs, error) {
	if !s.deployed {
		return EpisodeMetrics{}, nil, EpisodeLogs{}, ErrEpisodeNotDeployed
	}
	if !validEpisodeCapturePhase(phase) {
		return EpisodeMetrics{}, nil, EpisodeLogs{}, fmt.Errorf("%w: episode capture phase is invalid", ErrEpisodeSession)
	}
	finalizer, ok := s.deps.EpisodeFinalizeBackend.(episodeTelemetryFinalizer)
	if !ok {
		return EpisodeMetrics{}, nil, EpisodeLogs{}, fmt.Errorf(
			"%w: episode finalize backend does not finalize an episode's telemetry and logs together", ErrEpisodeSession)
	}
	args := append(s.telemetryArgs(phase, start, end, step), brainTelemetryArgs(brainStep, preroll)...)
	telemetry, logs, err := finalizer.FinalizeEpisode(ctx, args)
	if err != nil && !errors.Is(err, ErrTelemetryIncomplete) && !errors.Is(err, ErrEpisodeLogsIncomplete) {
		return EpisodeMetrics{}, nil, EpisodeLogs{}, fmt.Errorf("%w: collect telemetry: %w", ErrEpisodeSession, err)
	}

	return episodeMetricsFromTelemetry(telemetry), brainPlaneOf(telemetry), EpisodeLogs{
		Complete: logs.CaptureStatus == "logs_complete",
		Lines:    append([]string(nil), logs.RawLines...),
		Pods:     append([]string(nil), logs.CollectedPods...),
	}, nil
}
