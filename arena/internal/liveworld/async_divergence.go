package liveworld

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// SustainedDivergenceEvaluatorVersion names the one post-activation
// sustained-divergence rule shared by Kafka (consumer-group lag), RabbitMQ
// (ready + unacknowledged backlog) and Redis Streams (consumer-group lag)
// (D6-RC-04).
//
// The previous rules differed per provider and were both too loose and too
// tight. Kafka and RabbitMQ failed on any three samples whose second
// increase exceeded the first, so bounded noise such as 0 -> 1 -> 5 on a
// queue that receives 3.1 records per request failed a healthy world, while
// linear overload (100 -> 200 -> 300) passed. Redis failed on any positive
// growth in both halves of the window, however small.
const SustainedDivergenceEvaluatorVersion = "arena.async.sustained-divergence.v1"

// queueNoiseModel is what is known, before any sample, about how much a
// healthy queue's backlog can move between two samples. It comes from the
// world's execution model (worldgen.EvaluateWorldExecutionCapacity), which
// predicted live per-queue arrival within 4% on every queue of at least
// 0.5 records/s (D6_POSTREPAIR_FULL_VALIDATION_02).
type queueNoiseModel struct {
	// ArrivalPerSecond is the queue's peak predicted arrival rate: effective
	// RPS x effective burst multiplier x arrival multiplicity m_q.
	ArrivalPerSecond float64
	// BurstRecords is how many records one entry request enqueues at once
	// (ceil(m_q)): they arrive together, not spread over the interval.
	BurstRecords int64
	// ConsumerConcurrency bounds records held in flight by the consumer
	// (RabbitMQ prefetch equals it; a Kafka or Redis record being processed
	// is still counted in lag until it is committed or acknowledged).
	ConsumerConcurrency int64
}

// divergenceSample is one backlog observation of one queue.
type divergenceSample struct {
	At      time.Time
	Backlog int64
}

// noiseFloor is the largest backlog movement a queue that keeps up with its
// traffic can show between samples:
//
//	F = ceil(lambda_peak x dt_max) + max(1, ceil(m_q)) + max(1, c)
//
// the arrivals of one full sampling gap (the consumer may not have run in
// between), one request's burst of records, and the records in flight.
// dt_max is the measured largest gap between two consecutive samples of the
// queue, not the nominal poll interval: observations are taken queue by
// queue and each costs a kubectl round trip. A queue with no known rate
// gets the smallest floor, max(1,burst)+max(1,c), so missing knowledge
// makes the rule stricter, never looser.
func (m queueNoiseModel) noiseFloor(maxGap time.Duration) int64 {
	floor := int64(0)
	if m.ArrivalPerSecond > 0 && maxGap > 0 {
		floor = int64(math.Ceil(m.ArrivalPerSecond*maxGap.Seconds() - 1e-9))
	}
	burst := m.BurstRecords
	if burst < 1 {
		burst = 1
	}
	concurrency := m.ConsumerConcurrency
	if concurrency < 1 {
		concurrency = 1
	}

	return floor + burst + concurrency
}

// evaluateSustainedDivergence decides whether a queue's backlog grew
// persistently beyond what its own traffic explains. It fails when BOTH:
//
//   - the net growth over the window, last - first, exceeds the floor F; and
//   - the least-squares trend of backlog over time, extrapolated across the
//     window, also exceeds F.
//
// A backlog that fluctuates and returns (0 -> 1 -> 5 -> 0, 0 -> 3 -> 4 -> 1
// -> 0) has no net growth; one that ends higher only through a transient
// within the floor is noise. Any overload whose excess arrival over the
// window exceeds F fails, whether its growth is linear, accelerating or
// interrupted by a dip -- including linear overload, which the previous
// Kafka/RabbitMQ rule accepted.
func evaluateSustainedDivergence(
	provider string,
	queue string,
	model queueNoiseModel,
	samples []divergenceSample,
) error {
	if len(samples) < 3 {
		return fmt.Errorf(
			"queue %s has %d backlog samples; sustained divergence needs at least 3",
			queue,
			len(samples),
		)
	}

	maxGap := time.Duration(0)
	for index, sample := range samples {
		if sample.Backlog < 0 {
			return fmt.Errorf(
				"queue %s %s backlog sample %d is negative: %d",
				queue,
				provider,
				index,
				sample.Backlog,
			)
		}
		if index == 0 {
			continue
		}
		gap := sample.At.Sub(samples[index-1].At)
		if gap < 0 {
			return fmt.Errorf(
				"queue %s backlog samples are out of time order at sample %d",
				queue,
				index,
			)
		}
		if gap > maxGap {
			maxGap = gap
		}
	}

	floor := model.noiseFloor(maxGap)
	first := samples[0]
	last := samples[len(samples)-1]
	net := last.Backlog - first.Backlog
	trend := backlogTrendGrowth(samples)

	if float64(net) > float64(floor) && trend > float64(floor) {
		values := make([]string, 0, len(samples))
		for _, sample := range samples {
			values = append(values, fmt.Sprint(sample.Backlog))
		}

		return fmt.Errorf(
			"queue %s %s backlog sustained divergence: backlog=%s net=%d trend=%.1f noise_floor=%d (arrival=%.3f/s burst=%d concurrency=%d max_gap=%s) evaluator=%s",
			queue,
			provider,
			strings.Join(values, "->"),
			net,
			trend,
			floor,
			model.ArrivalPerSecond,
			model.BurstRecords,
			model.ConsumerConcurrency,
			maxGap.Round(time.Millisecond),
			SustainedDivergenceEvaluatorVersion,
		)
	}

	return nil
}

// backlogTrendGrowth is the least-squares slope of backlog over time times
// the window length: the growth a straight line through every sample
// attributes to the window. With identical timestamps (a degenerate
// window) it is the net growth.
func backlogTrendGrowth(samples []divergenceSample) float64 {
	origin := samples[0].At
	n := float64(len(samples))
	var sumX, sumY float64
	for _, sample := range samples {
		sumX += sample.At.Sub(origin).Seconds()
		sumY += float64(sample.Backlog)
	}
	meanX, meanY := sumX/n, sumY/n
	var sxx, sxy float64
	for _, sample := range samples {
		dx := sample.At.Sub(origin).Seconds() - meanX
		sxx += dx * dx
		sxy += dx * (float64(sample.Backlog) - meanY)
	}
	span := samples[len(samples)-1].At.Sub(origin).Seconds()
	if sxx == 0 || span == 0 {
		return float64(samples[len(samples)-1].Backlog - samples[0].Backlog)
	}

	return sxy / sxx * span
}
