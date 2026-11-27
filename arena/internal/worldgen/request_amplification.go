package worldgen

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/traffic"
)

// Request amplification (D6-RC-01, D6-RC-02, D6-RC-03).
//
// One entry request does not execute each service once. Every path of the
// generated request DAG executes, every execution publishes its async
// records, and every consumed record runs its consumer's continuation,
// which executes further sync calls and publishes. This file is the single
// model of that amplification, evaluated over the arena-node configs the
// world actually deploys (buildServiceConfig), with the runtime semantics
// of internal/server:
//
//   - HTTP execution of S: endpoint work, datastore ops, round-robin
//     routing to exactly one target (1/N each), then every call in order;
//     a sync call executes the target's HTTP endpoint, an async_publish
//     appends one record to its queue.
//   - Cache-aside: on a cache hit the single sync call to the configured
//     origin is skipped (server.cacheOriginSkipIndex), so the origin runs
//     with probability (1 - hit_ratio).
//   - Consumer continuation of queue Q at C (server.Continue): consumer
//     work, then the endpoint's datastore ops and calls. It never routes.
//   - Steps are sequential except a parallel call group: the runtime
//     (downstream.Client.Execute) runs every maximal run of consecutive
//     parallel sync calls concurrently, at most RuntimeParallelCallLimit at
//     a time, after the execution's async publishes. A group's worst-case
//     latency is ceil(n / limit) waves of its slowest member; any other
//     step adds its own latency. Generation config v1-v3 edges are never
//     parallel, so their model is unchanged.
//
// Multiplicities are expected executions per entry request; latencies are
// milliseconds of one execution at healthy (unqueued) load.

// SyncTimeoutHeadroom is the fraction of a caller's timeout a callee's
// worst-case healthy execution may occupy. The remainder absorbs
// scheduling, GC and queueing jitter so a healthy world never relies on
// its failure-path retry.
const SyncTimeoutHeadroom = 0.5

// FrontDoorRouteTimeoutMs mirrors the fixed timeout internal/server
// applies to a round-robin routing call (server.executeRouting).
const FrontDoorRouteTimeoutMs = 1000

// ErrWorldInfeasible reports a generated world that cannot satisfy the
// executable contract even after every removable forward-skip edge was
// pruned. Generation fails closed with it; it is never retried with other
// constants.
var ErrWorldInfeasible = errors.New(
	"worldgen: generated world is not executable under the request amplification contract",
)

// RuntimeOverhead is the per-operation cost the runtime adds on top of the
// generated work and datastore costs (D6-RC-03). See runtime_overhead.go
// for provenance.
type RuntimeOverhead struct {
	// HTTPHopMs is charged once per executed sync call or route.
	HTTPHopMs float64
	// PublishMs is charged once per executed async_publish.
	PublishMs float64
	// ConsumeRecordMs is charged once per consumed record (poll, ack or
	// commit, consumer span).
	ConsumeRecordMs float64
	// DatastoreExtraMs is charged once per execution that touches a
	// datastore of the given kind.
	DatastoreExtraMs map[string]float64
}

// CallBudget is one executable sync call (or front-door route) and the
// worst-case healthy time its callee needs, including the hop itself.
type CallBudget struct {
	Caller         string
	Target         string
	Route          bool
	TimeoutMs      int
	WorstLatencyMs float64
}

// AmplificationReport is the per-entry-request execution model of a world.
type AmplificationReport struct {
	Entries []string
	// HTTPMultiplicity: HTTP executions of each service per entry request.
	HTTPMultiplicity map[string]float64
	// ExecutionMultiplicity: HTTP executions plus consumer continuations.
	ExecutionMultiplicity map[string]float64
	// QueueMultiplicity: records appended to each queue per entry request.
	QueueMultiplicity map[string]float64
	QueueConsumer     map[string]string
	// HTTPLatencyMs / HTTPWorstLatencyMs: expected and worst-case duration
	// of one HTTP execution (worst: every cache lookup misses and routes
	// take their slowest target).
	HTTPLatencyMs      map[string]float64
	HTTPWorstLatencyMs map[string]float64
	// QueueServiceMs: per-record service time of each queue's serialized
	// consumer on its worst healthy branch (cache miss, origin executed).
	QueueServiceMs map[string]float64
	Calls          []CallBudget
}

