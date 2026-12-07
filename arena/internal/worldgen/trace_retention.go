package worldgen

import (
	"errors"
	"fmt"
	"github.com/psekashyap/odys/arena/internal/traffic"
	"math"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/tracesink"
)

// Trace evidence timing (D6-TR-01). The longest trace window any episode
// reads back is its observation window, read after the settle and a
// bounded horizon wait, in bounded slices, once the window's metrics and
// logs were collected. The sink must still hold that window's oldest span
// when the readback ends. The liveenv and episodeharness tests pin these
// to the harness values, so the contract cannot silently drift from them.
const (
	// TraceEvidenceWindow is episodeharness.ObservationWindow: the 17 min
	// capture window of the fixed Factory timing (240 s latest onset, the
	// 600 s fault backstop, a 180 s recovery tail).
	TraceEvidenceWindow = 17 * time.Minute
	// TraceEvidenceSettle is tracesink.DefaultHorizonSettle, the settle
	// liveenv waits out after window end.
	TraceEvidenceSettle = tracesink.DefaultHorizonSettle
	// TraceEvidenceHorizonWait is liveenv.DefaultTraceHorizonTimeout.
	TraceEvidenceHorizonWait = 60 * time.Second
	// TraceEvidenceReadbackBudget covers metric/log collection that
	// overruns the settle plus the sliced readback itself. The first live
	// readback (D6_POSTREPAIR_QUICK_VALIDATION_01 run 2, 81 services) ended
	// within ~40 s of the settle; this is ~4x that.
	TraceEvidenceReadbackBudget = 180 * time.Second
)

// The trace sink memory contract is derived per world from its evidence
// requirement, never below the floor and never above the ceiling.
//
// The floor is the D6-RC-05 contract (400k spans / 320 MiB estimated,
// GOMEMLIMIT 960 MiB, container 1024 MiB): a world with little trace
// traffic keeps the proven sink rather than a smaller unproven one.
//
// The ceiling bounds one sink pod. A world whose required evidence does not
// fit it fails closed (ErrTraceEvidenceUnretainable): it could never be
// TRAINABLE, because its observation window would be evicted before
// readback.
const (
	TraceSinkFloorMaxSpans              = 400_000
	TraceSinkFloorMaxBytes        int64 = 320 << 20
	TraceSinkFloorMemoryMiB             = 1024
	TraceSinkCeilingMemoryMiB           = 4096
	traceSinkMemoryGranularityMiB       = 64
)

// ErrTraceEvidenceUnretainable reports a world whose required trace
// evidence cannot be held inside the trace sink's memory ceiling.
var ErrTraceEvidenceUnretainable = errors.New(
	"trace sink cannot retain the world's required trace evidence window",
)

// TraceSpanRate is the model of the spans a world's healthy traffic emits.
type TraceSpanRate struct {
	// SpansPerRequest is the spans one entry request causes with every
	// cache lookup missing (cold cache): the healthy upper bound.
	SpansPerRequest float64 `json:"spans_per_request"`
	// ExpectedSpansPerRequest is the same at the modelled hit ratios.
	ExpectedSpansPerRequest float64 `json:"expected_spans_per_request"`
	// PeakRPS is the highest entry rate any traffic tier may offer the
	// world: the qualification policy never offers more than SafePeakRPS.
	PeakRPS int `json:"peak_rps"`
	// PeakMilliRPS, set for a generation config v4 world
	// (boundsLoadByTraceRetention), is that highest
	// rate exactly: the world's fractional derivation peak, which bounds
	// every load-profile target (LoadTargetDerivation) and does not depend
	// on the profile. SpansPerSecond is then taken at it.
	PeakMilliRPS int64 `json:"peak_milli_rps,omitempty"`
	// SpansPerSecond is SpansPerRequest at the peak.
	SpansPerSecond float64 `json:"spans_per_second"`
}

