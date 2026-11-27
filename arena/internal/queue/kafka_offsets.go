package queue

import (
	"context"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

// C13 F07 evidence: a Kafka consumer publishes, beside its queue depth, the
// broker-side terms of that depth: for every partition of its topic the
// log start and log end offsets, its group's committed offset and the
// position the group resumes from (KafkaGroupLagObserver.Offsets, the
// membership-free admin reads the depth fallback already uses). The read
// answers while the consumer's fetch is paused, rebalancing or not yet
// joined, so the offsets are evidence of a fetch pause: the log end
// advances with production, the committed offset stands still, and after
// the resume the committed offset catches up. It never joins, commits,
// seeks or edits anything.
//
// The sampler is optional. It runs only for a session that carries a group
// observer, a recorder that implements kafkaOffsetRecorder and a queue
// whose depth gauge is published (queueDepthTarget). A failed or late read
// withdraws every offset series of the slot (unknown is never the last
// value), and so does the sampler's stop. The series carry the local queue
// slot, never the topic name.
const (
	kafkaOffsetSampleInterval = 5 * time.Second
	kafkaOffsetReadTimeout    = 2 * time.Second
)

type kafkaOffsetRecorder interface {
	SetKafkaPartitionOffset(queueSlot string, partition int32, kind string, value int64)
	ClearKafkaPartitionOffset(queueSlot string, partition int32, kind string)
	SetKafkaOffsetsSampled(queueSlot string, at time.Time)
	ClearKafkaOffsets(queueSlot string)
}

type kafkaTopicOffsetReader interface {
	Offsets(ctx context.Context, topic string) (KafkaTopicOffsets, error)
}

// kafkaOffsetSource is implemented by a consume session that carries a
// broker-side observer for its own group.
type kafkaOffsetSource interface {
	brokerOffsetReader() kafkaTopicOffsetReader
}

func (s *KafkaConsumeSession) brokerOffsetReader() kafkaTopicOffsetReader {
	if s == nil || s.brokerLag == nil {
		return nil
	}

	return s.brokerLag
}

// publishKafkaOffsets performs one bounded read and publishes it, or
// withdraws the slot's offsets. It reports whether a read was published.
func publishKafkaOffsets(ctx context.Context, rec kafkaOffsetRecorder, reader kafkaTopicOffsetReader, slot, topic string,
	timeout time.Duration, now func() time.Time) bool {
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	off, err := reader.Offsets(readCtx, topic)
	if err != nil || readCtx.Err() != nil || len(off.Partitions) == 0 {
		rec.ClearKafkaOffsets(slot)

		return false
	}
	for _, p := range off.Partitions {
		rec.SetKafkaPartitionOffset(slot, p.Partition, telemetry.KafkaOffsetLogStart, p.LogStart)
		rec.SetKafkaPartitionOffset(slot, p.Partition, telemetry.KafkaOffsetLogEnd, p.LogEnd)
		rec.SetKafkaPartitionOffset(slot, p.Partition, telemetry.KafkaOffsetPosition, p.Position)
		if p.CommittedKnown {
			rec.SetKafkaPartitionOffset(slot, p.Partition, telemetry.KafkaOffsetCommitted, p.Committed)
		} else {
			rec.ClearKafkaPartitionOffset(slot, p.Partition, telemetry.KafkaOffsetCommitted)
		}
	}
	rec.SetKafkaOffsetsSampled(slot, now())

	return true
}

// startKafkaOffsetSampler starts the optional offset sampler of a Kafka
// consumer and returns its stop, which waits for the final withdrawal.
func startKafkaOffsetSampler(ctx context.Context, metrics MetricsRecorder, slots config.SlotAssignments, queueName string,
	session kafkaConsumeSession) func() {
	rec, ok := metrics.(kafkaOffsetRecorder)
	if !ok {
		return func() {}
	}
	src, ok := session.(kafkaOffsetSource)
	if !ok {
		return func() {}
	}
	reader := src.brokerOffsetReader()
	if reader == nil {
		return func() {}
	}
	slot, ok := queueDepthTarget(metrics, slots, queueName)
	if !ok {
		return func() {}
	}

	return runKafkaOffsetSampler(ctx, rec, reader, slot, queueName, kafkaOffsetSampleInterval, kafkaOffsetReadTimeout, time.Now)
}

func runKafkaOffsetSampler(ctx context.Context, rec kafkaOffsetRecorder, reader kafkaTopicOffsetReader, slot, topic string,
	interval, timeout time.Duration, now func() time.Time) func() {
	samplerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rec.ClearKafkaOffsets(slot)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			publishKafkaOffsets(samplerCtx, rec, reader, slot, topic, timeout, now)
			select {
			case <-samplerCtx.Done():
				return
			case <-t.C:
			}
		}
	}()

	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(timeout + time.Second):
		}
	}
}
