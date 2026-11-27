package queue

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

type spyFetchClient = FakeKafkaFetchClient

func newSpy() *spyFetchClient { return NewFakeKafkaFetchClient() }

type fetchClock struct{ t time.Time }

func (c *fetchClock) now() time.Time { return c.t }

func newTestPauser() (*KafkaFetchPauser, *spyFetchClient, *fetchClock) {
	spy := newSpy()
	clk := &fetchClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}

	return newKafkaFetchPauser(spy, clk.now), spy, clk
}

var whole = KafkaFetchScope{Topic: "orders", Partition: KafkaFetchWholeTopic}

// 1, 2: the session's pauser wraps the session's own client and the pause
// surface is satisfied by *kgo.Client itself, so no second client is needed.
func TestSessionPauserReusesTheSessionClient(t *testing.T) {
	var _ KafkaFetchClient = (*kgo.Client)(nil)

	client, err := kgo.NewClient(kgo.SeedBrokers("127.0.0.1:1"))
	if err != nil {
		t.Skipf("cannot build an offline kgo client: %v", err)
	}
	defer client.Close()

	s, err := NewKafkaConsumeSession(client)
	if err != nil {
		t.Fatal(err)
	}
	if s.FetchPauser() == nil || s.FetchPauser() != s.pauser {
		t.Fatal("session exposes no pauser")
	}
	if s.pauser.client != KafkaFetchClient(client) {
		t.Fatal("pauser does not wrap the session's own client")
	}

	// Real franz-go, no broker contact: pause and resume on the existing client.
	if created, _, err := s.FetchPauser().Pause("k1", whole); err != nil || !created {
		t.Fatalf("pause: %v %v", created, err)
	}
	if got := client.PauseFetchTopics(); len(got) != 1 || got[0] != "orders" {
		t.Fatalf("client paused topics %v", got)
	}
	if removed, err := s.FetchPauser().Resume("k1"); err != nil || !removed {
		t.Fatalf("resume: %v %v", removed, err)
	}
	if got := client.PauseFetchTopics(); len(got) != 0 {
		t.Fatalf("client still paused: %v", got)
	}
}

// 3, 4: pause and resume go through the franz-go pause APIs, topic and
// partition scoped.
func TestPauseAndResumeInvokeFetchAPIs(t *testing.T) {
	p, spy, _ := newTestPauser()

	if _, _, err := p.Pause("k1", whole); err != nil {
		t.Fatal(err)
	}
	if !spy.TopicPaused("orders") {
		t.Fatal("PauseFetchTopics did not pause the topic")
	}
	if _, err := p.Resume("k1"); err != nil {
		t.Fatal(err)
	}
	if spy.TopicPaused("orders") {
		t.Fatal("ResumeFetchTopics did not resume the topic")
	}

	part := KafkaFetchScope{Topic: "events", Partition: 3}
	if _, _, err := p.Pause("k2", part); err != nil {
		t.Fatal(err)
	}
	if !spy.PartitionPaused("events", 3) || spy.TopicPaused("events") {
		t.Fatal("partition pause must be partition scoped")
	}
	if _, err := p.Resume("k2"); err != nil {
		t.Fatal(err)
	}
	if spy.PartitionPaused("events", 3) {
		t.Fatal("ResumeFetchPartitions did not resume the partition")
	}

	want := map[string]bool{"PauseFetchTopics": true, "ResumeFetchTopics": true, "PauseFetchPartitions": true, "ResumeFetchPartitions": true}
	got := map[string]bool{}
	for _, c := range spy.Calls() {
		got[c] = true
	}
	for name := range want {
		if !got[name] {
			t.Errorf("%s never invoked", name)
		}
	}
}