// spansPerRequest counts the spans the arena-node runtime emits for one
// entry request, from the evaluated execution multiplicities. Only workload
// endpoints are traced (health and readiness are not), sampling is 1, and:
//
//   - an HTTP execution emits one server span, plus one client span when it
//     routes (a front door routes each request to one target);
//   - a consumed record emits one consumer span;
//   - every execution (HTTP or continuation) emits one span per datastore
//     operation, one client span per executed sync call and one span per
//     publish. A cache-aside origin call executes with the call's factor.
func spansPerRequest(report AmplificationReport, nodes map[string]ampNode) float64 {
	names := make([]string, 0, len(nodes))
	for name := range nodes {
		names = append(names, name)
	}
	sort.Strings(names)

	total := 0.0
	for _, name := range names {
		node := nodes[name]
		http := report.HTTPMultiplicity[name]
		exec := report.ExecutionMultiplicity[name]
		perHTTP := 1.0
		if len(node.routes) > 0 {
			perHTTP++
		}
		perExec := float64(node.datastoreOps)
		for _, c := range node.calls {
			if c.sync {
				perExec += c.factor
			} else {
				perExec++
			}
		}
		total += http*perHTTP + exec*perExec
		for _, q := range node.consumes {
			total += report.QueueMultiplicity[q]
		}
	}

	return total
}

// worldSpansPerRequest is the world's span model per entry request: cold
// cache (the healthy upper bound) and at the modelled hit ratios.
func worldSpansPerRequest(world WorldSpec) (float64, float64, error) {
	entries, err := worldTrafficEntries(world)
	if err != nil {
		return 0, 0, err
	}
	overhead := RuntimeOverheadForProvider(asyncProviderOf(world))
	cfgs := runtimeConfigsForWorld(world)

	cold, coldNodes, err := evaluateRequestAmplification(cfgs, entries, overhead, true)
	if err != nil {
		return 0, 0, err
	}
	expected, expectedNodes, err := evaluateRequestAmplification(cfgs, entries, overhead, false)
	if err != nil {
		return 0, 0, err
	}

	return spansPerRequest(cold, coldNodes), spansPerRequest(expected, expectedNodes), nil
}

// traceRetainable reports whether the trace sink can retain the evidence
// window of a world emitting spansPerRequest spans per entry request at
// rateMilli thousandths of a request per second.
func traceRetainable(spansPerRequest float64, rateMilli int64) bool {
	_, err := TraceSinkContractFor(TraceEvidenceFor(spansPerRequest * float64(rateMilli) / 1000))

	return err == nil
}

// TraceRetainableMilliRPS is the largest exact entry rate, up to the
// traffic driver ceiling, at which the trace sink can retain the world's
// required trace evidence window (D6-TR-01); 0 when not even one
// thousandth of a request per second can be. The sink's memory need is
// monotone in the span rate, so it is a bisection.
func TraceRetainableMilliRPS(world WorldSpec) (int64, error) {
	cold, _, err := worldSpansPerRequest(world)
	if err != nil {
		return 0, err
	}
	lo, hi := int64(0), int64(traffic.MaxRequestsPerSecond)*1000
	if traceRetainable(cold, hi) {
		return hi, nil
	}
	for lo+1 < hi {
		mid := lo + (hi-lo)/2
		if traceRetainable(cold, mid) {
			lo = mid
		} else {
			hi = mid
		}
	}

	return lo, nil
}

// EvaluateWorldTraceSpanRate models the span rate of the world's traffic.
func EvaluateWorldTraceSpanRate(world WorldSpec) (TraceSpanRate, error) {
	cold, expected, err := worldSpansPerRequest(world)
	if err != nil {
		return TraceSpanRate{}, err
	}
	capacity, err := EvaluateWorldExecutionCapacity(world)
	if err != nil {
		return TraceSpanRate{}, err
	}

	rate := TraceSpanRate{
		SpansPerRequest:         cold,
		ExpectedSpansPerRequest: expected,
		PeakRPS:                 capacity.SafePeakRPS,
	}
	rate.SpansPerSecond = rate.SpansPerRequest * float64(rate.PeakRPS)
	if boundsLoadByTraceRetention(world) {
		// A v4 world is offered at most its exact safe peak (every profile
		// target and every clamped steady rate is within it), or the
		// one-request-per-second floor. That peak is already bounded by
		// what the sink can retain (LimitingCauseTraceRetention), so a v4
		// world fails closed here only when even the floor is unretainable.
		rate.PeakMilliRPS = max(derivationPeak(capacity.SafePeakMilliRPS), LoadProfileFloorMilliRPS)
		rate.SpansPerSecond = rate.SpansPerRequest * float64(rate.PeakMilliRPS) / 1000
	}

	return rate, nil
}

