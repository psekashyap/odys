package compound

import "testing"

// C14 integration: isolating negative cases for the gating clauses the
// independent contract review's mutation run found unpinned
// (REPORTS-C11/DAY9-C14-Q01C-CONTRACT-REVIEW.md MAJOR-2: M04, M06, M07,
// M13, M14, M22b, M23, M25, M26) and for Q01C-POST-RECOVERY and
// Q01C-REMOVE-B, which had no negative case. Each case changes exactly one
// signal of the passing fixture and asserts the status of the check that
// owns the clause. Tests only: no criterion or value changes.
func TestQ01CIsolatingNegatives(t *testing.T) {
	runCases(t, []tcase{
		// EFFECT-A: each p95 clause alone (M04, M25).
		{name: "M04 X's own p95 below the threshold while its callers' call-slot p95 passes", fix: func(f *fixture) { f.xNotSlow = true },
			outcome: OutcomeReject, id: "Q01C-EFFECT-A", status: StatusFail},
		{name: "M25 X's callers' call-slot p95 below the threshold while X's own p95 passes", fix: func(f *fixture) { f.callersNotSlow = true },
			outcome: OutcomeReject, id: "Q01C-EFFECT-A", status: StatusFail},
		// PROPAGATION: the X-502 family alone (M22b).
		{name: "M22b no 502 from X while X->Y and X's callers' calls fail", fix: func(f *fixture) { f.noX502 = true },
			outcome: OutcomeReject, id: "Q01C-PROPAGATION", status: StatusFail},
		// DISTINCT: the harness A_ONLY edge read alone, Prometheus quiet (M26).
		{name: "M26 the A_ONLY X->Y call-slot read fails while the Prometheus reference is quiet", fix: func(f *fixture) {
			f.edges[WindowAOnly][fxX+"/c0"] = [2]int64{480, 2}
		}, outcome: OutcomeReject, id: "Q01C-DISTINCT", status: StatusFail},
		// POST-READS: an affected count with the mutation absent (M13), per member.
		{name: "M13 A's POST read delays operations with the mutation absent", fix: func(f *fixture) { f.reads[ActuatorA][WindowPost][SignalA] = 3 },
			outcome: OutcomeReject, id: "Q01C-POST-READS", status: StatusFail},
		{name: "M13 B's POST read crashes operations with the mutation absent", fix: func(f *fixture) { f.reads[ActuatorB][WindowPost][SignalB] = 2 },
			outcome: OutcomeReject, id: "Q01C-POST-READS", status: StatusFail},
		// POST-RECOVERY: namespace stationarity over RJ, non-2xx and p95 (M23).
		{name: "M23 POST-RECOVERY: non-2xx above the baseline in the judged recovery window", fix: func(f *fixture) { f.yErrorsInRec = 1 },
			outcome: OutcomeReject, id: "Q01C-POST-RECOVERY", status: StatusFail},
		{name: "M23 POST-RECOVERY: latency above the baseline in the judged recovery window", fix: func(f *fixture) { f.latencyUntil = f.rA + 40 },
			outcome: OutcomeReject, id: "Q01C-POST-RECOVERY", status: StatusFail},
		// REMOVE-B: journal and manifest disagree on B's removal.
		{name: "REMOVE-B journal and manifest disagree on B's removal", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) { faultMap(m, 1)["cleared_at"] = iso(f.rB + 5) }
		}, outcome: OutcomeReject, id: "Q01C-REMOVE-B", status: StatusFail},
		// EFFECT-B's own pre-B pod clause (M14; DISTINCT carries the same clause).
		{name: "M14 Y's pod replaced before B (EFFECT-B's own clause)", fix: func(f *fixture) { f.yReplaceEarly = f.aA + 30 },
			outcome: OutcomeReject, id: "Q01C-EFFECT-B", status: StatusFail},
		// WINDOWS: only the a_B < r_A order clause violated (M07): B applied
		// after A's removal with B's own windows consistent.
		{name: "M07 B applied after A's removal, every other window consistent", fix: func(f *fixture) {
			f.aB = f.rA + 10
			f.rB, f.eBEnd = f.aB+1.8, f.aB+75
			f.rB0, f.rB1 = f.eBEnd, f.eBEnd+40
			f.vB = f.rB1 + 0.8
		}, outcome: OutcomeReject, id: "Q01C-WINDOWS", status: StatusFail},
	})
}

// M06: RECOVERY-WINDOW's in-flight bound. One request of X slower than the
// judged window's offset after the last removal makes the drain bound 30 s:
// a request in flight at the removal could complete inside the judged
// window, so it is not attributable (MISSING), never PASS.
func TestQ01CRecoveryWindowInFlightBound(t *testing.T) {
	f := newFixture(t)
	f.longRequestAt = f.aA + 60
	v := Evaluate(f.inputs(f.build()))
	if c := check(v, "Q01C-RECOVERY-WINDOW"); c.Status != StatusMissing {
		t.Fatalf("RECOVERY-WINDOW %s (%s), want MISSING (drain bound above the offset)", c.Status, c.Detail)
	}
	if v.Outcome == OutcomePass || v.Established() {
		t.Fatalf("outcome %s", v.Outcome)
	}
	// Control: the same fixture without the long request passes the check.
	g := newFixture(t)
	if c := check(Evaluate(g.inputs(g.build())), "Q01C-RECOVERY-WINDOW"); c.Status != StatusPass {
		t.Fatalf("control RECOVERY-WINDOW %s (%s)", c.Status, c.Detail)
	}
}

// m6 (C14 integration, independent contract review): an adaptive member A
// -- its harness effect phase closed at EFFECT_ESTABLISHED 75 s after its
// application, as the sealed single-family F02 phases of lr-case-p22 and
// lr-case-p24 did -- never intersects B's effect phase (B is applied 120 s
// after A): H-OVL FAILs. The go lane keeps A non-adaptive in DC-1
// (episodeharness TestC14DC1MemberAEffectIsNonAdaptiveAndOverlapsB).
func TestQ01CAdaptiveMemberAFailsOverlap(t *testing.T) {
	runCases(t, []tcase{{name: "member A effect phase closed at EFFECT_ESTABLISHED after 75 s", fix: func(f *fixture) {
		f.editManifest = func(m map[string]any) {
			e := faultMap(m, 0)["effect"].(map[string]any)
			e["end"], e["stop_reason"] = iso(f.aA+75), "EFFECT_ESTABLISHED"
		}
	}, outcome: OutcomeReject, id: "Q01C-OVERLAP", status: StatusFail}})
}
