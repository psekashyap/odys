package live

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// CP9-GATE-B-SOURCE-REPAIR regression suite for late target binding and
// episode workload evidence. Everything above kubectl.Runner is real code:
// the Resolver, every provider.Handle, the shared kubectl adapter, the six
// F1-F6 actuator implementations and the arena-node intervention registry
// and control handler.

const (
	epNS        = "arena-ep-gb7"
	epContainer = "arena-node"
)

type epService struct {
	pods        []*simPod
	images      map[string]string
	annotations map[string]string
}

// epCluster simulates one generated episode world: several arena-node
// services in one namespace, each pod with its own runtime registry (the
// world carries runtime control), and the calls the in-world workload makes.
type epCluster struct {
	mu       sync.Mutex
	clk      *clock
	seq      int
	services map[string]*epService
	regs     map[string]*intervention.Registry
	// calls maps caller service -> slot -> callee, the private slot truth.
	calls map[string]map[string]string
	// badImage makes a callee running this image fail every call.
	badImage   string
	namespaces map[string]bool
	execs      []string
}

func newEpCluster(clk *clock) *epCluster {
	c := &epCluster{
		clk:        clk,
		services:   map[string]*epService{},
		regs:       map[string]*intervention.Registry{},
		namespaces: map[string]bool{},
		badImage:   badImage,
		calls: map[string]map[string]string{
			"svc-front":  {"c0": "svc-orders", "c1": "queue:events", "c2": "svc-cart"},
			"svc-cart":   {"c0": "svc-orders"},
			"svc-orders": {},
		},
	}
	for _, s := range []string{"svc-front", "svc-cart", "svc-orders"} {
		c.services[s] = &epService{images: map[string]string{epContainer: goodImage}, annotations: map[string]string{}}
		c.addPodLocked(s, true)
	}

	return c
}

func (c *epCluster) addPodLocked(service string, ready bool) *simPod {
	c.seq++
	p := &simPod{name: fmt.Sprintf("%s-%03d", service, c.seq), uid: fmt.Sprintf("uid-%d", c.seq), ready: ready}
	if ready {
		p.readyAt = c.clk.now()
	}
	svc := c.services[service]
	svc.pods = append(svc.pods, p)
	c.regs[p.name] = intervention.NewRegistry(c.clk.now)

	return p
}

func (c *epCluster) world() BoundWorld {
	return BoundWorld{Namespace: epNS, Calls: c.calls}
}

func (c *epCluster) podsOf(service string) []*simPod {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]*simPod(nil), c.services[service].pods...)
}

func (c *epCluster) readyPodsLocked(service string) []*simPod {
	var out []*simPod
	for _, p := range c.services[service].pods {
		if p.ready && !p.terminating {
			out = append(out, p)
		}
	}

	return out
}

func (c *epCluster) makeReady(service string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.services[service].pods {
		if !p.ready {
			p.readyAt = c.clk.now()
		}
		p.ready = true
	}
}

// tick is one step of the real in-world workload: every caller issues one
// call on each of its synchronous call slots; a call fails when its callee
// has no Ready pod or runs the registered bad image. Each callee pod that
// serves the call also sees one business request through its registry.
func (c *epCluster) tick() {
	c.mu.Lock()
	defer c.mu.Unlock()

	callers := make([]string, 0, len(c.calls))
	for s := range c.calls {
		callers = append(callers, s)
	}
	sort.Strings(callers)
	for _, caller := range callers {
		ready := c.readyPodsLocked(caller)
		if len(ready) == 0 {
			continue
		}
		reg := c.regs[ready[0].name]
		for slot, callee := range c.calls[caller] {
			svc, ok := c.services[callee]
			if !ok {
				continue
			}
			targets := c.readyPodsLocked(callee)
			failed := len(targets) == 0 || svc.images[epContainer] == c.badImage
			if !failed {
				if d := c.regs[targets[0].name].Request(""); d.Fail {
					failed = true
				}
			}
			reg.Downstream(slot, failed)
		}
	}
}

// drive runs n workload ticks, one second apart.
func (c *epCluster) drive(n int) {
	for i := 0; i < n; i++ {
		c.tick()
		c.clk.advance(time.Second)
	}
}

