package queue

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

type v7FreshnessMetrics struct {
	known atomic.Bool
	value atomic.Int64
}

func (m *v7FreshnessMetrics) SetQueueDepth(_ string, depth float64) {
	m.value.Store(int64(depth))
	m.known.Store(true)
}
func (m *v7FreshnessMetrics) SetQueueDepthUnknown(string)             { m.known.Store(false) }
func (*v7FreshnessMetrics) ObserveQueueConsume(string, time.Duration) {}

type v7StallingBacklog struct {
	first     int64
	calls     atomic.Int32
	active    atomic.Int32
	maxActive atomic.Int32
	entered   chan context.Context
}

func (s *v7StallingBacklog) Backlog(ctx context.Context, _ string) (int64, error) {
	if s.calls.Add(1) == 1 {
		return s.first, nil
	}
	active := s.active.Add(1)
	defer s.active.Add(-1)
	for {
		old := s.maxActive.Load()
		if active <= old || s.maxActive.CompareAndSwap(old, active) {
			break
		}
	}
	select {
	case s.entered <- ctx:
	default:
	}
	<-ctx.Done()

	return 0, ctx.Err()
}

type v7LagReader struct {
	group kadm.DescribedGroupLag
	parts kadm.PartitionDetails
	err   error
}

func (r *v7LagReader) Lag(context.Context, ...string) (kadm.DescribedGroupLags, error) {
	if r.err != nil {
		return nil, r.err
	}
	return kadm.DescribedGroupLags{"svc-test": r.group}, nil
}

func (r *v7LagReader) ListTopics(context.Context, ...string) (kadm.TopicDetails, error) {
	if r.err != nil {
		return nil, r.err
	}
	return kadm.TopicDetails{"orders": {Topic: "orders", Partitions: r.parts}}, nil
}

type v7BacklogMetrics struct {
	known   bool
	value   float64
	updates int
}

func (m *v7BacklogMetrics) SetQueueDepth(_ string, depth float64) {
	m.value, m.known = depth, true
	m.updates++
}
func (m *v7BacklogMetrics) SetQueueDepthUnknown(string) {
	m.known = false
	m.updates++
}
func (*v7BacklogMetrics) ObserveQueueConsume(string, time.Duration) {}

// v7Member is the reading consumer's own current member ID.
const v7Member = "svc-test-member-current"

func v7Current() (string, int32) { return v7Member, 3 }

func v7Partition(partition int32, start, end, commit int64) kadm.GroupMemberLag {
	return kadm.GroupMemberLag{
		Member: &kadm.DescribedGroupMember{MemberID: v7Member}, Topic: "orders", Partition: partition,
		Start:  kadm.ListedOffset{Topic: "orders", Partition: partition, Offset: start},
		End:    kadm.ListedOffset{Topic: "orders", Partition: partition, Offset: end},
		Commit: kadm.Offset{Topic: "orders", Partition: partition, At: commit},
		Lag:    end - commit,
	}
}

func v7CompleteLagReader() *v7LagReader {
	return &v7LagReader{
		group: kadm.DescribedGroupLag{Group: "svc-test", State: "Stable", Lag: kadm.GroupLag{
			"orders": {0: v7Partition(0, 0, 10, 10), 1: v7Partition(1, 0, 20, 20)},
		}},
		parts: kadm.PartitionDetails{0: {Topic: "orders", Partition: 0}, 1: {Topic: "orders", Partition: 1}},
	}
}

