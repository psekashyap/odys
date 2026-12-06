package compound

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// judgement accumulates one check's clauses: any failed clause FAILs it,
// otherwise any missing clause makes it MISSING.
type judgement struct {
	id          string
	fails, miss []string
	vals        map[string]float64
	passDetail  string
}

func newJudgement(id string) *judgement { return &judgement{id: id, vals: map[string]float64{}} }

func (j *judgement) fail(f string, a ...any)    { j.fails = append(j.fails, fmt.Sprintf(f, a...)) }
func (j *judgement) missing(f string, a ...any) { j.miss = append(j.miss, fmt.Sprintf(f, a...)) }

func (e *evaluation) record(j *judgement) {
	switch {
	case len(j.fails) > 0:
		e.add(j.id, StatusFail, strings.Join(append(j.fails, j.miss...), "; "), j.vals)
	case len(j.miss) > 0:
		e.add(j.id, StatusMissing, strings.Join(j.miss, "; "), j.vals)
	default:
		e.add(j.id, StatusPass, j.passDetail, j.vals)
	}
}

// edgeSeries are the series of metric on caller-side edges (service,
// call_slot).
func (x *export) edgeSeries(metric string, edges []Edge) []series {
	var out []series
	for _, ed := range edges {
		out = append(out, x.sel(metric, selector{"service": ed.Service, "call_slot": ed.Slot})...)
	}

	return out
}

// quantileOf is x.quantile over an explicit series list (the same code, on a
// one-metric export).
func quantileOf(q float64, metric string, ss []series, w window) (float64, string) {
	sub := &export{metrics: map[string][]series{metric: ss}}

	return sub.quantile(q, metric, selector{}, w)
}

// p95Delta is the p95 of the duration histogram series ss over w minus over
// the reference ref (q01's delta metric), with q01's coverage rule on both
// windows (an absent or stopping series is MISSING, never a zero).
func (e *evaluation) p95Delta(what, metric string, ss []series, w, ref window) (float64, string) {
	tel := e.tol.Telemetry
	if len(ss) == 0 {
		return 0, what + ": no series"
	}
	for _, c := range []struct {
		name string
		win  window
	}{{"reference", ref}, {"judged", w}} {
		if ok, why := coverage(ss, c.win, tel.MinSamples, tel.MaxGapSeconds); !ok {
			return 0, fmt.Sprintf("%s %s window: %s", what, c.name, why)
		}
	}
	b, why := quantileOf(0.95, metric, ss, ref)
	if why != "" {
		return 0, what + " reference: " + why
	}
	v, why := quantileOf(0.95, metric, ss, w)
	if why != "" {
		return 0, what + ": " + why
	}

	return v - b, ""
}

// failures are the failure count and the total over w of a counter family:
// all its series and the failure ones (bad). A failure series that does not
// exist has no failure (Prometheus creates it at the first failure).
func failures(all, bad []series, w window) (f, n float64, why string) {
	n, ok, r := sumIncrease(all, w)
	if !ok {
		return 0, 0, r
	}
	if len(bad) > 0 {
		v, ok, r := sumIncrease(bad, w)
		switch {
		case ok:
			f = v
		case r != "no series":
			return 0, 0, r
		}
	}

	return f, n, ""
}

