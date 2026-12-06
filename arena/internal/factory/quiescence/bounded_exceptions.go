package quiescence

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
)

// Contract v3 (C13): the two bounded exceptions of tolerances.go. Nothing in
// this file is reached under a v1 or v2 record, and the v3 inputs are decoded
// into their own structures, so a v1 or v2 evaluation decodes and judges
// exactly what it did before (byte-identical verdicts).

// v3State is what the v3 exceptions need from the v2 evaluation: the
// baseline B, the harness recovery window R, the removal instant, and the
// memoised Q01-QUEUE-DRAIN result (judged at most once per
// evaluation, and only when a v2 queue-gauge bound over R fails): QJ, the
// proof, the index of its check, whether a re-judged bound used it (only
// then is the check PASS; otherwise finishV3 records NOT_APPLICABLE), and the
// scrape instants it read.
type v3State struct {
	B, R    window
	removal float64
	drain   struct {
		done, ok, used bool
		idx            int
		qj             window
		scrapes        map[string]scrapeSeries
	}
}

// StatusNotApplicable is the status of a Q01-QUEUE-DRAIN check whose proof
// was not used (C13 review MINOR-2): no drain interval (QJ = R), or the proof
// held but no re-judged queue bound holds over QJ. It is neither PASS nor
// MISSING nor FAIL (the v2 FAIL it was consulted for stands), so a marker
// count over PASS checks counts only an exception actually used.
const StatusNotApplicable = "NOT_APPLICABLE"

// AnchoredRecoveryPassDetail marks a Q01-RECOVERY PASS that used the v3
// anchored-recovery exception (every other PASS has no detail), so every use
// is countable.
const AnchoredRecoveryPassDetail = "ANCHORED_RECOVERY_EXCEPTION (contract v3, DEF-033): journal RECOVERY_NOT_OBSERVED over [removed, verdict), " +
	"explained by affected calls inside the established EFFECT phase only; harness RECOVERY phase anchored at EFFECT_END established RECOVERED, " +
	"its recorded confirmation over [recovery start, after the verdict) clean, the crashed pod terminated and its single replacement Ready, " +
	"never restarted, up and serving successful (2xx) traffic in the judged recovery window"

// RecoveryAnchorAfterCauseRemoval is the executor's E4 v11 causal-chain
// anchor (scenario_version 11, dataset.RecoveryAnchorAfterCauseRemoval): the
// effect member's RECOVERY starts 20 s after the cause's removal. No Q01
// contract (v1-v4) and no q01c contract pre-registers a criterion for it, so
// every evaluator here refuses to credit it (fail closed): the v3/q01c
// anchored exception names it under C2 (PostCauseAnchorNote), and v4's
// Q01-RECOVERY-ANCHOR FAILs any anchor its record did not freeze
// (recoveryAnchorV4). Crediting it needs a new pre-registered contract.
const RecoveryAnchorAfterCauseRemoval = "AFTER_CAUSE_REMOVAL"

// PostCauseAnchorNote is the C2 explanation appended for the E4 v11 anchor
// ("" for every other anchor, so existing details are unchanged).
func PostCauseAnchorNote(anchor string) string {
	if anchor != RecoveryAnchorAfterCauseRemoval {
		return ""
	}

	return " (the E4 v11 post-cause anchor: no pre-registered contract credits it, the controller verdict stands)"
}

// QueueDrainPassDetail marks a Q01-POST-RECOVERY PASS whose queue clause
// held only over QJ, after the v3 drain allowance (every other PASS has no
// detail). Q01-FAMILY-RECOVERY records <metric>_drained instead.
const QueueDrainPassDetail = "QUEUE_DRAIN (contract v3): the queue depth over the harness recovery window exceeded its bound only before " +
	"removal + queue_drain.drain_seconds, drained monotonically above the bound (Q01-QUEUE-DRAIN), and is within the bound over QJ"

// manifestV3 is the part of the dataset manifest only contract v3 reads.
type manifestV3 struct {
	Phases struct {
		Policy struct {
			EffectMinEvidenceNS int64 `json:"effect_min_evidence_ns"`
			EffectConsecutive   int   `json:"effect_consecutive"`
			RecoveryConsecutive int   `json:"recovery_consecutive"`
		} `json:"policy"`
		Baseline phaseV3 `json:"baseline"`
		Faults   []struct {
			FaultID              string                `json:"fault_id"`
			AppliedAt            time.Time             `json:"applied_at"`
			ClearedAt            time.Time             `json:"cleared_at"`
			Effect               phaseV3               `json:"effect"`
			Recovery             phaseV3               `json:"recovery"`
			RecoveryAnchor       string                `json:"recovery_anchor"`
			RecoveryMode         string                `json:"recovery_mode"`
			RecoveryConfirmation *recoveryConfirmation `json:"recovery_confirmation"`
		} `json:"faults"`
	} `json:"phases"`
	Decision struct {
		RecoveryClass string `json:"recovery_class"`
	} `json:"decision"`
}

type phaseV3 struct {
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Criterion   string    `json:"criterion"`
	Consecutive int       `json:"consecutive"`
	StopReason  string    `json:"stop_reason"`
	DurationNS  int64     `json:"duration_ns"`
}

// confirmationRead is one recorded VerifyRecovery read of the harness
// (dataset.ConfirmationRead).
type confirmationRead struct {
	WindowStart     time.Time        `json:"window_start"`
	WindowEnd       time.Time        `json:"window_end"`
	Outcome         string           `json:"outcome"`
	NaturalEvidence bool             `json:"natural_evidence"`
	TargetReplaced  bool             `json:"target_replaced"`
	Observations    map[string]int64 `json:"observations"`
	Reason          string           `json:"reason"`
}

// recoveryConfirmation is the C13 harness's record of its anchored
// confirmation read (dataset.RecoveryConfirmation), with the attribution read
// over [journal removal, recovery start).
type recoveryConfirmation struct {
	confirmationRead
	AfterVerdictAt  time.Time         `json:"after_verdict_at"`
	TargetClearedAt time.Time         `json:"target_cleared_at"`
	Confirmed       bool              `json:"confirmed"`
	Attribution     *confirmationRead `json:"attribution"`
}

