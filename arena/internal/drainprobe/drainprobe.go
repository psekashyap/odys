// Package drainprobe decides whether a world's work has drained back to its
// own baseline after a fault was removed (DBLV-003).
//
// A fault actuator verifies recovery on its own target signal: for
// F-ERROR-RATE, the target's error ratio. DIAG-02 showed that is not world
// recovery: Gate-B declared RECOVERED 40 s after removal while one consumer
// queue still held ~6600 messages, and the world kept serving ~4x its
// baseline request rate until the backlog drained 4m30s later. Recovery is
// only scientific when the target recovered AND every world queue is back
// near its baseline depth AND the world's internal request rate is back
// near its baseline rate.
//
// Unknown is never drained: a failed query, a queue whose depth is not
// known, an empty answer where the baseline had series, or no queue series
// at all for a world that declares queues all fail closed.
package drainprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Policy is the drain criterion. Thresholds are relative to the world's own
// baseline phase, with absolute floors so an idle baseline still admits
// ordinary jitter.
type Policy struct {
	// QueueDepthFloor is the depth always considered drained.
	QueueDepthFloor float64
	// QueueDepthFactor bounds the current max depth by factor x baseline max.
	QueueDepthFactor float64
	// RateFactor bounds the current internal request rate by
	// factor x baseline rate + RateSlackRPS.
	RateFactor   float64
	RateSlackRPS float64
	// Lookback is the recent window each check reads (max depth, rate).
	Lookback time.Duration
}

// DefaultPolicy is the DAY8-LIVE-02 criterion.
var DefaultPolicy = Policy{QueueDepthFloor: 5, QueueDepthFactor: 2, RateFactor: 1.5, RateSlackRPS: 2, Lookback: 30 * time.Second}

// Bounds of a contract-derived Policy (V2 experiment options drain_policy;
// refused outside, never clamped). These are STRUCTURAL PLANNING CAPS
// (review MAJOR-3, I5 1.3), strictly inside the guard ceilings so the drain
// gate can never be made vacuous: the depth floor at most 0.2 x the guard's
// queue ceiling (500), the rate slack at most 0.2 x its internal ceiling
// (300 rps), both factors at most 5, the lookback within [10 s, 300 s]
// (at least two 5 s scrapes). A field looser than DefaultPolicy also needs
// a measured derivation (episodeharness ExperimentDrainPolicy); the caps are
// not "tighten-only against DefaultPolicy", whose healthy false-fail rate
// (~0.18) is a known V1 artefact.
const (
	MaxQueueDepthFloor = 100
	MinPolicyFactor    = 1.0
	MaxPolicyFactor    = 5.0
	MaxRateSlackRPS    = 60
	MinLookback        = 10 * time.Second
	MaxLookback        = 300 * time.Second
)

// LooserThan names the fields of p looser than d: a larger floor, factor or
// slack, or a lookback other than d's (it changes what "recent" means).
func (p Policy) LooserThan(d Policy) []string {
	var out []string
	for _, f := range []struct {
		name string
		v, w float64
	}{{"queue_depth_floor", p.QueueDepthFloor, d.QueueDepthFloor}, {"queue_depth_factor", p.QueueDepthFactor, d.QueueDepthFactor},
		{"rate_factor", p.RateFactor, d.RateFactor}, {"rate_slack_rps", p.RateSlackRPS, d.RateSlackRPS}} {
		if f.v > f.w {
			out = append(out, f.name)
		}
	}
	if p.Lookback != d.Lookback {
		out = append(out, "lookback_s")
	}

	return out
}

// Validate refuses a policy outside the bounds.
func (p Policy) Validate() error {
	ok := func(v, lo, hi float64) bool { return !math.IsNaN(v) && v >= lo && v <= hi }
	switch {
	case !ok(p.QueueDepthFloor, 0, MaxQueueDepthFloor):
		return fmt.Errorf("drainprobe: queue depth floor %g outside [0, %d]", p.QueueDepthFloor, MaxQueueDepthFloor)
	case !ok(p.QueueDepthFactor, MinPolicyFactor, MaxPolicyFactor), !ok(p.RateFactor, MinPolicyFactor, MaxPolicyFactor):
		return fmt.Errorf("drainprobe: factors (%g, %g) outside [%g, %g]", p.QueueDepthFactor, p.RateFactor, MinPolicyFactor, MaxPolicyFactor)
	case !ok(p.RateSlackRPS, 0, MaxRateSlackRPS):
		return fmt.Errorf("drainprobe: rate slack %g outside [0, %d] rps", p.RateSlackRPS, MaxRateSlackRPS)
	case p.Lookback < MinLookback || p.Lookback > MaxLookback || p.Lookback%time.Second != 0:
		return fmt.Errorf("drainprobe: lookback %s outside [%s, %s] whole seconds", p.Lookback, MinLookback, MaxLookback)
	}

	return nil
}

