package live

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

const (
	refKafka  provider.Ref = "kafka/orders"
	refRabbit provider.Ref = "rabbitmq/jobs"
	refMinIO  provider.Ref = "minio/objects"
)

func unverifiedWorld(t *testing.T) (*world, *Resolver, *kafkaNode) {
	t.Helper()

	w := newWorld()
	w.cfg.Targets[refKafka] = kafkaTarget()
	w.cfg.Targets[refRabbit] = Target{Kind: actuator.KindRabbitMQ, Namespace: testNS, Pod: "svc-a-0", Container: testContainer, Slot: "q0"}
	w.cfg.Targets[refMinIO] = Target{Kind: actuator.KindMinIO, Namespace: testNS, Pod: "svc-a-0", Container: testContainer, Slot: "d1"}

	node := newKafkaNode(t, w.clk, "orders")

	return w, chainResolver(w, node), node
}

func regFor(t *testing.T, id string) actuator.Registration {
	t.Helper()

	for _, r := range actuator.UnverifiedRegistrations() {
		if r.Definition.ID == id {
			return r
		}
	}
	t.Fatalf("no registration %s", id)

	return actuator.Registration{}
}

func prepare(t *testing.T, w *world, r *Resolver, id string, ref provider.Ref, params map[string]int64, ttl time.Duration) (fault.Actuator, fault.FaultHandle) {
	t.Helper()

	ctx := context.Background()
	ph, err := r.Resolve(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	act := regFor(t, id).New(actuator.Env{Resolver: r, Now: w.clk.now})
	h, err := act.Prepare(ctx, fault.FaultSpec{
		EpisodeID: "ep1", FaultID: id, IdempotencyKey: fault.IdempotencyKeyFor("ep1", id),
		Params: params, Deadline: w.clk.now().Add(ttl),
	}, ph)
	if err != nil {
		t.Fatal(err)
	}

	return act, h
}

// 12: Kafka does not resolve to the generic CONSUMER_SLOWDOWN control path.
func TestKafkaDoesNotResolveToGenericConsumerSlowdown(t *testing.T) {
	_, r, _ := unverifiedWorld(t)
	ctx := context.Background()

	kh, err := r.Resolve(ctx, refKafka)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := kh.(*kafkaHandle); !ok {
		t.Fatalf("kafka target resolved to %T", kh)
	}
	rh, err := r.Resolve(ctx, refRabbit)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rh.(*controlHandle); !ok {
		t.Fatalf("rabbit target resolved to %T", rh)
	}

	kdef := regFor(t, actuator.ActuatorKafkaConsumerSlowdown).Definition
	if _, ok := controlOps[kdef.Requirements.Operation]; ok {
		t.Fatalf("kafka operation %q is a generic runtime-control operation", kdef.Requirements.Operation)
	}
	for op, c := range controlOps {
		if strings.Contains(string(op), "kafka") {
			t.Errorf("controlOps has a kafka entry %q", op)
		}
		_ = c
	}
	if kdef.Requirements.Operation == regFor(t, actuator.ActuatorRabbitConsumerSlowdown).Definition.Requirements.Operation {
		t.Fatal("kafka and rabbit share an operation")
	}

	// The generic control path refuses the Kafka operation outright.
	ch := rh.(*controlHandle)
	_, err = ch.Apply(ctx, provider.Mutation{Key: "k", Operation: kdef.Requirements.Operation, Params: map[string]int64{"partition": -1}, Expiry: provider.ExpiryNone})
	if !errors.Is(err, provider.ErrInvalidMutation) {
		t.Fatalf("control handle accepted the kafka operation: %v", err)
	}

	src, err := os.ReadFile("consumer.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), `controlOps["kafka`) {
		t.Fatal("consumer.go maps a kafka operation")
	}
}

func TestKafkaHandleRefusesTargetNativeExpiryAndBadParams(t *testing.T) {
	_, r, _ := unverifiedWorld(t)
	ph, err := r.Resolve(context.Background(), refKafka)
	if err != nil {
		t.Fatal(err)
	}

	exp := time.Now().Add(time.Hour)
	for _, m := range []provider.Mutation{
		{Key: "k", Operation: OperationKafkaFetchPause, Params: map[string]int64{"partition": -1}, Expiry: provider.ExpiryTargetNative, ExpiresAt: exp},
		{Key: "k", Operation: OperationKafkaFetchPause, Params: map[string]int64{"partition": -2}, Expiry: provider.ExpiryNone},
		{Key: "k", Operation: OperationKafkaFetchPause, Params: map[string]int64{}, Expiry: provider.ExpiryNone},
		{Key: "k", Operation: "kafka.consumer_slowdown", Params: map[string]int64{"delay_ms": 5}, Expiry: provider.ExpiryTargetNative, ExpiresAt: exp},
	} {
		if _, err := ph.Apply(context.Background(), m); !errors.Is(err, provider.ErrInvalidMutation) {
			t.Errorf("mutation %+v accepted: %v", m, err)
		}
	}
}

func TestKafkaConfigTargetIsATopicNeverAnAddress(t *testing.T) {
	for _, topic := range []string{"", "broker:9092", "user@host", "a/b"} {
		tgt := kafkaTarget()
		tgt.Topic = topic
		c := Config{Targets: map[provider.Ref]Target{refKafka: tgt}}
		if err := c.Validate(); err == nil {
			t.Errorf("topic %q accepted", topic)
		}
	}
}

// RabbitMQ: q<N> slot only, bounded delay, absolute TTL removes it without a
// controller, and it never stacks.
func TestRabbitConsumerSlowdownSlotBoundsTTLAndNoStacking(t *testing.T) {
	w, r, _ := unverifiedWorld(t)
	ctx := context.Background()
	reg := w.k.registry("svc-a-0")

	act, h := prepare(t, w, r, actuator.ActuatorRabbitConsumerSlowdown, refRabbit, map[string]int64{"delay_ms": 100}, time.Minute)
	if h.RecoveryMode != fault.TargetNativeTTL {
		t.Fatalf("mode %s", h.RecoveryMode)
	}
	if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject %v %v", st, err)
	}
	if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("duplicate inject %v %v", st, err)
	}

	if d := reg.Consumer("q1"); d != 0 {
		t.Fatalf("other queue slot delayed %v", d)
	}
	if d := reg.Consumer("q0"); d != 100*time.Millisecond {
		t.Fatalf("targeted slot delay %v", d)
	}
	if d := reg.Request("x"); d.Delay != 0 {
		t.Fatal("consumer slowdown delayed ordinary business requests")
	}
	if d := reg.Datastore("d0"); d != 0 {
		t.Fatal("consumer slowdown delayed a datastore slot")
	}

	// A second, different key on the same slot never stacks.
	ph, _ := r.Resolve(ctx, refRabbit)
	_, err := ph.Apply(ctx, provider.Mutation{Key: "other", Operation: "rabbitmq.consumer_slowdown", Params: map[string]int64{"delay_ms": 50}, Expiry: provider.ExpiryTargetNative, ExpiresAt: w.clk.now().Add(time.Minute)})
	if !errors.Is(err, provider.ErrKeyConflict) {
		t.Fatalf("stacked slowdown: %v", err)
	}

	// TTL removes the delay with no controller involved.
	w.clk.advance(2 * time.Minute)
	if d := reg.Consumer("q0"); d != 0 {
		t.Fatalf("delay survived its deadline: %v", d)
	}
	st, ev, err := act.ObserveActuation(ctx, h)
	if err != nil || st != episode.ActuationNotApplied || ev.Kind != fault.EvidenceActuation {
		t.Fatalf("after ttl %v %v", st, err)
	}
	if err := act.Recover(ctx, h); err != nil {
		t.Fatal(err)
	}
	if err := act.Recover(ctx, h); err != nil {
		t.Fatalf("duplicate recover: %v", err)
	}

	// Slot bounds: a datastore slot or no slot is refused; delay is bounded.
	bad := map[provider.Ref]Target{
		"rabbitmq/dslot":  {Kind: actuator.KindRabbitMQ, Namespace: testNS, Pod: "svc-a-0", Container: testContainer, Slot: "d0"},
		"rabbitmq/noslot": {Kind: actuator.KindRabbitMQ, Namespace: testNS, Pod: "svc-a-0", Container: testContainer},
	}
	for ref, tgt := range bad {
		w.cfg.Targets[ref] = tgt
	}
	r2 := w.resolver()
	for ref := range bad {
		bh, err := r2.Resolve(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		_, err = bh.Apply(ctx, provider.Mutation{Key: "kb", Operation: "rabbitmq.consumer_slowdown", Params: map[string]int64{"delay_ms": 5}, Expiry: provider.ExpiryTargetNative, ExpiresAt: w.clk.now().Add(time.Minute)})
		if err == nil {
			t.Errorf("%s: wrong slot accepted", ref)
		}
	}
	if _, err := ph.Apply(ctx, provider.Mutation{Key: "big", Operation: "rabbitmq.consumer_slowdown", Params: map[string]int64{"delay_ms": 10001}, Expiry: provider.ExpiryTargetNative, ExpiresAt: w.clk.now().Add(time.Minute)}); err == nil {
		t.Error("unbounded delay accepted")
	}
}

// MinIO: d<N> slot only, no stacking, TTL removes it, and the mechanism is
// client-path latency (never a server effect).
func TestMinIOLatencySlotBoundsTTLAndClientPathEvidence(t *testing.T) {
	w, r, _ := unverifiedWorld(t)
	ctx := context.Background()
	reg := w.k.registry("svc-a-0")

	act, h := prepare(t, w, r, actuator.ActuatorMinIOLatency, refMinIO, map[string]int64{"latency_ms": 100}, time.Minute)
	if h.RecoveryMode != fault.TargetNativeTTL {
		t.Fatalf("mode %s", h.RecoveryMode)
	}
	for i := 0; i < 2; i++ {
		if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationApplied {
			t.Fatalf("inject %d: %v %v", i, st, err)
		}
	}
	if d := reg.Datastore("d0"); d != 0 {
		t.Fatalf("other slot delayed %v", d)
	}
	if d := reg.Datastore("d1"); d != 100*time.Millisecond {
		t.Fatalf("targeted slot delay %v", d)
	}
	if d := reg.Consumer("q0"); d != 0 {
		t.Fatal("MinIO latency delayed a consumer slot")
	}

	ph, _ := r.Resolve(ctx, refMinIO)
	if _, err := ph.Apply(ctx, provider.Mutation{Key: "other", Operation: "minio.latency", Params: map[string]int64{"latency_ms": 50}, Expiry: provider.ExpiryTargetNative, ExpiresAt: w.clk.now().Add(time.Minute)}); !errors.Is(err, provider.ErrKeyConflict) {
		t.Fatalf("stacked latency: %v", err)
	}

	w.clk.advance(time.Second)
	reg.Datastore("d1")
	es, ev, err := act.ObserveEffect(ctx, h, fault.ObservationWindow{Start: w.clk.now().Add(-time.Minute), End: w.clk.now().Add(time.Second)})
	if err != nil || es != episode.EffectObserved {
		t.Fatalf("effect %v %v", es, err)
	}
	for _, o := range ev.Observations {
		if strings.Contains(o.Signal, "server") || strings.Contains(o.Signal, "minio") {
			t.Errorf("evidence claims a MinIO server effect: %s", o.Signal)
		}
	}

	w.clk.advance(2 * time.Minute)
	if d := reg.Datastore("d1"); d != 0 {
		t.Fatalf("latency survived its deadline: %v", d)
	}

	w.cfg.Targets["minio/qslot"] = Target{Kind: actuator.KindMinIO, Namespace: testNS, Pod: "svc-a-0", Container: testContainer, Slot: "q0"}
	bh, err := w.resolver().Resolve(ctx, "minio/qslot")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bh.Apply(ctx, provider.Mutation{Key: "kq", Operation: "minio.latency", Params: map[string]int64{"latency_ms": 5}, Expiry: provider.ExpiryTargetNative, ExpiresAt: w.clk.now().Add(time.Minute)}); err == nil {
		t.Error("queue slot accepted for MinIO latency")
	}
}

// Nothing here can reach a second client stack or a destructive operation.
func TestUnverifiedProviderFilesAddNoClientStackOrDestructiveCalls(t *testing.T) {
	banned := []string{
		"minio-go", "amqp091", "github.com/twmb/franz-go", "kadm", "NewClient", "kgo.",
		"RemoveObject", "RemoveBucket", "MakeBucket", "PutObject", "PurgeQueue", "QueueDelete", "QueuePurge",
		"Cancel(", "Qos(", "Reconnect(", "reconnect(", "CommitRecords", "SetOffsets", "NET_ADMIN", "qdisc", "tc qdisc",
	}
	for _, f := range []string{"consumer.go", "objectstore.go", "kafka.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range banned {
			if strings.Contains(string(b), x) {
				t.Errorf("%s contains %q", f, x)
			}
		}
	}
}

// Exact-ID provider qualification through the live entry point requires the
// operator opt-in bound to that same ID, and never changes registry state.
func TestRunProviderQualificationRequiresExactIDOptIn(t *testing.T) {
	w, r, _ := unverifiedWorld(t)
	w.cfg.Qualify[actuator.ActuatorRabbitConsumerSlowdown] = refRabbit
	r = w.resolver()
	r.deps.NewProber = func(tg Target, _ RowLocker) Prober { return consumerProber{w: w, slot: tg.Slot} }

	if _, err := RunProviderQualification(context.Background(), actuator.ActuatorRabbitConsumerSlowdown, fault.OperatorOptIn{}, r); err == nil {
		t.Fatal("ran without opt-in")
	}
	wrong, _ := fault.NewOperatorOptIn("operator", actuator.ActuatorMinIOLatency)
	if _, err := RunProviderQualification(context.Background(), actuator.ActuatorRabbitConsumerSlowdown, wrong, r); err == nil {
		t.Fatal("ran with another actuator's opt-in")
	}
	good, _ := fault.NewOperatorOptIn("operator", actuator.ActuatorRabbitConsumerSlowdown)
	rep, err := RunProviderQualification(context.Background(), actuator.ActuatorRabbitConsumerSlowdown, good, r)
	if err != nil {
		t.Fatalf("%v\n%+v", err, rep)
	}
	if _, err := RunQualification(context.Background(), actuator.ActuatorRabbitConsumerSlowdown, r); err == nil {
		t.Fatal("the F1-F6 entry point ran an unverified actuator")
	}
}

// consumerProber stands in for ordinary messages reaching the consumer path.
type consumerProber struct {
	w    *world
	slot string
}

func (p consumerProber) Probe(context.Context) (bool, error) {
	return p.w.k.registry("svc-a-0").Consumer(p.slot) > 0, nil
}