// excess is the zero-reference excess rule (Tolerances.Compound.Propagation
// and UserFacing.Errors): over the judged window w at least MinCount
// failures and a failure ratio above the reference's by more than
// MinRatioExcess, with exactly zero failures on the same series over the
// reference ref and traffic in both. A reference with failures makes the
// excess unattributable (MISSING), never PASS.
func (e *evaluation) excess(j *judgement, what string, all, bad []series, w, ref window, rule Excess) (ok bool) {
	tel := e.tol.Telemetry
	if len(all) == 0 {
		j.missing("%s: no series", what)
		return false
	}
	for _, c := range []struct {
		name string
		win  window
	}{{"reference", ref}, {"judged", w}} {
		if ok, why := coverage(all, c.win, tel.MinSamples, tel.MaxGapSeconds); !ok {
			j.missing("%s %s window: %s", what, c.name, why)
			return false
		}
	}
	fr, nr, why := failures(all, bad, ref)
	if why != "" {
		j.missing("%s reference: %s", what, why)
		return false
	}
	fw, nw, why := failures(all, bad, w)
	if why != "" {
		j.missing("%s judged: %s", what, why)
		return false
	}
	key := valueKey(what)
	j.vals[key+"_failures"], j.vals[key+"_total"], j.vals[key+"_ref_failures"], j.vals[key+"_ref_total"] = fw, nw, fr, nr
	switch {
	case !(nr > 0) || !(nw > 0):
		j.missing("%s: no traffic in the reference (%v) or the judged window (%v)", what, nr, nw)
		return false
	case fr > 0:
		j.missing("%s: %v failures in the reference window: the excess is not attributable (zero-reference rule)", what, fr)
		return false
	}
	ratio := fw/nw - fr/nr
	j.vals[key+"_ratio_excess"] = ratio
	if !(fw >= float64(rule.MinCount) && ratio > rule.MinRatioExcess) {
		j.fail("%s: %v failures of %v (ratio excess %.4f), criterion >= %d and > %.4f over a quiet reference", what, fw, nw, ratio, rule.MinCount, rule.MinRatioExcess)
		return false
	}

	return true
}

// valueKey is the recorded value prefix of an excess family.
func valueKey(what string) string {
	switch what {
	case "X->Y calls":
		return "xy_calls"
	case "X 502 responses":
		return "x_502"
	case "X's callers' calls to X":
		return "x_callers_calls"
	case "front door non-2xx":
		return "front_door_non2xx"
	}

	return strings.NewReplacer(" ", "_", "'", "", "->", "_").Replace(what)
}

// nonOK are the failure series of a downstream_calls_total family.
func nonOK(ss []series) []series {
	var out []series
	for _, s := range ss {
		if s.labels["outcome"] != "ok" {
			out = append(out, s)
		}
	}

	return out
}

func statusIs(ss []series, pred func(string) bool) []series {
	var out []series
	for _, s := range ss {
		if pred(s.labels["status"]) {
			out = append(out, s)
		}
	}

	return out
}

func non2xx(s string) bool { return !strings.HasPrefix(s, "2") }

// effectA is Q01C-EFFECT-A (H-A): A's latency effect in the A-only window,
// on X itself (member A's signed effect criterion, target_http_p95_delta_s
// >= 0.24 over [a_A + 15 s, a_B)), on X's callers' call slots to X (the same
// threshold on the caller-side duration histograms) and in A's own actuator
// read of A_ONLY.
func (e *evaluation) effectA() {
	j := newJudgement("Q01C-EFFECT-A")
	x, w, c := e.x, e.w, e.tol.MemberA.Effect[0]
	if v, why := e.p95Delta("X "+e.in.A.TargetService+" http p95", "http_request_duration_seconds_bucket",
		x.sel("http_request_duration_seconds_bucket", selector{"service": e.in.A.TargetService}), w.AJ, w.BL); why != "" {
		j.missing("%s", why)
	} else {
		j.vals["x_http_p95_delta_s"] = v
		if !(v >= c.Value) {
			j.fail("X http p95 delta %.4f s over the A-only window, criterion %s %s %g", v, c.Metric, c.Op, c.Value)
		}
	}
	if e.topo == nil {
		j.missing("no re-derived topology (X's callers unknown)")
	} else if v, why := e.p95Delta("X's callers' call-slot p95", "downstream_duration_seconds_bucket",
		x.edgeSeries("downstream_duration_seconds_bucket", e.topo.xCallers), w.AJ, w.BL); why != "" {
		j.missing("%s", why)
	} else {
		j.vals["x_callers_p95_delta_s"] = v
		if !(v >= e.tol.Compound.CallerLatencyP95DeltaS) {
			j.fail("X's callers' call-slot p95 delta %.4f s over the A-only window, criterion >= %g", v, e.tol.Compound.CallerLatencyP95DeltaS)
		}
	}
	ex, ok1 := e.obs(ActuatorA, WindowAOnly, "exercised_ops")
	af, ok2 := e.obs(ActuatorA, WindowAOnly, SignalA)
	switch {
	case !ok1 || !ok2:
		j.missing("no usable A_ONLY read of A")
	case !(af >= 1 && ex >= af):
		j.fail("A's A_ONLY read %s=%d of exercised_ops=%d", SignalA, af, ex)
	}
	e.record(j)
}

