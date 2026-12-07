// Package harnesstest is the offline, fake-backed environment for the
// episode harness: a scaled virtual clock and a deterministic fake
// provisional world over provider.Fake. It exists for tests only and is
// imported by no command or production package (pinned by
// TestHarnessTestIsImportedByTestsOnly).
//
// It deliberately holds no registry, registration or qualification code:
// tests that need QUALIFIED actuators register them themselves, in test
// files, as the frozen qualification rules permit.
package harnesstest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/remediationaudit"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Base is the virtual instant every ScaledClock starts at.
var Base = time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

// ScaledClock is virtual time running Factor times faster than real time:
// a 12-minute observation window passes in 720ms at Factor 1000. Ordering
// between concurrent fault drivers is real-time ordering, so overlapping
// faults genuinely overlap.
//
// A ScaledClock made by NewSteppedClock is instead a discrete-event clock
// (stepped.go): virtual time moves only when the process is quiescent.
type ScaledClock struct {
	base      time.Time
	realStart time.Time
	factor    time.Duration
	step      *stepper
}

func NewScaledClock(factor int) *ScaledClock {
	return &ScaledClock{base: Base, realStart: time.Now(), factor: time.Duration(factor)}
}

func (c *ScaledClock) Now() time.Time {
	if c.step != nil {
		return c.step.Now()
	}

	return c.base.Add(time.Since(c.realStart) * c.factor)
}