// journalV3 is the part of the controller record only contract v3 reads.
type journalV3 struct {
	State               string    `json:"state"`
	Recovery            string    `json:"recovery"`
	RecoveryMode        string    `json:"recovery_mode"`
	AppliedAt           time.Time `json:"applied_at"`
	RemovedAt           time.Time `json:"removed_at"`
	LastProgressAt      time.Time `json:"last_progress_at"`
	TargetIdentity      string    `json:"target_identity"`
	TargetIdentityKnown bool      `json:"target_identity_known"`
}

// diagPod is one pod of the streaming log capture's diagnostics (the
// capture's own Kubernetes watch): its identity, whether it was deleted and
// its container restarts at the capture stop.
type diagPod struct {
	Name     string `json:"name"`
	UID      string `json:"uid"`
	Restarts *int64 `json:"restarts"`
	Deleted  bool   `json:"deleted"`
}

// anchoredRecoveryApplies reports whether the v3 anchored-recovery exception
// is consulted for this slot: a v3 record carrying the member, and the
// slot's actuator pre-registered in it (C1). Every other disagreement keeps
// v2's FAIL and detail exactly.
func (e *evaluation) anchoredRecoveryApplies() bool {
	ar := e.tol.AnchoredRecovery
	if !carriesV3Rules(e.tol.Contract) || ar == nil {
		return false
	}
	for _, id := range ar.Actuators {
		if id == e.in.ActuatorID {
			_, known := AnchoredActuators[id]
			return known
		}
	}

	return false
}

