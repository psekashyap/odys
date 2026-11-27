package factory

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"time"
)

// ErrInvalidTelemetryCompleteness reports a completeness input or record
// whose states contradict one another.
var ErrInvalidTelemetryCompleteness = errors.New("factory: invalid telemetry completeness")

// SignalState is the explicit completeness state of one expected signal.
// The five states are never collapsed into one another: a missing signal
// is not zero, a not-applicable signal is not zero, and a collection
// failure is not zero. Nothing here says anything about faults: a signal
// that exists, or is non-zero, is not evidence that a fault exists.
type SignalState string

const (
	SignalObservedZero     SignalState = "OBSERVED_ZERO"
	SignalObservedValue    SignalState = "OBSERVED_VALUE"
	SignalMissing          SignalState = "MISSING"
	SignalNotApplicable    SignalState = "NOT_APPLICABLE"
	SignalCollectionFailed SignalState = "COLLECTION_FAILED"
)

// SignalKind distinguishes counters (which can reset) from gauges.
type SignalKind string

const (
	SignalGauge   SignalKind = "GAUGE"
	SignalCounter SignalKind = "COUNTER"
)

// SignalExpectation declares one signal the episode is expected to carry.
// A signal that structurally cannot exist in the world (a queue metric in a
// queue-free world) is declared not applicable, with its reason.
type SignalExpectation struct {
	Signal              string
	Kind                SignalKind
	Applicable          bool
	NotApplicableReason string
	WindowStart         time.Time
	WindowEnd           time.Time
	Step                time.Duration
}

// Sample is one collected sample.
type Sample struct {
	At    time.Time
	Value float64
}

// SignalCollection is what the collector returned for one signal. Failed
// with a FailureClass is a collection failure, whatever samples it carries.
// IngestionLag is nil when the collector did not measure it.
type SignalCollection struct {
	Failed       bool
	FailureClass string
	Samples      []Sample
	IngestionLag *time.Duration
}

// CompletenessWindow is a closed time window.
type CompletenessWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// SignalCompleteness is the v2 completeness record of one signal. Optional
// metrics are pointers: null means "not measured / not defined", never 0.
type SignalCompleteness struct {
	Signal              string              `json:"signal"`
	Kind                SignalKind          `json:"kind"`
	State               SignalState         `json:"state"`
	Reason              string              `json:"reason,omitempty"`
	ExpectedWindow      CompletenessWindow  `json:"expected_window"`
	ObservedWindow      *CompletenessWindow `json:"observed_window"`
	SampleCount         int                 `json:"sample_count"`
	ExpectedSampleCount int                 `json:"expected_sample_count"`
	InvalidSampleCount  int                 `json:"invalid_sample_count"`
	CoveragePct         *float64            `json:"coverage_pct"`
	MaxGapSeconds       *float64            `json:"max_gap_seconds"`
	IngestionLagSeconds *float64            `json:"ingestion_lag_seconds"`
	CounterResetCount   *int                `json:"counter_reset_count"`
}

// TelemetryCompletenessReport is the v2 completeness record of an episode.
type TelemetryCompletenessReport struct {
	Schema  string               `json:"telemetry_completeness_schema"`
	Signals []SignalCompleteness `json:"signals"`
}

// TelemetryCompletenessSummary counts signals per state.
type TelemetryCompletenessSummary struct {
	Expected         int      `json:"expected"`
	ObservedValue    int      `json:"observed_value"`
	ObservedZero     int      `json:"observed_zero"`
	Missing          int      `json:"missing"`
	NotApplicable    int      `json:"not_applicable"`
	CollectionFailed int      `json:"collection_failed"`
	MinCoveragePct   *float64 `json:"min_coverage_pct"`
}

