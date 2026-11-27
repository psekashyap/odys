package liveworld

import (
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// episodeMetricsFromTelemetry is the metric plane as the Prometheus range
// collection recorded it, with the collector's own completeness report.
func episodeMetricsFromTelemetry(telemetry episodeTelemetryArtifact) EpisodeMetrics {
	metrics := EpisodeMetrics{
		Complete: telemetry.CaptureStatus == "telemetry_complete",
	}
	for _, series := range telemetry.Series {
		converted := EpisodeMetricSeries{
			Labels: make(map[string]string, len(series.Labels)),
		}
		for key, value := range series.Labels {
			converted.Labels[key] = value
		}
		for _, sample := range series.Samples {
			converted.Samples = append(converted.Samples, EpisodeMetricSample{
				Timestamp: sample.Timestamp,
				Value:     sample.Value,
			})
		}
		metrics.Series = append(metrics.Series, converted)
	}

	return metrics
}

// MetricInput maps the Prometheus range collection onto the BrainView metric
// plane. It is the one mapping from the Gate-B metric capture to the
// observation plane, so the query, the capture and the projection can be
// proven together (FC-P2-01).
func (m EpisodeMetrics) MetricInput() brainview.MetricInput {
	series := make([]brainview.RawSeries, 0, len(m.Series))
	for _, s := range m.Series {
		converted := brainview.RawSeries{Labels: s.Labels}
		for _, sample := range s.Samples {
			at, ok := prometheusInstant(sample.Timestamp)
			if !ok {
				continue
			}
			converted.Samples = append(converted.Samples, brainview.RawSample{At: at, Value: sample.Value})
		}
		series = append(series, converted)
	}

	status := brainview.CaptureIncomplete
	if m.Complete {
		status = brainview.CaptureComplete
	}
	if !m.Complete && len(series) == 0 {
		status = brainview.CaptureUnavailable
	}

	return brainview.MetricInput{Capture: brainview.Capture{Status: status}, Series: series}
}

// prometheusInstant parses the exact lexical timestamp Prometheus returned.
func prometheusInstant(raw string) (time.Time, bool) {
	seconds, nanos, ok := splitPrometheusInstant(raw)
	if !ok {
		return time.Time{}, false
	}

	return time.Unix(seconds, nanos).UTC(), true
}

func splitPrometheusInstant(raw string) (int64, int64, bool) {
	if raw == "" {
		return 0, 0, false
	}
	var (
		seconds  int64
		nanos    int64
		fraction int
		negative bool
		afterDot bool
		digits   int
	)
	for i, c := range raw {
		switch {
		case i == 0 && c == '-':
			negative = true
		case c == '.':
			if afterDot {
				return 0, 0, false
			}
			afterDot = true
		case c >= '0' && c <= '9':
			digits++
			if !afterDot {
				seconds = seconds*10 + int64(c-'0')

				continue
			}
			if fraction < 9 {
				nanos = nanos*10 + int64(c-'0')
				fraction++
			}
		default:
			return 0, 0, false
		}
	}
	if digits == 0 {
		return 0, 0, false
	}
	for ; fraction < 9; fraction++ {
		nanos *= 10
	}
	if negative {
		return -seconds, -nanos, true
	}

	return seconds, nanos, true
}