// anchoredRecovery is contract v3's exception to Q01-RECOVERY's journal
// agreement (DEF-033). It returns every condition that does not hold (none:
// the exception applies) and the values it measured. It is reached only when
// the four recovery verdicts disagree and the actuator is pre-registered
// (C1, anchoredRecoveryApplies).
//
// The disagreement (DEF-033):
//
//	C2  the manifest anchor is EFFECT_END;
//	C3  the manifest and the journal both record CONTROLLER_RECONCILE;
//	C4  the journal is exactly RECOVERY_VERIFIED / RECOVERY_NOT_OBSERVED
//	    (never RECOVERY_FAILED, UNVERIFIABLE or any other verdict);
//	C5  the EFFECT phase was established on the sealed policy
//	    (EFFECT_ESTABLISHED, OBSERVED, its consecutive count, at least its
//	    minimum evidence);
//	C6  the journal removal lies strictly inside (application, effect end),
//	    and the effect ends at most MaxEffectAfterRemovalSeconds after it
//	    and after the application (the bound's own derivation is anchored at
//	    the application: effect minimum evidence plus one poll; review
//	    MINOR-3);
//	C7  the RECOVERY phase starts exactly at the effect end;
//	C8  the RECOVERY phase was established (RECOVERY_ESTABLISHED, RECOVERED,
//	    the sealed policy's consecutive count);
//	C9  the recovery class is RECOVERED;
//	C10 the controller's verdict (journal last_progress_at) is at or after
//	    the harness recovery end, so its window [removed, verdict) contains
//	    the whole harness RECOVERY phase;
//
// its resolution from recorded evidence (the harness record, C13):
//
//	C11 the recorded confirmation read over [recovery start, window end),
//	    taken after the journaled verdict (after_verdict_at ==
//	    last_progress_at <= window end), is confirmed RECOVERED on natural
//	    evidence of exactly that window from the applied target, with the
//	    mutation absent, exercised calls and not one affected call;
//	C12 the recorded attribution read over exactly [journal removal,
//	    recovery start) -- the part of the controller's window inside the
//	    EFFECT phase -- shows affected calls: the controller's
//	    RECOVERY_NOT_OBSERVED rests on calls inside the EFFECT phase and on
//	    nothing after it. Its mutation_present comes from the actuator's
//	    point-in-time inspection at the read, not from the attribution
//	    window, and target_replaced is vacuous for the kube pod crash (its
//	    inspection carries no target identity); the pod turnover itself is
//	    proven by C13-C14 (review NIT-3);
//
// and the proof that the application recovered, not merely the pod:
//
//	C13 termination: the controller record names the crashed pod
//	    (target_identity), the streaming log capture's watch saw exactly
//	    that pod of the target deleted, and its up series reported in the
//	    baseline and never in the recovery window;
//	C14 replacement and readiness: the watch saw exactly one other pod of
//	    the target, never deleted and never restarted; its readiness
//	    transition (the provider's recorded clearing instant) lies in
//	    (application, effect end] and agrees with the journal removal within
//	    the clock skew; it was first scraped after the application and by
//	    the recovery start, and its up series covers the recovery window at
//	    1 throughout;
//	C15 the replacement served the target's traffic successfully in the
//	    judged recovery window RJ: its http_requests_total cover RJ and its
//	    2xx series increased (a replacement answering only errors does not
//	    serve; review MAJOR-1). The target's own non-2xx ratio over RJ is
//	    judged by the mandatory family recovery criterion
//	    (AnchoredRecoveryCriteria, Q01-FAMILY-RECOVERY).
//
// Recorded values include post_ready_failure_window_bound_s: the recorded
// reads place every affected call after the replacement's readiness inside
// [readiness, recovery start) (C12, C11 shows none after), so that span
// bounds the post-Ready failure duration from above. The harness records
// counts only, not the last failed call's instant, so the duration itself is
// not measured (review MINOR-3, disclosed).
//
// Every other check (Q01-APPLY, Q01-REMOVE, Q01-WINDOWS, Q01-RECOVERY-WINDOW,
// Q01-POST-RECOVERY, Q01-EFFECT, Q01-FAMILY-RECOVERY, ...) is unchanged and
// judged as in v2; any of them failing still REJECTs.
func (e *evaluation) anchoredRecovery(run string) ([]string, map[string]float64) {
	in, tol := e.in, e.tol
	ar := tol.AnchoredRecovery
	signal := AnchoredActuators[in.ActuatorID]
	skew := tol.Timing.MaxClockSkewSeconds
	vals := map[string]float64{}
	var why []string
	need := func(ok bool, format string, a ...any) {
		if !ok {
			why = append(why, fmt.Sprintf(format, a...))
		}
	}
	var m manifestV3
	if err := readJSON(filepath.Join(run, "dataset", in.EpisodeID+".json"), &m); err != nil || len(m.Phases.Faults) != 1 {
		return []string{fmt.Sprintf("C0 the manifest's v3 fields are unreadable (%v)", err)}, nil
	}
	var j journalV3
	if err := readJSON(filepath.Join(run, "journal", in.EpisodeID, in.ActuatorID+".json"), &j); err != nil {
		return []string{fmt.Sprintf("C0 the journal's v3 fields are unreadable (%v)", err)}, nil
	}
	f := m.Phases.Faults[0]
	pol := m.Phases.Policy

	// The disagreement.
	need(f.RecoveryAnchor == "EFFECT_END", "C2 recovery anchor %q%s", f.RecoveryAnchor, PostCauseAnchorNote(f.RecoveryAnchor))
	need(f.RecoveryMode == "CONTROLLER_RECONCILE" && j.RecoveryMode == "CONTROLLER_RECONCILE",
		"C3 recovery mode manifest %q journal %q", f.RecoveryMode, j.RecoveryMode)
	need(j.State == "RECOVERY_VERIFIED" && j.Recovery == "RECOVERY_NOT_OBSERVED", "C4 journal %s / %s", j.State, j.Recovery)
	need(pol.EffectMinEvidenceNS > 0 && pol.EffectConsecutive >= 1 && pol.RecoveryConsecutive >= 1, "C5 the manifest carries no phase policy")
	need(f.Effect.StopReason == "EFFECT_ESTABLISHED" && f.Effect.Criterion == "OBSERVED" && f.Effect.Consecutive >= pol.EffectConsecutive &&
		f.Effect.DurationNS >= pol.EffectMinEvidenceNS, "C5 effect %s / %s, %d consecutive, %d ns (not established)",
		f.Effect.StopReason, f.Effect.Criterion, f.Effect.Consecutive, f.Effect.DurationNS)
	inside := !j.RemovedAt.IsZero() && !j.AppliedAt.IsZero() && j.RemovedAt.After(j.AppliedAt) && j.RemovedAt.Before(f.Effect.End)
	need(inside, "C6 journal removal %v is not inside (application %v, effect end %v)", j.RemovedAt, j.AppliedAt, f.Effect.End)
	if inside {
		after := f.Effect.End.Sub(j.RemovedAt).Seconds()
		vals["effect_end_after_removal_s"] = after
		need(after <= ar.MaxEffectAfterRemovalSeconds, "C6 the effect ends %.1f s after the removal (> %.1f s)", after, ar.MaxEffectAfterRemovalSeconds)
		sinceApplied := f.Effect.End.Sub(j.AppliedAt).Seconds()
		vals["effect_end_after_applied_s"] = sinceApplied
		need(sinceApplied <= ar.MaxEffectAfterRemovalSeconds, "C6 the effect ends %.1f s after the application (> %.1f s, the bound's derivation: effect minimum evidence plus one poll after the application)",
			sinceApplied, ar.MaxEffectAfterRemovalSeconds)
	}
	need(!f.Recovery.Start.IsZero() && f.Recovery.Start.Equal(f.Effect.End), "C7 recovery start %v is not the effect end %v", f.Recovery.Start, f.Effect.End)
	need(f.Recovery.StopReason == "RECOVERY_ESTABLISHED" && f.Recovery.Criterion == "RECOVERED" && f.Recovery.Consecutive >= pol.RecoveryConsecutive,
		"C8 harness recovery %s / %s, %d consecutive (not established)", f.Recovery.StopReason, f.Recovery.Criterion, f.Recovery.Consecutive)
	need(m.Decision.RecoveryClass == "RECOVERED", "C9 recovery class %q", m.Decision.RecoveryClass)
	covers := !j.LastProgressAt.IsZero() && !f.Recovery.End.IsZero() && !j.LastProgressAt.Before(f.Recovery.End)
	need(covers, "C10 the controller verdict %v precedes the harness recovery end %v", j.LastProgressAt, f.Recovery.End)
	if covers {
		vals["verdict_after_recovery_end_s"] = j.LastProgressAt.Sub(f.Recovery.End).Seconds()
	}

	// Its resolution from the harness's recorded reads.
	obs := func(r *confirmationRead, k string) (int64, bool) { v, ok := r.Observations[k]; return v, ok }
	c := f.RecoveryConfirmation
	if c == nil {
		why = append(why, "C11 no recovery_confirmation record (the confirmation is never inferred)")
		why = append(why, "C12 no attribution read")
		why = append(why, "C14 no recorded readiness transition of the replacement")
	} else {
		mp, ok1 := obs(&c.confirmationRead, "mutation_present")
		ex, ok2 := obs(&c.confirmationRead, "exercised_ops")
		af, ok3 := obs(&c.confirmationRead, signal)
		need(c.Confirmed && c.Outcome == "RECOVERED" && c.NaturalEvidence && !c.TargetReplaced && c.Reason == "",
			"C11 confirmation confirmed=%t outcome %q natural=%t replaced=%t reason %q", c.Confirmed, c.Outcome, c.NaturalEvidence, c.TargetReplaced, c.Reason)
		need(ok1 && ok2 && ok3 && mp == 0 && ex > 0 && af == 0,
			"C11 confirmation observations mutation_present=%d exercised_ops=%d %s=%d (want 0, > 0, 0; all recorded)", mp, ex, signal, af)
		need(!c.WindowStart.IsZero() && c.WindowStart.Equal(f.Recovery.Start), "C11 confirmation window starts %v, not at the recovery start %v", c.WindowStart, f.Recovery.Start)
		need(!j.LastProgressAt.IsZero() && c.AfterVerdictAt.Equal(j.LastProgressAt) && !c.WindowEnd.Before(c.AfterVerdictAt),
			"C11 confirmation [%v, %v) after verdict %v does not follow the journaled verdict %v", c.WindowStart, c.WindowEnd, c.AfterVerdictAt, j.LastProgressAt)
		if !c.WindowEnd.IsZero() && !c.WindowStart.IsZero() {
			vals["confirmation_window_s"] = c.WindowEnd.Sub(c.WindowStart).Seconds()
		}
		vals["confirmation_exercised_ops"], vals["confirmation_affected_ops"] = float64(ex), float64(af)
		if a := c.Attribution; a == nil {
			why = append(why, "C12 no attribution read over [removal, recovery start)")
		} else {
			amp, ok1 := obs(a, "mutation_present")
			aex, ok2 := obs(a, "exercised_ops")
			aaf, ok3 := obs(a, signal)
			need(a.Reason == "" && a.NaturalEvidence && !a.TargetReplaced && !a.WindowStart.IsZero() && a.WindowStart.Equal(j.RemovedAt) && a.WindowEnd.Equal(f.Recovery.Start),
				"C12 attribution read [%v, %v) natural=%t replaced=%t reason %q is not of exactly [journal removal %v, recovery start %v)",
				a.WindowStart, a.WindowEnd, a.NaturalEvidence, a.TargetReplaced, a.Reason, j.RemovedAt, f.Recovery.Start)
			need(ok1 && ok2 && ok3 && amp == 0 && aaf > 0 && aex >= aaf,
				"C12 attribution observations mutation_present=%d exercised_ops=%d %s=%d: the controller's RECOVERY_NOT_OBSERVED is not explained by affected calls inside the EFFECT phase",
				amp, aex, signal, aaf)
			vals["attribution_exercised_ops"], vals["attribution_affected_ops"] = float64(aex), float64(aaf)
		}
	}

	// The proof that the application recovered.
	why = append(why, e.podTurnover(run, m, j, c, skew, vals)...)

	return why, vals
}

