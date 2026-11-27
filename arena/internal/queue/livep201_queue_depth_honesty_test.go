package queue

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// LIVE-P2-01: a Kafka consumer advertised queue_depth=0 with
// queue_depth_known=1 for over a minute while the broker showed its group's
// lag growing to 68. Reproduced on a real broker: one provider read that
// exceeded its bound ended the sampler for good, and from then on only the
// poll loop wrote the gauge, once per processed record, with no expiry. A
// fetch pause processes no records, so the caught-up 0 stayed "known".
//
// These tests pin the reporter contract through the production objects: a
// real grouped *KafkaConsumeSession (only broker I/O and the client's own
// membership view are substituted) and the real sampler.

// p201Recorder keeps the exported gauge state the way the telemetry
// registry does: a value, and a separate known flag.
type p201Recorder struct {
	mu       sync.Mutex
	known    bool
	value    float64
	sets     int
	unknowns int
}

func (m *p201Recorder) SetQueueDepth(_ string, depth float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.value, m.known = depth, true
	m.sets++
}

func (m *p201Recorder) SetQueueDepthUnknown(string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.known = false
	m.unknowns++
}

func (*p201Recorder) ObserveQueueConsume(string, time.Duration) {}

func (m *p201Recorder) state() (bool, float64, int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.known, m.value, m.sets
}

