package queue

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/telemetry"
)

// C13 F07 evidence: the broker-side offsets behind the Kafka depth.

func TestC13KafkaOffsetsAreBacklogsTermsPerPartition(t *testing.T) {
	a := kcr1NewAdmin()
	a.parts = []int32{0, 1, 2}
	a.starts = map[int32]int64{0: 0, 1: 5, 2: 3}
	a.ends = map[int32]int64{0: 15, 1: 27, 2: 9}
	// partition 0 committed at 10; partition 1 has no commit (resumes at log start 5);
	// partition 2 has a commit outside [start, end] (resumes at log start 3).
	a.commits = map[int32]int64{0: 10, 2: 1}
	o := kcr1Observer(t, a)
	off, err := o.Offsets(context.Background(), " orders ")
	if err != nil {
		t.Fatal(err)
	}
	backlog, err := o.Backlog(context.Background(), "orders")
	if err != nil {
		t.Fatal(err)
	}
	want := []KafkaPartitionOffsets{
		{Partition: 0, LogStart: 0, LogEnd: 15, Committed: 10, CommittedKnown: true, Position: 10, Lag: 5},
		{Partition: 1, LogStart: 5, LogEnd: 27, Committed: -1, CommittedKnown: false, Position: 5, Lag: 22},
		{Partition: 2, LogStart: 3, LogEnd: 9, Committed: 1, CommittedKnown: true, Position: 3, Lag: 6},
	}
	if off.Topic != "orders" || off.Group != "svc-test" || off.GroupState != "Empty" || len(off.Partitions) != len(want) {
		t.Fatalf("offsets %+v", off)
	}
	for i, p := range want {
		if off.Partitions[i] != p {
			t.Fatalf("partition %d: %+v, want %+v", i, off.Partitions[i], p)
		}
	}
	if off.Backlog != 33 || backlog != off.Backlog {
		t.Fatalf("offsets backlog %d, Backlog %d, want 33 (the sum of the lags)", off.Backlog, backlog)
	}
}

func TestC13KafkaOffsetsFailExactlyWhereBacklogFails(t *testing.T) {
	cases := map[string]func(a *kcr1Admin){
		"describe error":       func(a *kcr1Admin) { a.describe = errors.New("coordinator unavailable") },
		"dead group":           func(a *kcr1Admin) { a.state = "Dead" },
		"fetch error":          func(a *kcr1Admin) { a.fetchErr = errors.New("fetch failed") },
		"list error":           func(a *kcr1Admin) { a.listErr = errors.New("shard errors") },
		"missing end":          func(a *kcr1Admin) { delete(a.ends, 0) },
		"end before start":     func(a *kcr1Admin) { a.starts[0] = 11 },
		"partition commit err": func(a *kcr1Admin) { a.commitErr = map[int32]error{1: errors.New("unstable offset commit")} },
		"no partitions":        func(a *kcr1Admin) { a.parts = nil },
	}
	for name, mutate := range cases {
		a := kcr1NewAdmin()
		mutate(a)
		o := kcr1Observer(t, a)
		_, berr := o.Backlog(context.Background(), "orders")
		off, oerr := o.Offsets(context.Background(), "orders")
		if berr == nil || oerr == nil || berr.Error() != oerr.Error() || len(off.Partitions) != 0 {
			t.Fatalf("%s: Backlog err %v, Offsets err %v / %+v: both must fail identically with no partial read", name, berr, oerr, off)
		}
	}
}

// recordingOffsets is a kafkaOffsetRecorder that keeps the published state.
type recordingOffsets struct {
	mu      sync.Mutex
	set     map[string]int64
	sampled int
	clears  int
}

func newRecordingOffsets() *recordingOffsets { return &recordingOffsets{set: map[string]int64{}} }

func offKey(slot string, p int32, kind string) string {
	return slot + "/" + string(rune('0'+p)) + "/" + kind
}

func (r *recordingOffsets) SetKafkaPartitionOffset(slot string, p int32, kind string, v int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.set[offKey(slot, p, kind)] = v
}

func (r *recordingOffsets) ClearKafkaPartitionOffset(slot string, p int32, kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.set, offKey(slot, p, kind))
}

func (r *recordingOffsets) SetKafkaOffsetsSampled(string, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sampled++
}

func (r *recordingOffsets) ClearKafkaOffsets(string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.set = map[string]int64{}
	r.clears++
}