// podTurnover is C13-C15 of anchoredRecovery.
func (e *evaluation) podTurnover(run string, m manifestV3, j journalV3, c *recoveryConfirmation, skew float64, vals map[string]float64) []string {
	in, tol := e.in, e.tol
	f := m.Phases.Faults[0]
	var why []string
	need := func(ok bool, format string, a ...any) {
		if !ok {
			why = append(why, fmt.Sprintf(format, a...))
		}
	}
	re := targetPodRE(in.TargetService)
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
	need(j.TargetIdentityKnown && j.TargetIdentity != "", "C13 the controller record names no crashed pod (target_identity %q known %t)", j.TargetIdentity, j.TargetIdentityKnown)
	need(len(crashed) == 1 && crashed[0].Deleted, "C13 the log capture's watch did not see exactly the crashed pod %q of %s deleted (%d seen)", j.TargetIdentity, in.TargetService, len(crashed))
	need(len(others) == 1 && !others[0].Deleted && others[0].Restarts != nil && *others[0].Restarts == 0,
		"C14 the log capture's watch did not see exactly one replacement pod of %s, never deleted and never restarted (%s)", in.TargetService, describePods(others))
	if len(crashed) != 1 || len(others) != 1 {
		return why
	}
	x, err := loadExport(filepath.Join(in.StageDir, "prometheus-export"), "up", "http_requests_total")
	if err != nil {
		return append(why, "C13 "+err.Error())
	}
	scrapes, err := loadScrapes(in.StageDir)
	if err != nil {
		return append(why, "C14 scrape timestamps: "+err.Error())
	}
	B := window{unix(m.Phases.Baseline.Start), unix(m.Phases.Baseline.End)}
	R := window{unix(f.Recovery.Start), unix(f.Recovery.End)}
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
	need(reports(old, B) && !reports(old, R), "C13 the crashed pod %s's up series must report in the baseline and never in the recovery window", crashed[0].Name)
	switch {
	case len(repl) != 1:
		why = append(why, fmt.Sprintf("C14 the replacement %s has %d up series (need exactly one)", others[0].Name, len(repl)))
	default:
		s := repl[0]
		if ok, gap := coverage(repl, R, tol.Telemetry.MinSamples, tol.Telemetry.MaxGapSeconds); !ok {
			why = append(why, fmt.Sprintf("C14 the replacement's up series does not cover the recovery window: %s", gap))
		}
		if up, ok := x.gaugeMin("up", selector{"pod": others[0].Name}, R); !ok || up < 1 {
			why = append(why, fmt.Sprintf("C14 the replacement %s was down in the recovery window (up min %v)", others[0].Name, up))
		}
		first := s.t[0]
		sc, ok := podScrapes(scrapes, others[0].Name)
		when, okAt := sc.at(first)
		need(ok && okAt && when <= first, "C14 no valid scrape instant for the replacement's first up sample at %.1f", first)
		if ok && okAt && when <= first {
			vals["replacement_first_scrape_after_applied_s"] = when - applied
			need(when > applied-skew && first <= R.a, "C14 the replacement was first scraped %.1f s after the application (step %.1f), not after the application and by the recovery start", when-applied, first)
		}
	}
	if c != nil {
		ready := unix(c.TargetClearedAt)
		need(!c.TargetClearedAt.IsZero() && ready > applied && !c.TargetClearedAt.After(f.Effect.End) && math.Abs(ready-unix(j.RemovedAt)) <= skew,
			"C14 the replacement's readiness transition %v is not in (application, effect end] within %.1f s of the journal removal %v", c.TargetClearedAt, skew, j.RemovedAt)
		if !c.TargetClearedAt.IsZero() {
			vals["replacement_ready_after_applied_s"] = ready - applied
			vals["replacement_ready_minus_removal_s"] = ready - unix(j.RemovedAt)
			vals["post_ready_failure_window_bound_s"] = unix(f.Recovery.Start) - ready
		}
	}
	// C15: the replacement served the target's traffic successfully in RJ.
	RJ := R
	if ro := tol.RecoveryObservation; ro != nil {
		RJ = window{math.Max(R.a, unix(f.ClearedAt)+ro.StartOffsetSeconds), R.b}
	}
	served := x.sel("http_requests_total", selector{"service": in.TargetService, "pod": others[0].Name})
	var ok2xx []series
	for _, s := range served {
		if strings.HasPrefix(s.labels["status"], "2") {
			ok2xx = append(ok2xx, s)
		}
	}
	if ok, gap := coverage(served, RJ, tol.Telemetry.MinSamples, tol.Telemetry.MaxGapSeconds); !ok {
		why = append(why, fmt.Sprintf("C15 the replacement's http_requests_total does not cover the judged recovery window: %s", gap))
	} else if n, ok, r := sumIncrease(served, RJ); !ok || !(n > 0) {
		why = append(why, fmt.Sprintf("C15 the replacement served no request in the judged recovery window (%v %s)", n, r))
	} else if n2, ok, r := sumIncrease(ok2xx, RJ); !ok || !(n2 > 0) {
		vals["replacement_requests_judged"] = n
		why = append(why, fmt.Sprintf("C15 the replacement served no successful (2xx) request in the judged recovery window (%v of %v; %s)", n2, n, r))
	} else {
		vals["replacement_requests_judged"], vals["replacement_2xx_judged"] = n, n2
	}

	return why
}

func describePods(ps []diagPod) string {
	var out []string
	for _, p := range ps {
		r := "unknown"
		if p.Restarts != nil {
			r = fmt.Sprint(*p.Restarts)
		}
		out = append(out, fmt.Sprintf("%s deleted=%t restarts=%s", p.Name, p.Deleted, r))
	}
	if len(out) == 0 {
		return "none"
	}

	return strings.Join(out, ", ")
}

