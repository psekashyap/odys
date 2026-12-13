package queue

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// kcr1Admin is a fake broker: committed offsets per partition (absent = no
// commit), log start/end per partition, and the group's coordinator state.
type kcr1Admin struct {
	state     string
	groupErr  error
	describe  error
	fetchErr  error
	listErr   error
	parts     []int32
	starts    map[int32]int64
	ends      map[int32]int64
	commits   map[int32]int64
	commitErr map[int32]error
	calls     atomic.Int32
}

func kcr1NewAdmin() *kcr1Admin {
	return &kcr1Admin{
		state:   "Empty",
		parts:   []int32{0, 1},
		starts:  map[int32]int64{0: 0, 1: 0},
		ends:    map[int32]int64{0: 10, 1: 20},
		commits: map[int32]int64{0: 10, 1: 20},
	}
}

func (a *kcr1Admin) DescribeGroups(_ context.Context, groups ...string) (kadm.DescribedGroups, error) {
	a.calls.Add(1)
	if a.describe != nil {
		return nil, a.describe
	}
	out := kadm.DescribedGroups{}
	for _, g := range groups {
		out[g] = kadm.DescribedGroup{Group: g, State: a.state, Err: a.groupErr}
	}
	return out, nil
}

func (a *kcr1Admin) FetchOffsets(_ context.Context, group string) (kadm.OffsetResponses, error) {
	if a.fetchErr != nil {
		return nil, a.fetchErr
	}
	ps := map[int32]kadm.OffsetResponse{}
	for p, at := range a.commits {
		ps[p] = kadm.OffsetResponse{Offset: kadm.Offset{Topic: "orders", Partition: p, At: at}}
	}
	for p, err := range a.commitErr {
		r := ps[p]
		r.Err = err
		ps[p] = r
	}
	return kadm.OffsetResponses{"orders": ps}, nil
}

func (a *kcr1Admin) listed(offsets map[int32]int64) (kadm.ListedOffsets, error) {
	if a.listErr != nil {
		return nil, a.listErr
	}
	ps := map[int32]kadm.ListedOffset{}
	for p, o := range offsets {
		ps[p] = kadm.ListedOffset{Topic: "orders", Partition: p, Offset: o}
	}
	return kadm.ListedOffsets{"orders": ps}, nil
}

func (a *kcr1Admin) ListStartOffsets(context.Context, ...string) (kadm.ListedOffsets, error) {
	return a.listed(a.starts)
}

func (a *kcr1Admin) ListEndOffsets(context.Context, ...string) (kadm.ListedOffsets, error) {
	return a.listed(a.ends)
}

func (a *kcr1Admin) ListTopics(context.Context, ...string) (kadm.TopicDetails, error) {
	parts := kadm.PartitionDetails{}
	for _, p := range a.parts {
		parts[p] = kadm.PartitionDetail{Topic: "orders", Partition: p}
	}
	return kadm.TopicDetails{"orders": {Topic: "orders", Partitions: parts}}, nil
}

