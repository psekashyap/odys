package live

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kafkapause"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/queue"
)

const kafkaPod = "kafka-consumer-0"

func kafkaTarget() Target {
	return Target{Kind: actuator.KindKafka, Topic: "orders", Namespace: testNS, Pod: kafkaPod, Container: testContainer, ProbeURL: "http://probe.invalid"}
}

// kafkaNode is one simulated arena-node PROCESS: its own (fake) Kafka client
// pause state, in-process ownership state, hub and real loopback listener. A
// replaced pod is a new kafkaNode: the old client and its pauses are gone.
type kafkaNode struct {
	spy     *queue.FakeKafkaFetchClient
	pauser  *queue.KafkaFetchPauser
	hub     *kafkapause.Hub
	srv     *httptest.Server
	enabled bool
}

func newKafkaNode(t *testing.T, clk *clock, topic string) *kafkaNode {
	t.Helper()

	spy := queue.NewFakeKafkaFetchClient()
	p := queue.NewKafkaFetchPauser(spy, clk.now)
	h := kafkapause.NewHub()
	h.Register(topic, p)
	srv := httptest.NewServer(intervention.HandlerWithKafka(intervention.NewRegistry(clk.now), h))
	t.Cleanup(srv.Close)

	return &kafkaNode{spy: spy, pauser: p, hub: h, srv: srv, enabled: true}
}

// poll simulates the consumer entering (and leaving) a Poll.
func (n *kafkaNode) poll() {
	n.pauser.NotePollEntered()
	n.pauser.NotePollReturned()
}

// router is the kubectl seam: `exec ... /arena-node control kafka ...` reaches
// the current node exactly as the arena-node control subcommand would (the
// real loopback client against the real HTTP handler); everything else goes to
// the existing simulated cluster.
type router struct {
	base kubectl.Runner
	node *kafkaNode
}

func (r router) Run(ctx context.Context, args ...string) (kubectl.Result, error) {
	for i, a := range args {
		if a != "--" {
			continue
		}
		cmd := args[i+1:]
		if len(cmd) == 5 && cmd[0] == controlBinary && cmd[1] == "control" && cmd[2] == "kafka" {
			if !r.node.enabled {
				// Runtime control off: the subcommand prints nothing.
				return kubectl.Result{}, errors.New("exit status 1")
			}
			c := intervention.Client{Addr: r.node.srv.Listener.Addr().String(), HTTP: r.node.srv.Client()}
			resp, err := c.DoKafka(ctx, cmd[3], []byte(cmd[4]))
			var out []byte
			if resp.State != nil || resp.Created != nil || resp.Removed != nil || resp.Error != nil {
				out, _ = json.Marshal(resp)
			}

			return kubectl.Result{Stdout: out}, err
		}
	}

	return r.base.Run(ctx, args...)
}

// chainResolver is w.resolver() over the router, with the PRODUCTION Kafka
// opener: only the kubectl process beneath the exec adapter is substituted.
func chainResolver(w *world, node *kafkaNode) *Resolver {
	deps := ProductionDeps(func(string) string { return "" })
	deps.Kubectl = router{base: w.k, node: node}
	deps.Now = w.clk.now
	deps.Sleep = func(ctx context.Context, d time.Duration) error {
		w.clk.advance(d)
		w.k.makeReplacementsReady()

		return nil
	}
	deps.Getenv = func(string) string { return "" }
	deps.NewProber = func(t Target, _ RowLocker) Prober { return simProber{w: w, t: t} }

	r, err := NewResolver(w.cfg, deps)
	if err != nil {
		panic(err)
	}

	return r
}

func kafkaWorld(t *testing.T) (*world, *kafkaNode, *Resolver) {
	t.Helper()

	w := newWorld()
	w.cfg.Targets[refKafka] = kafkaTarget()
	// The consumer pod exists: a pause is bound to its identity (R3).
	w.k.addPod(kafkaPod, true)
	node := newKafkaNode(t, w.clk, "orders")

	return w, node, chainResolver(w, node)
}