// targetPodRE matches the pod names of service's Deployment pods:
// <service>-<replicaset hash>-<pod id>, never another service that merely
// shares the prefix (Kubernetes' pod-template-hash and generated suffix
// alphabet).
func targetPodRE(service string) *regexp.Regexp {
	re, err := regexp.Compile(`^` + regexp.QuoteMeta(service) + `-[bcdfghjklmnpqrstvwxz2456789]{6,10}-[bcdfghjklmnpqrstvwxz2456789]{5}$`)
	if err != nil {
		return nil
	}

	return re
}

// queueDrainDrained is the v3 re-judgement of Q01-POST-RECOVERY's queue
// clause (its v2 bound lim over R has failed): true when the record carries
// queue_drain, Q01-QUEUE-DRAIN passes and the queue depth over QJ is within
// lim. Every other result keeps the v2 FAIL. The QJ maximum is recorded as
// queue_depth_max_drained only when it is used (within lim), as
// queue_depth_max_qj otherwise.
func (e *evaluation) queueDrainDrained(x *export, vals map[string]float64, lim float64) bool {
	if !carriesV3Rules(e.tol.Contract) || e.tol.QueueDrain == nil {
		return false
	}
	qj, ok := e.queueDrain(x)
	if !ok {
		return false
	}
	q, ok := x.gaugeMax("queue_depth", nil, qj)
	if !ok {
		return false
	}
	if q > lim {
		vals["queue_depth_max_qj"] = q
		return false
	}
	vals["queue_depth_max_drained"] = q
	e.v3.drain.used = true

	return true
}

// queueGrowthDrained is the v3 re-judgement of a family recovery ceiling on
// slot_queue_depth_growth that failed over R: the growth recomputed with the
// gauge over QJ, only on a proven drain (Q01-QUEUE-DRAIN) AND only when the
// target queue also drained monotonically against the family ceiling itself
// (C13 review MINOR-1): in the drain interval, no post-removal sample of the
// target queue above bQ_t + ceiling (bQ_t its baseline maximum) is higher than
// its previous observed value, and every such sample has a pre-removal
// reference (drainOf, the D1/D2 rule with the family limit). The recomputed
// growth is recorded as <metric>_drained when used, <metric>_qj otherwise;
// the returned reason names a failed family-ceiling drain.
func (e *evaluation) queueGrowthDrained(x *export, c Criterion, B, w, after window, vals map[string]float64) (bool, string) {
	if !carriesV3Rules(e.tol.Contract) || e.tol.QueueDrain == nil {
		return false, ""
	}
	qj, ok := e.queueDrain(x)
	if !ok {
		return false, ""
	}
	d, why := e.metric(x, c.Metric, B, w, after, qj)
	if why != "" {
		return false, ""
	}
	if d > c.Value {
		vals[c.Metric+"_qj"] = d
		return false, ""
	}
	queue := selector{"service": e.in.TargetService, "queue_slot": e.in.TargetSlot}
	bQt, ok := x.gaugeMax("queue_depth", queue, B)
	if !ok {
		return false, "the v3 drain re-judgement does not apply: no baseline sample of the target queue"
	}
	limF := bQt + c.Value
	skew := e.tol.Timing.MaxClockSkewSeconds
	var bad []string
	ss := x.sel("queue_depth", queue)
	if len(ss) == 0 {
		bad = append(bad, "no target queue series")
	}
	for _, s := range ss {
		name := s.labels["service"] + "/" + s.labels["queue_slot"]
		sc, ok := e.v3.drain.scrapes[targetKey(s.labels)]
		if !ok {
			bad = append(bad, "no scrape timestamps for the target of queue "+name)
			continue
		}
		tr := drainOf(s, sc, name, limF, e.v3.R, qj, e.v3.removal, skew)
		bad = append(append(bad, tr.rises...), tr.gaps...)
	}
	vals[c.Metric+"_drain_ceiling"] = limF
	if len(bad) > 0 {
		vals[c.Metric+"_qj"] = d
		sort.Strings(bad)
		return false, fmt.Sprintf("the v3 drain re-judgement does not apply: the target queue did not drain monotonically against the family ceiling %.1f: %s",
			limF, strings.Join(bad, "; "))
	}
	vals[c.Metric+"_drained"] = d
	e.v3.drain.used = true

	return true, ""
}

// finishV3 completes the v3 checks once every clause has been judged: a
// Q01-QUEUE-DRAIN proof that held but that no re-judged bound used is
// NOT_APPLICABLE, never PASS (C13 review MINOR-2), so that only an
// exception actually used carries a PASS marker.
func (e *evaluation) finishV3() {
	st := &e.v3.drain
	if !st.done || !st.ok || st.used || st.idx < 0 || st.idx >= len(e.checks) {
		return
	}
	c := &e.checks[st.idx]
	c.Status = StatusNotApplicable
	c.Detail = "the drain proof held, but no queue bound re-judged over QJ holds: the exception was not used (the v2 FAIL stands)"
}

// Export metrics D5 reads (Q01-QUEUE-DRAIN only).
const (
	metricConsumeCount = "queue_consume_duration_seconds_count"
	metricDLQPublish   = "queue_dlq_publish_total"
)

// summaryMetrics is the export's own enumeration of the metric names that
// had series in the namespace over the export range (SUMMARY.json "metrics":
// name -> series count; export_prometheus.py enumerates __name__ values with
// series). An export without the enumeration cannot show that a metric is
// absent: error.
func summaryMetrics(dir string) (map[string]int, error) {
	var sum struct {
		Metrics map[string]struct {
			Series *int `json:"series"`
		} `json:"metrics"`
	}
	if err := readJSON(filepath.Join(dir, "SUMMARY.json"), &sum); err != nil {
		return nil, fmt.Errorf("SUMMARY.json: %w", err)
	}
	if len(sum.Metrics) == 0 {
		return nil, errors.New("SUMMARY.json does not enumerate the exported metrics")
	}
	out := map[string]int{}
	for k, v := range sum.Metrics {
		if v.Series == nil {
			return nil, fmt.Errorf("SUMMARY.json lists %s without its series count", k)
		}
		out[k] = *v.Series
	}

	return out, nil
}

