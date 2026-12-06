package compound

import (
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

// AnchoredMemberPassDetail marks a Q01C-RECOVERY-B PASS that used the
// member form of the C13 v3 anchored-recovery exception (countable, as v3's
// ANCHORED_RECOVERY_EXCEPTION).
const AnchoredMemberPassDetail = "ANCHORED_RECOVERY_EXCEPTION (q01c member B, C13 v3 DEF-033 C2-C15 on B's own fault phase): journal RECOVERY_NOT_OBSERVED " +
	"explained by affected calls inside B's established EFFECT phase only; B's harness RECOVERY anchored at EFFECT_END established RECOVERED, " +
	"its recorded confirmation clean, the crashed pod of Y terminated and its single replacement Ready, never restarted, up and serving 2xx"

// grace checks the v6 compound recovery grace on journal j and that the
// harness recovery R ended by the journal's recovery deadline.
func (e *evaluation) grace(jd *judgement, name string, j journal, R window) {
	skew := e.tol.Timing.MaxClockSkewSeconds
	if j.Deadline.IsZero() || j.RecoveryDeadline.IsZero() {
		jd.missing("%s journal has no deadline / recovery_deadline", name)
		return
	}
	g := j.RecoveryDeadline.Sub(j.Deadline).Seconds()
	jd.vals["recovery_grace_s"] = g
	if math.Abs(g-e.tol.Compound.RecoveryGraceSeconds) > skew {
		jd.fail("%s journal recovery grace %.1f s is not the compound grace %.0f s (not the v6 compound timing)", name, g, e.tol.Compound.RecoveryGraceSeconds)
	}
	if R.b > unix(j.RecoveryDeadline)+skew {
		jd.fail("%s harness recovery ended %.1f s after the journal's recovery deadline", name, R.b-unix(j.RecoveryDeadline))
	}
}

// recoveryA is Q01C-RECOVERY-A: q01's Q01-RECOVERY agreement for A (journal
// RECOVERY_VERIFIED / RECOVERED, harness RECOVERED, recovery class
// RECOVERED), within the compound grace.
func (e *evaluation) recoveryA() {
	j := newJudgement("Q01C-RECOVERY-A")
	if e.jA.Recovery != "RECOVERED" || e.jA.State != "RECOVERY_VERIFIED" || e.fA.Recovery.Criterion != "RECOVERED" || e.m.Decision.RecoveryClass != "RECOVERED" {
		j.fail("journal recovery %q state %q, harness recovery %q, recovery class %q (all must be RECOVERED / RECOVERY_VERIFIED)",
			e.jA.Recovery, e.jA.State, e.fA.Recovery.Criterion, e.m.Decision.RecoveryClass)
	}
	e.grace(j, "A", e.jA, e.w.RA)
	e.record(j)
}

// recoveryB is Q01C-RECOVERY-B: q01's agreement for B, or -- only where it
// fails -- the member form of the C13 v3 anchored-recovery exception
// (anchored_member, C2-C15 judged on B's own fault phase, journal and the
// pods of Y). Every condition must hold, otherwise the disagreement FAILs.
func (e *evaluation) recoveryB(run string) {
	j := newJudgement("Q01C-RECOVERY-B")
	e.grace(j, "B", e.jB, e.w.RB)
	if e.jB.Recovery == "RECOVERED" && e.jB.State == "RECOVERY_VERIFIED" && e.fB.Recovery.Criterion == "RECOVERED" && e.m.Decision.RecoveryClass == "RECOVERED" {
		e.record(j)
		return
	}
	disagree := fmt.Sprintf("journal recovery %q state %q, harness recovery %q, recovery class %q", e.jB.Recovery, e.jB.State, e.fB.Recovery.Criterion, e.m.Decision.RecoveryClass)
	why := e.anchoredMember(run, j.vals)
	if len(why) > 0 {
		j.fail("%s; the anchored member exception does not apply: %s", disagree, strings.Join(why, "; "))
	} else if len(j.fails) == 0 && len(j.miss) == 0 {
		j.passDetail = AnchoredMemberPassDetail
	}
	e.record(j)
}

// anchoredMember is v3's anchoredRecovery + podTurnover (C2-C15) for member
// B, unchanged in every condition and value; the only differences are that
// the fault phase is B's (the second manifest fault), the target is Y, and
// the recovery class is the episode's.
func (e *evaluation) anchoredMember(run string, vals map[string]float64) []string {
	tol := e.tol
	ar := tol.AnchoredMember
	if len(ar.Actuators) != 1 || ar.Actuators[0] != ActuatorB {
		return []string{"C1 member B is not the pre-registered anchored actuator"}
	}
	skew := tol.Timing.MaxClockSkewSeconds
	var why []string
	need := func(ok bool, format string, a ...any) {
		if !ok {
			why = append(why, fmt.Sprintf(format, a...))
		}
	}
	f, j, pol := e.fB, e.jB, e.m.Phases.Policy
	need(f.RecoveryAnchor == "EFFECT_END", "C2 recovery anchor %q%s", f.RecoveryAnchor, quiescence.PostCauseAnchorNote(f.RecoveryAnchor))
	need(f.RecoveryMode == "CONTROLLER_RECONCILE" && j.RecoveryMode == "CONTROLLER_RECONCILE", "C3 recovery mode manifest %q journal %q", f.RecoveryMode, j.RecoveryMode)
	need(j.State == "RECOVERY_VERIFIED" && j.Recovery == "RECOVERY_NOT_OBSERVED", "C4 journal %s / %s", j.State, j.Recovery)
	need(pol.EffectMinEvidenceNS > 0 && pol.EffectConsecutive >= 1 && pol.RecoveryConsecutive >= 1, "C5 the manifest carries no phase policy")
	need(f.Effect.StopReason == "EFFECT_ESTABLISHED" && f.Effect.Criterion == "OBSERVED" && f.Effect.Consecutive >= pol.EffectConsecutive &&
		f.Effect.DurationNS >= pol.EffectMinEvidenceNS, "C5 effect %s / %s, %d consecutive, %d ns (not established)",
		f.Effect.StopReason, f.Effect.Criterion, f.Effect.Consecutive, f.Effect.DurationNS)
	inside := !j.RemovedAt.IsZero() && !j.AppliedAt.IsZero() && j.RemovedAt.After(j.AppliedAt) && j.RemovedAt.Before(f.Effect.End)
	need(inside, "C6 journal removal %v is not inside (application %v, effect end %v)", j.RemovedAt, j.AppliedAt, f.Effect.End)
	if inside {
		after := f.Effect.End.Sub(j.RemovedAt).Seconds()
		since := f.Effect.End.Sub(j.AppliedAt).Seconds()
		vals["effect_end_after_removal_s"], vals["effect_end_after_applied_s"] = after, since
		need(after <= ar.MaxEffectAfterRemovalSeconds, "C6 the effect ends %.1f s after the removal (> %.1f s)", after, ar.MaxEffectAfterRemovalSeconds)
		need(since <= ar.MaxEffectAfterRemovalSeconds, "C6 the effect ends %.1f s after the application (> %.1f s)", since, ar.MaxEffectAfterRemovalSeconds)
	}
	need(!f.Recovery.Start.IsZero() && f.Recovery.Start.Equal(f.Effect.End), "C7 recovery start %v is not the effect end %v", f.Recovery.Start, f.Effect.End)
	need(f.Recovery.StopReason == "RECOVERY_ESTABLISHED" && f.Recovery.Criterion == "RECOVERED" && f.Recovery.Consecutive >= pol.RecoveryConsecutive,
		"C8 harness recovery %s / %s, %d consecutive (not established)", f.Recovery.StopReason, f.Recovery.Criterion, f.Recovery.Consecutive)
	need(e.m.Decision.RecoveryClass == "RECOVERED", "C9 recovery class %q", e.m.Decision.RecoveryClass)
	covers := !j.LastProgressAt.IsZero() && !f.Recovery.End.IsZero() && !j.LastProgressAt.Before(f.Recovery.End)
	need(covers, "C10 the controller verdict %v precedes B's harness recovery end %v", j.LastProgressAt, f.Recovery.End)
	obs := func(r *confirmationRead, k string) (int64, bool) { v, ok := r.Observations[k]; return v, ok }
	c := f.RecoveryConfirmation
	if c == nil {
		why = append(why, "C11 no recovery_confirmation record", "C12 no attribution read", "C14 no recorded readiness transition of the replacement")
	} else {
		mp, ok1 := obs(&c.confirmationRead, "mutation_present")
		ex, ok2 := obs(&c.confirmationRead, "exercised_ops")
		af, ok3 := obs(&c.confirmationRead, SignalB)
		need(c.Confirmed && c.Outcome == "RECOVERED" && c.NaturalEvidence && !c.TargetReplaced && c.Reason == "",
			"C11 confirmation confirmed=%t outcome %q natural=%t replaced=%t reason %q", c.Confirmed, c.Outcome, c.NaturalEvidence, c.TargetReplaced, c.Reason)
		need(ok1 && ok2 && ok3 && mp == 0 && ex > 0 && af == 0, "C11 confirmation observations mutation_present=%d exercised_ops=%d %s=%d (want 0, > 0, 0)", mp, ex, SignalB, af)
		need(!c.WindowStart.IsZero() && c.WindowStart.Equal(f.Recovery.Start), "C11 confirmation window starts %v, not at the recovery start %v", c.WindowStart, f.Recovery.Start)
		need(!j.LastProgressAt.IsZero() && c.AfterVerdictAt.Equal(j.LastProgressAt) && !c.WindowEnd.Before(c.AfterVerdictAt),
			"C11 confirmation [%v, %v) after verdict %v does not follow the journaled verdict %v", c.WindowStart, c.WindowEnd, c.AfterVerdictAt, j.LastProgressAt)
		vals["confirmation_exercised_ops"], vals["confirmation_affected_ops"] = float64(ex), float64(af)
		if a := c.Attribution; a == nil {
			why = append(why, "C12 no attribution read over [removal, recovery start)")
		} else {
			amp, ok1 := obs(a, "mutation_present")
			aex, ok2 := obs(a, "exercised_ops")
			aaf, ok3 := obs(a, SignalB)
			need(a.Reason == "" && a.NaturalEvidence && !a.TargetReplaced && !a.WindowStart.IsZero() && a.WindowStart.Equal(j.RemovedAt) && a.WindowEnd.Equal(f.Recovery.Start),
				"C12 attribution read [%v, %v) is not of exactly [journal removal %v, recovery start %v)", a.WindowStart, a.WindowEnd, j.RemovedAt, f.Recovery.Start)
			need(ok1 && ok2 && ok3 && amp == 0 && aaf > 0 && aex >= aaf,
				"C12 attribution observations mutation_present=%d exercised_ops=%d %s=%d: the RECOVERY_NOT_OBSERVED is not explained by affected calls inside the EFFECT phase", amp, aex, SignalB, aaf)
			vals["attribution_exercised_ops"], vals["attribution_affected_ops"] = float64(aex), float64(aaf)
		}
	}

	return append(why, e.podTurnoverB(run, c, skew, vals)...)
}

// podTurnoverB is v3's C13-C15 for member B (target Y, B's windows).
func (e *evaluation) podTurnoverB(run string, c *recoveryConfirmation, skew float64, vals map[string]float64) []string {
	tol, f, j := e.tol, e.fB, e.jB
	Y := e.in.B.TargetService
	var why []string
	need := func(ok bool, format string, a ...any) {
		if !ok {
			why = append(why, fmt.Sprintf(format, a...))
		}
	}
	re := targetPodRE(Y)
	var diag struct {
		Pods []diagPod `json:"pods"`
	}
	matches, _ := filepath.Glob(filepath.Join(run, "logs", "episodes", "*-phase-final-log-capture-diagnostics.json"))
	if len(matches) != 1 || re == nil {
		return append(why, fmt.Sprintf("C13 %d streaming log capture diagnostics (need exactly one)", len(matches)))
	}
	if err := readJSON(matches[0], &diag); err != nil {
		return append(why, "C13 streaming log capture diagnostics: "+err.Error())
	}
	var crashed, others []diagPod
	for _, p := range diag.Pods {
		switch {
		case !re.MatchString(p.Name):
		case j.TargetIdentity != "" && p.UID == j.TargetIdentity:
			crashed = append(crashed, p)
		default:
			others = append(others, p)
		}
	}
	need(j.TargetIdentityKnown && j.TargetIdentity != "", "C13 B's controller record names no crashed pod")
	need(len(crashed) == 1 && crashed[0].Deleted, "C13 the log capture's watch did not see exactly the crashed pod %q of %s deleted (%d seen)", j.TargetIdentity, Y, len(crashed))
	need(len(others) == 1 && !others[0].Deleted && others[0].Restarts != nil && *others[0].Restarts == 0,
		"C14 the log capture's watch did not see exactly one replacement pod of %s, never deleted and never restarted (%s)", Y, describePods(others))
	if len(crashed) != 1 || len(others) != 1 || e.x == nil {
		return why
	}
	x := e.x
	scrapes, err := loadScrapes(e.in.StageDir)
	if err != nil {
		return append(why, "C14 scrape timestamps: "+err.Error())
	}
	B, R := e.w.BL, e.w.RB
	applied := unix(f.AppliedAt)
	upOf := func(pod string) []series { return x.sel("up", selector{"pod": pod}) }
	reports := func(ss []series, w window) bool {
		for _, s := range ss {
			for _, t := range s.t {
				if t >= w.a && t <= w.b {
					return true
				}
			}
		}
		return false
	}
	old, repl := upOf(crashed[0].Name), upOf(others[0].Name)
	need(reports(old, B) && !reports(old, R), "C13 the crashed pod %s's up series must report in the baseline and never in B's recovery window", crashed[0].Name)
	if len(repl) != 1 {
		why = append(why, fmt.Sprintf("C14 the replacement %s has %d up series (need exactly one)", others[0].Name, len(repl)))
	} else {
		s := repl[0]
		if ok, gap := coverage(repl, R, tol.Telemetry.MinSamples, tol.Telemetry.MaxGapSeconds); !ok {
			why = append(why, "C14 the replacement's up series does not cover B's recovery window: "+gap)
		}
		if up, ok := x.gaugeMin("up", selector{"pod": others[0].Name}, R); !ok || up < 1 {
			why = append(why, fmt.Sprintf("C14 the replacement %s was down in B's recovery window", others[0].Name))
		}
		first := s.t[0]
		sc, ok := podScrapes(scrapes, others[0].Name)
		when, okAt := sc.at(first)
		need(ok && okAt && when <= first, "C14 no valid scrape instant for the replacement's first up sample at %.1f", first)
		if ok && okAt && when <= first {
			vals["replacement_first_scrape_after_applied_s"] = when - applied
			need(when > applied-skew && first <= R.a, "C14 the replacement was first scraped %.1f s after the application, not after it and by the recovery start", when-applied)
		}
	}
	if c != nil {
		ready := unix(c.TargetClearedAt)
		need(!c.TargetClearedAt.IsZero() && ready > applied && !c.TargetClearedAt.After(f.Effect.End) && math.Abs(ready-unix(j.RemovedAt)) <= skew,
			"C14 the replacement's readiness transition %v is not in (application, effect end] within %.1f s of the journal removal %v", c.TargetClearedAt, skew, j.RemovedAt)
		if !c.TargetClearedAt.IsZero() {
			vals["replacement_ready_after_applied_s"] = ready - applied
			vals["post_ready_failure_window_bound_s"] = unix(f.Recovery.Start) - ready
		}
	}
	RJ := window{math.Max(R.a, unix(f.ClearedAt)+tol.RecoveryObservation.StartOffsetSeconds), R.b}
	served := x.sel("http_requests_total", selector{"service": Y, "pod": others[0].Name})
	ok2xx := statusIs(served, func(s string) bool { return strings.HasPrefix(s, "2") })
	if ok, gap := coverage(served, RJ, tol.Telemetry.MinSamples, tol.Telemetry.MaxGapSeconds); !ok {
		why = append(why, "C15 the replacement's http_requests_total does not cover B's judged recovery window: "+gap)
	} else if n, ok, r := sumIncrease(served, RJ); !ok || !(n > 0) {
		why = append(why, fmt.Sprintf("C15 the replacement served no request in B's judged recovery window (%v %s)", n, r))
	} else if n2, ok, r := sumIncrease(ok2xx, RJ); !ok || !(n2 > 0) {
		why = append(why, fmt.Sprintf("C15 the replacement served no successful (2xx) request in B's judged recovery window (%v of %v; %s)", n2, n, r))
	} else {
		vals["replacement_requests_judged"], vals["replacement_2xx_judged"] = n, n2
	}

	return why
}

// drain is Q01C-DRAIN (O2, deferred drain): each fault's recovery carries
// its namespace drain checks; at least one is credited (drained, not
// deferred), and none is credited before the other fault's removal (a drain
// credited while the other fault was still active is contaminated).
func (e *evaluation) drain() {
	j := newJudgement("Q01C-DRAIN")
	skew := e.tol.Timing.MaxClockSkewSeconds
	for _, f := range []struct {
		name  string
		fp    *faultPhase
		other journal
	}{{"A", e.fA, e.jB}, {"B", e.fB, e.jA}} {
		if len(f.fp.DrainChecks) == 0 {
			j.missing("fault %s carries no drain_checks (the O2 record is required)", f.name)
			continue
		}
		credited, early := 0, 0
		for _, d := range f.fp.DrainChecks {
			if d.Drained && !d.Deferred {
				credited++
				if d.At.IsZero() || unix(d.At) < unix(f.other.RemovedAt)-skew {
					early++
				}
			}
		}
		j.vals[strings.ToLower(f.name)+"_credited_drains"] = float64(credited)
		switch {
		case early > 0:
			j.fail("fault %s: %d drain checks credited before the other fault's removal %v (O2 not applied)", f.name, early, f.other.RemovedAt)
		case credited == 0:
			j.fail("fault %s: no credited drain check (the namespace never drained)", f.name)
		}
	}
	e.record(j)
}

// recoveryWindow is q01's Q01-RECOVERY-WINDOW for the joint judged recovery
// window RJ (after both removals and B's anchored effect allowance, from the
// recovery observation offset): RJ counts no request in flight at the last
// removal. The proof, its scrape-instant rule and its values are q01's.
func (e *evaluation) recoveryWindow() bool {
	const id = "Q01C-RECOVERY-WINDOW"
	x, RJ := e.x, e.w.RJ
	skew := e.tol.Timing.MaxClockSkewSeconds
	removal := e.w.tLast
	vals := map[string]float64{"offset_s": RJ.a - removal, "clock_skew_s": skew}
	scrapes, err := loadScrapes(e.in.StageDir)
	if err != nil {
		e.add(id, StatusMissing, "scrape timestamps: "+err.Error(), vals)
		return false
	}
	d, reason := drainBound(x.sel("http_request_duration_seconds_bucket", selector{}), window{e.w.aA, RJ.b})
	if reason != "" {
		e.add(id, StatusMissing, "http: "+reason, vals)
		return false
	}
	earliest, contributing, maxAge := math.Inf(1), 0, 0.0
	var gaps []string
	for _, m := range []string{"http_requests_total", "http_request_duration_seconds_bucket"} {
		for _, s := range x.sel(m, selector{}) {
			last, in := math.Inf(-1), false
			for _, t := range s.t {
				if t <= RJ.a {
					last = t
				} else if t <= RJ.b {
					in = true
				}
			}
			if !in {
				continue
			}
			contributing++
			sc, ok := scrapes[targetKey(s.labels)]
			if !ok {
				gaps = append(gaps, fmt.Sprintf("no scrape timestamps for the target of %s %v", m, s.labels))
				continue
			}
			at := last
			if math.IsInf(last, -1) {
				at = sc.lastAtOrBefore(RJ.a)
				if math.IsInf(at, -1) {
					gaps = append(gaps, fmt.Sprintf("the target of %s %v was first scraped inside the judged window", m, s.labels))
					continue
				}
			}
			when, ok := sc.at(at)
			if !ok || when > at {
				gaps = append(gaps, fmt.Sprintf("no valid scrape instant for %s %v at %.1f", m, s.labels, at))
				continue
			}
			earliest, maxAge = math.Min(earliest, when), math.Max(maxAge, at-when)
		}
	}
	vals["http_drain_bound_s"], vals["http_max_edge_scrape_age_s"] = d, maxAge
	if !math.IsInf(earliest, 1) {
		vals["http_earliest_counted_after_removal_s"] = earliest - skew - removal
		vals["http_margin_s"] = earliest - skew - (removal + d)
	}
	sort.Strings(gaps)
	var why []string
	switch {
	case len(gaps) > 0:
		if len(gaps) > 3 {
			gaps = append(gaps[:3], fmt.Sprintf("and %d more", len(gaps)-3))
		}
		why = append(why, "http: "+strings.Join(gaps, "; "))
	case contributing == 0:
		why = append(why, "http: no series contributes to the judged recovery window")
	case earliest-skew < removal+d:
		why = append(why, fmt.Sprintf("http: the window counts completions from %.1f s after the last removal, but a request in flight at it may take up to %.1f s", earliest-skew-removal, d))
	}
	if len(why) > 0 {
		e.add(id, StatusMissing, strings.Join(why, "; "), vals)
		return false
	}
	e.add(id, StatusPass, "", vals)

	return true
}

// familyRecovery is Q01C-FAMILY-RECOVERY-A / -B: each member's signed
// family recovery criterion over the joint judged recovery window RJ (A:
// X's http p95 delta <= 0.1 s; B: Y's non-2xx ratio delta <= 0.05, v3's
// mandatory anchored criterion).
func (e *evaluation) familyRecovery() {
	x, w, tel := e.x, e.w, e.tol.Telemetry
	ja := newJudgement("Q01C-FAMILY-RECOVERY-A")
	ca := e.tol.MemberA.Recovery[0]
	if v, why := e.p95Delta("X http p95", "http_request_duration_seconds_bucket",
		x.sel("http_request_duration_seconds_bucket", selector{"service": e.in.A.TargetService}), w.RJ, w.BL); why != "" {
		ja.missing("%s", why)
	} else {
		ja.vals[ca.Metric] = v
		if !(v <= ca.Value) {
			ja.fail("%s = %.4f over the judged recovery window, criterion %s %g", ca.Metric, v, ca.Op, ca.Value)
		}
	}
	e.record(ja)
	jb := newJudgement("Q01C-FAMILY-RECOVERY-B")
	cb := e.tol.MemberB.Recovery[0]
	ys := x.sel("http_requests_total", selector{"service": e.in.B.TargetService})
	covered := true
	for _, c := range []struct {
		name string
		win  window
	}{{"baseline", w.BL}, {"judged", w.RJ}} {
		if ok, why := coverage(ys, c.win, tel.MinSamples, tel.MaxGapSeconds); !ok {
			jb.missing("Y http_requests_total %s window: %s", c.name, why)
			covered = false
		}
	}
	if covered {
		b, why1 := x.non2xxRatio(selector{"service": e.in.B.TargetService}, w.BL)
		v, why2 := x.non2xxRatio(selector{"service": e.in.B.TargetService}, w.RJ)
		if why1 != "" || why2 != "" {
			jb.missing("%s", strings.TrimSpace(why1+" "+why2))
		} else {
			jb.vals[cb.Metric] = v - b
			if !(v-b <= cb.Value) {
				jb.fail("%s = %.4f over the judged recovery window, criterion %s %g", cb.Metric, v-b, cb.Op, cb.Value)
			}
		}
	}
	e.record(jb)
}
