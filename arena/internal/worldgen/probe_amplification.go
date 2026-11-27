package worldgen

import (
	"fmt"
	"math"
)

// Gate-A probe amplification (DEF-028).
//
// Gate-A qualification traffic is ONE sequential prober (internal/fault/live
// Resolver.Drive): issue a GET of the target pod's /work, wait for the
// response, sleep probeInterval, repeat; the qualification phases run one
// after another. Its rate is therefore
//
//	r_probe = 1000 / (GateAProbeIntervalMs + L_probe_ms)  <=  1000 / GateAProbeIntervalMs
//
// and every probe executes the target's whole downstream request DAG, exactly
// as an entry request at the target would. The namespace-wide internal HTTP
// rate the guard reads (sum(rate(http_requests_total[30s]))) during Gate-A is
//
//	internal = entry_rps * M(entry) + r_probe * M(target)
//
// where M(s) is the HTTP executions (all services, including s) one request
// entering at s causes: the request amplification model of this package with
// entries = [s]. The upper bound takes every cache lookup as a miss (cold
// cache, every origin call executes), the burst peak of the world's own
// traffic and the probe at its interval-limited maximum (zero probe latency).
// Retries are excluded: they occur only on failed calls and have their own
// guard ceiling.

// GateAProbeIntervalMs mirrors internal/fault/live probeInterval. A test in
// that package pins the two together.
const GateAProbeIntervalMs = 250

// ProbeAmplification is the Gate-A probe load model of one target service.
type ProbeAmplification struct {
	Target string `json:"target"`
	// PerProbeExpected / PerProbeCold: HTTP executions per probe
	// (expected cache hit ratios / every lookup misses).
	PerProbeExpected float64 `json:"per_probe_http_expected"`
	PerProbeCold     float64 `json:"per_probe_http_cold"`
	// TargetLatencyMs / TargetWorstLatencyMs: one healthy execution of the
	// target (the probe's in-cluster duration, excluding the port-forward).
	TargetLatencyMs      float64 `json:"target_latency_ms"`
	TargetWorstLatencyMs float64 `json:"target_worst_latency_ms"`
	// EntryPerRequestExpected / EntryPerRequestCold: HTTP executions per
	// world-traffic entry request.
	EntryPerRequestExpected float64 `json:"entry_per_request_http_expected"`
	EntryPerRequestCold     float64 `json:"entry_per_request_http_cold"`
	EntryMilliRPS           int64   `json:"entry_milli_rps"`
	EntryPeakMilliRPS       int64   `json:"entry_peak_milli_rps"`
	// MaxProbeRPS is the interval-limited probe rate (zero latency).
	MaxProbeRPS float64 `json:"max_probe_rps"`
	// BackgroundExpectedRPS / BackgroundUpperRPS: the world's own traffic.
	BackgroundExpectedRPS float64 `json:"background_expected_rps"`
	BackgroundUpperRPS    float64 `json:"background_upper_rps"`
	// UpperBoundRPS = BackgroundUpperRPS + MaxProbeRPS * PerProbeCold.
	UpperBoundRPS float64 `json:"upper_bound_internal_rps"`
}

// ProbeRPSAt is the sequential prober's rate for a probe round trip of
// latencyMs.
func ProbeRPSAt(latencyMs float64) float64 {
	return 1000 / (GateAProbeIntervalMs + math.Max(0, latencyMs))
}

// sumMultiplicity totals an amplification report's HTTP executions.
func sumMultiplicity(r AmplificationReport) float64 {
	total := 0.0
	for _, m := range r.HTTPMultiplicity {
		total += m
	}

	return total
}

// EvaluateGateAProbeAmplification evaluates the Gate-A probe load model of
// target in world, over the arena-node configs the world deploys.
func EvaluateGateAProbeAmplification(world WorldSpec, target string) (ProbeAmplification, error) {
	out := ProbeAmplification{Target: target, MaxProbeRPS: ProbeRPSAt(0)}
	entries, err := worldTrafficEntries(world)
	if err != nil {
		return out, err
	}
	overhead := RuntimeOverheadForProvider(asyncProviderOf(world))
	cfgs := runtimeConfigsForWorld(world)

	probeExp, _, err := evaluateRequestAmplification(cfgs, []string{target}, overhead, false)
	if err != nil {
		return out, fmt.Errorf("gate-a probe amplification of %q: %w", target, err)
	}
	probeCold, _, err := evaluateRequestAmplification(cfgs, []string{target}, overhead, true)
	if err != nil {
		return out, fmt.Errorf("gate-a probe amplification of %q: %w", target, err)
	}
	entryExp, _, err := evaluateRequestAmplification(cfgs, entries, overhead, false)
	if err != nil {
		return out, err
	}
	entryCold, _, err := evaluateRequestAmplification(cfgs, entries, overhead, true)
	if err != nil {
		return out, err
	}

	out.PerProbeExpected = sumMultiplicity(probeExp)
	out.PerProbeCold = sumMultiplicity(probeCold)
	out.TargetLatencyMs = probeExp.HTTPLatencyMs[target]
	out.TargetWorstLatencyMs = probeExp.HTTPWorstLatencyMs[target]
	out.EntryPerRequestExpected = sumMultiplicity(entryExp)
	out.EntryPerRequestCold = sumMultiplicity(entryCold)

	out.EntryMilliRPS = world.Traffic.BaseMilliRPS()
	out.EntryPeakMilliRPS = max(world.Traffic.PeakMilliRPS(), out.EntryMilliRPS)
	out.BackgroundExpectedRPS = float64(out.EntryMilliRPS) / 1000 * out.EntryPerRequestExpected
	out.BackgroundUpperRPS = float64(out.EntryPeakMilliRPS) / 1000 * out.EntryPerRequestCold
	out.UpperBoundRPS = out.BackgroundUpperRPS + out.MaxProbeRPS*out.PerProbeCold

	return out, nil
}

