package worldgen

import (
	"fmt"
)

// AsyncExecutionCapacityReport is the serialized-consumer bound of a world.
//
// Since generation config v3 it is derived from the shared request
// amplification model (request_amplification.go): a queue receives
// ArrivalMultiplicity records per entry request, not one (D6-RC-01), and
// each record costs its consumer RecordBudgetMilliseconds including the
// runtime overhead (D6-RC-03).
type AsyncExecutionCapacityReport struct {
	HasQueues      bool
	RawSafePeakRPS int
	SafePeakRPS    int
	// LimitingService / LimitingQueue name the queue with the largest
	// demand per entry request (ArrivalMultiplicity * service time).
	LimitingService string
	LimitingQueue   string
	// RecordBudgetMilliseconds is the limiting queue's per-record service
	// time, rounded up.
	RecordBudgetMilliseconds int64
	// ArrivalMultiplicity is the limiting queue's records per entry request.
	ArrivalMultiplicity float64
	// PredictedUtilization is the limiting consumer's utilization at
	// SafePeakRPS; above the baseline target only when even the 1-RPS
	// floor overloads it (RawSafePeakRPS < 1).
	PredictedUtilization float64
	// Queues is every queue's demand, sorted by name.
	Queues []QueueCapacity
}

// EvaluateAsyncExecutionCapacity is the healthy serialized execution
// envelope of a world's queue consumers: the largest entry rate at which
// every consumer's utilization, arrival_multiplicity * rate *
// service_time, stays within the world's baseline utilization target.
// A queue-free world has no async bound.
func EvaluateAsyncExecutionCapacity(
	world WorldSpec,
) (AsyncExecutionCapacityReport, error) {
	if len(world.Queues) == 0 {
		return AsyncExecutionCapacityReport{}, nil
	}

	report, err := EvaluateWorldExecutionCapacity(world)
	if err != nil {
		return AsyncExecutionCapacityReport{}, err
	}

	return report.Async, nil
}

// enforceExecutionFeasibility makes a generated topology executable at the
// 1-RPS minimum, or fails closed with ErrWorldInfeasible (D6-RC-02).
//
// It evaluates the provisional deployed world (front door, cache-aside and
// all) with the shared amplification model and repeats, one deterministic
// change at a time:
//
//  1. If a sync call or route violates its timeout headroom, or a service
//     exceeds its admission bound at 1 RPS, remove the forward-skip sync
//     edge with the largest induced work per entry request
//     (ExecutionMultiplicity(from) * (hop + worst latency(to))) among those that
//     can affect a violation. Mandatory reachability chain edges are never
//     candidates; if no candidate exists the world fails closed.
//
//  2. Otherwise, if a serialized consumer is below the 1-RPS minimum,
//     restore that queue's edge to sync (the v2 contract), then re-evaluate:
//     the restored edge may itself need pruning in step 1.
//
//  3. With boundTrace (a bounded-depth, generation config v4 large_dense
//     world), if the trace sink cannot retain the world's trace evidence at
//     the healthy tier ladder's minimum peak (LadderMinimumPeakMilliRPS,
//     just above 1 rps: the lowest rate at which LOW, NORMAL and HIGH are
//     all observable), remove the forward-skip sync edge whose spans per
//     entry request are largest (syncCallSpanContribution): the same
//     pruning, for the same kind of executable bound. Mandatory edges are
//     never candidates; if no candidate exists the world fails closed.
//
// Every step removes an edge or converts one async edge, so the loop
// terminates. A world whose queues all had to be restored fails closed
// rather than manufacturing an async-free world.
func enforceExecutionFeasibility(
	input GenerationInput,
	services []ServiceSpec,
	edges []EdgeSpec,
	queues []QueueSpec,
	datastores []DatastoreResourceSpec,
	entryServices []string,
	chain map[[2]string]bool,
	baselineUtilization float64,
	asyncProvider string,
	boundTrace bool,
) ([]EdgeSpec, []QueueSpec, error) {
	edges = append([]EdgeSpec(nil), edges...)
	queues = append([]QueueSpec(nil), queues...)
	hadQueues := len(queues) > 0

	// Each step removes one edge or converts one async edge to sync, so the
	// initial edge count bounds the steps. It is fixed here: edges shrinks.
	maxSteps := 2*len(edges) + len(queues) + 1

	for step := 0; step <= maxSteps; step++ {
		world, err := provisionalExecutionWorld(
			input, services, edges, queues, datastores,
			entryServices, baselineUtilization, asyncProvider,
		)
		if err != nil {
			return nil, nil, err
		}

		report, err := EvaluateWorldExecutionCapacity(world)
		if err != nil {
			return nil, nil, fmt.Errorf("evaluate execution feasibility: %w", err)
		}

		violations := syncViolations(world, report)
		if len(violations) > 0 {
			index := worstRemovableSkipEdge(world, report, edges, chain, violations)
			if index < 0 {
				return nil, nil, fmt.Errorf(
					"%w: %s cannot be satisfied without removing a mandatory reachability edge",
					ErrWorldInfeasible,
					violations[0],
				)
			}
			edges = append(edges[:index], edges[index+1:]...)
			continue
		}

		if report.Async.HasQueues && report.Async.RawSafePeakRPS < 1 {
			limiting := report.Async.LimitingQueue
			queueIndex := -1
			for i := range queues {
				if queues[i].Name == limiting {
					queueIndex = i
					break
				}
			}
			edgeIndex := -1
			for i := range edges {
				if edges[i].Kind == "async" && edges[i].Queue == limiting {
					edgeIndex = i
					break
				}
			}
			if queueIndex < 0 || edgeIndex < 0 {
				return nil, nil, fmt.Errorf("limiting queue %q has no queue or async edge", limiting)
			}
			edges[edgeIndex].Kind = "sync"
			edges[edgeIndex].Queue = ""
			queues = append(queues[:queueIndex], queues[queueIndex+1:]...)
			if hadQueues && len(queues) == 0 {
				return nil, nil, fmt.Errorf(
					"%w: no non-empty async queue subset can sustain minimum executable 1 rps",
					ErrWorldInfeasible,
				)
			}
			continue
		}

		if boundTrace {
			spans, _, err := worldSpansPerRequest(world)
			if err != nil {
				return nil, nil, err
			}
			if !traceRetainable(spans, LadderMinimumPeakMilliRPS()) {
				index, err := largestSpanSkipEdge(world, edges, chain)
				if err != nil {
					return nil, nil, err
				}
				if index < 0 {
					return nil, nil, fmt.Errorf(
						"%w: %w: %.0f spans per request at the %d milli-rps tier-ladder minimum cannot be retained without removing a mandatory reachability edge",
						ErrWorldInfeasible, ErrTraceEvidenceUnretainable, spans, LadderMinimumPeakMilliRPS(),
					)
				}
				edges = append(edges[:index], edges[index+1:]...)
				continue
			}
		}

		return edges, queues, nil
	}

	return nil, nil, fmt.Errorf("%w: feasibility enforcement did not converge", ErrWorldInfeasible)
}