// InternalRateQuery is guard v4's internal_http_rps query
// (guard_v4_def010.py: sum(rate(http_requests_total{namespace}[30s]))).
func InternalRateQuery(namespace string) string {
	return fmt.Sprintf("sum(rate(http_requests_total{namespace=%s}[30s]))", strconv.Quote(namespace))
}

// ScreenStep is the resolution of the baseline median internal rate.
const ScreenStep = 5 * time.Second

// BaselineMedianInternalRPS is the median, over [baselineStart,
// baselineEnd] at ScreenStep, of the guard's own internal_http_rps: the
// in-episode baseline B of the pre-injection screen. ok is false when the
// world served no observable internal rate (unknown is never a rate).
func BaselineMedianInternalRPS(ctx context.Context, q Querier, namespace string, baselineStart, baselineEnd time.Time) (float64, bool, error) {
	if namespace == "" || q == nil || !baselineEnd.After(baselineStart) {
		return 0, false, errors.New("drainprobe: namespace, querier and an ordered baseline window are required")
	}
	query := fmt.Sprintf("quantile_over_time(0.5, (%s)[%s:%s])", InternalRateQuery(namespace),
		promDuration(baselineEnd.Sub(baselineStart)), promDuration(ScreenStep))

	return q.Scalar(ctx, query, baselineEnd)
}

// Evidence is one drain check.
type Evidence struct {
	At               time.Time
	Drained          bool
	BaselineMaxDepth float64
	CurrentMaxDepth  float64
	DepthThreshold   float64
	BaselineRPS      float64
	CurrentRPS       float64
	RateThreshold    float64
	DepthKnown       bool
	Reason           string
}

func (e Evidence) String() string {
	return fmt.Sprintf("recovery_drain\tat=%s\tdrained=%t\tqueue_max=%.0f\tqueue_threshold=%.0f\tqueue_baseline_max=%.0f\tdepth_known=%t\trps=%.2f\trps_threshold=%.2f\trps_baseline=%.2f\treason=%s",
		e.At.UTC().Format(time.RFC3339), e.Drained, e.CurrentMaxDepth, e.DepthThreshold, e.BaselineMaxDepth, e.DepthKnown,
		e.CurrentRPS, e.RateThreshold, e.BaselineRPS, e.Reason)
}

// Querier answers a Prometheus instant query with the single scalar the
// query aggregates to; ok is false when the result is empty.
type Querier interface {
	Scalar(ctx context.Context, query string, at time.Time) (value float64, ok bool, err error)
}

// Probe evaluates the drain criterion for one namespace.
type Probe struct {
	Namespace string
	Query     Querier
	Policy    Policy
	// WorldHasQueues reports whether the deployed world declares any queue
	// (DRAIN-NOQ-1). When it does, a world with no queue_depth series at
	// all is an unobserved queue plane, never "a world with no queues".
	// Nil keeps the earlier inference from the series alone.
	WorldHasQueues func() bool
}