// RedisOpsPerExecution counts the datastore ops one execution of service
// performs on datastore ref (the F-REDIS-LATENCY client-path delay applies
// to each of them).
func RedisOpsPerExecution(world WorldSpec, service, ref string) (int, error) {
	for _, cfg := range runtimeConfigsForWorld(world) {
		if cfg.Service.Name != service {
			continue
		}
		n := 0
		for _, ep := range cfg.Endpoints {
			for _, op := range ep.Datastore {
				if op.Ref == ref {
					n++
				}
			}
		}

		return n, nil
	}

	return 0, fmt.Errorf("service %q is not in the world", service)
}

// FaultTimeoutCall is one executable sync call (or route) whose callee time,
// with the Gate-A fault applied, exceeds the caller's timeout: in the worst
// healthy case (every cache lookup misses, slowest branch) and/or expected.
type FaultTimeoutCall struct {
	Caller            string  `json:"caller"`
	Target            string  `json:"target"`
	Route             bool    `json:"route"`
	TimeoutMs         int     `json:"timeout_ms"`
	WorstLatencyMs    float64 `json:"worst_latency_ms"`
	ExpectedLatencyMs float64 `json:"expected_latency_ms"`
	ExpectedExceeds   bool    `json:"expected_exceeds_timeout"`
}

// GateAFaultTimeoutExposure reports every executable sync call (or route)
// whose worst-case callee time exceeds the caller's timeout once extraMs is
// added to each execution of target: the Gate-A fault itself
// (F-SERVICE-LATENCY latency_ms, or F-REDIS-LATENCY latency_ms times the
// target's ops on the slowed datastore). A timed-out call is retried and,
// inside a consumer continuation, the record is redelivered: load the probe
// model above does not bound (G1-attempt-1, latency_ms 1500 against 1000 ms
// callers). An empty result means the fault cannot cause a healthy timeout.
func GateAFaultTimeoutExposure(world WorldSpec, target string, extraMs float64) ([]FaultTimeoutCall, error) {
	entries, err := worldTrafficEntries(world)
	if err != nil {
		return nil, err
	}
	cfgs := runtimeConfigsForWorld(world)
	found := false
	for i := range cfgs {
		if cfgs[i].Service.Name != target {
			continue
		}
		found = true
		for j := range cfgs[i].Endpoints {
			w := &cfgs[i].Endpoints[j].Work.CPUMs
			if w.Kind != "fixed" {
				return nil, fmt.Errorf("target %q work is not fixed", target)
			}
			w.Value = math.Max(1, w.Value) + extraMs
		}
	}
	if !found {
		return nil, fmt.Errorf("target %q is not in the world", target)
	}
	overhead := RuntimeOverheadForProvider(asyncProviderOf(world))
	cold, _, err := evaluateRequestAmplification(cfgs, entries, overhead, true)
	if err != nil {
		return nil, err
	}
	expected, _, err := evaluateRequestAmplification(cfgs, entries, overhead, false)
	if err != nil {
		return nil, err
	}
	var out []FaultTimeoutCall
	for _, c := range cold.Calls {
		if c.WorstLatencyMs <= float64(c.TimeoutMs) {
			continue
		}
		exp := overhead.HTTPHopMs + expected.HTTPLatencyMs[c.Target]
		out = append(out, FaultTimeoutCall{Caller: c.Caller, Target: c.Target, Route: c.Route, TimeoutMs: c.TimeoutMs,
			WorstLatencyMs: c.WorstLatencyMs, ExpectedLatencyMs: exp, ExpectedExceeds: exp > float64(c.TimeoutMs)})
	}

	return out, nil
}