func kafkaAct(w *world, r *Resolver) fault.Actuator {
	return regFor2(actuator.ActuatorKafkaConsumerSlowdown).New(actuator.Env{Resolver: r, Now: w.clk.now})
}

func regFor2(id string) actuator.Registration {
	for _, r := range actuator.UnverifiedRegistrations() {
		if r.Definition.ID == id {
			return r
		}
	}
	panic("no registration " + id)
}

func kafkaHandleFor(t *testing.T, w *world, r *Resolver, params map[string]int64) (fault.Actuator, fault.FaultHandle) {
	t.Helper()

	ph, err := r.Resolve(context.Background(), refKafka)
	if err != nil {
		t.Fatal(err)
	}
	act := kafkaAct(w, r)
	id := actuator.ActuatorKafkaConsumerSlowdown
	h, err := act.Prepare(context.Background(), fault.FaultSpec{
		EpisodeID: "ep1", FaultID: id, IdempotencyKey: fault.IdempotencyKeyFor("ep1", id),
		Params: params, Deadline: w.clk.now().Add(time.Hour),
	}, ph)
	if err != nil {
		t.Fatal(err)
	}

	return act, h
}

// 15, 16: production deps wire the real control path, and a correctly
// configured, enabled target is reachable (not UNREACHABLE) with no second
// Kafka client anywhere in the live package.
func TestProductionDepsWireKafkaControlAndResolverIsReachable(t *testing.T) {
	if ProductionDeps(func(string) string { return "" }).KafkaFetch == nil {
		t.Fatal("ProductionDeps.KafkaFetch is not wired")
	}

	_, _, r := kafkaWorld(t)
	h, err := r.Resolve(context.Background(), refKafka)
	if err != nil {
		t.Fatalf("configured, enabled kafka target: %v", err)
	}
	if _, ok := h.(*kafkaHandle); !ok {
		t.Fatalf("resolved %T", h)
	}

	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name(), "_test.go") || !strings.HasSuffix(f.Name(), ".go") {
			continue
		}
		b, _ := os.ReadFile(f.Name())
		src := string(b)
		for _, banned := range []string{"github.com/twmb/franz-go", "kgo.", "kadm.", "provider.NewFake", "NewFake("} {
			if strings.Contains(src, banned) {
				t.Errorf("%s contains %q", f.Name(), banned)
			}
		}
	}
}

// 14: with runtime control disabled the path fails closed: UNREACHABLE, an
// UNVERIFIABLE actuation, no fake and no mutation anywhere.
func TestDisabledRuntimeControlFailsClosedForKafka(t *testing.T) {
	w, node, r := kafkaWorld(t)
	node.enabled = false
	ctx := context.Background()

	act, h := kafkaHandleFor(t, w, r, map[string]int64{"partition": -1})
	st, err := act.Inject(ctx, h)
	if err != nil || st != episode.ActuationUnverifiable {
		t.Fatalf("inject with control disabled: %v %v", st, err)
	}
	if as, _, err := act.ObserveActuation(ctx, h); err != nil || as != episode.ActuationUnverifiable {
		t.Fatalf("observe: %v %v", as, err)
	}
	if err := act.Recover(ctx, h); !provider.ErrUnreachable.Is(err) {
		t.Fatalf("recover with control disabled: %v", err)
	}
	if node.spy.Mutations() != 0 {
		t.Fatalf("mutated while control was disabled: %v", node.spy.Calls())
	}

	// Unconfigured: no pod to reach at all is also unreachable, never faked.
	if _, err := openKafkaControl(ctx, refKafka, Target{Kind: actuator.KindKafka, Topic: "orders"}, nil); !provider.ErrUnreachable.Is(err) {
		t.Fatalf("unconfigured opener: %v", err)
	}
}