// 5, 6: an unrelated pre-existing pause is neither taken over nor resumed.
func TestPreexistingPauseIsPreserved(t *testing.T) {
	for _, scope := range []KafkaFetchScope{whole, {Topic: "orders", Partition: 2}} {
		p, spy, _ := newTestPauser()
		if scope.Partition == KafkaFetchWholeTopic {
			spy.PauseFetchTopics("orders")
		} else {
			spy.PauseFetchPartitions(map[string][]int32{"orders": {2}})
		}
		before := spy.Mutations()

		created, _, err := p.Pause("k1", scope)
		if err != nil || !created {
			t.Fatal(created, err)
		}
		if spy.Mutations() != before {
			t.Fatalf("%v: a pre-existing pause was mutated again", scope)
		}
		if in := p.Inspect("k1"); !in.Active || in.Owned || !in.Paused {
			t.Fatalf("%v: inspection %+v", scope, in)
		}

		if removed, err := p.Resume("k1"); err != nil || removed {
			t.Fatalf("%v: resume of a not-owned pause: %v %v", scope, removed, err)
		}
		if spy.Mutations() != before {
			t.Fatalf("%v: recovery resumed a pause it did not introduce", scope)
		}
		if scope.Partition == KafkaFetchWholeTopic && !spy.TopicPaused("orders") {
			t.Fatal("pre-existing topic pause was resumed")
		}
		if scope.Partition != KafkaFetchWholeTopic && !spy.PartitionPaused("orders", 2) {
			t.Fatal("pre-existing partition pause was resumed")
		}
	}
}