// effectB is Q01C-EFFECT-B (H-B): Y's pod replaced (member B's signed effect
// criterion target_pod_replaced >= 1, q01's rule: no baseline pod of Y
// reports in B's harness recovery window and one does, the pods unchanged
// from the baseline to B's application), and X->Y calls failing at B's
// application (B's own actuator read and the X->Y call-slot read of
// B_EFFECT).
func (e *evaluation) effectB() {
	j := newJudgement("Q01C-EFFECT-B")
	x, w, tel := e.x, e.w, e.tol.Telemetry
	Y := e.in.B.TargetService
	pods := x.podsOf(Y)
	preB := window{math.Max(w.obs.a, w.aB-e.tol.Timing.PreInjectionSeconds), w.aB}
	covered := true
	for _, c := range []struct {
		name string
		win  window
	}{{"baseline", w.BL}, {"B recovery", w.RB}} {
		if ok, why := coverage(pods, c.win, tel.MinSamples, tel.MaxGapSeconds); !ok {
			j.missing("up of Y's pods, %s window: %s", c.name, why)
			covered = false
		}
	}
	if covered {
		before, pre, later := x.podsReporting(Y, w.BL), x.podsReporting(Y, preB), x.podsReporting(Y, w.RB)
		replaced := len(before) > 0 && len(later) > 0
		for p := range before {
			replaced = replaced && !later[p]
		}
		switch {
		case len(before) == 0 || len(later) == 0:
			j.missing("up: no pod of Y reports in the baseline or in B's recovery window")
		case !sameSet(pre, before):
			j.fail("Y's pods changed between the baseline and B's application (not B's effect)")
		case !replaced:
			j.fail("target_pod_replaced = 0: a baseline pod of Y still reports in B's recovery window, criterion target_pod_replaced >= 1")
		default:
			j.vals["target_pod_replaced"] = 1
		}
	}
	ex, ok1 := e.obs(ActuatorB, WindowBEffect, "exercised_ops")
	af, ok2 := e.obs(ActuatorB, WindowBEffect, SignalB)
	switch {
	case !ok1 || !ok2:
		j.missing("no usable B_EFFECT read of B")
	case !(af >= 1 && ex >= af):
		j.fail("B's B_EFFECT read %s=%d of exercised_ops=%d", SignalB, af, ex)
	default:
		j.vals["b_read_"+SignalB], j.vals["b_read_exercised_ops"] = float64(af), float64(ex)
	}
	if e.topo == nil {
		j.missing("no re-derived topology (X->Y slots unknown)")
	} else if ex, f, ok := e.edgeSum(WindowBEffect, e.topo.edges()); !ok {
		j.missing("no usable B_EFFECT call-slot read")
	} else {
		j.vals["xy_read_exercised"], j.vals["xy_read_failed"] = float64(ex), float64(f)
		if !(f >= 1 && ex >= f) {
			j.fail("X->Y call-slot read over B_EFFECT: %d failed of %d (B's crash did not reach the X->Y edge)", f, ex)
		}
	}
	e.record(j)
}