// Through the real chain: exec adapter -> control subcommand transport ->
// listener -> hub -> pauser -> the (fake) existing client. Duplicate inject is
// one pause, ownership is private and OWNED, and duplicate recover is safe.
func TestKafkaChainInjectRecoverIdempotentAndOwned(t *testing.T) {
	w, node, r := kafkaWorld(t)
	ctx := context.Background()
	node.spy.PauseFetchTopics("audit") // an unrelated, pre-existing pause
	base := node.spy.Count("PauseFetchTopics")

	act, h := kafkaHandleFor(t, w, r, map[string]int64{"partition": -1})
	if h.RecoveryMode != fault.ControllerReconcile {
		t.Fatalf("mode %s", h.RecoveryMode)
	}
	for i := 0; i < 2; i++ {
		if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationApplied {
			t.Fatalf("inject %d: %v %v", i, st, err)
		}
	}
	if n := node.spy.Count("PauseFetchTopics") - base; n != 1 {
		t.Fatalf("PauseFetchTopics issued %d times", n)
	}

	as, ev, err := act.ObserveActuation(ctx, h)
	if err != nil || as != episode.ActuationApplied || ev.Kind != fault.EvidenceActuation {
		t.Fatalf("actuation %v %v %+v", as, err, ev)
	}

	// The private control state says OWNED.
	ke, _ := r.deps.KafkaFetch(ctx, refKafka, kafkaTarget(), r.kube)
	st, err := ke.Inspect(ctx, intervention.KafkaInspectRequest{Key: string(h.IdempotencyKey), Topic: "orders"})
	if err != nil || st.Ownership != intervention.KafkaOwned || !st.Paused || st.Partition != -1 {
		t.Fatalf("private state %v %+v", err, st)
	}

	for i := 0; i < 2; i++ {
		if err := act.Recover(ctx, h); err != nil {
			t.Fatalf("recover %d: %v", i, err)
		}
	}
	if node.spy.TopicPaused("orders") || !node.spy.TopicPaused("audit") {
		t.Fatal("recovery must resume only the owned pause")
	}
	if n := node.spy.Count("ResumeFetchTopics"); n != 1 {
		t.Fatalf("ResumeFetchTopics issued %d times", n)
	}

	w.clk.advance(time.Second)
	node.poll()
	_, eev, err := act.ObserveEffect(ctx, h, fault.ObservationWindow{Start: w.clk.now().Add(-time.Minute), End: w.clk.now().Add(time.Second)})
	if err != nil || eev.Kind != fault.EvidenceEffect {
		t.Fatalf("effect evidence %v %+v", err, eev)
	}
}

// A pre-existing pause on the target is NOT_OWNED end to end: no Pause call,
// and recovery never resumes it.
func TestKafkaChainPreexistingPauseNotOwned(t *testing.T) {
	w, node, r := kafkaWorld(t)
	ctx := context.Background()
	node.spy.PauseFetchTopics("orders")
	before := node.spy.Mutations()

	act, h := kafkaHandleFor(t, w, r, map[string]int64{"partition": -1})
	if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject %v %v", st, err)
	}
	ke, _ := r.deps.KafkaFetch(ctx, refKafka, kafkaTarget(), r.kube)
	st, _ := ke.Inspect(ctx, intervention.KafkaInspectRequest{Key: string(h.IdempotencyKey), Topic: "orders"})
	if st.Ownership != intervention.KafkaNotOwned {
		t.Fatalf("ownership %s", st.Ownership)
	}
	if err := act.Recover(ctx, h); err != nil {
		t.Fatal(err)
	}
	if node.spy.Mutations() != before || !node.spy.TopicPaused("orders") {
		t.Fatalf("a pre-existing pause was touched: %v", node.spy.Calls())
	}
}