func (c *epCluster) deploymentJSON(service string) map[string]any {
	svc := c.services[service]
	containers := []map[string]any{}
	for name, img := range svc.images {
		containers = append(containers, map[string]any{"name": name, "image": img,
			"env": []map[string]string{{"name": "ARENA_RUNTIME_CONTROL", "value": "enabled"}}})
	}

	return map[string]any{
		"metadata": map[string]any{"annotations": svc.annotations},
		"spec": map[string]any{
			"selector": map[string]any{"matchLabels": map[string]string{"app.kubernetes.io/name": service}},
			"template": map[string]any{"spec": map[string]any{"containers": containers}},
		},
	}
}

func nsOf(args []string) string {
	for i, a := range args {
		if a == "-n" && i+1 < len(args) {
			return args[i+1]
		}
	}

	return ""
}

// Run implements kubectl.Runner.
func (c *epCluster) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.namespaces[nsOf(args)] = true
	if nsOf(args) != epNS {
		return kubectl.Result{}, fmt.Errorf("namespace %q does not exist", nsOf(args))
	}
	join := strings.Join(args, " ")
	serviceOfDeploy := func(a string) string { return strings.TrimPrefix(a, "deployment/") }

	switch {
	case strings.HasPrefix(join, "get deployment "):
		if _, ok := c.services[args[2]]; !ok {
			return kubectl.Result{}, errors.New("not found")
		}

		return kubectl.Result{Stdout: mustJSON(c.deploymentJSON(args[2]))}, nil

	case strings.HasPrefix(join, "get pods "):
		selector := args[5]
		service := strings.TrimPrefix(selector, "app.kubernetes.io/name=")
		items := []map[string]any{}
		if svc, ok := c.services[service]; ok {
			for _, p := range svc.pods {
				items = append(items, podJSON(p))
			}
		}

		return kubectl.Result{Stdout: mustJSON(map[string]any{"items": items})}, nil

	case strings.HasPrefix(join, "get pod "):
		for _, svc := range c.services {
			for _, p := range svc.pods {
				if p.name == args[2] {
					return kubectl.Result{Stdout: mustJSON(podJSON(p))}, nil
				}
			}
		}

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "delete pod "):
		for name, svc := range c.services {
			for i, p := range svc.pods {
				if p.name == args[2] {
					svc.pods = append(svc.pods[:i], svc.pods[i+1:]...)
					delete(c.regs, p.name)
					c.addPodLocked(name, false) // the controller recreates it, not yet Ready

					return kubectl.Result{}, nil
				}
			}
		}

		return kubectl.Result{}, errors.New("not found")

	case strings.HasPrefix(join, "annotate deployment/"):
		svc := c.services[serviceOfDeploy(args[1])]
		if strings.HasSuffix(args[2], "-") && !strings.Contains(args[2], "=") {
			delete(svc.annotations, strings.TrimSuffix(args[2], "-"))

			return kubectl.Result{}, nil
		}
		kv := strings.SplitN(args[2], "=", 2)
		svc.annotations[kv[0]] = kv[1]

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "set image deployment/"):
		svc := c.services[serviceOfDeploy(args[2])]
		kv := strings.SplitN(args[3], "=", 2)
		svc.images[kv[0]] = kv[1]

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "rollout status "):
		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "exec "):
		// exec -n ns pod -c container -- /arena-node control ACTION JSON
		pod, argv := args[3], args[7:]
		c.execs = append(c.execs, pod+" "+argv[2])
		reg := c.regs[pod]
		if reg == nil || len(argv) != 4 || argv[0] != "/arena-node" || argv[1] != "control" {
			return kubectl.Result{}, errors.New("kubectl command failed")
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/"+argv[2], strings.NewReader(argv[3]))
		req.RemoteAddr = "127.0.0.1:40000"
		rec := httptest.NewRecorder()
		intervention.Handler(reg).ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			return kubectl.Result{Stdout: rec.Body.Bytes()}, errors.New("kubectl command failed")
		}

		return kubectl.Result{Stdout: rec.Body.Bytes()}, nil
	}

	return kubectl.Result{}, fmt.Errorf("unexpected kubectl call: %s", join)
}