// TraceSinkContract is one world's trace sink retention and memory
// contract.
type TraceSinkContract struct {
	Rate      TraceSpanRate                 `json:"rate"`
	Evidence  tracesink.EvidenceRequirement `json:"evidence"`
	Retention tracesink.Retention           `json:"retention"`
	// RequiredMemoryBytes is Retention.RequiredMemoryBytes().
	RequiredMemoryBytes int64 `json:"required_memory_bytes"`
	GoMemLimitMiB       int   `json:"go_mem_limit_mib"`
	// MemoryMiB is the container request and limit.
	MemoryMiB int `json:"memory_mib"`
}

// TraceEvidenceFor is the evidence requirement of a span rate.
func TraceEvidenceFor(spansPerSecond float64) tracesink.EvidenceRequirement {
	return tracesink.EvidenceRequirement{
		Window:         TraceEvidenceWindow,
		Settle:         TraceEvidenceSettle,
		HorizonWait:    TraceEvidenceHorizonWait,
		ReadbackBudget: TraceEvidenceReadbackBudget,
		SpansPerSecond: spansPerSecond,
	}
}

// TraceSinkContractFor sizes the sink for an evidence requirement: the
// retention bounds cover the required evidence (and the floor), GOMEMLIMIT
// leaves tracesink.SoftLimitHeadroomBytes above the memory model, and the
// container limit leaves tracesink.ContainerHeadroomBytes above GOMEMLIMIT,
// rounded up to the memory granularity. It fails closed above the ceiling,
// and the result is proven with tracesink.CheckMemoryFit, the check the
// deployed sink itself runs at startup.
func TraceSinkContractFor(evidence tracesink.EvidenceRequirement) (TraceSinkContract, error) {
	if err := evidence.Validate(); err != nil {
		return TraceSinkContract{}, err
	}
	requiredSpans := evidence.RequiredSpans()
	requiredBytes := evidence.RequiredBytes()
	if requiredSpans <= 0 || requiredSpans > math.MaxInt32 {
		return TraceSinkContract{}, fmt.Errorf("%w: %d required spans", ErrTraceEvidenceUnretainable, requiredSpans)
	}
	retention := tracesink.Retention{
		MaxSpans:      max(requiredSpans, TraceSinkFloorMaxSpans),
		MaxBytes:      max(requiredBytes, TraceSinkFloorMaxBytes),
		RequiredSpans: requiredSpans,
		RequiredBytes: requiredBytes,
	}
	need := retention.RequiredMemoryBytes()
	const mib = int64(1 << 20)
	containerBytes := need + tracesink.SoftLimitHeadroomBytes + tracesink.ContainerHeadroomBytes
	granule := int64(traceSinkMemoryGranularityMiB) * mib
	memoryMiB := int((containerBytes + granule - 1) / granule * granule / mib)
	memoryMiB = max(memoryMiB, TraceSinkFloorMemoryMiB)
	contract := TraceSinkContract{
		Evidence:            evidence,
		Retention:           retention,
		RequiredMemoryBytes: need,
		MemoryMiB:           memoryMiB,
		GoMemLimitMiB:       memoryMiB - int(tracesink.ContainerHeadroomBytes/mib),
	}
	if contract.MemoryMiB > TraceSinkCeilingMemoryMiB {
		return contract, fmt.Errorf(
			"%w: %.1f spans/s over %s needs %d spans / %d bytes and a %d MiB sink, above the %d MiB ceiling",
			ErrTraceEvidenceUnretainable, evidence.SpansPerSecond, evidence.Horizon(),
			requiredSpans, requiredBytes, contract.MemoryMiB, TraceSinkCeilingMemoryMiB,
		)
	}
	if err := tracesink.CheckMemoryFit(
		retention,
		int64(contract.MemoryMiB)*mib,
		int64(contract.GoMemLimitMiB)*mib,
	); err != nil {
		return contract, fmt.Errorf("%w: %w", ErrTraceEvidenceUnretainable, err)
	}

	return contract, nil
}