type ampCall struct {
	target    string
	sync      bool
	parallel  bool
	queue     string
	factor    float64
	timeoutMs int
}

// RuntimeParallelCallLimit mirrors the runtime's concurrent sync calls per
// parallel group (downstream.New ParallelLimit).
const RuntimeParallelCallLimit = 16

// callLatency is the expected and worst-case duration of an execution's
// calls under the runtime's execution order: publishes inline, then the
// sync calls in order, each maximal run of consecutive parallel sync calls
// (publishes are not in the runtime's sync call list, so they do not break
// a run) as one concurrent group of ceil(n / RuntimeParallelCallLimit)
// waves of its slowest member. latency/worst give a sync target's one-call
// expected/worst duration (excluding the hop). Steps are summed in call
// order, so a world with no parallel call sums exactly as v1-v3 did.
func callLatency(calls []ampCall, hop, publish float64, latency, worst func(string) float64) (float64, float64) {
	exp, wst := 0.0, 0.0
	groupExp, groupWorst, n := 0.0, 0.0, 0
	flush := func() {
		if n == 0 {
			return
		}
		waves := float64((n + RuntimeParallelCallLimit - 1) / RuntimeParallelCallLimit)
		// The expected group duration is reported only; the worst case,
		// which every safety bound reads, is exact for the wave model.
		exp += waves * groupExp
		wst += waves * groupWorst
		groupExp, groupWorst, n = 0, 0, 0
	}
	for _, c := range calls {
		switch {
		case !c.sync:
			exp += publish
			wst += publish
		case c.parallel:
			n++
			groupExp = math.Max(groupExp, c.factor*(hop+latency(c.target)))
			groupWorst = math.Max(groupWorst, hop+worst(c.target))
		default:
			flush()
			exp += c.factor * (hop + latency(c.target))
			wst += hop + worst(c.target)
		}
	}
	flush()

	return exp, wst
}

type ampNode struct {
	name         string
	workMs       float64
	datastoreMs  float64
	datastoreWMs float64
	datastoreOps int
	routes       []string
	calls        []ampCall
	consumes     []string
	consumerWork map[string]float64
}

func fixedDist(d config.Dist, what string) (float64, error) {
	if d.Kind != "fixed" {
		return 0, fmt.Errorf("%s: distribution %q is not modelled (generated configs use fixed)", what, d.Kind)
	}
	if d.Value < 0 || math.IsNaN(d.Value) || math.IsInf(d.Value, 0) {
		return 0, fmt.Errorf("%s: invalid value %v", what, d.Value)
	}

	return d.Value, nil
}

// workMs keeps the v2 model's conservative 1 ms floor for a zero-cost step.
func workMs(d config.Dist, what string) (float64, error) {
	v, err := fixedDist(d, what)
	if err != nil {
		return 0, err
	}

	return math.Max(1, v), nil
}