// overlap is Q01C-OVERLAP (H-OVL): the two effects measurably intersect.
// B's whole pre-registered effect window [a_B, a_B + 60 s] lies inside A's
// active interval (journal), A's effect is measured inside it (member A's
// signed threshold on X's p95 over XB, and A's own B_EFFECT read showing
// every request to X delayed), and the
// two harness-established effect phases intersect for at least
// timing.min_effect_seconds.
func (e *evaluation) overlap() {
	j := newJudgement("Q01C-OVERLAP")
	w, skew := e.w, e.tol.Timing.MaxClockSkewSeconds
	if !(w.aA < w.XB.a && w.XB.b <= w.rA-skew) {
		j.fail("B's effect window [%.1f, %.1f] is not inside A's active interval [%.1f, %.1f)", w.XB.a, w.XB.b, w.aA, w.rA)
	}
	c := e.tol.MemberA.Effect[0]
	if v, why := e.p95Delta("X http p95 in B's effect window", "http_request_duration_seconds_bucket",
		e.x.sel("http_request_duration_seconds_bucket", selector{"service": e.in.A.TargetService}), w.XB, w.BL); why != "" {
		j.missing("%s", why)
	} else {
		j.vals["x_http_p95_delta_in_b_effect_s"] = v
		if !(v >= c.Value) {
			j.fail("A's effect is not present in B's effect window: X http p95 delta %.4f s, criterion %s %g", v, c.Op, c.Value)
		}
	}
	ex, ok1 := e.obs(ActuatorA, WindowBEffect, "exercised_ops")
	af, ok2 := e.obs(ActuatorA, WindowBEffect, SignalA)
	switch {
	case !ok1 || !ok2:
		j.missing("no usable B_EFFECT read of A")
	case !(af >= 1 && af == ex):
		// The latency applies to every request while present (sealed F02
		// Gate-A effect reads: delayed_ops == exercised_ops, e.g. 91 of 91 on
		// lr-case-p22), and B_EFFECT lies strictly inside A's active
		// interval: every request to X in B's effect window was delayed.
		j.fail("A's B_EFFECT read %s=%d of exercised_ops=%d (A's latency did not cover B's whole effect window)", SignalA, af, ex)
	default:
		j.vals["a_read_b_effect_"+SignalA], j.vals["a_read_b_effect_exercised_ops"] = float64(af), float64(ex)
	}
	eA, eB := e.fA.Effect, e.fB.Effect
	if eA.Start.IsZero() || eA.End.IsZero() || eB.Start.IsZero() || eB.End.IsZero() {
		j.missing("a harness effect phase has no start or end")
	} else {
		ov := math.Min(unix(eA.End), unix(eB.End)) - math.Max(unix(eA.Start), unix(eB.Start))
		j.vals["effect_phase_intersection_s"] = ov
		if !(ov >= e.tol.Timing.MinEffectSeconds) {
			j.fail("the harness effect phases of A [%v, %v] and B [%v, %v] intersect %.1f s (< %.1f s)", eA.Start, eA.End, eB.Start, eB.End, ov, e.tol.Timing.MinEffectSeconds)
		}
	}
	e.record(j)
}