// This is the production object path: arena-node constructs a grouped
// *KafkaConsumeSession, then the runner passes that same object to the
// canonical sampler. The fake admin only replaces broker I/O.
func TestV7KafkaBacklogProductionSessionPath(t *testing.T) {
	client, err := kgo.NewClient(kgo.SeedBrokers("127.0.0.1:1"), kgo.ConsumeTopics("orders"), kgo.ConsumerGroup("svc-test"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session, err := NewKafkaConsumeSession(client, "svc-test")
	if err != nil {
		t.Fatal(err)
	}
	reader := v7CompleteLagReader()
	session.lagReader = reader
	session.membership = v7Current
	metrics := &v7BacklogMetrics{}
	legacy, err := NewKafkaConsumeSession(client)
	if err != nil {
		t.Fatal(err)
	}
	legacy.lagReader = reader
	if observeCanonicalQueueDepth(context.Background(), metrics, d4Found009Slots("orders"), "orders", legacy) || metrics.known {
		t.Fatal("the original session path unexpectedly had a usable group identity")
	}
	observe := func(wantKnown bool, want float64) {
		t.Helper()
		got := observeCanonicalQueueDepth(context.Background(), metrics, d4Found009Slots("orders"), "orders", session)
		if got != wantKnown || metrics.known != wantKnown || (wantKnown && metrics.value != want) {
			t.Fatalf("sample=%v known=%v value=%v; want known=%v value=%v", got, metrics.known, metrics.value, wantKnown, want)
		}
	}
	observe(true, 0) // The V6 member-ID-as-group path emitted no sample here.
	reader.group.Lag["orders"][0] = v7Partition(0, 0, 15, 10)
	observe(true, 5)
	reader.group.Lag["orders"][1] = v7Partition(1, 0, 27, 20)
	observe(true, 12) // sum both partitions
	reader.group.Lag["orders"][0] = v7Partition(0, 0, 15, 15)
	reader.group.Lag["orders"][1] = v7Partition(1, 0, 27, 27)
	observe(true, 0)
	reader.group.State = "PreparingRebalance"
	observe(false, 0)
	reader.group.State = "Stable"
	delete(reader.group.Lag["orders"], 1)
	observe(false, 0) // unassigned partition must not make an apparent zero
	reader.group.Lag["orders"][1] = v7Partition(1, 0, 27, 27)
	reader.err = errors.New("coordinator unavailable")
	observe(false, 0) // provider error clears the previous sample
}

func TestV7KafkaBacklogOffsetAndIncompleteStates(t *testing.T) {
	r := v7CompleteLagReader()
	lag := r.group.Lag["orders"][0]
	lag.Commit.At = -1 // no commit: earliest retained offset is the reset position
	lag.Start.Offset = 4
	lag.End.Offset = 10
	lag.Lag = 6
	r.group.Lag["orders"][0] = lag
	if got, err := kafkaCompleteTopicLag(r.group, "orders", r.parts); err != nil || got != 6 {
		t.Fatalf("missing commit backlog=%d err=%v, want 6", got, err)
	}
	lag.Commit.At = 1 // retained log start advanced past commit
	r.group.Lag["orders"][0] = lag
	if got, err := kafkaCompleteTopicLag(r.group, "orders", r.parts); err != nil || got != 6 {
		t.Fatalf("expired commit backlog=%d err=%v, want 6", got, err)
	}
	lag.Commit.At = 100 // truncated/reset partition starts from retained beginning
	r.group.Lag["orders"][0] = lag
	if got, err := kafkaCompleteTopicLag(r.group, "orders", r.parts); err != nil || got != 6 {
		t.Fatalf("future commit backlog=%d err=%v, want 6", got, err)
	}
	lag.Err = errors.New("offset listing failed")
	r.group.Lag["orders"][0] = lag
	if _, err := kafkaCompleteTopicLag(r.group, "orders", r.parts); err == nil {
		t.Fatal("partial lag accepted")
	}
	r.group.Lag["orders"] = nil
	r.group.State = "Empty"
	if _, err := kafkaCompleteTopicLag(r.group, "orders", r.parts); err == nil {
		t.Fatal("empty/missing group accepted as zero")
	}
}

func TestV7BacklogFreshnessExpiresAcrossStalledReads(t *testing.T) {
	for _, first := range []int64{0, 17} {
		t.Run(map[bool]string{true: "positive", false: "zero"}[first > 0], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			metrics := &v7FreshnessMetrics{}
			source := &v7StallingBacklog{first: first, entered: make(chan context.Context, 1)}
			done := make(chan struct{})
			go func() {
				defer close(done)
				runCanonicalQueueDepthSampler(ctx, metrics, d4Found009Slots("orders"), "orders", source)
			}()

			deadline := time.After(3 * time.Second)
			for !metrics.known.Load() {
				select {
				case <-deadline:
					cancel()
					<-done
					t.Fatal("initial sample was not published")
				case <-time.After(10 * time.Millisecond):
				}
			}
			if got := metrics.value.Load(); got != first {
				t.Fatalf("initial depth=%d want %d", got, first)
			}

			select {
			case readCtx := <-source.entered:
				if _, ok := readCtx.Deadline(); !ok {
					t.Fatal("provider read has no deadline")
				}
			case <-time.After(3 * time.Second):
				cancel()
				<-done
				t.Fatal("stalled sample did not start")
			}

			unknownBy := time.After(queueDepthFreshness + queueDepthSampleInterval)
			for metrics.known.Load() {
				select {
				case <-unknownBy:
					cancel()
					<-done
					t.Fatal("stale backlog remained known")
				case <-time.After(10 * time.Millisecond):
				}
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("sampler cancellation did not finish")
			}
			if active := source.active.Load(); active != 0 {
				t.Fatalf("%d provider read(s) leaked", active)
			}
			if max := source.maxActive.Load(); max > 1 {
				t.Fatalf("sampler accumulated %d concurrent provider reads", max)
			}
		})
	}
}