func journalHarness(t *testing.T, w *world) (*fault.Registry, controlstate.Store, fault.OperatorOptIn) {
	t.Helper()

	optIn, err := fault.NewOperatorOptIn("operator", actuator.ActuatorKafkaConsumerSlowdown)
	if err != nil {
		t.Fatal(err)
	}

	return nil, controlstate.NewFake(), optIn
}

func newController(t *testing.T, w *world, r *Resolver, store controlstate.Store, optIn fault.OperatorOptIn) (*fault.Controller, fault.Resolved) {
	t.Helper()

	reg := fault.NewRegistry()
	if err := actuator.RegisterUnverified(reg, actuator.Env{Resolver: r, Now: w.clk.now}); err != nil {
		t.Fatal(err)
	}
	resolve := func(id string) (fault.Resolved, error) { return reg.ResolveForProviderQualification(id, optIn) }
	c, err := fault.NewController(fault.ControllerConfig{Store: store, Resolve: resolve, Now: w.clk.now, RecoveryGrace: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	res, err := resolve(actuator.ActuatorKafkaConsumerSlowdown)
	if err != nil {
		t.Fatal(err)
	}

	return c, res
}

func kafkaSpec(w *world) fault.FaultSpec {
	id := actuator.ActuatorKafkaConsumerSlowdown

	return fault.FaultSpec{
		EpisodeID: "ep1", FaultID: id, IdempotencyKey: fault.IdempotencyKeyFor("ep1", id),
		Params: map[string]int64{"partition": -1}, Deadline: w.clk.now().Add(10 * time.Minute),
	}
}

// 12: a fresh controller against the SAME arena-node reconciles the ACTIVE
// journal: it removes the owned pause and never pauses again.
func TestKafkaControllerRestartSameNodeRemovesOwnedPauseWithoutRepause(t *testing.T) {
	w, node, r := kafkaWorld(t)
	ctx := context.Background()
	_, store, optIn := journalHarness(t, w)

	c1, res := newController(t, w, r, store, optIn)
	ph, err := r.Resolve(ctx, refKafka)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := c1.Inject(ctx, res, kafkaSpec(w), ph)
	if err != nil || rec.State != episode.FaultActive {
		t.Fatalf("inject: %v %+v", err, rec)
	}
	if !node.spy.TopicPaused("orders") || node.spy.Count("PauseFetchTopics") != 1 {
		t.Fatal("no owned pause after inject")
	}

	// Controller process vanishes. A fresh controller and resolver, same store, same node.
	r2 := chainResolver(w, node)
	c2, _ := newController(t, w, r2, store, optIn)
	if _, err := c2.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if node.spy.TopicPaused("orders") {
		t.Fatal("recovery did not remove the owned pause")
	}
	if n := node.spy.Count("PauseFetchTopics"); n != 1 {
		t.Fatalf("recovery issued a pause: PauseFetchTopics=%d", n)
	}
	if n := node.spy.Count("ResumeFetchTopics"); n != 1 {
		t.Fatalf("ResumeFetchTopics=%d", n)
	}

	// Duplicate resume by yet another controller is a no-op.
	c3, _ := newController(t, w, chainResolver(w, node), store, optIn)
	if _, err := c3.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if node.spy.Count("ResumeFetchTopics") != 1 || node.spy.Count("PauseFetchTopics") != 1 {
		t.Fatalf("duplicate reconciliation mutated: %v", node.spy.Calls())
	}
}

// 13: ARENA-NODE RESTART. The journal says ACTIVE; the old process (and its
// client, and the pause with it) is gone; the new process has an empty
// ownership registry and an unpaused client. A fresh controller must
// recognise the mutation is already absent, never re-apply or re-own it, and
// verify recovery only against the fresh target.
func TestKafkaArenaNodeRestartReconcilesWithoutReapplying(t *testing.T) {
	w, oldNode, r := kafkaWorld(t)
	ctx := context.Background()
	_, store, optIn := journalHarness(t, w)

	c1, res := newController(t, w, r, store, optIn)
	ph, _ := r.Resolve(ctx, refKafka)
	rec, err := c1.Inject(ctx, res, kafkaSpec(w), ph)
	if err != nil || rec.State != episode.FaultActive {
		t.Fatalf("inject: %v %+v", err, rec)
	}
	if !oldNode.spy.TopicPaused("orders") {
		t.Fatal("old process holds no pause")
	}
	key := controlstate.Key{EpisodeID: "ep1", FaultID: actuator.ActuatorKafkaConsumerSlowdown}

	// The pod is replaced: fresh client, empty ownership registry, no pause.
	newNode := newKafkaNode(t, w.clk, "orders")
	if newNode.spy.TopicPaused("orders") || newNode.spy.Mutations() != 0 {
		t.Fatal("fresh node is not clean")
	}
	r2 := chainResolver(w, newNode)
	c2, _ := newController(t, w, r2, store, optIn)

	// The fresh controller resumes: ACTIVE -> recovery requested -> the target
	// reports the mutation absent -> REMOVED.
	if _, err := c2.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	cur, err := store.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if cur.State != episode.FaultRemoved {
		t.Fatalf("state %s, want REMOVED (mutation already absent)", cur.State)
	}
	if newNode.spy.Mutations() != 0 {
		t.Fatalf("the fresh target was mutated: %v", newNode.spy.Calls())
	}

	// Verification needs traffic on the FRESH target after removal.
	w.clk.advance(2 * time.Second)
	newNode.poll()
	w.clk.advance(2 * time.Second)
	final, err := c2.Reconcile(ctx, key)
	if err != nil || final.State != episode.FaultRecoveryVerified || final.Recovery != episode.RecoveryRecovered {
		t.Fatalf("recovery verification: %v %+v", err, final)
	}
	if newNode.spy.Mutations() != 0 {
		t.Fatalf("recovery turned into reinjection: %v", newNode.spy.Calls())
	}

	// No ownership was recreated on the fresh process.
	ke, _ := r2.deps.KafkaFetch(ctx, refKafka, kafkaTarget(), r2.kube)
	st, err := ke.Inspect(ctx, intervention.KafkaInspectRequest{Key: string(fault.IdempotencyKeyFor("ep1", actuator.ActuatorKafkaConsumerSlowdown)), Topic: "orders"})
	if err != nil || st.Found || st.Ownership != intervention.KafkaAbsent || st.Paused {
		t.Fatalf("fresh process state %v %+v", err, st)
	}
}

// If the fresh target IS paused (by anything), recovery is not marked verified
// after an arena-node replacement.
func TestKafkaRestartRecoveryNotVerifiedWhileTargetPaused(t *testing.T) {
	w, _, r := kafkaWorld(t)
	ctx := context.Background()
	_, store, optIn := journalHarness(t, w)

	c1, res := newController(t, w, r, store, optIn)
	ph, _ := r.Resolve(ctx, refKafka)
	if _, err := c1.Inject(ctx, res, kafkaSpec(w), ph); err != nil {
		t.Fatal(err)
	}

	newNode := newKafkaNode(t, w.clk, "orders")
	newNode.spy.PauseFetchTopics("orders") // fresh client paused by something else
	before := newNode.spy.Mutations()
	c2, _ := newController(t, w, chainResolver(w, newNode), store, optIn)
	if _, err := c2.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	w.clk.advance(2 * time.Second)
	newNode.poll()
	w.clk.advance(2 * time.Second)
	key := controlstate.Key{EpisodeID: "ep1", FaultID: actuator.ActuatorKafkaConsumerSlowdown}
	final, err := c2.Reconcile(ctx, key)
	if err == nil && final.Recovery == episode.RecoveryRecovered {
		t.Fatalf("recovery verified against a paused target: %+v", final)
	}
	if newNode.spy.Mutations() != before {
		t.Fatal("the paused target was mutated by recovery")
	}
}