func TestC13KafkaOffsetPublicationIsCompleteOrWithdrawn(t *testing.T) {
	a := kcr1NewAdmin()
	a.commits = map[int32]int64{0: 4}
	o := kcr1Observer(t, a)
	rec := newRecordingOffsets()
	now := func() time.Time { return time.Unix(1700000000, 0) }
	if !publishKafkaOffsets(context.Background(), rec, o, "q0", "orders", time.Second, now) {
		t.Fatal("a complete read must be published")
	}
	want := map[string]int64{
		offKey("q0", 0, "log_start"): 0, offKey("q0", 0, "log_end"): 10, offKey("q0", 0, "position"): 4, offKey("q0", 0, "committed"): 4,
		offKey("q0", 1, "log_start"): 0, offKey("q0", 1, "log_end"): 20, offKey("q0", 1, "position"): 0,
	}
	if len(rec.set) != len(want) || rec.sampled != 1 {
		t.Fatalf("published %v (sampled %d), want %v", rec.set, rec.sampled, want)
	}
	for k, v := range want {
		if rec.set[k] != v {
			t.Fatalf("%s = %d, want %d (all %v)", k, rec.set[k], v, rec.set)
		}
	}
	// NEGATIVE: a failed read withdraws everything; the last value is never left advertised.
	a.fetchErr = errors.New("coordinator moved")
	if publishKafkaOffsets(context.Background(), rec, o, "q0", "orders", time.Second, now) || len(rec.set) != 0 || rec.clears != 1 {
		t.Fatalf("failed read: published %v, clears %d", rec.set, rec.clears)
	}
	// NEGATIVE: a commit that disappears is withdrawn for its partition only.
	a.fetchErr = nil
	publishKafkaOffsets(context.Background(), rec, o, "q0", "orders", time.Second, now)
	a.commits = map[int32]int64{}
	publishKafkaOffsets(context.Background(), rec, o, "q0", "orders", time.Second, now)
	if _, ok := rec.set[offKey("q0", 0, "committed")]; ok || rec.set[offKey("q0", 0, "position")] != 0 {
		t.Fatalf("a vanished commit must be withdrawn: %v", rec.set)
	}
}

// slowOffsets blocks until its context ends.
type slowOffsets struct{}

func (slowOffsets) Offsets(ctx context.Context, _ string) (KafkaTopicOffsets, error) {
	<-ctx.Done()
	return KafkaTopicOffsets{Topic: "orders", Partitions: []KafkaPartitionOffsets{{Partition: 0, LogEnd: 1}}}, nil
}

func TestC13KafkaOffsetLateReadIsUnknown(t *testing.T) {
	rec := newRecordingOffsets()
	if publishKafkaOffsets(context.Background(), rec, slowOffsets{}, "q0", "orders", 20*time.Millisecond, time.Now) || len(rec.set) != 0 || rec.clears != 1 {
		t.Fatalf("a read that returns only after its deadline is not a measurement: %v", rec.set)
	}
}

func TestC13KafkaOffsetSamplerPublishesWhilePausedAndWithdrawsOnStop(t *testing.T) {
	a := kcr1NewAdmin()
	o := kcr1Observer(t, a)
	rec := newRecordingOffsets()
	stop := runKafkaOffsetSampler(context.Background(), rec, o, "q0", "orders", 5*time.Millisecond, time.Second, time.Now)
	deadline := time.Now().Add(2 * time.Second)
	for {
		rec.mu.Lock()
		n := rec.sampled
		rec.mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sampler did not publish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.set) != 0 || rec.clears < 1 {
		t.Fatalf("stop must withdraw every offset: %v", rec.set)
	}
}

func TestC13KafkaOffsetSamplerIsOptional(t *testing.T) {
	cfg := config.Config{Consumers: []config.ConsumerConfig{{Queue: "orders", Concurrency: 1}}}
	slots := config.AssignSlots(cfg)
	m, err := telemetry.NewMetrics("svc-007")
	if err != nil {
		t.Fatal(err)
	}
	// A session without a group observer (a test double) gets no sampler.
	stop := startKafkaOffsetSampler(context.Background(), m, slots, "orders", &kafkaFakeSessionNoObserver{})
	stop()
	// A session whose observer is nil gets none either.
	stop = startKafkaOffsetSampler(context.Background(), m, slots, "orders", &KafkaConsumeSession{})
	stop()
	body := scrapeQueueMetrics(t, m)
	if strings.Contains(body, telemetry.KafkaPartitionOffsetMetric+"{") {
		t.Fatalf("no observer, no offsets:\n%s", body)
	}
}

type kafkaFakeSessionNoObserver struct{ kafkaConsumeSession }

func TestC13KafkaOffsetMetricsCarryTheSlotNeverTheTopic(t *testing.T) {
	const hostileTopic = "private_orders_events"
	cfg := config.Config{Consumers: []config.ConsumerConfig{{Queue: hostileTopic, Concurrency: 1}}}
	slots := config.AssignSlots(cfg)
	slot, ok := slots.QueueSlot(hostileTopic)
	if !ok {
		t.Fatal("no slot")
	}
	m, err := telemetry.NewMetrics("svc-007")
	if err != nil {
		t.Fatal(err)
	}
	a := kcr1NewAdmin()
	o := kcr1Observer(t, a)
	if !publishKafkaOffsets(context.Background(), m, o, slot, "orders", time.Second, time.Now) {
		t.Fatal("not published")
	}
	body := scrapeQueueMetrics(t, m)
	for _, want := range []string{
		`queue_kafka_partition_offset{offset="log_end",partition="1",queue_slot="q0",service="svc-007"} 20`,
		`queue_kafka_partition_offset{offset="committed",partition="0",queue_slot="q0",service="svc-007"} 10`,
		`queue_kafka_offsets_sampled_timestamp_seconds{queue_slot="q0",service="svc-007"}`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, hostileTopic) || strings.Contains(body, `topic=`) {
		t.Fatalf("offset metrics leaked queue identity:\n%s", body)
	}
	m.ClearKafkaOffsets(slot)
	if body := scrapeQueueMetrics(t, m); strings.Contains(body, "queue_kafka_partition_offset{") || strings.Contains(body, "queue_kafka_offsets_sampled_timestamp_seconds{") {
		t.Fatalf("clear must withdraw every series:\n%s", body)
	}
}