type syncViolation struct {
	// services whose downstream closure (and, for rate bounds, upstream
	// ancestry) can resolve the violation.
	downstreamOf string
	upstreamOf   string
	text         string
}

func (v syncViolation) String() string { return v.text }

// syncViolations lists every per-hop timeout violation and every service
// whose admission bound fails at the 1-RPS executable minimum.
func syncViolations(world WorldSpec, report ExecutionCapacityReport) []syncViolation {
	out := []syncViolation{}
	for _, call := range report.TimeoutViolations {
		out = append(out, syncViolation{
			downstreamOf: call.Target,
			text: fmt.Sprintf(
				"call %s -> %s needs %.1f ms worst case, over %.0f%% of its %d ms timeout",
				call.Caller, call.Target, call.WorstLatencyMs, 100*SyncTimeoutHeadroom, call.TimeoutMs,
			),
		})
	}

	util := world.Traffic.BaselineUtilizationTarget
	amp := report.Amplification
	for _, cfg := range runtimeConfigsForWorld(world) {
		name := cfg.Service.Name
		inflight := amp.HTTPMultiplicity[name] * amp.HTTPWorstLatencyMs[name] / 1000
		limit := util * admissionShed(cfg) * float64(cfg.Server.MaxConcurrent)
		if inflight > limit {
			out = append(out, syncViolation{
				downstreamOf: name,
				upstreamOf:   name,
				text: fmt.Sprintf(
					"service %s needs %.2f in-flight requests at 1 rps, over its admission bound %.2f",
					name, inflight, limit,
				),
			})
		}
	}

	return out
}