// BuildTelemetryCompleteness classifies every expected signal. An expected
// signal with no collection is MISSING; a collection for an undeclared
// signal is refused.
func BuildTelemetryCompleteness(
	expected []SignalExpectation,
	collected map[string]SignalCollection,
) (TelemetryCompletenessReport, error) {
	declared := make(map[string]bool, len(expected))
	report := TelemetryCompletenessReport{Schema: TelemetryCompletenessSchema}
	for _, e := range expected {
		if declared[e.Signal] {
			return TelemetryCompletenessReport{}, fmt.Errorf("%w: signal %q declared twice", ErrInvalidTelemetryCompleteness, e.Signal)
		}
		declared[e.Signal] = true
		c, ok := collected[e.Signal]
		s, err := ClassifySignal(e, c, ok)
		if err != nil {
			return TelemetryCompletenessReport{}, err
		}
		report.Signals = append(report.Signals, s)
	}
	for name := range collected {
		if !declared[name] {
			return TelemetryCompletenessReport{}, fmt.Errorf("%w: collection for undeclared signal %q", ErrInvalidTelemetryCompleteness, name)
		}
	}
	sort.Slice(report.Signals, func(i, j int) bool { return report.Signals[i].Signal < report.Signals[j].Signal })

	return report, report.Validate()
}

// ClassifySignal classifies one signal. present is false when the collector
// returned nothing at all for it.
func ClassifySignal(e SignalExpectation, c SignalCollection, present bool) (SignalCompleteness, error) {
	bad := func(format string, args ...any) (SignalCompleteness, error) {
		return SignalCompleteness{}, fmt.Errorf("%w: signal %q: %s", ErrInvalidTelemetryCompleteness, e.Signal, fmt.Sprintf(format, args...))
	}
	if e.Signal == "" {
		return bad("empty signal name")
	}
	if e.Kind != SignalGauge && e.Kind != SignalCounter {
		return bad("kind %q", e.Kind)
	}
	if !e.WindowEnd.After(e.WindowStart) {
		return bad("expected window is empty")
	}

	out := SignalCompleteness{
		Signal:         e.Signal,
		Kind:           e.Kind,
		ExpectedWindow: CompletenessWindow{Start: e.WindowStart.UTC(), End: e.WindowEnd.UTC()},
	}

	if !e.Applicable {
		if e.NotApplicableReason == "" {
			return bad("not applicable without a reason")
		}
		if present && (c.Failed || len(c.Samples) > 0) {
			return bad("not applicable but collected")
		}
		out.State = SignalNotApplicable
		out.Reason = e.NotApplicableReason

		return out, nil
	}
	if e.Step <= 0 {
		return bad("applicable signal without a sample step")
	}
	if c.Failed && c.FailureClass == "" {
		return bad("collection failed without a failure class")
	}
	if !c.Failed && c.FailureClass != "" {
		return bad("failure class %q without a failure", c.FailureClass)
	}

	window := e.WindowEnd.Sub(e.WindowStart)
	out.ExpectedSampleCount = int(window/e.Step) + 1

	var valid []Sample
	for _, s := range c.Samples {
		if math.IsNaN(s.Value) || math.IsInf(s.Value, 0) || s.At.Before(e.WindowStart) || s.At.After(e.WindowEnd) {
			out.InvalidSampleCount++

			continue
		}
		valid = append(valid, s)
	}
	sort.SliceStable(valid, func(i, j int) bool { return valid[i].At.Before(valid[j].At) })
	distinct := 0
	for i := range valid {
		if i == 0 || !valid[i].At.Equal(valid[i-1].At) {
			distinct++
		}
	}
	out.SampleCount = distinct

	coverage := math.Min(100, 100*float64(distinct)/float64(out.ExpectedSampleCount))
	out.CoveragePct = &coverage
	gap := window.Seconds()
	if len(valid) > 0 {
		out.ObservedWindow = &CompletenessWindow{Start: valid[0].At.UTC(), End: valid[len(valid)-1].At.UTC()}
		gap = math.Max(valid[0].At.Sub(e.WindowStart).Seconds(), e.WindowEnd.Sub(valid[len(valid)-1].At).Seconds())
		for i := 1; i < len(valid); i++ {
			gap = math.Max(gap, valid[i].At.Sub(valid[i-1].At).Seconds())
		}
		if e.Kind == SignalCounter {
			resets := 0
			for i := 1; i < len(valid); i++ {
				if valid[i].Value < valid[i-1].Value {
					resets++
				}
			}
			out.CounterResetCount = &resets
		}
	}
	out.MaxGapSeconds = &gap
	if c.IngestionLag != nil {
		lag := c.IngestionLag.Seconds()
		if lag < 0 {
			return bad("negative ingestion lag")
		}
		out.IngestionLagSeconds = &lag
	}

	switch {
	case c.Failed:
		// Partial samples never turn a failed collection into an
		// observation.
		out.State = SignalCollectionFailed
		out.Reason = c.FailureClass
	case len(valid) == 0:
		out.State = SignalMissing
	default:
		out.State = SignalObservedZero
		for _, s := range valid {
			if s.Value != 0 {
				out.State = SignalObservedValue

				break
			}
		}
	}

	return out, nil
}