// d5Evidence is the D5 evidence rule for one export metric m (C13 review
// MAJOR-3): missing evidence is never read as zero.
//
//   - m listed in SUMMARY.json: its file must be present and readable and
//     hold exactly the listed number of series; otherwise an error (MISSING).
//     Every judged queue's own series must then be present (the caller
//     treats an absent target series as MISSING, never as zero).
//   - m not listed: no series of m existed in the namespace over the export
//     range. Its file must be absent too (a file the summary does not list
//     is contradictory: error). listed is false: for queue_dlq_publish_total
//     this is the one way "no dead letter" is established (the world
//     dead-letters, on_error.dlq, but none was published); for the consume
//     count, which D5 requires, the caller treats it as MISSING.
func d5Evidence(dir string, listed map[string]int, x *export, m string) (bool, error) {
	n, inSum := listed[m]
	got, loaded := x.metrics[m]
	_, statErr := os.Stat(filepath.Join(dir, m+".json"))
	switch {
	case inSum && !loaded:
		return false, fmt.Errorf("%s is listed in SUMMARY.json (%d series) but its export file is absent or unreadable", m, n)
	case inSum && len(got) != n:
		return false, fmt.Errorf("%s: its export file holds %d series, SUMMARY.json lists %d", m, len(got), n)
	case inSum:
		return true, nil
	case statErr == nil:
		return false, fmt.Errorf("%s has an export file that SUMMARY.json does not list", m)
	case !errors.Is(statErr, fs.ErrNotExist):
		return false, fmt.Errorf("%s: %v", m, statErr)
	}

	return false, nil
}

// worldConsumer is one queue consumer of the slot's sealed world.
type worldConsumer struct {
	queue       string
	concurrency int
	dlq         bool
}

// worldConsumers reads the queue consumers of the slot's sealed materialized
// world (run/world-artifacts/worlds/*.json, exactly one, bound to the episode
// and its namespace): every service configuration (configs/*.yaml), decoded
// and validated exactly as the service decodes it (config.Load), keyed by
// service and service-local queue slot (config.AssignSlots, the slot the
// service's telemetry labels). Any unreadable, unbound or ambiguous world is
// an error (MISSING).
func (e *evaluation) worldConsumers() (map[string]map[string]worldConsumer, error) {
	matches, _ := filepath.Glob(filepath.Join(e.in.StageDir, "run", "world-artifacts", "worlds", "*.json"))
	if len(matches) != 1 {
		return nil, fmt.Errorf("%d sealed materialized worlds (need exactly one)", len(matches))
	}
	var w struct {
		EpisodeID  string            `json:"EpisodeID"`
		Namespace  string            `json:"Namespace"`
		WorldFiles map[string][]byte `json:"WorldFiles"`
	}
	if err := readJSON(matches[0], &w); err != nil {
		return nil, fmt.Errorf("sealed materialized world: %w", err)
	}
	if w.EpisodeID != e.in.EpisodeID || w.Namespace != "arena-"+e.in.EpisodeID {
		return nil, fmt.Errorf("the sealed materialized world is of episode %q namespace %q, not %s", w.EpisodeID, w.Namespace, e.in.EpisodeID)
	}
	out := map[string]map[string]worldConsumer{}
	n := 0
	names := make([]string, 0, len(w.WorldFiles))
	for k := range w.WorldFiles {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !strings.HasPrefix(k, "configs/") || !strings.HasSuffix(k, ".yaml") {
			continue
		}
		cfg, err := config.Load(bytes.NewReader(w.WorldFiles[k]))
		if err != nil {
			return nil, fmt.Errorf("sealed world %s: %w", k, err)
		}
		n++
		slots := config.AssignSlots(cfg)
		for _, c := range cfg.Consumers {
			slot, ok := slots.QueueSlot(c.Queue)
			if !ok {
				return nil, fmt.Errorf("sealed world %s: consumer of %s has no queue slot", k, c.Queue)
			}
			if out[cfg.Service.Name] == nil {
				out[cfg.Service.Name] = map[string]worldConsumer{}
			}
			if _, dup := out[cfg.Service.Name][slot]; dup {
				return nil, fmt.Errorf("sealed world %s: two consumers on queue slot %s", k, slot)
			}
			out[cfg.Service.Name][slot] = worldConsumer{queue: c.Queue, concurrency: c.Concurrency, dlq: c.OnError.DLQ}
		}
	}
	if n == 0 {
		return nil, errors.New("the sealed materialized world carries no service configuration")
	}

	return out, nil
}

// drainTrace is D1-D3 of one queue series against one limit.
type drainTrace struct {
	ref, refStep float64
	haveRef      bool
	peak         float64
	rises, gaps  []string
}

// drainOf traces queue series s (scrape instants sc) over the drain interval
// [R start, QJ start) against limit lim: its reference (the last sample
// scraped at or before removal - skew), the post-removal samples in scrape
// order, and the D1 rises (a post-removal sample above lim higher than the
// previous observed value, the reference for the first) and D2/D3 gaps (a
// sample above lim with no reference; a step without a valid scrape instant).
func drainOf(s series, sc scrapeSeries, name string, lim float64, R, QJ window, removal, skew float64) drainTrace {
	var d drainTrace
	type obs struct{ when, v float64 }
	var post []obs
	for i, t := range s.t {
		if t >= QJ.a {
			break
		}
		when, ok := sc.at(t)
		if !ok || when > t {
			if t >= R.a {
				d.gaps = append(d.gaps, fmt.Sprintf("no valid scrape instant for queue %s at %.1f", name, t))
			}
			continue
		}
		switch {
		case when <= removal-skew:
			d.ref, d.refStep, d.haveRef = s.v[i], t, true
		case t >= R.a:
			post = append(post, obs{when, s.v[i]})
		}
	}
	sort.SliceStable(post, func(a, b int) bool { return post[a].when < post[b].when })
	prev, havePrev := d.ref, d.haveRef
	for k, o := range post {
		if k > 0 && o.when == post[k-1].when {
			continue // the same scrape at two steps
		}
		d.peak = math.Max(d.peak, o.v)
		if o.v > lim {
			switch {
			case !d.haveRef:
				d.gaps = append(d.gaps, fmt.Sprintf("queue %s at %.0f (> %.1f) %.1f s after the removal has no pre-removal reference", name, o.v, lim, o.when-removal))
			case havePrev && o.v > prev:
				d.rises = append(d.rises, fmt.Sprintf("queue %s rose to %.0f from %.0f (> %.1f) %.1f s after the removal", name, o.v, prev, lim, o.when-removal))
			}
		}
		prev, havePrev = o.v, true
	}

	return d
}