func (c *ScaledClock) SleepUntil(ctx context.Context, t time.Time) error {
	if c.step != nil {
		return c.step.SleepUntil(ctx, t)
	}
	for {
		d := t.Sub(c.Now())
		if d <= 0 {
			return ctx.Err()
		}
		timer := time.NewTimer(d/c.factor + time.Microsecond)
		select {
		case <-ctx.Done():
			timer.Stop()

			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Targets of the fake provisional world (FrontDoor -> two separated paths:
// svc-orders -> orders-db and svc-cart -> cart-cache).
const (
	RefOrdersDB     provider.Ref = "postgresql/orders-db"
	RefCartCache    provider.Ref = "redis/cart-cache"
	RefOrdersPods   provider.Ref = "kubernetes/svc-orders"
	RefFrontPods    provider.Ref = "kubernetes/svc-front"
	RefCartControl  provider.Ref = "workload-control/svc-cart"
	RefFrontControl provider.Ref = "workload-control/svc-front"
)

// Seeds and world identity of the fake world. They are distinctive so a
// leak into any Brain-visible byte is detectable.
const (
	WorldSeed = 910000001
	WorldGen  = "gen-harnesstest-7c1e"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))

	return hex.EncodeToString(h[:])
}

// FakeWorld is what the fake environment materializes.
func FakeWorld() episodeharness.World {
	return episodeharness.World{
		Seed:                     WorldSeed,
		Namespace:                "arena-harnesstest",
		MaterializedBundleSHA256: sum("harnesstest-materialized-bundle"),
		Identity: evaluator.WorldIdentity{
			WorldBundleSHA256: sum("harnesstest-world-bundle"),
			WorldTruthSHA256:  sum("harnesstest-world-truth"),
			GeneratorSHA:      WorldGen,
		},
		// The front door calls two separated paths, so svc-orders (and its
		// orders-db) and svc-cart (and its cart-cache) are provably
		// independent in the world's dependency graph (F1-10).
		Slots: map[string]config.SlotGroundTruth{
			"svc-front":  {Calls: map[string]string{"c0": "svc-orders", "c1": "svc-cart"}},
			"svc-orders": {Datastores: map[string]string{"d0": "orders-db"}},
			"svc-cart":   {Datastores: map[string]string{"d0": "cart-cache"}},
		},
	}
}

var targets = map[provider.Ref]provider.Kind{
	RefOrdersDB:     provider.KindPostgreSQL,
	RefCartCache:    provider.KindRedis,
	RefOrdersPods:   provider.KindKubernetes,
	RefFrontPods:    provider.KindKubernetes,
	RefCartControl:  actuator.KindWorkloadControl,
	RefFrontControl: actuator.KindWorkloadControl,
}

// Choice binds one F1-F6 actuator to its fake-world target with in-bound
// parameters. It panics on an unknown ID: tests name IDs explicitly.
func Choice(faultID string) episodeharness.FaultChoice {
	c, ok := map[string]episodeharness.FaultChoice{
		actuator.ActuatorPodCrash: {
			Target: evaluator.FaultTarget{Service: "svc-orders", ProviderKind: provider.KindKubernetes, ProviderRef: RefOrdersPods},
			Params: map[string]int64{"pod_count": 1},
		},
		actuator.ActuatorServiceLatency: {
			Target: evaluator.FaultTarget{Service: "svc-cart", ProviderKind: actuator.KindWorkloadControl, ProviderRef: RefCartControl},
			Params: map[string]int64{"latency_ms": 250},
		},
		actuator.ActuatorErrorRate: {
			Target: evaluator.FaultTarget{Service: "svc-front", ProviderKind: actuator.KindWorkloadControl, ProviderRef: RefFrontControl},
			Params: map[string]int64{"error_ppm": 100000},
		},
		actuator.ActuatorPostgresLock: {
			Target: evaluator.FaultTarget{Service: "svc-orders", Slot: "d0", ProviderKind: provider.KindPostgreSQL, ProviderRef: RefOrdersDB},
			Params: map[string]int64{"hold_ms": 5000, "lock_rows": 1},
		},
		actuator.ActuatorRedisLatency: {
			Target: evaluator.FaultTarget{Service: "svc-cart", Slot: "d0", ProviderKind: provider.KindRedis, ProviderRef: RefCartCache},
			Params: map[string]int64{"latency_ms": 200},
		},
		actuator.ActuatorBadDeploy: {
			Target: evaluator.FaultTarget{Service: "svc-front", ProviderKind: provider.KindKubernetes, ProviderRef: RefFrontPods},
			Params: map[string]int64{"bad_variant": 1, "restore_on_recover": 1},
		},
	}[faultID]
	if !ok {
		panic("harnesstest: no fake-world choice for " + faultID)
	}
	c.FaultID = faultID

	return c
}

// Stage names the environment calls, for recording and failure injection.
type Stage string

const (
	StageMaterialize Stage = "materialize"
	StageDeploy      Stage = "deploy"
	StageWarm        Stage = "warm"
	StageBaseline    Stage = "baseline"
	StageTraffic     Stage = "traffic"
	StageCollect     Stage = "collect"
	StageDestroy     Stage = "destroy"
)

// Plane names one observation plane.
type Plane string

const (
	PlaneLogs       Plane = "logs"
	PlaneMetrics    Plane = "metrics"
	PlaneTraces     Plane = "traces"
	PlaneKubernetes Plane = "kubernetes"
)

// PresenceSample is which targets held a present mutation at one traffic
// tick.
type PresenceSample struct {
	At      time.Time
	Present []provider.Ref
}

// Environment is the fake provisional environment.
type Environment struct {
	Clock    *ScaledClock
	Provider *provider.Fake
	// Fail makes a stage return its error.
	Fail map[Stage]error
	// UnreachableAfter makes a target unreachable from this offset after the
	// start of OBSERVING onwards.
	UnreachableAfter map[provider.Ref]time.Duration
	// Incomplete reports a plane INCOMPLETE, covering only the first given
	// duration of the window (records outside it are not collected).
	Incomplete map[Plane]time.Duration
	// Unavailable reports a plane UNAVAILABLE, with no records.
	Unavailable map[Plane]bool

	// BaselinePolicy is the required-telemetry policy the runner handed to
	// baseline admission.
	BaselinePolicy episodeharness.TelemetryPolicy
	// World, when set, is materialized instead of FakeWorld (C14 DC-1 tests
	// need a caller -> callee topology over the same fake targets).
	World *episodeharness.World
	// Targeted is the V2 targeted load the fake world drives
	// (episodeharness.TargetedLoadReporter); none by default.
	Targeted []worldgen.TargetedStream
	// RemediationTargets names, per fake target, what an ODYS remediation
	// of it acts on (episodeharness.RemediationTargeter); none by default.
	RemediationTargets map[provider.Ref]remediationaudit.Target

	mu       sync.Mutex
	calls    []Stage
	start    time.Time
	presence []PresenceSample
}

func NewEnvironment(clock *ScaledClock) *Environment {
	p := provider.NewFake(clock.Now)
	refs := make([]provider.Ref, 0, len(targets))
	for r := range targets {
		refs = append(refs, r)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i] < refs[j] })
	for _, r := range refs {
		if err := p.AddTarget(r, targets[r]); err != nil {
			panic(err)
		}
	}

	return &Environment{Clock: clock, Provider: p}
}