// Drained evaluates the criterion at now against the baseline phase
// [baselineStart, baselineEnd].
func (p Probe) Drained(ctx context.Context, baselineStart, baselineEnd, now time.Time) (Evidence, error) {
	ev := Evidence{At: now}
	pol := p.Policy
	if pol == (Policy{}) {
		pol = DefaultPolicy
	}
	if p.Namespace == "" || p.Query == nil || !baselineEnd.After(baselineStart) || now.Before(baselineEnd) {
		ev.Reason = "invalid_probe"
		return ev, errors.New("drainprobe: namespace, querier and an ordered baseline window are required")
	}
	ns := strconv.Quote(p.Namespace)
	span := promDuration(baselineEnd.Sub(baselineStart))
	look := promDuration(pol.Lookback)

	baseDepth, baseHasQueues, err := p.Query.Scalar(ctx, fmt.Sprintf("max(max_over_time(queue_depth{namespace=%s}[%s]))", ns, span), baselineEnd)
	if err != nil {
		ev.Reason = "query_failed"
		return ev, err
	}
	baseRPS, _, err := p.Query.Scalar(ctx, fmt.Sprintf("sum(increase(http_requests_total{namespace=%s}[%s])) / %f", ns, span, baselineEnd.Sub(baselineStart).Seconds()), baselineEnd)
	if err != nil {
		ev.Reason = "query_failed"
		return ev, err
	}
	curRPS, rateOK, err := p.Query.Scalar(ctx, fmt.Sprintf("sum(rate(http_requests_total{namespace=%s}[%s]))", ns, look), now)
	if err != nil {
		ev.Reason = "query_failed"
		return ev, err
	}
	ev.BaselineMaxDepth, ev.BaselineRPS, ev.CurrentRPS = baseDepth, baseRPS, curRPS
	ev.DepthThreshold = math.Max(pol.QueueDepthFloor, pol.QueueDepthFactor*baseDepth)
	ev.RateThreshold = pol.RateFactor*baseRPS + pol.RateSlackRPS
	cur, curHasQueues, err := p.Query.Scalar(ctx, fmt.Sprintf("max(max_over_time(queue_depth{namespace=%s}[%s]))", ns, look), now)
	if err != nil {
		ev.Reason = "query_failed"
		return ev, err
	}
	ev.CurrentMaxDepth = cur
	ev.DepthKnown = !baseHasQueues && !curHasQueues // a world with no queues
	if baseHasQueues {
		known, kok, err := p.Query.Scalar(ctx, fmt.Sprintf("min(min_over_time(queue_depth_known{namespace=%s}[%s]))", ns, look), now)
		if err != nil {
			ev.Reason = "query_failed"
			return ev, err
		}
		ev.DepthKnown = curHasQueues && kok && known >= 1
	}
	if !baseHasQueues && !curHasQueues && p.WorldHasQueues != nil && p.WorldHasQueues() {
		ev.DepthKnown = false
		ev.Reason = "queue_depth_unobserved"

		return ev, nil
	}
	switch {
	case !baseHasQueues && curHasQueues:
		ev.DepthKnown = false
		ev.Reason = "baseline_queue_depth_unobserved"
	case !rateOK:
		ev.Reason = "request_rate_unobserved"
	case !ev.DepthKnown:
		ev.Reason = "queue_depth_unknown"
	case ev.CurrentMaxDepth > ev.DepthThreshold:
		ev.Reason = "queue_backlog"
	case ev.CurrentRPS > ev.RateThreshold:
		ev.Reason = "request_rate_elevated"
	default:
		ev.Drained, ev.Reason = true, "drained"
	}

	return ev, nil
}

func promDuration(d time.Duration) string {
	s := int64(math.Ceil(d.Seconds()))
	if s < 1 {
		s = 1
	}

	return strconv.FormatInt(s, 10) + "s"
}

// HTTPQuerier is a bounded Prometheus instant-query client.
type HTTPQuerier struct {
	BaseURL string
	Client  *http.Client
}

const maxResponseBytes = 1 << 20

// Scalar runs one instant query and returns its single value.
func (q HTTPQuerier) Scalar(ctx context.Context, query string, at time.Time) (float64, bool, error) {
	if q.BaseURL == "" || q.Client == nil {
		return 0, false, errors.New("drainprobe: Prometheus base URL and client are required")
	}
	u := q.BaseURL + "/api/v1/query?" + url.Values{"query": {query}, "time": {strconv.FormatFloat(float64(at.UnixNano())/1e9, 'f', 3, 64)}}.Encode()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, false, err
	}
	resp, err := q.Client.Do(req)
	if err != nil {
		return 0, false, fmt.Errorf("drainprobe: query: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(raw) > maxResponseBytes || resp.StatusCode != http.StatusOK {
		return 0, false, fmt.Errorf("drainprobe: query status %d", resp.StatusCode)
	}
	var doc struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value [2]json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Status != "success" {
		return 0, false, errors.New("drainprobe: malformed Prometheus response")
	}
	switch len(doc.Data.Result) {
	case 0:
		return 0, false, nil
	case 1:
	default:
		return 0, false, errors.New("drainprobe: query did not aggregate to one series")
	}
	var s string
	if err := json.Unmarshal(doc.Data.Result[0].Value[1], &s); err != nil {
		return 0, false, errors.New("drainprobe: malformed sample")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false, nil
	}

	return v, true, nil
}
