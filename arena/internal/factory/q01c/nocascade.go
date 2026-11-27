package q01c

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// NoCascadeRule names the Q01C-NOCASCADE rule (C14 integration, independent
// contract review MAJOR-1 (iii); refuse-only).
const NoCascadeRule = "DC1_A_ALONE_NO_UPSTREAM_TIMEOUT_WORST_BRANCH_V1"

// NoCascadeHop is one executable synchronous call or front-door route of the
// frozen request-amplification model whose target is X or an ancestor of X.
type NoCascadeHop struct {
	Caller    string `json:"caller"`
	Target    string `json:"target"`
	Route     bool   `json:"route"`
	TimeoutMs int    `json:"timeout_ms"`
	// WorstLatencyMs is the frozen model's worst healthy duration of the
	// call (hop included); AddedLatencyMs is A's latency added along the
	// target's worst branch (once per execution of X on it).
	WorstLatencyMs float64 `json:"worst_latency_ms"`
	AddedLatencyMs float64 `json:"added_latency_ms"`
	MarginMs       float64 `json:"margin_ms"`
	TimedOut       bool    `json:"timed_out"`
}

// NoCascadeResult is the rule's evaluation on one world.
type NoCascadeResult struct {
	Rule      string         `json:"rule"`
	X         string         `json:"x"`
	LatencyMs float64        `json:"latency_ms"`
	Verdict   string         `json:"verdict"` // PASS | FAIL | MISSING
	Reason    string         `json:"reason,omitempty"`
	Ancestors []string       `json:"ancestors"`
	Hops      []NoCascadeHop `json:"hops"`
	// WorstMarginMs is the smallest timeout - (worst + added) over the hops.
	WorstMarginMs float64 `json:"worst_margin_ms"`
}

// NoCascadeIndex evaluates the rule on a world's runtime configurations
// (every service), traffic entries and async provider -- the exact inputs
// of worldgen.EvaluateRequestAmplification, the frozen model the C14
// lr-plan reports -- for A = latencyMs on X. For every executable call and
// front-door route of the model into X or an ancestor of X (a service that
// reaches X through executable calls or routes), the call's frozen worst
// healthy duration plus A's latency added along the target's worst branch
// must stay strictly below the call's timeout:
//
//	WorstLatencyMs(c) + added(target(c)) < TimeoutMs(c)
//
// added(X) = latencyMs; added(s) for another service is, over its worst
// endpoint, the sum over its sequential synchronous calls of added(callee),
// plus for each maximal run of consecutive parallel synchronous calls the
// run's waves (ceil(n / RuntimeParallelCallLimit)) times its largest
// added(callee), plus the largest added(target) of its routes (the frozen
// worst-branch composition of worldgen callLatency: every cache lookup
// misses, a route takes its slowest target; the parallel term is an upper
// bound). With added(target) = latencyMs it is the frozen timeout-cascade
// index (pre-seed gate C-NOCASCADE part (i)); the worst-branch sum is what
// the gate's cascade model (part (ii)) shows: on sealed lr-case-p22 (X
// svc-011) and lr-case-p24 (X svc-016) an ancestor executes X up to three
// times on its worst branch, and A alone at 600 ms failed upstream calls on
// both, while the single-addition index stays 0 on both. Any hop at or
// above its timeout is FAIL; an unevaluable model, a cyclic call graph, no
// positive latency or no hop into X is MISSING.
func NoCascadeIndex(cfgs []config.Config, entries []string, asyncProvider, x string, latencyMs float64) NoCascadeResult {
	r := NoCascadeResult{Rule: NoCascadeRule, X: x, LatencyMs: latencyMs, Verdict: StatusMissing, Ancestors: []string{}, Hops: []NoCascadeHop{}}
	switch {
	case !(latencyMs > 0) || math.IsInf(latencyMs, 0):
		r.Reason = fmt.Sprintf("A's latency_ms %v is not a positive number", latencyMs)
		return r
	case len(entries) == 0:
		r.Reason = "the world declares no traffic entry services"
		return r
	}
	byName := map[string]config.Config{}
	for _, c := range cfgs {
		byName[c.Service.Name] = c
	}
	if _, ok := byName[x]; !ok {
		r.Reason = fmt.Sprintf("X %q has no configuration in the world", x)
		return r
	}
	amp, err := worldgen.EvaluateRequestAmplification(cfgs, entries, worldgen.RuntimeOverheadForProvider(asyncProvider))
	if err != nil {
		r.Reason = "the frozen request-amplification model is not evaluable: " + err.Error()
		return r
	}
	added := map[string]float64{}
	state := map[string]int{} // 1 visiting, 2 done
	var cyc string
	var walk func(s string) float64
	walk = func(s string) float64 {
		switch state[s] {
		case 2:
			return added[s]
		case 1:
			cyc = s
			return 0
		}
		state[s] = 1
		v := 0.0
		if s == x {
			v = latencyMs
		} else if c, ok := byName[s]; ok {
			for _, ep := range c.Endpoints {
				d, gm, n := 0.0, 0.0, 0
				flush := func() {
					if n > 0 {
						d += float64((n+worldgen.RuntimeParallelCallLimit-1)/worldgen.RuntimeParallelCallLimit) * gm
					}
					gm, n = 0, 0
				}
				for _, call := range ep.Calls {
					switch {
					case call.Kind != "sync":
						// publishes do not break a parallel run (callLatency)
					case call.Parallel:
						n++
						gm = math.Max(gm, walk(call.Target))
					default:
						flush()
						d += walk(call.Target)
					}
				}
				flush()
				rm := 0.0
				for _, t := range ep.Routing.Targets {
					rm = math.Max(rm, walk(t))
				}
				v = math.Max(v, d+rm)
			}
		}
		state[s], added[s] = 2, v

		return v
	}
	ups := map[string]bool{x: true}
	for changed := true; changed; {
		changed = false
		for _, c := range amp.Calls {
			if ups[c.Target] && !ups[c.Caller] {
				ups[c.Caller], changed = true, true
			}
		}
	}
	for n := range ups {
		walk(n)
		if n != x {
			r.Ancestors = append(r.Ancestors, n)
		}
	}
	sort.Strings(r.Ancestors)
	if cyc != "" {
		r.Reason = fmt.Sprintf("the call graph has a cycle through %s (the worst-branch composition needs the frozen acyclic graph)", cyc)
		return r
	}
	var bad []string
	for _, c := range amp.Calls {
		if !ups[c.Target] {
			continue
		}
		h := NoCascadeHop{Caller: c.Caller, Target: c.Target, Route: c.Route, TimeoutMs: c.TimeoutMs, WorstLatencyMs: c.WorstLatencyMs, AddedLatencyMs: added[c.Target]}
		h.MarginMs = float64(c.TimeoutMs) - (c.WorstLatencyMs + h.AddedLatencyMs)
		h.TimedOut = !(c.WorstLatencyMs+h.AddedLatencyMs < float64(c.TimeoutMs))
		if len(r.Hops) == 0 || h.MarginMs < r.WorstMarginMs {
			r.WorstMarginMs = h.MarginMs
		}
		r.Hops = append(r.Hops, h)
		if h.TimedOut {
			kind := "call"
			if c.Route {
				kind = "route"
			}
			bad = append(bad, fmt.Sprintf("%s %s -> %s: worst %.1f ms + A's added %.1f ms >= timeout %d ms", kind, c.Caller, c.Target, c.WorstLatencyMs, h.AddedLatencyMs, c.TimeoutMs))
		}
	}
	sort.Slice(r.Hops, func(i, j int) bool {
		if r.Hops[i].Caller != r.Hops[j].Caller {
			return r.Hops[i].Caller < r.Hops[j].Caller
		}
		return r.Hops[i].Target < r.Hops[j].Target
	})
	sort.Strings(bad)
	switch {
	case len(r.Hops) == 0:
		r.Reason = fmt.Sprintf("the frozen model executes no call or route into X %s", x)
	case len(bad) > 0:
		r.Verdict = StatusFail
		if len(bad) > 6 {
			bad = append(bad[:6], fmt.Sprintf("and %d more", len(bad)-6))
		}
		r.Reason = "A alone can time out an upstream hop of X: " + strings.Join(bad, "; ")
	default:
		r.Verdict = StatusPass
	}

	return r
}

