package liveworld

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// prometheusReadContract is the one declared contract for reading a
// telemetry window out of Prometheus (D6-PR-01).
//
// A window's response grows with the world: at 148 and 150 services the
// final-window response was 9.23 MB and 9.46 MB (6,537 and 6,709 series,
// ~49 points each), and the previous single read truncated it at 8 MiB
// into a decode failure. The window is now read as time chunks on the
// query's own step grid. Each chunk is one bounded response
// (maxPrometheusRangeResponseBytes); a chunk whose body would exceed it is
// split in half, down to a single evaluation instant. Because query_range
// evaluates every grid instant independently, the chunks' union is exactly
// the single query's result.
type prometheusReadContract struct {
	// MaxChunks bounds the requests one window may take. A 12-minute window
	// at a 15 s step has 49 instants, so even single-instant chunks fit.
	MaxChunks int
	// MaxSamples bounds the merged result held in memory: ~12x a
	// 150-service window (328,741 samples) and ~9x a 200-service one
	// (~440,000), the largest world the generator makes.
	MaxSamples int
}

var prometheusRangeReadContract = prometheusReadContract{
	MaxChunks:  1024,
	MaxSamples: 4_000_000,
}

var (
	errPrometheusChunkTooLarge = errors.New("Prometheus range response exceeds the per-response bound")
	errPrometheusReadContract  = errors.New("Prometheus range read exceeds its contract")
)

// prometheusRangeStats describes how a window was read. It is an operator
// record: it carries no metric data.
type prometheusRangeStats struct {
	Chunks            int    `json:"chunks"`
	Splits            int    `json:"splits"`
	OversizeResponses int    `json:"oversize_responses"`
	LogicalBytes      int64  `json:"logical_bytes"`
	LargestChunkBytes int64  `json:"largest_chunk_bytes"`
	MaxChunkBytes     int64  `json:"max_chunk_bytes"`
	Series            int    `json:"series"`
	Samples           int    `json:"samples"`
	DuplicateSamples  int    `json:"duplicate_samples"`
	GridInstants      int    `json:"grid_instants"`
	Failure           string `json:"failure,omitempty"`
}

// prometheusRangeStatsQuerier is a querier that also reports its read.
type prometheusRangeStatsQuerier interface {
	QueryRangeWithStats(
		ctx context.Context,
		request prometheusRangeRequest,
	) ([]episodeTelemetrySeries, *prometheusRangeStats, error)
}

// prometheusChunkReader reads one chunk; queryRangeOnce outside tests.
type prometheusChunkReader func(ctx context.Context, request prometheusRangeRequest) ([]episodeTelemetrySeries, int64, error)

// QueryRangeWithStats reads the range under prometheusRangeReadContract.
func (c prometheusRangeClient) QueryRangeWithStats(
	ctx context.Context,
	request prometheusRangeRequest,
) ([]episodeTelemetrySeries, *prometheusRangeStats, error) {
	return queryRangeChunked(ctx, request, prometheusRangeReadContract, c.queryRangeOnce)
}

// queryRangeChunked reads [Start, End] as grid-aligned chunks, splitting any
// chunk whose response is over the per-response bound, and merges them
// deterministically. Any chunk failure, malformed chunk, conflicting
// duplicate or contract overflow fails the whole read: a window is either
// read completely or not at all.
func queryRangeChunked(
	ctx context.Context,
	request prometheusRangeRequest,
	contract prometheusReadContract,
	read prometheusChunkReader,
) ([]episodeTelemetrySeries, *prometheusRangeStats, error) {
	stats := &prometheusRangeStats{MaxChunkBytes: maxPrometheusRangeResponseBytes}
	fail := func(reason string, err error) ([]episodeTelemetrySeries, *prometheusRangeStats, error) {
		stats.Failure = reason

		return nil, stats, err
	}
	if request.Step <= 0 || request.Start.IsZero() || request.End.Before(request.Start) {
		return fail("invalid_request", fmt.Errorf("Prometheus range request is invalid"))
	}
	last := int(request.End.Sub(request.Start) / request.Step)
	stats.GridInstants = last + 1

	merged := newPrometheusSeriesMerge()
	type span struct{ from, to int }
	pending := []span{{0, last}}
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return fail("canceled", fmt.Errorf("Prometheus range read canceled"))
		}
		cur := pending[0]
		pending = pending[1:]
		if stats.Chunks+stats.OversizeResponses >= contract.MaxChunks {
			return fail("chunk_limit", fmt.Errorf("%w: more than %d requests", errPrometheusReadContract, contract.MaxChunks))
		}
		chunk := prometheusRangeRequest{
			Query: request.Query,
			Start: request.Start.Add(time.Duration(cur.from) * request.Step),
			End:   request.Start.Add(time.Duration(cur.to) * request.Step),
			Step:  request.Step,
		}
		series, size, err := read(ctx, chunk)
		if errors.Is(err, errPrometheusChunkTooLarge) {
			stats.OversizeResponses++
			if cur.from == cur.to {
				return fail("single_instant_over_bound", fmt.Errorf("%w: one evaluation instant exceeds %d bytes", errPrometheusReadContract, maxPrometheusRangeResponseBytes))
			}
			mid := cur.from + (cur.to-cur.from)/2
			stats.Splits++
			// Earlier half first: chunks are read in time order.
			pending = append([]span{{cur.from, mid}, {mid + 1, cur.to}}, pending...)

			continue
		}
		if err != nil {
			return fail("chunk_failed", err)
		}
		stats.Chunks++
		stats.LogicalBytes += size
		if size > stats.LargestChunkBytes {
			stats.LargestChunkBytes = size
		}
		if err := merged.add(series, contract.MaxSamples, stats); err != nil {
			return fail("merge_refused", err)
		}
	}
	out := merged.result()
	stats.Series = len(out)

	return out, stats, nil
}