func buildAmpNode(cfg config.Config, overhead RuntimeOverhead) (ampNode, error) {
	name := cfg.Service.Name
	node := ampNode{name: name, consumerWork: map[string]float64{}}
	if len(cfg.Endpoints) != 1 {
		return node, fmt.Errorf("service %q has %d endpoints; the model covers generated single-endpoint services", name, len(cfg.Endpoints))
	}
	ep := cfg.Endpoints[0]

	var err error
	if node.workMs, err = workMs(ep.Work.CPUMs, name+" work"); err != nil {
		return node, err
	}

	node.datastoreOps = len(ep.Datastore)
	hit := -1.0
	touched := map[string]bool{}
	for _, op := range ep.Datastore {
		cost, err := fixedDist(op.CostMs, name+" datastore "+op.Ref)
		if err != nil {
			return node, err
		}
		if op.HitRatio < 0 || op.HitRatio > 1 {
			return node, fmt.Errorf("service %q datastore %q hit ratio %v", name, op.Ref, op.HitRatio)
		}
		miss := float64(op.MissPenaltyMs)
		node.datastoreMs += cost + (1-op.HitRatio)*miss
		node.datastoreWMs += cost
		if op.HitRatio < 1 {
			node.datastoreWMs += miss
		}
		touched[op.Ref] = true
		if ep.Cache != nil && op.Ref == ep.Cache.Datastore && op.Op == "get" {
			if hit >= 0 {
				return node, fmt.Errorf("service %q has multiple cache lookups on %q", name, op.Ref)
			}
			hit = op.HitRatio
		}
	}
	refs := make([]string, 0, len(touched))
	for ref := range touched {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		ds, ok := cfg.Datastores[ref]
		if !ok {
			return node, fmt.Errorf("service %q datastore op references undeclared %q", name, ref)
		}
		extra := overhead.DatastoreExtraMs[ds.Kind]
		node.datastoreMs += extra
		node.datastoreWMs += extra
	}
	if ep.Cache != nil && hit < 0 {
		return node, fmt.Errorf("service %q cache on %q has no lookup", name, ep.Cache.Datastore)
	}

	if ep.Routing.Policy != "" {
		if ep.Routing.Policy != "round_robin" || len(ep.Routing.Targets) == 0 {
			return node, fmt.Errorf("service %q routing policy %q is not modelled", name, ep.Routing.Policy)
		}
		node.routes = append([]string(nil), ep.Routing.Targets...)
	}

	originSeen := false
	for _, call := range ep.Calls {
		switch call.Kind {
		case "sync":
			c := ampCall{target: call.Target, sync: true, parallel: call.Parallel, factor: 1, timeoutMs: call.TimeoutMs}
			if ep.Cache != nil && call.Target == ep.Cache.Origin {
				if originSeen {
					return node, fmt.Errorf("service %q has multiple sync origin calls to %q", name, call.Target)
				}
				originSeen = true
				c.factor = 1 - hit
			}
			node.calls = append(node.calls, c)
		case "async_publish":
			queue := strings.TrimPrefix(call.Target, "queue:")
			if queue == call.Target || queue == "" {
				return node, fmt.Errorf("service %q publish target %q is not a queue", name, call.Target)
			}
			node.calls = append(node.calls, ampCall{queue: queue})
		default:
			return node, fmt.Errorf("service %q call kind %q is not modelled", name, call.Kind)
		}
	}

	for _, consumer := range cfg.Consumers {
		if consumer.ContinuePath != ep.Path {
			return node, fmt.Errorf("service %q consumer of %q continues %q, not its endpoint %q", name, consumer.Queue, consumer.ContinuePath, ep.Path)
		}
		w, err := workMs(consumer.Work.CPUMs, name+" consumer work")
		if err != nil {
			return node, err
		}
		node.consumes = append(node.consumes, consumer.Queue)
		node.consumerWork[consumer.Queue] = w
	}

	return node, nil
}

// EvaluateRequestAmplification evaluates the execution model of a set of
// arena-node configs for traffic entering, evenly, at entries.
func EvaluateRequestAmplification(
	cfgs []config.Config,
	entries []string,
	overhead RuntimeOverhead,
) (AmplificationReport, error) {
	report, _, err := evaluateRequestAmplification(cfgs, entries, overhead, false)

	return report, err
}

