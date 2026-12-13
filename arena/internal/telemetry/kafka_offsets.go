package telemetry

import (
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// C13 F07 evidence: the Kafka consumer's broker-side position, per
// partition. The queue package's offset sampler (queue/kafka_offsets.go)
// is the only writer. These families are deliberately outside the frozen
// BrainView metric catalogue (brainview.metricFamilies), so the BrainView
// projection and the episode telemetry query (brainview.MetricSeriesNames)
// never select them; the namespace-wide Prometheus export does, which makes
// them sealed evaluator evidence of the fault: which partitions of its
// topic the consumer owes, the log end offsets that kept advancing while it was
// paused, the committed offsets that did not, and the catch-up after.
// Like every queue family they carry the service-local queue slot, never the
// queue or topic name (no queue identity in metrics); the evaluator maps the
// slot to the episode topic through the sealed world.
const (
	KafkaPartitionOffsetMetric = "queue_kafka_partition_offset"
	KafkaOffsetsSampledMetric  = "queue_kafka_offsets_sampled_timestamp_seconds"
)

// Kafka offset kinds (label offset).
const (
	KafkaOffsetLogStart  = "log_start"
	KafkaOffsetLogEnd    = "log_end"
	KafkaOffsetCommitted = "committed"
	KafkaOffsetPosition  = "position"
)

// SetKafkaPartitionOffset publishes one offset of one partition.
func (m *Metrics) SetKafkaPartitionOffset(queueSlot string, partition int32, kind string, value int64) {
	m.queueKafkaOffset.WithLabelValues(m.service, queueSlot, strconv.FormatInt(int64(partition), 10), kind).Set(float64(value))
}

// ClearKafkaPartitionOffset withdraws one offset of one partition (for
// example a commit the group no longer has).
func (m *Metrics) ClearKafkaPartitionOffset(queueSlot string, partition int32, kind string) {
	m.queueKafkaOffset.DeleteLabelValues(m.service, queueSlot, strconv.FormatInt(int64(partition), 10), kind)
}

// SetKafkaOffsetsSampled records the instant of the read the published
// offsets come from.
func (m *Metrics) SetKafkaOffsetsSampled(queueSlot string, at time.Time) {
	m.queueKafkaOffsetSampled.WithLabelValues(m.service, queueSlot).Set(float64(at.UnixNano()) / 1e9)
}

// ClearKafkaOffsets withdraws every offset series of the queue slot: a
// failed read is unknown, never the previous value.
func (m *Metrics) ClearKafkaOffsets(queueSlot string) {
	l := prometheus.Labels{"service": m.service, "queue_slot": queueSlot}
	m.queueKafkaOffset.DeletePartialMatch(l)
	m.queueKafkaOffsetSampled.DeletePartialMatch(l)
}
