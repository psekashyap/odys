package queue

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/twmb/franz-go/pkg/kadm"
)

// kafkaGroupOffsetAdmin is the broker-side read set of the committed-offset
// lag observer. Every call is a plain admin read: none joins, syncs, or
// heartbeats the consumer group, so the answer does not depend on which
// process (if any) currently owns the group's partitions.
type kafkaGroupOffsetAdmin interface {
	DescribeGroups(context.Context, ...string) (kadm.DescribedGroups, error)
	FetchOffsets(context.Context, string) (kadm.OffsetResponses, error)
	ListStartOffsets(context.Context, ...string) (kadm.ListedOffsets, error)
	ListEndOffsets(context.Context, ...string) (kadm.ListedOffsets, error)
	ListTopics(context.Context, ...string) (kadm.TopicDetails, error)
}

// KafkaGroupLagObserver measures a consumer group's backlog on one topic from
// the broker's committed offsets, without group membership:
//
//	backlog = sum over every partition of (log end offset - from)
//
// where from is the group's committed offset, or the partition's log start
// offset when the group has no commit there or the commit is outside
// [log start, log end]. That is the arena consumer's reset policy
// (kgo.ConsumeResetOffset AtStart), so it is the exact set of records the
// group still owes, the same rule kafkaCompleteTopicLag applies in-process.
//
// It answers while the group's consumer is paused, rebalancing, restarting
// (not yet joined) or absent. Any missing or failed piece makes the whole
// sample unknown: a group unknown to the coordinator, a partition without
// both listed offsets, a per-partition commit error, or inconsistent offsets.
type KafkaGroupLagObserver struct {
	admin kafkaGroupOffsetAdmin
	group string
}

// NewKafkaGroupLagObserver builds the observer over a kadm client. The client
// may be the consumer's own kgo client (admin reads do not touch its group
// session) or a separate one.
func NewKafkaGroupLagObserver(
	admin *kadm.Client,
	group string,
) (*KafkaGroupLagObserver, error) {
	if admin == nil {
		return nil, fmt.Errorf("Kafka admin client is required")
	}

	return newKafkaGroupLagObserver(admin, group)
}

func newKafkaGroupLagObserver(
	admin kafkaGroupOffsetAdmin,
	group string,
) (*KafkaGroupLagObserver, error) {
	if admin == nil {
		return nil, fmt.Errorf("Kafka admin client is required")
	}
	group = strings.TrimSpace(group)
	if group == "" {
		return nil, fmt.Errorf("Kafka consumer group is required")
	}

	return &KafkaGroupLagObserver{admin: admin, group: group}, nil
}

func (o *KafkaGroupLagObserver) Backlog(
	ctx context.Context,
	topic string,
) (int64, error) {
	offsets, err := o.Offsets(ctx, topic)
	if err != nil {
		return 0, err
	}

	return offsets.Backlog, nil
}

// KafkaPartitionOffsets is one partition of a KafkaTopicOffsets read: the
// broker's log start and log end offsets, the group's committed offset
// (CommittedKnown false when the group has no commit there) and Position,
// the offset the group resumes from (the commit when it lies inside
// [LogStart, LogEnd], else LogStart). Lag = LogEnd - Position.
type KafkaPartitionOffsets struct {
	Partition      int32
	LogStart       int64
	LogEnd         int64
	Committed      int64
	CommittedKnown bool
	Position       int64
	Lag            int64
}

// KafkaTopicOffsets is one complete, membership-free broker read of a
// group's position on one topic. Backlog is the sum of the partition lags,
// exactly what Backlog reports.
type KafkaTopicOffsets struct {
	Topic      string
	Group      string
	GroupState string
	Partitions []KafkaPartitionOffsets // sorted by partition
	Backlog    int64
}