// distinct is Q01C-DISTINCT (H-DIST): B's signature is absent before B, so
// that what follows B's application is B's and not A's: no failed call to Y
// in B's own A_ONLY read, no failed X->Y call in the A_ONLY call-slot read or
// in Prometheus over the pre-B reference, no 502 from X over it, Y's pods
// unchanged until B. A's own signature before B is H-A.
func (e *evaluation) distinct() {
	j := newJudgement("Q01C-DISTINCT")
	x, w := e.x, e.w
	ex, ok1 := e.obs(ActuatorB, WindowAOnly, "exercised_ops")
	af, ok2 := e.obs(ActuatorB, WindowAOnly, SignalB)
	switch {
	case !ok1 || !ok2:
		j.missing("no usable A_ONLY read of B")
	case !(af == 0 && ex >= 1):
		j.fail("B's A_ONLY read %s=%d of exercised_ops=%d (calls to Y failed before B, or none was made)", SignalB, af, ex)
	}
	if e.topo == nil {
		j.missing("no re-derived topology")
		e.record(j)
		return
	}
	if ex, f, ok := e.edgeSum(WindowAOnly, e.topo.edges()); !ok {
		j.missing("no usable A_ONLY call-slot read")
	} else if !(f == 0 && ex >= 1) {
		j.fail("X->Y call-slot read over A_ONLY: %d failed of %d (A alone failed X->Y calls: the effects are not distinct)", f, ex)
	}
	for _, c := range []struct {
		what     string
		all, bad []series
	}{
		{"X->Y calls", x.edgeSeries("downstream_calls_total", e.topo.edges()), nonOK(x.edgeSeries("downstream_calls_total", e.topo.edges()))},
		{"X 502 responses", x.sel("http_requests_total", selector{"service": e.topo.x}),
			statusIs(x.sel("http_requests_total", selector{"service": e.topo.x}), func(s string) bool { return s == "502" })},
	} {
		if ok, why := coverage(c.all, w.REF, e.tol.Telemetry.MinSamples, e.tol.Telemetry.MaxGapSeconds); !ok {
			j.missing("%s over the pre-B reference: %s", c.what, why)
			continue
		}
		f, n, why := failures(c.all, c.bad, w.REF)
		switch {
		case why != "":
			j.missing("%s over the pre-B reference: %s", c.what, why)
		case !(n > 0):
			j.missing("%s: no traffic in the pre-B reference", c.what)
		case f > 0:
			j.fail("%s: %v failures of %v before B's application (B's signature before B)", c.what, f, n)
		}
	}
	preB := window{math.Max(w.obs.a, w.aB-e.tol.Timing.PreInjectionSeconds), w.aB}
	if before, pre := x.podsReporting(e.topo.y, w.BL), x.podsReporting(e.topo.y, preB); len(before) == 0 {
		j.missing("no pod of Y reports in the baseline")
	} else if !sameSet(before, pre) {
		j.fail("Y's pods changed before B's application")
	}
	e.record(j)
}

// propagation is Q01C-PROPAGATION (H-P): B's effect propagates through X to
// X's callers in B's effect window XB, by the zero-reference excess rule over
// the pre-B reference, on three independent Prometheus series families --
// the X->Y call slots (failed X->Y calls), X's own 502 responses ("required
// dependency failure"; A's latency produces one only when X's callers time
// out mid-call, which the quiet pre-B reference excludes), X's callers' call
// slots to X -- and in the harness's call-slot reads of X's callers (failed
// calls in B_EFFECT, none in A_ONLY).
func (e *evaluation) propagation() {
	j := newJudgement("Q01C-PROPAGATION")
	if e.topo == nil {
		j.missing("no re-derived topology")
		e.record(j)
		return
	}
	x, w, rule := e.x, e.w, e.tol.Compound.Propagation
	xy := x.edgeSeries("downstream_calls_total", e.topo.edges())
	e.excess(j, "X->Y calls", xy, nonOK(xy), w.XB, w.REF, rule)
	xs := x.sel("http_requests_total", selector{"service": e.topo.x})
	e.excess(j, "X 502 responses", xs, statusIs(xs, func(s string) bool { return s == "502" }), w.XB, w.REF, rule)
	cs := x.edgeSeries("downstream_calls_total", e.topo.xCallers)
	e.excess(j, "X's callers' calls to X", cs, nonOK(cs), w.XB, w.REF, rule)
	exA, fA, okA := e.edgeSum(WindowAOnly, e.topo.xCallers)
	exB, fB, okB := e.edgeSum(WindowBEffect, e.topo.xCallers)
	switch {
	case !okA || !okB:
		j.missing("no usable A_ONLY / B_EFFECT call-slot read of X's callers")
	case fA > 0:
		j.missing("X's callers' call-slot read over A_ONLY shows %d failed of %d: the propagated failures are not attributable", fA, exA)
	case !(fB >= int64(rule.MinCount) && exB >= fB):
		j.fail("X's callers' call-slot read over B_EFFECT: %d failed of %d (B's failure did not reach X's callers)", fB, exB)
	default:
		j.vals["x_callers_read_failed"], j.vals["x_callers_read_exercised"] = float64(fB), float64(exB)
	}
	e.record(j)
}