// worstRemovableSkipEdge picks the forward-skip sync edge to remove, or -1.
func worstRemovableSkipEdge(
	world WorldSpec,
	report ExecutionCapacityReport,
	edges []EdgeSpec,
	chain map[[2]string]bool,
	violations []syncViolation,
) int {
	succ := map[string][]string{}
	pred := map[string][]string{}
	arc := func(from, to string) {
		succ[from] = append(succ[from], to)
		pred[to] = append(pred[to], from)
	}
	consumerOf := map[string]string{}
	for _, q := range world.Queues {
		consumerOf[q.Name] = q.Consumer
	}
	for _, e := range edges {
		switch e.Kind {
		case "sync":
			arc(e.From, e.To)
		case "async":
			if c, ok := consumerOf[e.Queue]; ok {
				arc(e.From, c)
			}
		}
	}
	for _, m := range world.MotifInstances {
		if m.Kind == "FrontDoor" && len(m.Actors) > 1 {
			for _, t := range m.Actors[1:] {
				arc(m.Actors[0], t)
			}
		}
	}
	closure := func(start string, next map[string][]string, into map[string]bool) {
		stack := []string{start}
		for len(stack) > 0 {
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if into[n] {
				continue
			}
			into[n] = true
			stack = append(stack, next[n]...)
		}
	}
	implicated := map[string]bool{}
	for _, v := range violations {
		if v.downstreamOf != "" {
			closure(v.downstreamOf, succ, implicated)
		}
		if v.upstreamOf != "" {
			closure(v.upstreamOf, pred, implicated)
		}
	}

	amp := report.Amplification
	hop := RuntimeOverheadForProvider(asyncProviderOf(world)).HTTPHopMs
	best, bestLoad := -1, -1.0
	for i, e := range edges {
		if e.Kind != "sync" || chain[[2]string{e.From, e.To}] || !implicated[e.From] {
			continue
		}
		load := amp.ExecutionMultiplicity[e.From] * (hop + amp.HTTPWorstLatencyMs[e.To])
		if best < 0 || load > bestLoad ||
			(load == bestLoad && (e.From < edges[best].From || (e.From == edges[best].From && e.To < edges[best].To))) {
			best, bestLoad = i, load
		}
	}

	return best
}

// largestSpanSkipEdge picks the forward-skip sync edge whose removal saves
// the most spans per entry request, or -1. Ties go to the lexically first
// edge, so the choice is deterministic.
func largestSpanSkipEdge(world WorldSpec, edges []EdgeSpec, chain map[[2]string]bool) (int, error) {
	contribution, err := syncCallSpanContribution(world)
	if err != nil {
		return -1, err
	}
	best, bestSpans := -1, 0.0
	for i, e := range edges {
		key := [2]string{e.From, e.To}
		if e.Kind != "sync" || chain[key] {
			continue
		}
		spans := contribution[key]
		if spans <= 0 {
			continue
		}
		if best < 0 || spans > bestSpans ||
			(spans == bestSpans && (e.From < edges[best].From || (e.From == edges[best].From && e.To < edges[best].To))) {
			best, bestSpans = i, spans
		}
	}

	return best, nil
}

// provisionalExecutionWorld assembles the deployable shape of a topology
// under construction: the backend services behind the same front door and
// cache-aside policy Generate will emit, with the world's traffic entry.
func provisionalExecutionWorld(
	input GenerationInput,
	services []ServiceSpec,
	edges []EdgeSpec,
	queues []QueueSpec,
	datastores []DatastoreResourceSpec,
	entryServices []string,
	baselineUtilization float64,
	asyncProvider string,
) (WorldSpec, error) {
	targets, err := frontDoorTargetsFor(entryServices, services)
	if err != nil {
		return WorldSpec{}, err
	}

	motifs := []MotifInstance{{
		ID:     "motif-provisional-front-door",
		Kind:   "FrontDoor",
		Actors: append([]string{frontDoorName}, targets...),
	}}
	if owner, origin, resource, ok := selectCacheAside(datastores, edges); ok {
		motifs = append(motifs, MotifInstance{
			ID:        "motif-provisional-cache-aside",
			Kind:      "CacheAside",
			Actors:    []string{owner, origin},
			Resources: []string{resource},
		})
	}

	// Only the provider matters to the model (its runtime overhead).
	// redis_streams keeps the historical nil realization, exactly as
	// realizeAsyncTransportProvider emits it.
	var transport *AsyncTransportRealization
	if len(queues) > 0 && asyncProvider != "" && asyncProvider != "redis_streams" {
		names := make([]string, 0, len(queues))
		for _, q := range queues {
			names = append(names, q.Name)
		}
		transport = &AsyncTransportRealization{Provider: asyncProvider, Queues: names}
	}

	return WorldSpec{
		GeneratorSHA:       input.GeneratorSHA,
		WorldSchemaVersion: input.WorldSchemaVersion,
		Services:           append([]ServiceSpec{newFrontDoorService()}, services...),
		Edges:              edges,
		Queues:             queues,
		AsyncTransport:     transport,
		Datastores:         datastores,
		MotifInstances:     motifs,
		Traffic: TrafficConfiguration{
			BaselineUtilizationTarget: baselineUtilization,
			EntryServices:             []string{frontDoorName},
			RequestsPerSecond:         1,
			BurstMultiplier:           1,
			Profile:                   "steady",
		},
	}, nil
}