func (e *Environment) record(s Stage) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, s)

	return e.Fail[s]
}

// Calls lists the stages called so far, in order.
func (e *Environment) Calls() []Stage {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]Stage(nil), e.calls...)
}

// Presence lists the traffic-tick presence samples.
func (e *Environment) Presence() []PresenceSample {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]PresenceSample(nil), e.presence...)
}

func (e *Environment) Materialize(context.Context) (episodeharness.World, error) {
	if err := e.record(StageMaterialize); err != nil {
		return episodeharness.World{}, err
	}
	if e.World != nil {
		return *e.World, nil
	}

	return FakeWorld(), nil
}

func (e *Environment) Deploy(context.Context) error { return e.record(StageDeploy) }

// TargetedStreams reports the fake world's targeted load.
func (e *Environment) TargetedStreams() []worldgen.TargetedStream { return e.Targeted }

func (e *Environment) Warm(context.Context, trafficprofile.Profile) error {
	return e.record(StageWarm)
}

// CaptureBaseline records the stage and the policy it was given, so a test
// can pin that the runner hands the scenario's own required-telemetry
// policy to baseline admission (DB5-013).
func (e *Environment) CaptureBaseline(_ context.Context, policy episodeharness.TelemetryPolicy) error {
	e.mu.Lock()
	e.BaselinePolicy = policy
	e.mu.Unlock()

	return e.record(StageBaseline)
}

func (e *Environment) Destroy(context.Context) error { return e.record(StageDestroy) }

// Resolver applies the reachability schedule on every resolution, then
// resolves through provider.Fake.
func (e *Environment) Resolver() provider.Resolver { return scheduledResolver{e} }

type scheduledResolver struct{ e *Environment }

func (r scheduledResolver) Resolve(ctx context.Context, ref provider.Ref) (provider.Handle, error) {
	r.e.applySchedule()

	return r.e.Provider.Resolve(ctx, ref)
}

// RemediationTarget is Environment.RemediationTargets.
func (r scheduledResolver) RemediationTarget(ref provider.Ref) (remediationaudit.Target, bool) {
	t, ok := r.e.RemediationTargets[ref]

	return t, ok
}

func (e *Environment) applySchedule() {
	e.mu.Lock()
	start := e.start
	e.mu.Unlock()
	if start.IsZero() {
		return
	}
	now := e.Clock.Now()
	for ref, after := range e.UnreachableAfter {
		if !now.Before(start.Add(after)) {
			e.Provider.SetReachable(ref, false)
		}
	}
}

// trafficTick is the virtual interval between traffic bursts.
const trafficTick = time.Second

// DriveTraffic exercises every target once per tick at the profile's base
// rate, from the window start until one tick before its end, and samples
// which targets hold a present mutation.
func (e *Environment) DriveTraffic(ctx context.Context, p trafficprofile.Profile, w fault.ObservationWindow) error {
	e.mu.Lock()
	e.start = w.Start
	e.mu.Unlock()
	if err := e.record(StageTraffic); err != nil {
		return err
	}
	refs := make([]provider.Ref, 0, len(targets))
	for r := range targets {
		refs = append(refs, r)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i] < refs[j] })
	ops := int(p.BaseRPS)
	for {
		now := e.Clock.Now()
		if !now.Before(w.End.Add(-trafficTick)) {
			return nil
		}
		e.applySchedule()
		var present []provider.Ref
		for _, r := range refs {
			e.Provider.Exercise(r, ops)
			if e.Provider.Counters(r).Present > 0 {
				present = append(present, r)
			}
		}
		e.mu.Lock()
		e.presence = append(e.presence, PresenceSample{At: now, Present: present})
		e.mu.Unlock()
		if err := e.Clock.SleepUntil(ctx, now.Add(trafficTick)); err != nil {
			return err
		}
	}
}