// episodeTargets is an episode configuration naming stable logical identity
// only: no namespace, no pod, no probe URL.
func episodeTargets() Config {
	return Config{Targets: map[provider.Ref]Target{
		"ep/orders-pods":    {Kind: provider.KindKubernetes, Scope: ScopeEpisode, Deployment: "svc-orders", Container: epContainer, ReplacementTimeoutSec: 30},
		"ep/orders-image":   {Kind: provider.KindKubernetes, Scope: ScopeEpisode, Deployment: "svc-orders", Container: epContainer, BadImages: map[string]string{"1": badImage}},
		"ep/orders-latency": {Kind: actuator.KindWorkloadControl, Scope: ScopeEpisode, Deployment: "svc-orders", Container: epContainer},
		"ep/front-pods":     {Kind: provider.KindKubernetes, Scope: ScopeEpisode, Deployment: "svc-front", Container: epContainer},
	}}
}

type epRig struct {
	clk *clock
	c   *epCluster
	r   *Resolver
}

func newEpRig(t *testing.T, cfg Config) *epRig {
	t.Helper()
	clk := newClock()
	c := newEpCluster(clk)
	r, err := NewResolver(cfg, Deps{Kubectl: c, Now: clk.now, Sleep: clk.sleep, Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatalf("resolver: %v", err)
	}

	return &epRig{clk: clk, c: c, r: r}
}

func (g *epRig) actuator(t *testing.T, id string) fault.Actuator {
	t.Helper()
	for _, reg := range actuator.Registrations() {
		if reg.Definition.ID == id {
			return reg.New(actuator.Env{Resolver: g.r, Now: g.clk.now})
		}
	}
	t.Fatalf("no actuator %s", id)

	return nil
}

func (g *epRig) prepare(t *testing.T, act fault.Actuator, id string, ref provider.Ref, params map[string]int64) fault.FaultHandle {
	t.Helper()
	ph, err := g.r.Resolve(context.Background(), ref)
	if err != nil {
		t.Fatalf("resolve %s: %v", ref, err)
	}
	h, err := act.Prepare(context.Background(), fault.FaultSpec{
		EpisodeID: "ep-gb7", FaultID: id, IdempotencyKey: fault.IdempotencyKeyFor("ep-gb7", id),
		Params: params, Deadline: g.clk.now().Add(10 * time.Minute),
	}, ph)
	if err != nil {
		t.Fatalf("prepare %s: %v", id, err)
	}

	return h
}

func obs(ev fault.Evidence, signal string) int64 {
	for _, o := range ev.Observations {
		if o.Signal == signal {
			return o.Value
		}
	}

	return -1
}

func (g *epRig) ledgerEmpty(t *testing.T) {
	t.Helper()
	g.r.ledger.mu.Lock()
	defer g.r.ledger.mu.Unlock()
	if len(g.r.ledger.samples) != 0 {
		t.Fatalf("the qualification probe ledger was written during an episode: %v", g.r.ledger.samples)
	}
}

// TestEpisodePodCrashLateBindsFromServiceIdentity (required test 1): an
// episode target names only the world service. Before the world exists it
// cannot be resolved at all; once bound, F1 crashes a pod of exactly that
// service, found in the episode namespace after DEPLOY/READY, and the choice
// is recorded for audit.
func TestEpisodePodCrashLateBindsFromServiceIdentity(t *testing.T) {
	t.Parallel()
	g := newEpRig(t, episodeTargets())

	// Before binding there is no target to point anything at.
	if _, err := g.r.Resolve(context.Background(), "ep/orders-pods"); err == nil {
		t.Fatal("an episode target resolved before the episode world was bound")
	}
	if err := g.r.BindEpisode(g.c.world()); err != nil {
		t.Fatalf("bind: %v", err)
	}

	// Two Ready replicas: the lowest-name Ready pod is chosen, deterministically.
	g.c.mu.Lock()
	extra := g.c.addPodLocked("svc-orders", true)
	g.c.mu.Unlock()
	orders := g.c.podsOf("svc-orders")
	want := orders[0]
	if extra.name < want.name {
		want = extra
	}
	front := g.c.podsOf("svc-front")[0]

	act := g.actuator(t, actuator.ActuatorPodCrash)
	h := g.prepare(t, act, actuator.ActuatorPodCrash, "ep/orders-pods", map[string]int64{"pod_count": 1})
	if h.ProviderRef != "ep/orders-pods" {
		t.Fatalf("handle ref %q", h.ProviderRef)
	}
	st, err := act.Inject(context.Background(), h)
	if err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}

	for _, p := range g.c.podsOf("svc-orders") {
		if p.name == want.name {
			t.Fatalf("pod %s was not crashed", want.name)
		}
	}
	if got := g.c.podsOf("svc-front"); len(got) != 1 || got[0].name != front.name {
		t.Fatal("a pod of another service was touched")
	}

	res := g.r.Resolutions()
	if len(res) != 1 || res[0].Pod != want.name || res[0].PodUID != want.uid || res[0].Service != "svc-orders" ||
		res[0].Namespace != epNS || res[0].Candidates != 2 || res[0].Key != h.IdempotencyKey {
		t.Fatalf("resolution audit %+v, want pod %s of 2 candidates", res, want.name)
	}

	// Repeating Inject never crashes a second pod.
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("repeat inject: %s %v", st, err)
	}
	if n := len(g.c.podsOf("svc-orders")); n != 2 {
		t.Fatalf("repeat inject changed the pod set: %d pods", n)
	}

	// Only the episode namespace was ever addressed.
	for ns := range g.c.namespaces {
		if ns != epNS {
			t.Fatalf("kubectl addressed namespace %q", ns)
		}
	}
}