// TraceSinkContractForWorld derives the world's trace sink contract from its
// modelled span rate. A world whose evidence window cannot be retained is
// infeasible: it fails closed with ErrWorldInfeasible and
// ErrTraceEvidenceUnretainable rather than being deployed to evict the
// evidence its dataset needs.
func TraceSinkContractForWorld(world WorldSpec) (TraceSinkContract, error) {
	rate, err := EvaluateWorldTraceSpanRate(world)
	if err != nil {
		return TraceSinkContract{}, fmt.Errorf("evaluate trace span rate: %w", err)
	}
	contract, err := TraceSinkContractFor(TraceEvidenceFor(rate.SpansPerSecond))
	contract.Rate = rate
	if err != nil {
		return contract, fmt.Errorf("%w: %w", ErrWorldInfeasible, err)
	}

	return contract, nil
}

// syncCallSpanContribution is, for every executed synchronous call
// caller -> target of the world, the spans one entry request would no
// longer emit without that call, cold cache: ExecutionMultiplicity(caller)
// x factor x (1 + T(target)), where the 1 is the call's client span and
// T(n) the spans of one HTTP execution of n with everything it causes:
//
//	T(n) = 1 + [1 if n routes] + E(n) + sum over routes r of T(r)/len(routes)
//	E(n) = datastore ops + calls (one span each, factor-weighted)
//	       + sum over sync calls of factor x T(target)
//	       + sum over publishes of K(queue)
//	K(q) = 1 + E(consumer of q)
//
// Spans are linear in execution multiplicities and the request graph is a
// DAG, so the contribution is exact, and the entry-weighted sum of T over
// the traffic entries is spansPerRequest.
func syncCallSpanContribution(world WorldSpec) (map[[2]string]float64, error) {
	entries, err := worldTrafficEntries(world)
	if err != nil {
		return nil, err
	}
	report, nodes, err := evaluateRequestAmplification(runtimeConfigsForWorld(world), entries,
		RuntimeOverheadForProvider(asyncProviderOf(world)), true)
	if err != nil {
		return nil, err
	}
	memoT, memoE := map[string]float64{}, map[string]float64{}
	var spansT, spansE func(string) float64
	spansE = func(name string) float64 {
		if v, ok := memoE[name]; ok {
			return v
		}
		node := nodes[name]
		e := float64(node.datastoreOps)
		for _, c := range node.calls {
			if c.sync {
				e += c.factor * (1 + spansT(c.target))
				continue
			}
			e += 1 + 1 + spansE(report.QueueConsumer[c.queue])
		}
		memoE[name] = e

		return e
	}
	spansT = func(name string) float64 {
		if v, ok := memoT[name]; ok {
			return v
		}
		node := nodes[name]
		t := 1 + spansE(name)
		if len(node.routes) > 0 {
			t++
			for _, r := range node.routes {
				t += spansT(r) / float64(len(node.routes))
			}
		}
		memoT[name] = t

		return t
	}
	out := map[[2]string]float64{}
	for name, node := range nodes {
		exec := report.ExecutionMultiplicity[name]
		if exec <= 0 {
			continue
		}
		for _, c := range node.calls {
			if c.sync {
				out[[2]string{name, c.target}] += exec * c.factor * (1 + spansT(c.target))
			}
		}
	}

	return out, nil
}