// Validate checks every record's state against its metadata, so a record
// read back can never carry a collapsed state.
func (r TelemetryCompletenessReport) Validate() error {
	if r.Schema != TelemetryCompletenessSchema {
		return fmt.Errorf("%w: telemetry_completeness_schema %q", ErrInvalidTelemetryCompleteness, r.Schema)
	}
	seen := map[string]bool{}
	for _, s := range r.Signals {
		bad := func(format string, args ...any) error {
			return fmt.Errorf("%w: signal %q (%s): %s", ErrInvalidTelemetryCompleteness, s.Signal, s.State, fmt.Sprintf(format, args...))
		}
		if seen[s.Signal] {
			return bad("duplicate")
		}
		seen[s.Signal] = true
		switch s.State {
		case SignalObservedZero, SignalObservedValue:
			if s.SampleCount == 0 || s.ObservedWindow == nil || s.CoveragePct == nil || s.Reason != "" {
				return bad("observed without samples, window and coverage")
			}
		case SignalMissing:
			if s.SampleCount != 0 || s.ObservedWindow != nil || s.CoveragePct == nil || *s.CoveragePct != 0 {
				return bad("missing with samples or coverage")
			}
		case SignalNotApplicable:
			if s.Reason == "" || s.SampleCount != 0 || s.ExpectedSampleCount != 0 || s.CoveragePct != nil ||
				s.ObservedWindow != nil || s.MaxGapSeconds != nil || s.CounterResetCount != nil || s.IngestionLagSeconds != nil {
				return bad("not applicable with collection metadata")
			}
		case SignalCollectionFailed:
			if s.Reason == "" {
				return bad("collection failure without a failure class")
			}
		default:
			return bad("unknown state")
		}
		if s.State != SignalNotApplicable && (s.ExpectedSampleCount < 1 || s.MaxGapSeconds == nil) {
			return bad("applicable signal without expected sample count or gap")
		}
		if s.Kind == SignalGauge && s.CounterResetCount != nil {
			return bad("gauge with a counter reset count")
		}
	}

	return nil
}

// Summary counts signals per state.
func (r TelemetryCompletenessReport) Summary() TelemetryCompletenessSummary {
	out := TelemetryCompletenessSummary{Expected: len(r.Signals)}
	for _, s := range r.Signals {
		switch s.State {
		case SignalObservedValue:
			out.ObservedValue++
		case SignalObservedZero:
			out.ObservedZero++
		case SignalMissing:
			out.Missing++
		case SignalNotApplicable:
			out.NotApplicable++
		case SignalCollectionFailed:
			out.CollectionFailed++
		}
		if s.State != SignalNotApplicable && s.CoveragePct != nil {
			if out.MinCoveragePct == nil || *s.CoveragePct < *out.MinCoveragePct {
				c := *s.CoveragePct
				out.MinCoveragePct = &c
			}
		}
	}

	return out
}