// evaluateRequestAmplification is the model. With coldCache every cache
// lookup misses, so every origin call executes: the upper bound of the
// executions a request can cause in a healthy world (a cold cache at
// episode start is a real state, not a pathological one). It also returns
// the evaluated nodes.
func evaluateRequestAmplification(
	cfgs []config.Config,
	entries []string,
	overhead RuntimeOverhead,
	coldCache bool,
) (AmplificationReport, map[string]ampNode, error) {
	report := AmplificationReport{
		Entries:               append([]string(nil), entries...),
		HTTPMultiplicity:      map[string]float64{},
		ExecutionMultiplicity: map[string]float64{},
		QueueMultiplicity:     map[string]float64{},
		QueueConsumer:         map[string]string{},
		HTTPLatencyMs:         map[string]float64{},
		HTTPWorstLatencyMs:    map[string]float64{},
		QueueServiceMs:        map[string]float64{},
	}
	if len(entries) == 0 {
		return report, nil, fmt.Errorf("request amplification requires at least one traffic entry service")
	}

	nodes := make(map[string]ampNode, len(cfgs))
	names := make([]string, 0, len(cfgs))
	for _, cfg := range cfgs {
		node, err := buildAmpNode(cfg, overhead)
		if err != nil {
			return report, nil, err
		}
		if coldCache {
			for i := range node.calls {
				if node.calls[i].sync {
					node.calls[i].factor = 1
				}
			}
		}
		if _, dup := nodes[node.name]; dup {
			return report, nil, fmt.Errorf("duplicate service %q", node.name)
		}
		nodes[node.name] = node
		names = append(names, node.name)
	}
	sort.Strings(names)

	for _, name := range names {
		for _, q := range nodes[name].consumes {
			if other, dup := report.QueueConsumer[q]; dup {
				return report, nil, fmt.Errorf("queue %q has two consumers %q and %q", q, other, name)
			}
			report.QueueConsumer[q] = name
		}
	}

	// Execution-order graph: route, sync call and publish->consumer arcs.
	succ := make(map[string][]string, len(names))
	indegree := make(map[string]int, len(names))
	for _, name := range names {
		node := nodes[name]
		add := func(to string) {
			succ[name] = append(succ[name], to)
			indegree[to]++
		}
		for _, t := range node.routes {
			if _, ok := nodes[t]; !ok {
				return report, nil, fmt.Errorf("service %q routes to missing %q", name, t)
			}
			add(t)
		}
		for _, c := range node.calls {
			if c.sync {
				if _, ok := nodes[c.target]; !ok {
					return report, nil, fmt.Errorf("service %q calls missing %q", name, c.target)
				}
				add(c.target)
				continue
			}
			consumer, ok := report.QueueConsumer[c.queue]
			if !ok {
				return report, nil, fmt.Errorf("service %q publishes to queue %q with no consumer", name, c.queue)
			}
			add(consumer)
		}
	}
	for _, e := range entries {
		if _, ok := nodes[e]; !ok {
			return report, nil, fmt.Errorf("traffic entry %q is not a service", e)
		}
	}

	order := make([]string, 0, len(names))
	ready := []string{}
	for _, name := range names {
		if indegree[name] == 0 {
			ready = append(ready, name)
		}
	}
	for len(ready) > 0 {
		sort.Strings(ready)
		name := ready[0]
		ready = ready[1:]
		order = append(order, name)
		for _, to := range succ[name] {
			indegree[to]--
			if indegree[to] == 0 {
				ready = append(ready, to)
			}
		}
	}
	if len(order) != len(names) {
		return report, nil, fmt.Errorf("request graph (sync calls, routes and queue continuations) contains a cycle")
	}

	// Multiplicities, forward in execution order.
	for _, name := range names {
		report.HTTPMultiplicity[name] = 0
		report.ExecutionMultiplicity[name] = 0
	}
	for _, e := range entries {
		report.HTTPMultiplicity[e] += 1 / float64(len(entries))
	}
	for _, name := range order {
		node := nodes[name]
		http := report.HTTPMultiplicity[name]
		exec := http
		for _, q := range node.consumes {
			exec += report.QueueMultiplicity[q]
		}
		report.ExecutionMultiplicity[name] = exec
		for _, t := range node.routes {
			report.HTTPMultiplicity[t] += http / float64(len(node.routes))
		}
		for _, c := range node.calls {
			if c.sync {
				report.HTTPMultiplicity[c.target] += exec * c.factor
			} else {
				report.QueueMultiplicity[c.queue] += exec
			}
		}
	}

	// Latencies, backward in execution order.
	for i := len(order) - 1; i >= 0; i-- {
		name := order[i]
		node := nodes[name]
		callsExp, callsWorst := callLatency(node.calls, overhead.HTTPHopMs, overhead.PublishMs,
			func(t string) float64 { return report.HTTPLatencyMs[t] },
			func(t string) float64 { return report.HTTPWorstLatencyMs[t] })
		routeExp, routeWorst := 0.0, 0.0
		for _, t := range node.routes {
			routeExp += (overhead.HTTPHopMs + report.HTTPLatencyMs[t]) / float64(len(node.routes))
			routeWorst = math.Max(routeWorst, overhead.HTTPHopMs+report.HTTPWorstLatencyMs[t])
		}
		report.HTTPLatencyMs[name] = node.workMs + node.datastoreMs + routeExp + callsExp
		report.HTTPWorstLatencyMs[name] = node.workMs + node.datastoreWMs + routeWorst + callsWorst
		// Service time keeps the v2 contract's conservative worst healthy
		// branch (every cache lookup misses and the origin runs); expected
		// values are used only for arrival rates.
		for _, q := range node.consumes {
			report.QueueServiceMs[q] = overhead.ConsumeRecordMs + node.consumerWork[q] + node.datastoreWMs + callsWorst
		}
	}

	for _, name := range names {
		node := nodes[name]
		if report.HTTPMultiplicity[name] > 0 {
			for _, t := range node.routes {
				report.Calls = append(report.Calls, CallBudget{
					Caller: name, Target: t, Route: true, TimeoutMs: FrontDoorRouteTimeoutMs,
					WorstLatencyMs: overhead.HTTPHopMs + report.HTTPWorstLatencyMs[t],
				})
			}
		}
		if report.ExecutionMultiplicity[name] > 0 {
			for _, c := range node.calls {
				if !c.sync || c.factor == 0 {
					continue
				}
				report.Calls = append(report.Calls, CallBudget{
					Caller: name, Target: c.target, TimeoutMs: c.timeoutMs,
					WorstLatencyMs: overhead.HTTPHopMs + report.HTTPWorstLatencyMs[c.target],
				})
			}
		}
	}

	return report, nodes, nil
}