// TestEpisodePodCrashFailsClosedWithoutAReadyPod: with no Ready pod to
// resolve, nothing is crashed and the actuation is UNVERIFIABLE, which the
// verdict turns into INVALID; it is never pointed at another service.
func TestEpisodePodCrashFailsClosedWithoutAReadyPod(t *testing.T) {
	t.Parallel()
	g := newEpRig(t, episodeTargets())
	if err := g.r.BindEpisode(g.c.world()); err != nil {
		t.Fatal(err)
	}
	g.c.mu.Lock()
	for _, p := range g.c.services["svc-orders"].pods {
		p.ready = false
	}
	g.c.mu.Unlock()

	act := g.actuator(t, actuator.ActuatorPodCrash)
	h := g.prepare(t, act, actuator.ActuatorPodCrash, "ep/orders-pods", map[string]int64{"pod_count": 1})
	st, err := act.Inject(context.Background(), h)
	if err != nil || st != episode.ActuationUnverifiable {
		t.Fatalf("inject: %s %v, want UNVERIFIABLE", st, err)
	}
	if n := len(g.c.podsOf("svc-orders")); n != 1 {
		t.Fatalf("a pod was deleted: %d left", n)
	}
	if len(g.r.Resolutions()) != 0 {
		t.Fatal("a resolution was recorded for a target that was not resolved")
	}
	v := episode.DeriveVerdict([]episode.FaultOutcome{{FaultID: actuator.ActuatorPodCrash, Expected: episode.ExpectedRequired, Actuation: st}})
	if v.Validity != episode.Invalid {
		t.Fatalf("verdict %+v", v)
	}
}

// TestEpisodePodCrashEffectAndRecoveryComeFromTheWorkload (required test 4):
// the effect and the recovery are observed from the calls the world's own
// callers made to the crashed service, never from qualification probes.
func TestEpisodePodCrashEffectAndRecoveryComeFromTheWorkload(t *testing.T) {
	t.Parallel()
	g := newEpRig(t, episodeTargets())
	if err := g.r.BindEpisode(g.c.world()); err != nil {
		t.Fatal(err)
	}

	g.c.drive(30) // BASELINE workload
	act := g.actuator(t, actuator.ActuatorPodCrash)
	h := g.prepare(t, act, actuator.ActuatorPodCrash, "ep/orders-pods", map[string]int64{"pod_count": 1})
	applied := g.clk.now()
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	g.c.drive(8) // the replacement is not Ready yet: calls to svc-orders fail
	g.c.makeReady("svc-orders")
	g.c.drive(20)

	w := fault.ObservationWindow{Start: applied, End: g.clk.now()}
	es, ev, err := act.ObserveEffect(context.Background(), h, w)
	if err != nil || es != episode.EffectObserved {
		t.Fatalf("effect: %s %v %+v", es, err, ev)
	}
	// svc-front c0 and svc-cart c0 call svc-orders: 2 calls per tick for 28 ticks.
	if obs(ev, "exercised_ops") != 56 || obs(ev, "crashed_path_ops") != 16 {
		t.Fatalf("effect evidence %+v, want 56 exercised and 16 failed calls", ev.Observations)
	}

	if err := act.Recover(context.Background(), h); err != nil {
		t.Fatalf("recover: %v", err)
	}
	removed := g.clk.now()
	g.c.drive(30)
	rs, rev, err := act.VerifyRecovery(context.Background(), h, fault.ObservationWindow{Start: removed, End: g.clk.now()})
	if err != nil || rs != episode.RecoveryRecovered {
		t.Fatalf("recovery: %s %v %+v", rs, err, rev)
	}
	if obs(rev, "exercised_ops") != 60 || obs(rev, "crashed_path_ops") != 0 {
		t.Fatalf("recovery evidence %+v", rev.Observations)
	}
	g.ledgerEmpty(t)
}