func p201Session(t *testing.T, reader *v7LagReader, membership func() (string, int32)) *KafkaConsumeSession {
	t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers("127.0.0.1:1"), kgo.ConsumeTopics("orders"), kgo.ConsumerGroup("svc-test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	session, err := NewKafkaConsumeSession(client, "svc-test")
	if err != nil {
		t.Fatal(err)
	}
	session.lagReader = reader
	session.membership = membership

	return session
}

func TestLiveP201KafkaReporterKnownOnlyForCurrentMeasurements(t *testing.T) {
	reader := v7CompleteLagReader()
	membership := v7Current
	session := p201Session(t, reader, func() (string, int32) { return membership() })
	metrics := &p201Recorder{}
	observe := func(step string, wantKnown bool, want float64) {
		t.Helper()
		observeCanonicalQueueDepth(context.Background(), metrics, d4Found009Slots("orders"), "orders", session)
		known, value, _ := metrics.state()
		if known != wantKnown || (wantKnown && value != want) {
			t.Fatalf("%s: known=%v value=%v; want known=%v value=%v", step, known, value, wantKnown, want)
		}
	}

	// A1 a caught-up consumer is a measured zero.
	observe("A1 caught up", true, 0)
	// A2 a natural backlog is reported as itself.
	reader.group.Lag["orders"][0] = v7Partition(0, 0, 40, 10)
	observe("A2 backlog", true, 30)

	// A3 a restarted/reinitialised consumer that has not joined yet: the
	// group still describes its previous incarnation, which is not a
	// measurement of this consumer.
	membership = func() (string, int32) { return "", -1 }
	observe("A3 not joined", false, 0)

	// A4 unavailable or ambiguous assignment.
	membership = v7Current
	other := reader.group.Lag["orders"][1]
	other.Member = &kadm.DescribedGroupMember{MemberID: "svc-test-member-other"}
	reader.group.Lag["orders"][1] = other
	observe("A4 partition held by another member", false, 0)
	delete(reader.group.Lag["orders"], 1)
	observe("A4 unassigned partition", false, 0)
	reader.group.Lag["orders"][1] = v7Partition(1, 0, 20, 20)
	reader.group.State = "CompletingRebalance"
	observe("A4 rebalancing group", false, 0)
	reader.group.State = "Stable"

	// A5 a previous generation's state never becomes a current measurement:
	// the assignment still names the old incarnation, or the generation
	// moves while the read is in flight.
	for p, lag := range reader.group.Lag["orders"] {
		lag.Member = &kadm.DescribedGroupMember{MemberID: "svc-test-member-previous"}
		reader.group.Lag["orders"][p] = lag
	}
	observe("A5 previous incarnation still assigned", false, 0)
	reader.group.Lag["orders"][0] = v7Partition(0, 0, 40, 10)
	reader.group.Lag["orders"][1] = v7Partition(1, 0, 20, 20)
	calls := 0
	membership = func() (string, int32) {
		calls++
		if calls%2 == 0 {
			return v7Member, 4
		}

		return v7Member, 3
	}
	observe("A5 generation changed during the read", false, 0)

	// A6 the first current measurement is known again, with the right lag.
	membership = v7Current
	reader.group.Lag["orders"][1] = v7Partition(1, 0, 27, 20)
	observe("A6 current measurement", true, 37)
}

// scriptedBacklog answers from a script: a number is a successful read, errStall
// blocks until the read's deadline, errHang blocks until released (a provider
// that ignores its deadline).
type scriptedBacklog struct {
	mu      sync.Mutex
	script  []any
	calls   atomic.Int32
	release chan struct{}
}

var (
	errStall = errors.New("stall")
	errHang  = errors.New("hang")
)

func (s *scriptedBacklog) Backlog(ctx context.Context, _ string) (int64, error) {
	s.calls.Add(1)
	s.mu.Lock()
	var step any = errStall
	if len(s.script) > 0 {
		step = s.script[0]
		if len(s.script) > 1 {
			s.script = s.script[1:]
		}
	}
	s.mu.Unlock()
	switch v := step.(type) {
	case int64:
		return v, nil
	case error:
		if v == errHang {
			<-s.release

			return 5, nil // a late answer: its read deadline has long passed
		}
		<-ctx.Done()

		return 0, ctx.Err()
	}

	return 0, errors.New("bad script")
}

func (s *scriptedBacklog) set(script ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = script
}

func waitFor(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s not reached within %s", what, within)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The exact LIVE-P2-01 mechanism: a read that times out must not end the
// sampler, and a value that stops being refreshed must stop being known.
func TestLiveP201SamplerSurvivesTimeoutsAndNeverFreezesAKnownValue(t *testing.T) {
	source := &scriptedBacklog{release: make(chan struct{})}
	source.set(int64(0))
	metrics := &p201Recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runCanonicalQueueDepthSampler(ctx, metrics, d4Found009Slots("orders"), "orders", source)
	}()

	waitFor(t, "a measured zero", 3*time.Second, func() bool { k, v, _ := metrics.state(); return k && v == 0 })

	// Broker reads now exceed their bound (the fetch-paused, lagging group
	// of the live counterexample): the zero must be withdrawn, not kept.
	source.set(errStall)
	waitFor(t, "the stale zero withdrawn", queueDepthFreshness+queueDepthSampleInterval+time.Second,
		func() bool { k, _, _ := metrics.state(); return !k })
	for i := 0; i < 20; i++ {
		if k, _, _ := metrics.state(); k {
			t.Fatal("an unmeasured interval was advertised as known")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// The sampler kept going: the next successful read is published.
	source.set(int64(41))
	waitFor(t, "the recovered measurement", 3*time.Second, func() bool { k, v, _ := metrics.state(); return k && v == 41 })

	// A provider that ignores its deadline: the expiry withdraws the value
	// even though the read never returns, and the late answer is discarded.
	source.set(errHang)
	waitFor(t, "expiry while a read hangs", queueDepthFreshness+queueDepthSampleInterval+time.Second,
		func() bool { k, _, _ := metrics.state(); return !k })
	source.set(int64(12))
	close(source.release)
	waitFor(t, "the next current measurement", 3*time.Second, func() bool { k, v, _ := metrics.state(); return k && v == 12 })
	if _, v, _ := metrics.state(); v == 5 {
		t.Fatal("the late answer was published")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("sampler did not stop")
	}
	if k, _, _ := metrics.state(); k {
		t.Fatal("a stopped consumer still advertises a known depth")
	}
}

// p201Records is a consume session that delivers records as fast as they
// are asked for and counts backlog reads.
type p201Records struct {
	backlogs atomic.Int32
	polled   atomic.Int32
	limit    int32
	stop     func()
}

func (s *p201Records) Poll(ctx context.Context) (*kgo.Record, error) {
	if s.polled.Add(1) > s.limit {
		s.stop()
		<-ctx.Done()

		return nil, ctx.Err()
	}

	return &kgo.Record{Topic: "orders", Headers: []kgo.RecordHeader{{Key: kafkaEventIDHeader, Value: []byte("event-p201")}}, Value: []byte("x")}, nil
}

func (*p201Records) Commit(context.Context, *kgo.Record) error { return nil }
func (*p201Records) AllowRebalance()                           {}
func (s *p201Records) Backlog(context.Context, string) (int64, error) {
	s.backlogs.Add(1)

	return 0, nil
}

// Depth is published by the sampler alone: processing records never writes
// it, so the gauge cannot outlive its freshness just because records stop.
func TestLiveP201ProcessedRecordsNeverPublishDepth(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &p201Records{limit: 300, stop: cancel}
	metrics := &p201Recorder{}
	runner := NewKafkaConsumerRunner(session, nil, "svc-test")
	runner.SetMetrics(metrics, config.AssignSlots(config.Config{Consumers: []config.ConsumerConfig{{Queue: "orders", Concurrency: 1}}}))
	if err := runner.Run(ctx, config.ConsumerConfig{Queue: "orders", Concurrency: 1}, func(context.Context, Message) error { return nil }); err != nil {
		t.Fatalf("run: %v", err)
	}
	if n := session.backlogs.Load(); n > 3 {
		t.Fatalf("300 processed records caused %d backlog reads; depth must be sampled, not written per record", n)
	}
	if k, _, _ := metrics.state(); k {
		t.Fatal("a stopped consumer still advertises a known depth")
	}
}