// asyncProviderOf names what realizes a world's queues: its explicit
// transport provider, legacy Redis Streams for queues without one, or ""
// for a queue-free world.
func asyncProviderOf(world WorldSpec) string {
	if world.AsyncTransport != nil {
		return world.AsyncTransport.Provider
	}
	if len(world.Queues) > 0 {
		return "legacy_redis_streams"
	}

	return ""
}

// runtimeConfigsForWorld renders the arena-node config every service of
// the world deploys with: the exact runtime input the model evaluates.
func runtimeConfigsForWorld(world WorldSpec) []config.Config {
	datastoreByName := make(map[string]DatastoreResourceSpec, len(world.Datastores))
	for _, d := range world.Datastores {
		datastoreByName[d.Name] = d
	}
	input := GenerationInput{
		GeneratorSHA:       world.GeneratorSHA,
		WorldSchemaVersion: world.WorldSchemaVersion,
	}
	cfgs := make([]config.Config, 0, len(world.Services))
	for i := range world.Services {
		cfgs = append(cfgs, buildServiceConfig(input, world, i, datastoreByName))
	}

	return cfgs
}

func worldTrafficEntries(world WorldSpec) ([]string, error) {
	if len(world.Traffic.EntryServices) == 0 {
		return nil, fmt.Errorf(
			"world traffic declares no entry services; arrival multiplicity is undefined",
		)
	}

	return world.Traffic.EntryServices, nil
}