func kcr1Observer(t *testing.T, a *kcr1Admin) *KafkaGroupLagObserver {
	t.Helper()
	o, err := newKafkaGroupLagObserver(a, "svc-test")
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestKCR1BrokerLagSumsCommittedOffsetsWithoutMembership(t *testing.T) {
	a := kcr1NewAdmin()
	o := kcr1Observer(t, a)
	want := func(n int64) {
		t.Helper()
		got, err := o.Backlog(context.Background(), "orders")
		if err != nil || got != n {
			t.Fatalf("backlog=%d err=%v, want %d", got, err, n)
		}
	}
	want(0)
	// Consumer down: producer keeps appending, commits stay put.
	a.ends[0], a.ends[1] = 15, 27
	want(12)
	// Every non-Dead state has committed offsets that define the backlog.
	for _, state := range []string{"Stable", "PreparingRebalance", "CompletingRebalance", "Empty"} {
		a.state = state
		want(12)
	}
	// No commit on a partition: the consumer resets to the log start.
	delete(a.commits, 1)
	a.starts[1] = 4
	want(5 + 23)
	// Commit below the retained start, and commit beyond the end: start.
	a.commits[1] = 2
	want(5 + 23)
	a.commits[1] = 99
	want(5 + 23)
	a.commits[1] = 27
	want(5)
}

func TestKCR1BrokerLagUnknownStates(t *testing.T) {
	cases := map[string]func(a *kcr1Admin){
		"describe error":       func(a *kcr1Admin) { a.describe = errors.New("coordinator unavailable") },
		"group error":          func(a *kcr1Admin) { a.groupErr = errors.New("not coordinator") },
		"dead group":           func(a *kcr1Admin) { a.state = "Dead" },
		"no state":             func(a *kcr1Admin) { a.state = "" },
		"fetch error":          func(a *kcr1Admin) { a.fetchErr = errors.New("fetch failed") },
		"list error":           func(a *kcr1Admin) { a.listErr = errors.New("shard errors") },
		"missing start":        func(a *kcr1Admin) { delete(a.starts, 1) },
		"missing end":          func(a *kcr1Admin) { delete(a.ends, 0) },
		"negative end":         func(a *kcr1Admin) { a.ends[0] = -1 },
		"end before start":     func(a *kcr1Admin) { a.starts[0] = 11 },
		"partition commit err": func(a *kcr1Admin) { a.commitErr = map[int32]error{1: errors.New("unstable offset commit")} },
		"no partitions":        func(a *kcr1Admin) { a.parts = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			a := kcr1NewAdmin()
			mutate(a)
			if got, err := kcr1Observer(t, a).Backlog(context.Background(), "orders"); err == nil {
				t.Fatalf("backlog=%d accepted, want unknown", got)
			}
		})
	}
	if _, err := newKafkaGroupLagObserver(kcr1NewAdmin(), " "); err == nil {
		t.Fatal("empty group accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a := kcr1NewAdmin()
	if _, err := kcr1Observer(t, a).Backlog(ctx, "orders"); err == nil || a.calls.Load() != 0 {
		t.Fatalf("cancelled read err=%v calls=%d", err, a.calls.Load())
	}
}

type kcr1Backlog struct {
	depth int64
	err   error
	calls atomic.Int32
}

func (b *kcr1Backlog) Backlog(context.Context, string) (int64, error) {
	b.calls.Add(1)
	return b.depth, b.err
}

func TestKCR1FallbackPrefersInProcessAnswer(t *testing.T) {
	inProcess := &kcr1Backlog{depth: 3}
	broker := &kcr1Backlog{depth: 9}
	f := &kafkaBacklogWithBrokerFallback{inProcess: inProcess, broker: broker}
	if got, err := f.Backlog(context.Background(), "orders"); err != nil || got != 3 || broker.calls.Load() != 0 {
		t.Fatalf("got=%d err=%v brokerCalls=%d, want in-process 3 only", got, err, broker.calls.Load())
	}
	inProcess.err = errors.New("Kafka consumer has not joined its group")
	if got, err := f.Backlog(context.Background(), "orders"); err != nil || got != 9 {
		t.Fatalf("got=%d err=%v, want broker 9", got, err)
	}
	broker.err = errors.New("coordinator unavailable")
	if _, err := f.Backlog(context.Background(), "orders"); err == nil {
		t.Fatal("both failing produced a depth")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := broker.calls.Load()
	if _, err := f.Backlog(ctx, "orders"); err == nil || broker.calls.Load() != before {
		t.Fatal("an expired read deadline still consulted the broker")
	}
}

// The production object path: arena-node's grouped *KafkaConsumeSession,
// as the runner hands it to the canonical sampler, keeps queue_depth known
// while the in-process read cannot answer.
func TestKCR1ProductionSessionFallsBackToBroker(t *testing.T) {
	client, err := kgo.NewClient(kgo.SeedBrokers("127.0.0.1:1"), kgo.ConsumeTopics("orders"), kgo.ConsumerGroup("svc-test"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session, err := NewKafkaConsumeSession(client, "svc-test")
	if err != nil {
		t.Fatal(err)
	}
	if session.brokerLag == nil || session.brokerLag.group != "svc-test" {
		t.Fatal("grouped session has no broker-side observer for its own group")
	}
	reader := v7CompleteLagReader()
	session.lagReader = reader
	session.membership = v7Current
	admin := kcr1NewAdmin()
	admin.ends[0], admin.ends[1] = 14, 20
	session.brokerLag.admin = admin
	source := kafkaQueueDepthSource(session)
	metrics := &v7BacklogMetrics{}
	observe := func(wantKnown bool, want float64) {
		t.Helper()
		got := observeCanonicalQueueDepth(context.Background(), metrics, d4Found009Slots("orders"), "orders", source)
		if got != wantKnown || metrics.known != wantKnown || (wantKnown && metrics.value != want) {
			t.Fatalf("sample=%v known=%v value=%v; want known=%v value=%v", got, metrics.known, metrics.value, wantKnown, want)
		}
	}
	observe(true, 0) // in-process answer (complete, owned) is preferred
	reader.group.State = "PreparingRebalance"
	observe(true, 4) // rebalancing: broker-side committed lag
	reader.group.State = "Stable"
	session.membership = func() (string, int32) { return "", -1 }
	observe(true, 4) // restarted process not yet joined
	admin.state = "Dead"
	observe(false, 0) // neither can answer: unknown, previous value withdrawn

	// A session without a group has no broker-side observer.
	legacy, err := NewKafkaConsumeSession(client)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.brokerLag != nil || kafkaQueueDepthSource(legacy) != any(legacy) {
		t.Fatal("group-less session gained a broker-side observer")
	}
}

// kcr1Session is a consume session whose in-process backlog never answers
// but which carries a broker-side observer, like a grouped session that has
// not joined.
type kcr1Session struct {
	broker *kcr1Backlog
}

func (s *kcr1Session) Poll(ctx context.Context) (*kgo.Record, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (s *kcr1Session) Commit(context.Context, *kgo.Record) error { return nil }
func (s *kcr1Session) AllowRebalance()                           {}
func (s *kcr1Session) Backlog(context.Context, string) (int64, error) {
	return 0, errors.New("Kafka consumer has not joined its group")
}
func (s *kcr1Session) brokerBacklogObserver() queueBacklogObserver { return s.broker }

func TestKCR1RunnerSamplerUsesBrokerFallback(t *testing.T) {
	session := &kcr1Session{broker: &kcr1Backlog{depth: 6}}
	runner := NewKafkaConsumerRunner(session, nil, "svc-test")
	metrics := &v7FreshnessMetrics{}
	runner.SetMetrics(metrics, d4Found009Slots("orders"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runner.Run(ctx, config.ConsumerConfig{Queue: "orders", Concurrency: 1}, func(context.Context, Message) error { return nil })
	}()
	deadline := time.Now().Add(3 * time.Second)
	for !(metrics.known.Load() && metrics.value.Load() == 6) {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("runner sampler never published the broker-side depth (known=%v value=%d)", metrics.known.Load(), metrics.value.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if metrics.known.Load() {
		t.Fatal("a stopped consumer still advertises a depth")
	}
}