// noCascade is Q01C-NOCASCADE (H-VALID): NoCascadeIndex on the stage's
// sealed world (every service configuration, world.json's traffic entries
// and async provider) for A's sealed latency_ms on X. FAIL is REJECT (A
// alone could fail an upstream call, so B's propagation evidence would not
// be attributable: contract REPORT R1); MISSING is INCONCLUSIVE. The C14
// lr-preseed-go reports the same function on the scheduled world and the
// pre-seed gate requires it PASS, so a world the gate admits is not refused
// here unless the sealed stage world differs from the scheduled one.
func (e *evaluation) noCascade() {
	const id = "Q01C-NOCASCADE"
	t := e.topo
	if t == nil || len(t.cfgs) == 0 {
		e.add(id, StatusMissing, "no re-derived sealed world (Q01C-TOPOLOGY did not read it)", nil)
		return
	}
	r := NoCascadeIndex(t.cfgs, t.trafficEntry, t.asyncProvider, t.x, e.in.A.Params["latency_ms"])
	vals := map[string]float64{"latency_ms": r.LatencyMs, "upstream_hops_checked": float64(len(r.Hops))}
	timedOut := 0
	for _, h := range r.Hops {
		if h.TimedOut {
			timedOut++
		}
	}
	vals["upstream_hops_timed_out"] = float64(timedOut)
	if len(r.Hops) > 0 {
		vals["worst_margin_ms"] = r.WorstMarginMs
	}
	switch r.Verdict {
	case StatusPass:
		e.add(id, StatusPass, fmt.Sprintf("%s: %d hops into X %s and its ancestors %v keep worst + A's added latency below their timeouts (worst margin %.1f ms)",
			r.Rule, len(r.Hops), r.X, r.Ancestors, r.WorstMarginMs), vals)
	case StatusFail:
		e.add(id, StatusFail, r.Rule+": "+r.Reason, vals)
	default:
		e.add(id, StatusMissing, r.Rule+": "+r.Reason, vals)
	}
}