// EvaluateWorldRequestAmplification evaluates a world with the documented
// runtime overhead of its async provider.
func EvaluateWorldRequestAmplification(world WorldSpec) (AmplificationReport, error) {
	return evaluateWorldRequestAmplification(world, RuntimeOverheadForProvider(asyncProviderOf(world)))
}

func evaluateWorldRequestAmplification(world WorldSpec, overhead RuntimeOverhead) (AmplificationReport, error) {
	entries, err := worldTrafficEntries(world)
	if err != nil {
		return AmplificationReport{}, err
	}

	return EvaluateRequestAmplification(runtimeConfigsForWorld(world), entries, overhead)
}

// admissionShed is the in-flight fraction of max_concurrent at which a
// service starts shedding (server.AdmissionController).
func admissionShed(cfg config.Config) float64 {
	if cfg.Behaviour.ShedLoadAbove > 0 && cfg.Behaviour.ShedLoadAbove <= 1 {
		return cfg.Behaviour.ShedLoadAbove
	}

	return 1
}

// QueueCapacity is one queue's serialized-consumer demand.
type QueueCapacity struct {
	Queue               string
	Consumer            string
	ArrivalMultiplicity float64
	ServiceMs           float64
	// UtilizationPerRPS is consumer utilization per entry RPS:
	// ArrivalMultiplicity * ServiceMs / 1000.
	UtilizationPerRPS float64
}

// ExecutionCapacityReport combines every rate bound of a world.
type ExecutionCapacityReport struct {
	Amplification AmplificationReport
	Async         AsyncExecutionCapacityReport
	// SyncRawSafePeakRPS is the largest entry rate at which every service's
	// in-flight HTTP work stays within util * shed * max_concurrent.
	SyncRawSafePeakRPS  float64
	SyncLimitingService string
	// SyncInflightPerRPS is the limiting service's in-flight requests per
	// entry RPS (Little's law), SyncAdmissionLimit its allowed in-flight.
	SyncInflightPerRPS float64
	SyncAdmissionLimit float64
	// TimeoutViolations are executable calls whose worst-case healthy
	// callee time exceeds SyncTimeoutHeadroom of the caller's timeout.
	TimeoutViolations []CallBudget
	RawSafePeakRPS    int
	SafePeakRPS       int
	// SafePeakMilliRPS is the same bound, before any executable floor, in
	// exact thousandths of a request per second (floor): the fractional
	// safe execution peak Factory-v4 load targets derive from. It never
	// exceeds the bound; RawSafePeakRPS is floor(SafePeakMilliRPS / 1000).
	SafePeakMilliRPS int64
	// LimitingCause is "async_queue", "sync_admission" or, for a generation
	// config v4 world, "trace_retention".
	LimitingCause string
	// TraceRetainableMilliRPS, for a generation config v4 world
	// (boundsLoadByTraceRetention), is the highest exact rate whose trace
	// evidence the trace sink can retain (TraceRetainableMilliRPS). It is a
	// rate bound like the others: every safe peak above is capped by it.
	TraceRetainableMilliRPS int64
	// Feasible: no timeout violation and RawSafePeakRPS >= 1.
	Feasible bool
}

// Limiting causes.
const (
	LimitingCauseAsyncQueue     = "async_queue"
	LimitingCauseSyncAdmission  = "sync_admission"
	LimitingCauseTraceRetention = "trace_retention"
)