// franz-go cannot lift a topic pause next to paused partitions of that topic,
// so such a pause is refused rather than applied and left irreversible.
func TestWholeTopicPauseRefusedWhenIrreversible(t *testing.T) {
	p, spy, _ := newTestPauser()
	spy.Quirk = true
	spy.PauseFetchPartitions(map[string][]int32{"orders": {7}})
	before := spy.Mutations()

	if _, _, err := p.Pause("k1", whole); !errors.Is(err, ErrKafkaFetchIrreversible) {
		t.Fatalf("got %v", err)
	}
	if spy.Mutations() != before || spy.TopicPaused("orders") {
		t.Fatal("an irreversible pause reached the client")
	}
	if in := p.Inspect("k1"); in.Found {
		t.Fatal("refused pause was recorded")
	}
	// The narrower partition pause is still available and reversible.
	if _, _, err := p.Pause("k2", KafkaFetchScope{Topic: "orders", Partition: 8}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Resume("k2"); err != nil {
		t.Fatal(err)
	}
	if !spy.PartitionPaused("orders", 7) || spy.PartitionPaused("orders", 8) {
		t.Fatal("partition pause state wrong")
	}
}

// A resume that does not take effect is reported and stays recorded.
func TestResumeThatDoesNotTakeEffectIsReported(t *testing.T) {
	p, spy, _ := newTestPauser()
	if _, _, err := p.Pause("k1", whole); err != nil {
		t.Fatal(err)
	}
	spy.Stuck = true
	if _, err := p.Resume("k1"); !errors.Is(err, ErrKafkaFetchNotResumed) {
		t.Fatalf("got %v", err)
	}
	if in := p.Inspect("k1"); !in.Active || !in.Paused {
		t.Fatalf("record dropped although still paused: %+v", in)
	}
	spy.Stuck = false
	if removed, err := p.Resume("k1"); err != nil || !removed {
		t.Fatalf("retry: %v %v", removed, err)
	}
}

// Only what the actuator introduced is resumed, even next to other pauses.
func TestOnlyActuatorOwnedPauseIsResumed(t *testing.T) {
	p, spy, _ := newTestPauser()
	spy.PauseFetchTopics("other")
	spy.PauseFetchPartitions(map[string][]int32{"elsewhere": {9}})

	if _, _, err := p.Pause("k1", whole); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Resume("k1"); err != nil {
		t.Fatal(err)
	}
	if spy.TopicPaused("orders") {
		t.Error("owned pause not resumed")
	}
	if !spy.TopicPaused("other") || !spy.PartitionPaused("elsewhere", 9) {
		t.Error("unrelated pauses were resumed")
	}
}

// 7, 8: idempotency, including after recovery (keys are single-use).
func TestDuplicatePauseAndResumeAreOneMutation(t *testing.T) {
	p, spy, _ := newTestPauser()

	c1, at1, err := p.Pause("k1", whole)
	if err != nil || !c1 {
		t.Fatal(c1, err)
	}
	c2, at2, err := p.Pause("k1", whole)
	if err != nil || c2 || !at1.Equal(at2) {
		t.Fatalf("duplicate pause: %v %v %v", c2, at2, err)
	}
	if n := countCalls(spy, "PauseFetchTopics"); n != 1 {
		t.Fatalf("PauseFetchTopics invoked %d times", n)
	}

	if removed, err := p.Resume("k1"); err != nil || !removed {
		t.Fatal(removed, err)
	}
	if removed, err := p.Resume("k1"); err != nil || removed {
		t.Fatalf("duplicate resume: %v %v", removed, err)
	}
	if removed, err := p.Resume("never-applied"); err != nil || removed {
		t.Fatalf("resume of unknown key: %v %v", removed, err)
	}
	if n := countCalls(spy, "ResumeFetchTopics"); n != 1 {
		t.Fatalf("ResumeFetchTopics invoked %d times", n)
	}

	// A stale retry after recovery never re-pauses.
	if c, _, err := p.Pause("k1", whole); err != nil || c || spy.TopicPaused("orders") {
		t.Fatalf("stale retry re-paused: %v %v", c, err)
	}
	if _, _, err := p.Pause("k1", KafkaFetchScope{Topic: "orders", Partition: 1}); !errors.Is(err, ErrKafkaFetchKeyConflict) {
		t.Fatalf("same key, different scope: %v", err)
	}
	if _, _, err := p.Pause("k2", whole); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Pause("k3", KafkaFetchScope{Topic: "orders", Partition: 0}); !errors.Is(err, ErrKafkaFetchBusy) {
		t.Fatalf("overlapping pause stacked: %v", err)
	}
}

func countCalls(c *spyFetchClient, name string) int { return c.Count(name) }

// 9: after a controller restart the same non-secret key and scope reach the
// same target-side record: recovery still resumes only the owned pause.
func TestRestartReconcileFromNonSecretKey(t *testing.T) {
	p, spy, _ := newTestPauser()
	if _, _, err := p.Pause("ep1/F-KAFKA-CONSUMER-SLOWDOWN", whole); err != nil {
		t.Fatal(err)
	}

	// A new controller process re-resolves the target and knows only the key.
	in := p.Inspect("ep1/F-KAFKA-CONSUMER-SLOWDOWN")
	if !in.Found || !in.Active || !in.Owned || !in.Paused {
		t.Fatalf("inspection after restart %+v", in)
	}
	if c, _, err := p.Pause("ep1/F-KAFKA-CONSUMER-SLOWDOWN", whole); err != nil || c {
		t.Fatalf("re-inject after restart: %v %v", c, err)
	}
	if _, err := p.Resume("ep1/F-KAFKA-CONSUMER-SLOWDOWN"); err != nil {
		t.Fatal(err)
	}
	if spy.TopicPaused("orders") {
		t.Fatal("not resumed")
	}
	if in := p.Inspect("ep1/F-KAFKA-CONSUMER-SLOWDOWN"); !in.Found || in.Active || in.Paused || in.ClearedAt.IsZero() {
		t.Fatalf("inspection after recovery %+v", in)
	}
}

// An external resume is visible as "not paused": the actuation is not there.
func TestInspectReportsExternalResume(t *testing.T) {
	p, spy, _ := newTestPauser()
	if _, _, err := p.Pause("k1", whole); err != nil {
		t.Fatal(err)
	}
	spy.ResumeFetchTopics("orders")

	if in := p.Inspect("k1"); !in.Active || in.Paused {
		t.Fatalf("inspection %+v", in)
	}
}

func TestSampleRepresentsHeldPollAndRecovery(t *testing.T) {
	p, _, clk := newTestPauser()
	start := clk.t

	p.NotePollEntered() // consumer blocks in Poll before the fault
	clk.t = start.Add(time.Second)
	if _, _, err := p.Pause("k1", whole); err != nil {
		t.Fatal(err)
	}
	clk.t = start.Add(5 * time.Second)

	ex, af := p.Sample("k1", start.Add(2*time.Second), start.Add(4*time.Second))
	if ex != 1 || af != 1 {
		t.Fatalf("paused window exercised=%d affected=%d, want 1/1", ex, af)
	}

	clk.t = start.Add(6 * time.Second)
	if _, err := p.Resume("k1"); err != nil {
		t.Fatal(err)
	}
	p.NotePollReturned() // consumption resumes
	clk.t = start.Add(7 * time.Second)
	p.NotePollEntered()
	p.NotePollReturned()

	ex, af = p.Sample("k1", start.Add(7*time.Second), start.Add(9*time.Second))
	if ex != 1 || af != 0 {
		t.Fatalf("recovered window exercised=%d affected=%d, want 1/0", ex, af)
	}
	// A key never applied here is never affected; polls still count as exercised.
	if ex, af := p.Sample("unknown", start, start.Add(time.Hour)); ex != 2 || af != 0 {
		t.Fatalf("unknown key sampled %d/%d, want 2/0", ex, af)
	}
}

func TestPauseScopeValidation(t *testing.T) {
	p, spy, _ := newTestPauser()
	for _, s := range []KafkaFetchScope{{Topic: "", Partition: -1}, {Topic: "a b", Partition: -1}, {Topic: "a:9092", Partition: -1}, {Topic: "t", Partition: -2}} {
		if _, _, err := p.Pause("k", s); err == nil {
			t.Errorf("scope %+v accepted", s)
		}
	}
	if spy.Mutations() != 0 {
		t.Error("invalid scope reached the client")
	}
}

// 10, 11: the pause adapter introduces no offset, commit, seek, group, topic
// or second-client behaviour.
func TestPauseAdapterIntroducesNoOffsetGroupOrClientBehaviour(t *testing.T) {
	b, err := os.ReadFile("kafka_fetch_pause.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, banned := range []string{
		"CommitRecords", "CommitOffsets", "CommitMarkedOffsets", "MarkCommitRecords", "SetOffsets", "AddConsume",
		"PurgeTopicsFromClient", "kadm", "NewClient", "kgo.New", "DeleteTopics", "CreateTopics", "AlterConfigs",
		"LeaveGroup", "ForceRebalance", "OffsetForLeaderEpoch", "DeleteGroup", "SASL", "kgo.DialTLS", "tls.",
	} {
		if strings.Contains(src, banned) {
			t.Errorf("kafka_fetch_pause.go contains %q", banned)
		}
	}
	if strings.Contains(src, "github.com/twmb/franz-go") {
		t.Error("the pause adapter must not depend on kgo directly; it uses the narrow interface")
	}

	// The only edit to the existing session is counting Poll calls; Commit
	// and AllowRebalance are untouched.
	k, err := os.ReadFile("kafka.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(k), "pauser."); n != 2 {
		t.Errorf("kafka.go references the pauser %d times, want exactly the two poll counters", n)
	}
	if strings.Count(string(k), "kgo.NewClient") != 0 {
		t.Error("internal/queue must not create Kafka clients")
	}
}

func TestPauseMarkerPresent(t *testing.T) {
	b, err := os.ReadFile("kafka_fetch_pause.go")
	if err != nil {
		t.Fatal(err)
	}
	want := "// UNVERIFIED(F-KAFKA-CONSUMER-SLOWDOWN): provider plumbing implemented but never\n" +
		"// executed against a real broker. Registry-disabled until post-DAY4_FINAL qualification."
	if !strings.Contains(string(b), want) {
		t.Fatal("exact frozen UNVERIFIED marker missing")
	}
}