// KubernetesSnapshotLead is how long before the window closes the fake reads
// its Kubernetes snapshot.
const KubernetesSnapshotLead = 30 * time.Second

// Hostile raw values. Each is planted in raw telemetry fields the BrainView
// allowlist has no destination for; none may reach a Brain-visible byte.
const (
	HostileEnvValue     = "HARNESSTEST-ENV-VALUE-5d1"
	HostileEventMessage = "HARNESSTEST-EVENT-MESSAGE-9b2"
	HostileConfigData   = "HARNESSTEST-CONFIGMAP-DATA-3f7"
	HostileSpanStatus   = "HARNESSTEST-SPAN-STATUS-TEXT-8a4"
)

func (e *Environment) capture(p Plane, w brainview.Window) brainview.Capture {
	if e.Unavailable[p] {
		return brainview.Capture{Status: brainview.CaptureUnavailable}
	}
	if d, ok := e.Incomplete[p]; ok {
		return brainview.Capture{Status: brainview.CaptureIncomplete, CoveredFrom: w.Start, CoveredTo: w.Start.Add(d)}
	}

	return brainview.Capture{Status: brainview.CaptureComplete}
}

// kubernetesCapture reports the Kubernetes plane exactly as the live
// collector does: one read is a snapshot, never a continuous COMPLETE
// capture, so an in-window read is INCOMPLETE covering [read, window end]
// (F1-08). Configured unavailability or incompleteness still applies.
func (e *Environment) kubernetesCapture(w brainview.Window) brainview.Capture {
	c := e.capture(PlaneKubernetes, w)
	if c.Status != brainview.CaptureComplete {
		return c
	}
	snap := w.End.Add(-KubernetesSnapshotLead)
	if snap.Before(w.Start) {
		snap = w.Start
	}

	return brainview.Capture{Status: brainview.CaptureIncomplete, CoveredFrom: snap, CoveredTo: w.End}
}

func covers(c brainview.Capture, at time.Time) bool {
	switch c.Status {
	case brainview.CaptureUnavailable:
		return false
	case brainview.CaptureIncomplete:
		return !at.Before(c.CoveredFrom) && !at.After(c.CoveredTo)
	default:
		return true
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}

	return b
}