// EvaluateWorldExecutionCapacity evaluates every rate bound of a world with
// the documented runtime overhead of its async provider.
func EvaluateWorldExecutionCapacity(world WorldSpec) (ExecutionCapacityReport, error) {
	return EvaluateWorldExecutionCapacityWithOverhead(world, RuntimeOverheadForProvider(asyncProviderOf(world)))
}

// safeFloor floors a positive rate, tolerating float noise just below an
// integer (e.g. 6.9999999999 from 1000*0.5/(m*s)).
func safeFloor(x float64) int {
	if math.IsInf(x, 1) || x > math.MaxInt32 {
		return math.MaxInt32
	}

	return int(math.Floor(x + 1e-9))
}

// boundsLoadByTraceRetention reports whether a world has the generation
// config v4 load semantics: exact fractional load targets, and trace
// retention as a bound of its safe peak. It is the world's own version
// label, set before its load profile is derived; a historical (v1-v3)
// world, and the provisional topology generation evaluates while it is
// still under construction (which carries no version), keep the historical
// semantics.
func boundsLoadByTraceRetention(world WorldSpec) bool {
	return world.GenerationConfigVersion == GenerationConfigVersion
}

// maxSafePeakMilliRPS caps an unbounded fractional peak; every consumer
// further caps it at the traffic ceiling.
const maxSafePeakMilliRPS = int64(math.MaxInt32) * 1000

// safeFloorMilli floors a positive rate to thousandths of a request per
// second with safeFloor's tolerance (1e-9 rps), so floor(safeFloorMilli(x)
// / 1000) == safeFloor(x).
func safeFloorMilli(x float64) int64 {
	if math.IsInf(x, 1) || x > float64(math.MaxInt32) {
		return maxSafePeakMilliRPS
	}
	if x <= 0 || math.IsNaN(x) {
		return 0
	}

	return int64(math.Floor(x*1000 + 1e-6))
}