// Offsets is Backlog with its per-partition terms (C13 F07 evidence: topic,
// partitions, offsets and lag). It performs exactly Backlog's admin reads
// in the same order and fails exactly where Backlog fails.
func (o *KafkaGroupLagObserver) Offsets(
	ctx context.Context,
	topic string,
) (KafkaTopicOffsets, error) {
	var none KafkaTopicOffsets
	if o == nil || o.admin == nil {
		return none, fmt.Errorf("Kafka group lag observer is required")
	}
	if ctx == nil {
		return none, fmt.Errorf("Kafka backlog context is required")
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return none, fmt.Errorf("Kafka backlog topic is required")
	}

	// A group the coordinator does not know ("Dead") has no committed
	// state: its "backlog" would be the topic's whole retained history,
	// which is not a measurement of any consumer (for example a wrong
	// group name). Empty (no members, offsets retained), rebalancing and
	// Stable groups all have committed offsets that define the backlog.
	groups, err := o.admin.DescribeGroups(ctx, o.group)
	if err != nil {
		return none, fmt.Errorf("describe Kafka consumer group: %w", err)
	}
	described, ok := groups[o.group]
	if !ok {
		return none, fmt.Errorf("Kafka consumer group is not described")
	}
	if described.Err != nil {
		return none, fmt.Errorf("describe Kafka consumer group: %w", described.Err)
	}
	if described.State == "" || described.State == "Dead" {
		return none, fmt.Errorf("Kafka consumer group %q is unknown to its coordinator", o.group)
	}

	topics, err := o.admin.ListTopics(ctx, topic)
	if err != nil {
		return none, fmt.Errorf("describe Kafka topic partitions: %w", err)
	}
	detail, ok := topics[topic]
	if !ok || detail.Err != nil {
		return none, fmt.Errorf("Kafka topic metadata is unavailable")
	}
	if len(detail.Partitions) == 0 {
		return none, fmt.Errorf("Kafka topic partitions are unavailable")
	}

	// Commits are read before the log offsets. Both only move forward, so
	// a commit read first cannot exceed an end offset read after it except
	// across a log truncation, which the consumer also resolves to start.
	commits, err := o.admin.FetchOffsets(ctx, o.group)
	if err != nil {
		return none, fmt.Errorf("fetch Kafka committed offsets: %w", err)
	}
	starts, err := o.admin.ListStartOffsets(ctx, topic)
	if err != nil {
		return none, fmt.Errorf("list Kafka log start offsets: %w", err)
	}
	ends, err := o.admin.ListEndOffsets(ctx, topic)
	if err != nil {
		return none, fmt.Errorf("list Kafka log end offsets: %w", err)
	}

	out := KafkaTopicOffsets{Topic: topic, Group: o.group, GroupState: described.State}
	var total int64
	for partition, meta := range detail.Partitions {
		if meta.Err != nil {
			return none, fmt.Errorf("Kafka partition %d metadata: %w", partition, meta.Err)
		}
		start, ok := starts.Lookup(topic, partition)
		if !ok || start.Err != nil || start.Offset < 0 {
			return none, fmt.Errorf("Kafka partition %d log start offset is unavailable", partition)
		}
		end, ok := ends.Lookup(topic, partition)
		if !ok || end.Err != nil || end.Offset < 0 {
			return none, fmt.Errorf("Kafka partition %d log end offset is unavailable", partition)
		}
		if end.Offset < start.Offset {
			return none, fmt.Errorf("Kafka partition %d offsets are inconsistent", partition)
		}
		p := KafkaPartitionOffsets{Partition: partition, LogStart: start.Offset, LogEnd: end.Offset, Committed: -1, Position: start.Offset}
		if commit, ok := commits.Lookup(topic, partition); ok {
			if commit.Err != nil {
				return none, fmt.Errorf("Kafka partition %d committed offset: %w", partition, commit.Err)
			}
			p.Committed, p.CommittedKnown = commit.At, true
			if commit.At >= start.Offset && commit.At <= end.Offset {
				p.Position = commit.At
			}
		}
		p.Lag = end.Offset - p.Position
		if total > int64(^uint64(0)>>1)-p.Lag {
			return none, fmt.Errorf("Kafka topic lag overflows int64")
		}
		total += p.Lag
		out.Partitions = append(out.Partitions, p)
	}
	sort.Slice(out.Partitions, func(i, j int) bool { return out.Partitions[i].Partition < out.Partitions[j].Partition })
	out.Backlog = total

	return out, nil
}

// kafkaBrokerBacklogSource is implemented by a consume session that carries
// a broker-side committed-offset observer for its own group.
type kafkaBrokerBacklogSource interface {
	brokerBacklogObserver() queueBacklogObserver
}

// kafkaBacklogWithBrokerFallback is the Kafka consumer's queue-depth source:
// the in-process, ownership-checked answer first, and the broker-side
// committed-offset answer when the in-process one cannot be given (the group
// is rebalancing, this process has not yet joined after a restart, another
// member such as a dead previous incarnation still holds partitions, or the
// in-process read fails for any other reason). Both reads
// share the sampler's single bounded deadline; if both fail the sample is
// unknown. A consumer process that is not running has no sampler at all, so
// its queue_depth series is absent for that interval: this fallback does not
// and cannot report for a crashed process.
type kafkaBacklogWithBrokerFallback struct {
	inProcess queueBacklogObserver
	broker    queueBacklogObserver
}

func (o *kafkaBacklogWithBrokerFallback) Backlog(
	ctx context.Context,
	topic string,
) (int64, error) {
	depth, err := o.inProcess.Backlog(ctx, topic)
	if err == nil && depth >= 0 {
		return depth, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	brokerDepth, brokerErr := o.broker.Backlog(ctx, topic)
	if brokerErr != nil {
		return 0, fmt.Errorf("in-process Kafka backlog: %v; broker-side Kafka backlog: %w", err, brokerErr)
	}

	return brokerDepth, nil
}

// kafkaQueueDepthSource returns what the consumer's queue-depth sampler
// reads: the session itself, or the session with its broker-side fallback
// when the session carries one.
func kafkaQueueDepthSource(session kafkaConsumeSession) any {
	inProcess, ok := session.(queueBacklogObserver)
	if !ok {
		return session
	}
	source, ok := session.(kafkaBrokerBacklogSource)
	if !ok {
		return session
	}
	broker := source.brokerBacklogObserver()
	if broker == nil {
		return session
	}

	return &kafkaBacklogWithBrokerFallback{inProcess: inProcess, broker: broker}
}

func (s *KafkaConsumeSession) brokerBacklogObserver() queueBacklogObserver {
	if s == nil || s.brokerLag == nil {
		return nil
	}

	return s.brokerLag
}