// Collect returns deterministic raw telemetry for the window: one request
// every 30s through svc-front -> svc-orders (-> orders-db d0, -> svc-cart
// -> cart-cache d0), with hostile raw fields planted in every plane.
func (e *Environment) Collect(_ context.Context, w brainview.Window) (brainview.Input, error) {
	if err := e.record(StageCollect); err != nil {
		return brainview.Input{}, err
	}
	in := brainview.Input{
		Window:     w,
		Logs:       brainview.LogInput{Capture: e.capture(PlaneLogs, w)},
		Metrics:    brainview.MetricInput{Capture: e.capture(PlaneMetrics, w)},
		Traces:     brainview.TraceInput{Capture: e.capture(PlaneTraces, w)},
		Kubernetes: brainview.KubernetesInput{Capture: e.kubernetesCapture(w)},
	}
	hostileFault := actuator.ActuatorRedisLatency

	httpReqs := brainview.RawSeries{Labels: map[string]string{
		"__name__": "http_requests_total", "service": "svc-front", "endpoint": "/checkout", "status": "200",
		"pod": "svc-front-7d9f", "fault_id": hostileFault, "target": string(RefOrdersDB),
	}}
	calls := brainview.RawSeries{Labels: map[string]string{
		"__name__": "downstream_calls_total", "service": "svc-front", "call_slot": "c0", "outcome": "ok", "callee": "svc-orders",
	}}
	dsOps := brainview.RawSeries{Labels: map[string]string{
		"__name__": "datastore_ops_total", "service": "svc-orders", "datastore_slot": "d0", "kind": "postgres", "op": "query",
		"outcome": "ok", "db": "orders-db", "provider_ref": string(RefOrdersDB),
	}}

	for i := 0; ; i++ {
		at := w.Start.Add(time.Duration(i)*30*time.Second + time.Second)
		if !at.Before(w.End) {
			break
		}
		n := i + 1
		trace := fmt.Sprintf("%032x", uint64(n)*0x9e3779b1)
		span := func(k int) string { return fmt.Sprintf("%016x", uint64(n)<<8|uint64(k)) }
		ts := at.UTC().Format(time.RFC3339Nano)

		if covers(in.Logs.Capture, at) {
			in.Logs.Lines = append(in.Logs.Lines,
				mustJSON(map[string]any{
					"time": ts, "level": "INFO", "event": "request_complete", "service": "svc-front", "role": "front_door",
					"request_id": fmt.Sprintf("req-%x-%x", n, n*7), "trace_id": trace, "span_id": span(1),
					"endpoint": "/checkout", "status": 200, "latency_ms": 12.5,
					"fault_id": hostileFault, "arm": "FAULTED", "relationship": "independent",
					"callee": "svc-orders", "url": "http://svc-orders.arena.svc/orders", "target": string(RefOrdersDB),
				}),
				mustJSON(map[string]any{
					"time": ts, "event": "downstream_call", "service": "svc-front", "call_slot": "c0", "outcome": "ok",
					"latency_ms": 8.0, "trace_id": trace, "span_id": span(2), "callee_service": "svc-orders",
				}),
				mustJSON(map[string]any{
					"time": ts, "event": "datastore_op", "service": "svc-orders", "datastore_slot": "d0", "kind": "postgres",
					"op": "query", "outcome": "ok", "latency_ms": 3.0, "datastore": "orders-db", "provider_ref": string(RefOrdersDB),
				}),
				mustJSON(map[string]any{
					"time": ts, "event": "datastore_op", "service": "svc-cart", "datastore_slot": "d0", "kind": "redis",
					"op": "get", "outcome": "ok", "latency_ms": 1.0, "datastore": "cart-cache", "provider_ref": string(RefCartCache),
				}),
			)
		}
		if covers(in.Metrics.Capture, at) {
			v := fmt.Sprintf("%d", n*10)
			httpReqs.Samples = append(httpReqs.Samples, brainview.RawSample{At: at, Value: v})
			calls.Samples = append(calls.Samples, brainview.RawSample{At: at, Value: v})
			dsOps.Samples = append(dsOps.Samples, brainview.RawSample{At: at, Value: v})
		}
		if covers(in.Traces.Capture, at) {
			sp := func(k, parent int, service, name, kind string, attrs map[string]any) brainview.RawSpan {
				s := brainview.RawSpan{
					TraceID: trace, SpanID: span(k), Name: name, Kind: kind,
					Start: at, End: at.Add(10 * time.Millisecond), StatusCode: "STATUS_CODE_OK",
					Resource:   map[string]string{"service.name": service, "k8s.pod.name": service + "-7d9f"},
					Attributes: attrs,
				}
				if parent > 0 {
					s.ParentSpanID = span(parent)
				}

				return s
			}
			in.Traces.Spans = append(in.Traces.Spans,
				sp(1, 0, "svc-front", "http POST /checkout", "SPAN_KIND_SERVER",
					map[string]any{"http.request.method": "POST", "http.route": "/checkout", "http.response.status_code": 200}),
				sp(2, 1, "svc-front", "http client", "SPAN_KIND_CLIENT",
					map[string]any{"arena.call.slot": "c0", "server.address": "svc-orders.arena.svc", "peer.service": "svc-orders", "fault.id": hostileFault}),
				sp(3, 2, "svc-orders", "http POST /orders", "SPAN_KIND_SERVER",
					map[string]any{"http.request.method": "POST", "http.route": "/orders", "http.response.status_code": 200}),
				sp(4, 3, "svc-orders", "datastore query", "SPAN_KIND_CLIENT",
					map[string]any{"arena.datastore.slot": "d0", "db.operation.name": "query", "db.system": "postgresql", "server.address": "orders-db"}),
				sp(5, 3, "svc-orders", "http client", "SPAN_KIND_CLIENT",
					map[string]any{"arena.call.slot": "c0"}),
				sp(6, 5, "svc-cart", "http GET /cart", "SPAN_KIND_SERVER",
					map[string]any{"http.request.method": "GET", "http.route": "/cart", "http.response.status_code": 200}),
				sp(7, 6, "svc-cart", "datastore get", "SPAN_KIND_CLIENT",
					map[string]any{"arena.datastore.slot": "d0", "db.operation.name": "get", "arena.cache.hit": true, "provider_ref": string(RefCartCache)}),
			)
			in.Traces.Spans[len(in.Traces.Spans)-4].StatusMessage = HostileSpanStatus
		}
	}
	if len(httpReqs.Samples) > 0 {
		in.Metrics.Series = []brainview.RawSeries{httpReqs, calls, dsOps}
	}

	// The Kubernetes plane is one snapshot read shortly before the window
	// closes, as the live environment reads it.
	if snap := w.End.Add(-KubernetesSnapshotLead); covers(in.Kubernetes.Capture, snap) {
		obs := snap
		owned := map[string]string{"app.kubernetes.io/name": "svc-orders", "arena.aiops/owned": "true", "fault": hostileFault}
		in.Kubernetes.Objects = []brainview.RawKubernetesObject{
			{ObservedAt: obs, JSON: mustJSON(map[string]any{
				"kind":     "Pod",
				"metadata": map[string]any{"name": "svc-orders-7d9f", "labels": owned, "annotations": map[string]string{"arena.aiops/fault": hostileFault}},
				"spec": map[string]any{"containers": []any{map[string]any{
					"name": "arena-node", "image": "arena-node@sha256:" + sum("image"),
					"env": []any{map[string]any{"name": "ARENA_DSN", "value": HostileEnvValue}},
				}}},
				"status": map[string]any{
					"phase":      "Running",
					"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
					"containerStatuses": []any{map[string]any{
						"name": "arena-node", "ready": true, "restartCount": 0, "state": map[string]any{"running": map[string]any{}},
					}},
				},
			})},
			{ObservedAt: obs, JSON: mustJSON(map[string]any{
				"kind":     "Deployment",
				"metadata": map[string]any{"name": "svc-orders", "labels": owned, "annotations": map[string]string{"deployment.kubernetes.io/revision": "1"}},
				"spec":     map[string]any{"replicas": 1},
				"status":   map[string]any{"readyReplicas": 1, "availableReplicas": 1, "updatedReplicas": 1},
			})},
			{ObservedAt: obs, JSON: mustJSON(map[string]any{
				"kind": "Event", "type": "Normal", "reason": "Pulled", "count": 1,
				"lastTimestamp":  obs.UTC().Format(time.RFC3339),
				"message":        HostileEventMessage,
				"involvedObject": map[string]any{"kind": "Pod", "name": "svc-orders-7d9f"},
			})},
			{ObservedAt: obs, JSON: mustJSON(map[string]any{
				"kind": "ConfigMap", "metadata": map[string]any{"name": "svc-orders-config", "labels": owned},
				"data": map[string]string{"dsn": HostileConfigData},
			})},
		}
	}

	return in, nil
}

// DependentWorld is FakeWorld's targets in the C14 DC-1 topology: the front
// door calls svc-cart, which calls svc-orders, so F-SERVICE-LATENCY on
// svc-cart (X) and F-POD-CRASH on svc-orders (Y) are a DOWN1 pair.
func DependentWorld() episodeharness.World {
	w := FakeWorld()
	w.Slots = map[string]config.SlotGroundTruth{
		"svc-front":  {Calls: map[string]string{"c0": "svc-cart"}},
		"svc-cart":   {Calls: map[string]string{"c0": "svc-orders"}, Datastores: map[string]string{"d0": "cart-cache"}},
		"svc-orders": {Datastores: map[string]string{"d0": "orders-db"}},
	}

	return w
}