// queueDrain is Q01-QUEUE-DRAIN (contract v3, QueueDrain). It is judged at
// most once per evaluation and only when a v2 queue-gauge bound over R has
// failed. It returns QJ and whether the drain was proven; any other result
// leaves the v2 FAIL standing.
//
// The limit L is Q01-POST-RECOVERY's, max(factor x bQ, bQ + add), bQ the
// baseline maximum over every queue. QJ = [max(R start, removal + D), R end];
// the drain interval is I = [R start, QJ start). With I empty (QJ = R, e.g.
// an anchored F01 recovery) nothing can drain: NOT_APPLICABLE. A queue_depth
// sample is post-removal when its real scrape instant (SCRAPE-TIMESTAMPS.json,
// the sample's own target) is after removal - skew; the series' last sample
// scraped at or before removal - skew is its reference (a pre-removal scrape
// is the effect, used only as the drain's starting point).
//
//	D1 (FAIL)    monotone drain above the limit: in scrape order, no
//	             post-removal sample of the drain interval above L is higher
//	             than the series' previous observed value (its reference for
//	             the first one). No in-flight tail is exempted: a sample
//	             scraped within the skew of the removal is judged too;
//	D2 (MISSING) every series with a post-removal sample above L in the drain
//	             interval has a reference;
//	D3 (MISSING) every drain-interval step of every queue series has a valid
//	             scrape instant (at or before its step), and no queue series
//	             has a gap over telemetry.max_gap_seconds across the drain
//	             interval (its last sample at or before the interval, those
//	             inside it and its first at or after it);
//	D4 (MISSING) every queue (service, queue_slot) covers QJ (telemetry
//	             min_samples, max_gap_seconds);
//	D5 (FAIL / MISSING; require_consumption, which Validate requires) every
//	             series whose drain started above L (its reference) shows over
//	             [reference step, QJ start] a queue_consume_duration_seconds
//	             count increase, net of queue_dlq_publish_total, of at least
//	             its starting depth minus L: a drain by consumption, not by
//	             loss. No consume series, a reset, or DLQ evidence that
//	             d5Evidence does not establish: MISSING (never zero);
//	D6 (FAIL)    bounded dead-lettering (review MAJOR-2, Q01-V3-UNIFIED MQ4):
//	             each such series' queue_dlq_publish_total increase over
//	             [reference step, R end] is at most its consumer's
//	             concurrency, read from the sealed world: the messages in
//	             handling when the fault was removed, the only deliveries the
//	             fault itself can still fail after its removal. A healthy
//	             drain dead-letters nothing else; any more is a drain by
//	             loss or a consumer still failing after the removal;
//	D7 (MISSING) the sealed world is readable and bound to the episode, every
//	             consumer of it dead-letters (on_error.dlq true: otherwise a
//	             retry-exhausted message is dropped, and the consume count,
//	             which counts every delivery, would show the loss as
//	             consumption; review MINOR-6), and every D5-judged series has
//	             its consumer in it.
//
// Its check is PASS only when a re-judged bound used it (finishV3). The
// values recorded are the drain allowance, L, QJ's offset and length, the
// highest post-removal depth in the drain interval, the smallest consumption
// margin and the smallest dead-letter margin (concurrency minus
// dead-letters over [reference, R end]).
func (e *evaluation) queueDrain(x *export) (window, bool) {
	st := &e.v3
	if st.drain.done {
		return st.drain.qj, st.drain.ok
	}
	st.drain.done, st.drain.idx = true, -1
	const id = "Q01-QUEUE-DRAIN"
	tol, qd := e.tol, e.tol.QueueDrain
	skew, tel := tol.Timing.MaxClockSkewSeconds, tol.Telemetry
	R, removal := st.R, st.removal
	QJ := window{math.Max(R.a, removal+qd.DrainSeconds), R.b}
	st.drain.qj = QJ
	I := window{R.a, QJ.a}
	pr := tol.PostRecovery
	bQ, _ := x.gaugeMax("queue_depth", nil, st.B)
	lim := math.Max(pr.QueueDepthFactor*bQ, bQ+pr.QueueDepthAdd)
	vals := map[string]float64{"drain_seconds": qd.DrainSeconds, "limit": lim, "qj_offset_s": QJ.a - removal, "qj_s": QJ.dur()}
	add := func(status, detail string) {
		e.add(id, status, detail, vals)
		st.drain.idx = len(e.checks) - 1
	}
	if !(I.b > I.a) {
		add(StatusNotApplicable, "no drain interval: the harness recovery window starts at or after removal + drain_seconds (QJ = R), so nothing can drain (the v2 FAIL stands)")
		return QJ, false
	}
	scrapes, err := loadScrapes(e.in.StageDir)
	if err != nil {
		add(StatusMissing, "scrape timestamps: "+err.Error())
		return QJ, false
	}
	st.drain.scrapes = scrapes
	// The queues' own consumption evidence (read only here, D5/D6) and the
	// export's enumeration of what it holds.
	dir := filepath.Join(e.in.StageDir, "prometheus-export")
	qx, err := loadExport(dir, metricConsumeCount, metricDLQPublish)
	if err != nil {
		add(StatusMissing, err.Error())
		return QJ, false
	}
	var gaps []string
	listed, err := summaryMetrics(dir)
	consumeOK, dlqListed := false, false
	if err != nil {
		gaps = append(gaps, "D5 "+err.Error())
	} else {
		if l, err := d5Evidence(dir, listed, qx, metricConsumeCount); err != nil {
			gaps = append(gaps, "D5 "+err.Error())
		} else if !l {
			gaps = append(gaps, "D5 "+metricConsumeCount+" is not in the export (no consumption evidence)")
		} else {
			consumeOK = true
		}
		if l, err := d5Evidence(dir, listed, qx, metricDLQPublish); err != nil {
			gaps = append(gaps, "D5 "+err.Error())
		} else {
			dlqListed = l
		}
	}
	consumers, err := e.worldConsumers()
	if err != nil {
		gaps = append(gaps, "D7 "+err.Error())
	}
	for _, svc := range sortedConsumerServices(consumers) {
		for _, slot := range sortedSlots(consumers[svc]) {
			if c := consumers[svc][slot]; !c.dlq {
				gaps = append(gaps, fmt.Sprintf("D7 the sealed world's consumer %s of %s (%s) has on_error.dlq false: a retry-exhausted message is dropped and counted as consumed", svc, c.queue, slot))
			}
		}
	}
	var rises, losses []string
	peak, minMargin, minDLQMargin := 0.0, math.Inf(1), math.Inf(1)
	groups := map[string][]series{}
	for _, s := range x.sel("queue_depth", nil) {
		name := s.labels["service"] + "/" + s.labels["queue_slot"]
		groups[name] = append(groups[name], s)
		sc, ok := scrapes[targetKey(s.labels)]
		if !ok {
			gaps = append(gaps, "no scrape timestamps for the target of queue "+name)
			continue
		}
		if ok, why := spanGap(s, I, tel.MaxGapSeconds); !ok {
			gaps = append(gaps, fmt.Sprintf("queue %s does not cover the drain interval: %s", name, why))
		}
		tr := drainOf(s, sc, name, lim, R, QJ, removal, skew)
		peak = math.Max(peak, tr.peak)
		rises, gaps = append(rises, tr.rises...), append(gaps, tr.gaps...)
		start := tr.ref // the depth the drain starts from
		if !tr.haveRef || !(start > lim) {
			continue
		}
		// D5-D7: a drain from above the limit was by consumption, with
		// bounded dead-lettering, by a consumer that dead-letters.
		cons, known := consumers[s.labels["service"]][s.labels["queue_slot"]]
		if consumers != nil && (!known || cons.concurrency < 1) {
			gaps = append(gaps, fmt.Sprintf("D7 queue %s has no consumer with a concurrency in the sealed world", name))
		}
		if !consumeOK {
			continue
		}
		w, wr := window{tr.refStep, QJ.a}, window{tr.refStep, R.b}
		target := selector{"service": s.labels["service"], "queue_slot": s.labels["queue_slot"], "job": s.labels["job"],
			"instance": s.labels["instance"], "pod": s.labels["pod"]}
		consumed, ok, why := sumIncrease(qx.sel(metricConsumeCount, target), w)
		if !ok {
			gaps = append(gaps, fmt.Sprintf("queue %s consumption over the drain: %s", name, why))
			continue
		}
		dead, deadR := 0.0, 0.0 // not listed: no dead letter in the namespace (d5Evidence)
		if dlqListed {
			ds := qx.sel(metricDLQPublish, target)
			d1, ok1, why1 := sumIncrease(ds, w)
			d2, ok2, why2 := sumIncrease(ds, wr)
			if !ok1 || !ok2 {
				why := why1
				if ok1 {
					why = why2
				}
				gaps = append(gaps, fmt.Sprintf("queue %s dead-letter publications: %s (%s is listed in SUMMARY.json: an absent or unreadable series is never read as zero)",
					name, why, metricDLQPublish))
				continue
			}
			dead, deadR = d1, d2
		}
		margin := consumed - dead - (start - lim)
		minMargin = math.Min(minMargin, margin)
		if margin < 0 {
			losses = append(losses, fmt.Sprintf("queue %s drained from %.0f to the limit %.1f with %.0f messages consumed and %.0f dead-lettered (not a drain by consumption)",
				name, start, lim, consumed, dead))
		}
		if known && cons.concurrency >= 1 {
			dm := float64(cons.concurrency) - deadR
			minDLQMargin = math.Min(minDLQMargin, dm)
			if dm < 0 {
				losses = append(losses, fmt.Sprintf("queue %s dead-lettered %.0f messages from its reference to the recovery end (more than its consumer's concurrency %d, the messages in handling at the removal)",
					name, deadR, cons.concurrency))
			}
		}
	}
	vals["max_post_removal_in_drain_interval"] = peak
	if !math.IsInf(minMargin, 1) {
		vals["consumption_margin_min"] = minMargin
	}
	if !math.IsInf(minDLQMargin, 1) {
		vals["dead_letter_margin_min"] = minDLQMargin
	}
	names := make([]string, 0, len(groups))
	for n := range groups {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if ok, why := coverage(groups[n], QJ, tel.MinSamples, tel.MaxGapSeconds); !ok {
			gaps = append(gaps, fmt.Sprintf("queue %s QJ: %s", n, why))
		}
	}
	if len(groups) == 0 {
		gaps = append(gaps, "queue_depth: no series")
	}
	sort.Strings(rises)
	sort.Strings(losses)
	sort.Strings(gaps)
	switch {
	case len(rises) > 0 || len(losses) > 0:
		add(StatusFail, "not a monotone drain by consumption: "+strings.Join(append(rises, losses...), "; "))
	case len(gaps) > 0:
		add(StatusMissing, "the drain cannot be shown: "+strings.Join(gaps, "; "))
	default:
		add(StatusPass, "")
		st.drain.ok = true
	}

	return QJ, st.drain.ok
}