// prometheusSeriesMerge merges chunk results into one series per label set.
type prometheusSeriesMerge struct {
	series  map[string]*mergedPrometheusSeries
	samples int
}

type mergedPrometheusSeries struct {
	labels  map[string]string
	samples map[string]string
}

func newPrometheusSeriesMerge() *prometheusSeriesMerge {
	return &prometheusSeriesMerge{series: map[string]*mergedPrometheusSeries{}}
}

// prometheusLabelKey is a canonical, unambiguous key for a label set.
func prometheusLabelKey(labels map[string]string) string {
	names := make([]string, 0, len(labels))
	for name := range labels {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		b.WriteString(strconv.Quote(name))
		b.WriteByte('=')
		b.WriteString(strconv.Quote(labels[name]))
		b.WriteByte(',')
	}

	return b.String()
}

// add merges one chunk. The same (series, timestamp) seen twice must carry
// the same value; a conflicting value is refused rather than resolved.
func (m *prometheusSeriesMerge) add(chunk []episodeTelemetrySeries, maxSamples int, stats *prometheusRangeStats) error {
	for _, s := range chunk {
		key := prometheusLabelKey(s.Labels)
		ms, ok := m.series[key]
		if !ok {
			labels := make(map[string]string, len(s.Labels))
			for k, v := range s.Labels {
				labels[k] = v
			}
			ms = &mergedPrometheusSeries{labels: labels, samples: map[string]string{}}
			m.series[key] = ms
		}
		for _, sample := range s.Samples {
			ts, err := canonicalPrometheusTimestamp(sample.Timestamp)
			if err != nil {
				return err
			}
			if prev, dup := ms.samples[ts]; dup {
				if prev != sample.Value {
					return fmt.Errorf("Prometheus range chunks disagree on one series sample")
				}
				stats.DuplicateSamples++

				continue
			}
			if m.samples >= maxSamples {
				return fmt.Errorf("%w: more than %d samples", errPrometheusReadContract, maxSamples)
			}
			ms.samples[ts] = sample.Value
			m.samples++
		}
	}
	stats.Samples = m.samples

	return nil
}

// result orders series as Prometheus does (label pairs sorted by name,
// compared pairwise) and samples by time.
func (m *prometheusSeriesMerge) result() []episodeTelemetrySeries {
	type sorted struct {
		pairs [][2]string
		s     *mergedPrometheusSeries
	}
	all := make([]sorted, 0, len(m.series))
	for _, ms := range m.series {
		pairs := make([][2]string, 0, len(ms.labels))
		for k, v := range ms.labels {
			pairs = append(pairs, [2]string{k, v})
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
		all = append(all, sorted{pairs, ms})
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i].pairs, all[j].pairs
		for k := 0; k < len(a) && k < len(b); k++ {
			if a[k][0] != b[k][0] {
				return a[k][0] < b[k][0]
			}
			if a[k][1] != b[k][1] {
				return a[k][1] < b[k][1]
			}
		}

		return len(a) < len(b)
	})
	out := make([]episodeTelemetrySeries, 0, len(all))
	for _, e := range all {
		ts := make([]string, 0, len(e.s.samples))
		for t := range e.s.samples {
			ts = append(ts, t)
		}
		sort.Slice(ts, func(i, j int) bool { return prometheusSeconds(ts[i]) < prometheusSeconds(ts[j]) })
		samples := make([]episodeTelemetrySample, 0, len(ts))
		for _, t := range ts {
			samples = append(samples, episodeTelemetrySample{Timestamp: t, Value: e.s.samples[t]})
		}
		labels := make(map[string]string, len(e.s.labels))
		for k, v := range e.s.labels {
			labels[k] = v
		}
		out = append(out, episodeTelemetrySeries{Labels: labels, Samples: samples})
	}

	return out
}

// canonicalPrometheusTimestamp keeps the lexical timestamp (the artifact
// preserves Prometheus' exact representation) after checking it is a finite
// number; two chunks report one instant with the same lexical form.
func canonicalPrometheusTimestamp(ts string) (string, error) {
	if err := validateFiniteNumericString(ts); err != nil {
		return "", fmt.Errorf("Prometheus sample timestamp is invalid")
	}

	return ts, nil
}

func prometheusSeconds(ts string) float64 {
	v, _ := strconv.ParseFloat(ts, 64)

	return v
}

// prometheusTimestampWithin reports whether a sample's timestamp lies in
// [start, end], with a millisecond of tolerance for Prometheus' ms
// resolution.
func prometheusTimestampWithin(ts string, start, end time.Time) bool {
	v, err := strconv.ParseFloat(ts, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return false
	}
	const tol = 0.001
	lo := float64(start.UnixNano())/1e9 - tol
	hi := float64(end.UnixNano())/1e9 + tol

	return v >= lo && v <= hi
}