// userFacing is Q01C-USER-FACING (H-UF): user-facing degradation at the
// world's front door during the compound: its http p95 over the overlap
// above its pre-injection p95 by member A's signed effect threshold (latency
// arm), OR its non-2xx responses over B's effect window by the zero-reference
// excess rule over the pre-B reference (error arm). PASS when either arm
// passes; FAIL when both fail; otherwise MISSING.
func (e *evaluation) userFacing() {
	j := newJudgement("Q01C-USER-FACING")
	if e.topo == nil {
		j.missing("no re-derived topology (front door unknown)")
		e.record(j)
		return
	}
	x, w, uf := e.x, e.w, e.tol.Compound.UserFacing
	fd := e.topo.frontDoor
	lat := newJudgement("latency")
	if v, why := e.p95Delta("front door "+fd+" http p95", "http_request_duration_seconds_bucket",
		x.sel("http_request_duration_seconds_bucket", selector{"service": fd}), w.OJ, w.PRE); why != "" {
		lat.missing("%s", why)
	} else {
		j.vals["front_door_p95_delta_s"] = v
		if !(v >= uf.P95DeltaS) {
			lat.fail("front door p95 delta %.4f s over the overlap vs pre-injection, criterion >= %g", v, uf.P95DeltaS)
		}
	}
	errs := newJudgement("errors")
	fs := x.sel("http_requests_total", selector{"service": fd})
	e.excess(errs, "front door non-2xx", fs, statusIs(fs, non2xx), w.XB, w.REF, uf.Errors)
	for k, v := range errs.vals {
		j.vals[k] = v
	}
	pass := func(s *judgement) bool { return len(s.fails) == 0 && len(s.miss) == 0 }
	both := append(append(append([]string{}, lat.fails...), lat.miss...), append(errs.fails, errs.miss...)...)
	sort.Strings(both)
	switch {
	case pass(lat) && pass(errs):
		j.passDetail = "latency and error arms"
	case pass(lat):
		j.passDetail = "latency arm (error arm: " + strings.Join(append(errs.fails, errs.miss...), "; ") + ")"
	case pass(errs):
		j.passDetail = "error arm (latency arm: " + strings.Join(append(lat.fails, lat.miss...), "; ") + ")"
	case len(lat.fails) > 0 && len(errs.fails) > 0:
		j.fails = both
	default:
		j.miss = both
	}
	e.record(j)
}

// postReads is Q01C-POST-READS (part of H-R): after both removals both
// actuators read no affected operation with their mutation absent and
// operations exercised, and no X->Y call failed (the C13 F01 confirmation
// rule C11, applied to both members and the X->Y edge).
func (e *evaluation) postReads() {
	j := newJudgement("Q01C-POST-READS")
	for _, f := range []struct{ id, signal string }{{ActuatorA, SignalA}, {ActuatorB, SignalB}} {
		ex, ok1 := e.obs(f.id, WindowPost, "exercised_ops")
		af, ok2 := e.obs(f.id, WindowPost, f.signal)
		mp, ok3 := e.obs(f.id, WindowPost, "mutation_present")
		switch {
		case !ok1 || !ok2 || !ok3:
			j.missing("no usable POST read of %s", f.id)
		case !(af == 0 && mp == 0 && ex >= 1):
			j.fail("%s POST read %s=%d mutation_present=%d exercised_ops=%d (want 0, 0, > 0)", f.id, f.signal, af, mp, ex)
		}
	}
	if e.topo == nil {
		j.missing("no re-derived topology")
	} else if ex, f, ok := e.edgeSum(WindowPost, e.topo.edges()); !ok {
		j.missing("no usable POST call-slot read")
	} else if !(f == 0 && ex >= 1) {
		j.fail("X->Y call-slot read over POST: %d failed of %d (want 0 of > 0)", f, ex)
	}
	e.record(j)
}