// TestEpisodeZeroExercisedOperationsStayInvalid (required test 5): a window
// in which the workload never exercised the path is not an effect, and a
// service no in-world caller reaches has no evidence at all. Both make the
// episode INVALID; neither is silently counted as success.
func TestEpisodeZeroExercisedOperationsStayInvalid(t *testing.T) {
	t.Parallel()
	g := newEpRig(t, episodeTargets())
	if err := g.r.BindEpisode(g.c.world()); err != nil {
		t.Fatal(err)
	}

	act := g.actuator(t, actuator.ActuatorPodCrash)
	h := g.prepare(t, act, actuator.ActuatorPodCrash, "ep/orders-pods", map[string]int64{"pod_count": 1})
	applied := g.clk.now()
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	g.clk.advance(time.Minute) // no workload at all

	es, ev, err := act.ObserveEffect(context.Background(), h, fault.ObservationWindow{Start: applied, End: g.clk.now()})
	if err != nil || es != episode.EffectNotObserved || obs(ev, "exercised_ops") != 0 {
		t.Fatalf("zero-operation effect: %s %v %+v", es, err, ev.Observations)
	}
	v := episode.DeriveVerdict([]episode.FaultOutcome{{
		FaultID: actuator.ActuatorPodCrash, Expected: episode.ExpectedRequired,
		Actuation: episode.ActuationApplied, Effect: es, Recovery: episode.RecoveryRecovered,
	}})
	if v.Validity != episode.Invalid || v.Reasons[0].Code != episode.ReasonRequiredEffectNotObserved {
		t.Fatalf("zero exercised operations produced %+v", v)
	}

	// svc-front has no in-world caller (only the traffic generator reaches
	// it), so there is no workload evidence path: UNVERIFIABLE.
	act2 := g.actuator(t, actuator.ActuatorPodCrash)
	h2 := g.prepare(t, act2, actuator.ActuatorPodCrash, "ep/front-pods", map[string]int64{"pod_count": 1})
	h2.IdempotencyKey = "ep-gb7/F-POD-CRASH-front"
	g.c.drive(10)
	es2, _, err := act2.ObserveEffect(context.Background(), h2, fault.ObservationWindow{Start: applied, End: g.clk.now()})
	if err != nil || es2 != episode.EffectUnverifiable {
		t.Fatalf("callerless service effect: %s %v, want UNVERIFIABLE", es2, err)
	}
	g.ledgerEmpty(t)
}