func sortedConsumerServices(m map[string]map[string]worldConsumer) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

func sortedSlots(m map[string]worldConsumer) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

// spanGap reports whether series s has no gap longer than maxGap across w:
// its last sample at or before w.a, every sample inside w and its first
// sample at or after w.b, consecutively (a series that does not reach both
// edges has an unbounded gap).
func spanGap(s series, w window, maxGap float64) (bool, string) {
	var ts []float64
	before, after := math.Inf(-1), math.Inf(1)
	for _, t := range s.t {
		switch {
		case t <= w.a:
			before = t
		case t >= w.b:
			after = math.Min(after, t)
		default:
			ts = append(ts, t)
		}
	}
	if math.IsInf(before, -1) || math.IsInf(after, 1) {
		return false, "no sample at or before the interval's start or at or after its end"
	}
	ts = append(append([]float64{before}, ts...), after)
	gap := 0.0
	for i := 1; i < len(ts); i++ {
		gap = math.Max(gap, ts[i]-ts[i-1])
	}
	if gap > maxGap {
		return false, fmt.Sprintf("a %.1f s gap > %.1f s", gap, maxGap)
	}

	return true, ""
}

// podScrapes is the scrape-instant series of the one scrape target of pod
// (false when the pod has none or more than one).
func podScrapes(scrapes map[string]scrapeSeries, pod string) (scrapeSeries, bool) {
	var out scrapeSeries
	n := 0
	for k, sc := range scrapes {
		if parts := strings.Split(k, "|"); len(parts) == 3 && parts[2] == pod {
			out, n = sc, n+1
		}
	}

	return out, n == 1
}