// EvaluateWorldExecutionCapacityWithOverhead is EvaluateWorldExecutionCapacity
// with an explicit overhead (tests prove the model monotonic in it).
func EvaluateWorldExecutionCapacityWithOverhead(
	world WorldSpec,
	overhead RuntimeOverhead,
) (ExecutionCapacityReport, error) {
	report := ExecutionCapacityReport{}

	util := world.Traffic.BaselineUtilizationTarget
	if util <= 0 || util > 1 {
		return report, fmt.Errorf("execution capacity baseline utilization must be in (0,1]")
	}

	amp, err := evaluateWorldRequestAmplification(world, overhead)
	if err != nil {
		return report, err
	}
	report.Amplification = amp

	// Async: every serialized consumer at or below the utilization target.
	asyncRaw := math.Inf(1)
	if len(world.Queues) > 0 {
		queues := make([]string, 0, len(world.Queues))
		for _, q := range world.Queues {
			queues = append(queues, q.Name)
		}
		sort.Strings(queues)

		async := AsyncExecutionCapacityReport{HasQueues: true}
		worstDemand := -1.0
		for _, name := range queues {
			consumer, ok := amp.QueueConsumer[name]
			if !ok {
				return report, fmt.Errorf("queue %q has no consumer", name)
			}
			m := amp.QueueMultiplicity[name]
			s := amp.QueueServiceMs[name]
			if s <= 0 {
				return report, fmt.Errorf("queue %q has invalid service time %v", name, s)
			}
			qc := QueueCapacity{Queue: name, Consumer: consumer, ArrivalMultiplicity: m, ServiceMs: s, UtilizationPerRPS: m * s / 1000}
			async.Queues = append(async.Queues, qc)

			demand := m * s
			worse := demand > worstDemand ||
				(demand == worstDemand && s > amp.QueueServiceMs[async.LimitingQueue])
			if worse {
				worstDemand = demand
				async.LimitingQueue = name
				async.LimitingService = consumer
				async.ArrivalMultiplicity = m
				async.RecordBudgetMilliseconds = int64(math.Ceil(s - 1e-9))
			}
		}
		if worstDemand > 0 {
			asyncRaw = 1000 * util / worstDemand
		}
		async.RawSafePeakRPS = safeFloor(asyncRaw)
		async.SafePeakRPS = async.RawSafePeakRPS
		if async.SafePeakRPS < 1 {
			async.SafePeakRPS = 1
		}
		async.PredictedUtilization = float64(async.SafePeakRPS) * worstDemand / 1000
		report.Async = async
	}

	// Sync admission: in-flight = rps * m_http * L / 1000 (Little's law),
	// with L the worst healthy HTTP duration (conservative, like service
	// time above).
	syncRaw := math.Inf(1)
	cfgs := runtimeConfigsForWorld(world)
	sort.Slice(cfgs, func(i, j int) bool { return cfgs[i].Service.Name < cfgs[j].Service.Name })
	for _, cfg := range cfgs {
		name := cfg.Service.Name
		perRPS := amp.HTTPMultiplicity[name] * amp.HTTPWorstLatencyMs[name] / 1000
		if perRPS <= 0 {
			continue
		}
		if cfg.Server.MaxConcurrent <= 0 {
			return report, fmt.Errorf("service %q has no admission capacity", name)
		}
		limit := util * admissionShed(cfg) * float64(cfg.Server.MaxConcurrent)
		if peak := limit / perRPS; peak < syncRaw {
			syncRaw = peak
			report.SyncLimitingService = name
			report.SyncInflightPerRPS = perRPS
			report.SyncAdmissionLimit = limit
		}
	}
	report.SyncRawSafePeakRPS = syncRaw

	for _, call := range amp.Calls {
		if call.TimeoutMs <= 0 {
			return report, fmt.Errorf("sync call %s -> %s has no timeout", call.Caller, call.Target)
		}
		if call.WorstLatencyMs > SyncTimeoutHeadroom*float64(call.TimeoutMs) {
			report.TimeoutViolations = append(report.TimeoutViolations, call)
		}
	}

	report.LimitingCause = LimitingCauseSyncAdmission
	bound := syncRaw
	if asyncRaw <= syncRaw {
		report.LimitingCause = LimitingCauseAsyncQueue
		bound = asyncRaw
	}
	report.RawSafePeakRPS = safeFloor(bound)
	report.SafePeakMilliRPS = safeFloorMilli(bound)
	// A v4 world is never offered a rate whose trace evidence its sink
	// would evict (D6-TR-01): trace retention bounds its safe peak too.
	// Historical worlds keep their own contract, which instead fails
	// closed at render when the sink cannot retain their safe peak.
	if boundsLoadByTraceRetention(world) {
		trace, err := TraceRetainableMilliRPS(world)
		if err != nil {
			return report, err
		}
		report.TraceRetainableMilliRPS = trace
		if trace < min(report.SafePeakMilliRPS, int64(traffic.MaxRequestsPerSecond)*1000) {
			report.LimitingCause = LimitingCauseTraceRetention
			report.SafePeakMilliRPS = trace
			report.RawSafePeakRPS = int(trace / 1000)
		}
	}
	report.SafePeakRPS = report.RawSafePeakRPS
	if report.SafePeakRPS < 1 {
		report.SafePeakRPS = 1
	}
	report.Feasible = len(report.TimeoutViolations) == 0 && report.RawSafePeakRPS >= 1

	return report, nil
}

// QueueConsumerConcurrency reports each queue's consumer concurrency as the
// world's arena-node configs deploy it: the records its consumer can hold
// in flight at once. It reads the rendered runtime configs; it does not
// change generation.
func QueueConsumerConcurrency(world WorldSpec) map[string]int {
	out := make(map[string]int, len(world.Queues))
	for _, cfg := range runtimeConfigsForWorld(world) {
		for _, consumer := range cfg.Consumers {
			out[consumer.Queue] = consumer.Concurrency
		}
	}

	return out
}