// TestEpisodeServiceLatencyUsesTheWorldRuntimeControl (required tests 3/4
// at the provider seam): a generated world's arena-node carries the runtime
// control listener, so F2 needs no setup step; the pod is late-bound, and
// both effect and recovery are counted from the workload's own requests.
func TestEpisodeServiceLatencyUsesTheWorldRuntimeControl(t *testing.T) {
	t.Parallel()
	g := newEpRig(t, episodeTargets())
	if err := g.r.BindEpisode(g.c.world()); err != nil {
		t.Fatal(err)
	}
	pod := g.c.podsOf("svc-orders")[0].name

	g.c.drive(10)
	act := g.actuator(t, actuator.ActuatorServiceLatency)
	h := g.prepare(t, act, actuator.ActuatorServiceLatency, "ep/orders-latency", map[string]int64{"latency_ms": 200})
	applied := g.clk.now()
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	g.c.drive(20)
	es, ev, err := act.ObserveEffect(context.Background(), h, fault.ObservationWindow{Start: applied, End: g.clk.now()})
	if err != nil || es != episode.EffectObserved || obs(ev, "exercised_ops") != 40 || obs(ev, "delayed_ops") != 40 {
		t.Fatalf("effect: %s %v %+v", es, err, ev.Observations)
	}
	if err := act.Recover(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	removed := g.clk.now()
	g.c.drive(20)
	rs, rev, err := act.VerifyRecovery(context.Background(), h, fault.ObservationWindow{Start: removed, End: g.clk.now()})
	if err != nil || rs != episode.RecoveryRecovered || obs(rev, "delayed_ops") != 0 {
		t.Fatalf("recovery: %s %v %+v", rs, err, rev.Observations)
	}
	// The runtime registry is clean again: nothing remains active.
	if st := g.c.regs[pod].Inspect(string(h.IdempotencyKey), time.Time{}, time.Time{}); st.Active {
		t.Fatal("the intervention is still active after recovery")
	}
	if res := g.r.Resolutions(); len(res) != 1 || res[0].Pod != pod || res[0].Namespace != epNS {
		t.Fatalf("resolution audit %+v", res)
	}
	g.ledgerEmpty(t)
}

// TestEpisodeBadDeployEffectAndRecoveryComeFromTheWorkload: F6's bad image
// is seen by the callers' failed calls, and the restored image by their
// successful ones.
func TestEpisodeBadDeployEffectAndRecoveryComeFromTheWorkload(t *testing.T) {
	t.Parallel()
	g := newEpRig(t, episodeTargets())
	if err := g.r.BindEpisode(g.c.world()); err != nil {
		t.Fatal(err)
	}

	g.c.drive(10)
	act := g.actuator(t, actuator.ActuatorBadDeploy)
	h := g.prepare(t, act, actuator.ActuatorBadDeploy, "ep/orders-image", map[string]int64{"bad_variant": 1, "restore_on_recover": 1})
	applied := g.clk.now()
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	g.c.drive(15)
	es, ev, err := act.ObserveEffect(context.Background(), h, fault.ObservationWindow{Start: applied, End: g.clk.now()})
	if err != nil || es != episode.EffectObserved || obs(ev, "bad_image_ops") != 30 {
		t.Fatalf("effect: %s %v %+v", es, err, ev.Observations)
	}
	if err := act.Recover(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	removed := g.clk.now()
	g.c.drive(15)
	rs, rev, err := act.VerifyRecovery(context.Background(), h, fault.ObservationWindow{Start: removed, End: g.clk.now()})
	if err != nil || rs != episode.RecoveryRecovered || obs(rev, "exercised_ops") != 30 || obs(rev, "bad_image_ops") != 0 {
		t.Fatalf("recovery: %s %v %+v", rs, err, rev.Observations)
	}
	g.ledgerEmpty(t)
}

// TestEpisodeModeNeverReadsQualificationProbes: once bound to an episode,
// even a ledger full of degraded qualification probes is never evidence:
// a fixed kube target and a PostgreSQL target report no evidence path, and
// Drive refuses to run.
func TestEpisodeModeNeverReadsQualificationProbes(t *testing.T) {
	t.Parallel()
	cfg := episodeTargets()
	cfg.Targets["fixed/orders"] = Target{Kind: provider.KindKubernetes, Namespace: epNS, Deployment: "svc-orders", Container: epContainer, Pod: "svc-orders-003", ProbeURL: "http://svc-orders:8080/work"}
	cfg.Targets["fixed/pg"] = Target{Kind: provider.KindPostgreSQL, PostgresDSNEnv: "ARENA_TEST_DSN"}
	g := newEpRig(t, cfg)
	w := newPGWorld(g.clk)
	g.r.deps.Getenv = func(string) string { return "postgres://unused" }
	g.r.deps.OpenPostgres = func(context.Context, string) (RowLocker, func() error, error) { return w.locker(), nil, nil }

	from := g.clk.now()
	for _, ref := range []provider.Ref{"fixed/orders", "fixed/pg"} {
		for i := 0; i < 10; i++ {
			g.r.ledger.record(ref, g.clk.now(), true)
			g.clk.advance(time.Second)
		}
	}
	to := g.clk.now()

	// Qualification mode still reads them (the Gate-A contract).
	ph, err := g.r.Resolve(context.Background(), "fixed/orders")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := ph.Sample(context.Background(), "k", from, to); err != nil || s.Affected != 10 {
		t.Fatalf("qualification sample %+v %v", s, err)
	}

	if err := g.r.BindEpisode(g.c.world()); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []provider.Ref{"fixed/orders", "fixed/pg"} {
		ph, err := g.r.Resolve(context.Background(), ref)
		if err != nil {
			t.Fatalf("resolve %s: %v", ref, err)
		}
		s, err := ph.Sample(context.Background(), "k", from, to)
		if !provider.ErrUnreachable.Is(err) || s != (provider.Sample{}) {
			t.Fatalf("%s: episode-mode sample %+v %v; the probe ledger must not be evidence", ref, s, err)
		}
	}
	if err := g.r.Drive(context.Background(), "fixed/orders", time.Second, time.Millisecond); err == nil {
		t.Fatal("qualification probes were driven while bound to an episode")
	}
	if err := g.r.Drive(context.Background(), "ep/orders-pods", time.Second, time.Millisecond); err == nil {
		t.Fatal("qualification probes were driven against an episode target")
	}
}

// TestEpisodeBindingIsOnceAndHostileInputIsRefused.
func TestEpisodeBindingIsOnceAndHostileInputIsRefused(t *testing.T) {
	t.Parallel()
	g := newEpRig(t, episodeTargets())

	for name, w := range map[string]BoundWorld{
		"namespace":       {Namespace: "Arena_EP", Calls: nil},
		"empty namespace": {Namespace: ""},
		"service":         {Namespace: epNS, Calls: map[string]map[string]string{"../etc": {"c0": "svc-a"}}},
		"slot":            {Namespace: epNS, Calls: map[string]map[string]string{"svc-a": {"d0": "svc-b"}}},
		"routing slot":    {Namespace: epNS, Calls: map[string]map[string]string{"svc-a": {"r0": "svc-b"}}},
	} {
		if err := g.r.BindEpisode(w); !errors.Is(err, ErrEpisodeBinding) {
			t.Errorf("%s: bind accepted (%v)", name, err)
		}
	}

	if err := g.r.BindEpisode(g.c.world()); err != nil {
		t.Fatal(err)
	}
	if err := g.r.BindEpisode(g.c.world()); err != nil {
		t.Fatalf("re-binding the identical world: %v", err)
	}
	if err := g.r.BindEpisode(BoundWorld{Namespace: "arena-ep-other", Calls: g.c.calls}); !errors.Is(err, ErrEpisodeBinding) {
		t.Fatalf("rebinding to another world: %v", err)
	}
}

// TestEpisodeTargetConfigurationIsLogicalIdentityOnly: an episode target can
// never carry a namespace, pod, probe, DSN or setup step; a datastore target
// needs its dN slot; the IMPLEMENTED_UNVERIFIED provider kinds cannot be
// episode-scoped; Gate A can
// never qualify an episode target; and a Gate-B binding must name an episode
// target of the same service and slot.
func TestEpisodeTargetConfigurationIsLogicalIdentityOnly(t *testing.T) {
	t.Parallel()

	base := Target{Kind: provider.KindKubernetes, Scope: ScopeEpisode, Deployment: "svc-orders", Container: epContainer}
	if err := base.validate(); err != nil {
		t.Fatalf("a minimal episode target is refused: %v", err)
	}
	for name, mutate := range map[string]func(*Target){
		"namespace":        func(t *Target) { t.Namespace = epNS },
		"pod":              func(t *Target) { t.Pod = "svc-orders-1" },
		"probe":            func(t *Target) { t.ProbeURL = "http://svc-orders:8080/work" },
		"slow":             func(t *Target) { t.SlowAfterMs = 100 },
		"setup":            func(t *Target) { t.EnableRuntimeControl = true },
		"no service":       func(t *Target) { t.Deployment = "" },
		"bad service":      func(t *Target) { t.Deployment = "svc_orders;rm" },
		"postgres no slot": func(t *Target) { t.Kind = provider.KindPostgreSQL },
		"postgres q slot":  func(t *Target) { t.Kind = provider.KindPostgreSQL; t.Slot = "q0" },
		"kafka":            func(t *Target) { t.Kind = actuator.KindKafka },
		"rabbitmq":         func(t *Target) { t.Kind = actuator.KindRabbitMQ },
		"minio":            func(t *Target) { t.Kind = actuator.KindMinIO },
		"redis no slot":    func(t *Target) { t.Kind = provider.KindRedis },
		"unknown scope":    func(t *Target) { t.Scope = "cluster" },
		"dsn":              func(t *Target) { t.PostgresDSNEnv = "X" },
	} {
		tt := base
		mutate(&tt)
		if err := tt.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	pgTarget := Target{Kind: provider.KindPostgreSQL, Scope: ScopeEpisode, Deployment: "svc-orders", Slot: "d0", Container: epContainer}
	if err := pgTarget.validate(); err != nil {
		t.Fatalf("an episode PostgreSQL target by logical slot is refused: %v", err)
	}

	cfg := Config{
		Targets: map[provider.Ref]Target{"ep/orders": base},
		Qualify: map[string]provider.Ref{actuator.ActuatorPodCrash: "ep/orders"},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Gate A may qualify an episode-scoped target")
	}

	world := EpisodeWorld{Seed: 1, Regime: "r", GeneratorSHA: "g", WorldSchemaVersion: "v1", GenerationConfigVersion: "v4",
		LoadProfile: "HEALTHY_NORMAL", ProfileName: "p", ArenaImageRepository: "repo", ArenaImageDigest: "sha256:x", ClusterCPUMilli: 1, ClusterMemoryMiB: 1, ClusterPods: 1}
	sound := Config{Targets: map[provider.Ref]Target{"ep/orders": base}, Episode: &EpisodeConfig{World: world,
		Faults: map[string]EpisodeFaultBinding{actuator.ActuatorPodCrash: {Ref: "ep/orders", Service: "svc-orders"}}}}
	if err := sound.Validate(); err != nil {
		t.Fatalf("the sound baseline binding is refused, so the cases below prove nothing: %v", err)
	}
	fixed := Target{Kind: provider.KindKubernetes, Namespace: epNS, Deployment: "svc-orders", Container: epContainer}
	for name, c := range map[string]Config{
		"fixed target": {Targets: map[provider.Ref]Target{"f/orders": fixed}, Episode: &EpisodeConfig{World: world,
			Faults: map[string]EpisodeFaultBinding{actuator.ActuatorPodCrash: {Ref: "f/orders", Service: "svc-orders"}}}},
		"other service": {Targets: map[provider.Ref]Target{"ep/orders": base}, Episode: &EpisodeConfig{World: world,
			Faults: map[string]EpisodeFaultBinding{actuator.ActuatorPodCrash: {Ref: "ep/orders", Service: "svc-cart"}}}},
		"other slot": {Targets: map[provider.Ref]Target{"ep/orders": base}, Episode: &EpisodeConfig{World: world,
			Faults: map[string]EpisodeFaultBinding{actuator.ActuatorPodCrash: {Ref: "ep/orders", Service: "svc-orders", Slot: "d1"}}}},
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%s: an unsound episode binding validated", name)
		}
	}
}

// TestExactPodQualificationTargetingIsUnchanged (required tests 2 and 11): a
// fixed target still crashes exactly its configured pod even when a
// lower-named Ready pod exists, a fixed target with no pod is still refused,
// and qualification still reads its own probes.
func TestExactPodQualificationTargetingIsUnchanged(t *testing.T) {
	t.Parallel()
	cfg := Config{Targets: map[provider.Ref]Target{
		"q/exact":  {Kind: provider.KindKubernetes, Namespace: epNS, Deployment: "svc-orders", Container: epContainer},
		"q/no-pod": {Kind: provider.KindKubernetes, Namespace: epNS, Deployment: "svc-orders", Container: epContainer},
	}}
	g := newEpRig(t, cfg)
	g.c.mu.Lock()
	g.c.addPodLocked("svc-orders", true)
	g.c.mu.Unlock()
	pods := g.c.podsOf("svc-orders")
	exact := pods[len(pods)-1] // the highest-named pod: late binding would not pick it
	tt := cfg.Targets["q/exact"]
	tt.Pod = exact.name
	g.r.cfg.Targets["q/exact"] = tt

	act := g.actuator(t, actuator.ActuatorPodCrash)
	h := g.prepare(t, act, actuator.ActuatorPodCrash, "q/exact", map[string]int64{"pod_count": 1})
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	for _, p := range g.c.podsOf("svc-orders") {
		if p.name == exact.name {
			t.Fatal("the configured pod was not the one crashed")
		}
	}
	if n := len(g.c.podsOf("svc-orders")); n != 2 {
		t.Fatalf("%d pods; exactly one must have been crashed and replaced", n)
	}
	if len(g.r.Resolutions()) != 0 {
		t.Fatal("an exact-pod target was late-bound")
	}

	act2 := g.actuator(t, actuator.ActuatorPodCrash)
	h2 := g.prepare(t, act2, actuator.ActuatorPodCrash, "q/no-pod", map[string]int64{"pod_count": 1})
	h2.IdempotencyKey = "ep-gb7/no-pod"
	if _, err := act2.Inject(context.Background(), h2); err == nil {
		t.Fatal("a fixed target with no configured pod was crashed")
	}
}
