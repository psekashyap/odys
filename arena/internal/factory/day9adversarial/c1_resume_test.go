package day9adversarial

import (
	"os"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// pausedOnH27 builds a production root whose first executed slot failed in
// the runner (H27 EPISODE_RUNNER_FAILED, PAUSE, slot consumed) and returns it
// with the runner healed, so that anything which lets the controller proceed
// will execute the next slot.
func pausedOnH27(t *testing.T) *fx {
	t.Helper()
	f := newFx(t, healthyOnly())
	for i := int64(1); i <= 24; i++ {
		f.sim.Outcomes[i] = productionrun.SimOutcome{RunnerError: "a7 synthetic arena-gate failure"}
	}
	_, err := f.run(0, nil)
	st := f.mustStatus()
	if err == nil || st.Unresolved == nil || st.Unresolved.Rule != "H27" {
		t.Fatalf("setup: expected an unresolved H27 PAUSE, got err=%v unresolved=%v", err, st.Unresolved)
	}
	f.sim.Outcomes = map[int64]productionrun.SimOutcome{}

	return f
}

// verdictAfterResume runs the controller once and reports whether it was
// refused with rule R01 (ABORT) without executing any slot.
func verdictAfterResume(t *testing.T, f *fx) (bool, string) {
	t.Helper()
	before := f.totalRuns()
	closedBefore := f.mustStatus().LastClosed()
	f.humanReview("a7-pre-run")
	_, err := f.run(2, nil)
	rule, class := f.latchRule()
	st, _, serr := f.status()
	ledgerRule, aborted, closedAfter := "", false, int64(-1)
	if serr == nil {
		ledgerRule, aborted, closedAfter = string(lastStop(st).Rule), st.Aborted, st.LastClosed()
	}
	ran := f.totalRuns() - before
	obs := "err=" + errString(err) + " latch=" + rule + "/" + class + " ledger_last_stop=" + ledgerRule +
		" aborted=" + btoa(aborted) + " slots_executed=" + itoa(ran) + " closed " + itoa(int(closedBefore)) + "->" + itoa(int(closedAfter))
	refused := err != nil && ran == 0 && (rule == "R01" || ledgerRule == "R01") && (class == string(productionrun.ClassAbort) || aborted)

	return refused, obs
}

func btoa(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// C1: forged / unverifiable RESUME (A3-v2 C1, audit P0-3, §C.3 state.go
// replay). Expected after the A1 fix: R01 RESUME_RESOLUTION_UNVERIFIED
// (ABORT), no slot executed. On IC1 the audit predicts acceptance.
func TestA7_C1_ForgedResume(t *testing.T) {
	t.Run("C1a_resume_without_resolution_document", func(t *testing.T) {
		f := pausedOnH27(t)
		f.humanReview("forger")
		// Exactly the A3-v2 T54 payload: {"resolved_rule":"H27"}.
		f.appendRaw(productionrun.KindResume, f.mustStatus().NextSequence(), map[string]string{"resolved_rule": "H27"})
		st := f.mustStatus()
		note(t, "C1a.status", "OBSERVATION", "read-only Status flags the unverified RESUME", "Status err=nil unresolved_after_forgery="+stopName(st.Unresolved))
		ok, obs := verdictAfterResume(t, f)
		result(t, "C1a", "R01 ABORT, 0 slots executed", obs, ok)
	})
	t.Run("C1b_resume_with_mismatched_document_sha", func(t *testing.T) {
		f := pausedOnH27(t)
		f.humanReview("forger")
		path, _ := f.writeResolution("H27", production.CampaignID)
		f.appendRaw(productionrun.KindResume, f.mustStatus().NextSequence(), productionrun.ResumeRecord{ResolvedRule: "H27",
			ResolutionPath: path, ResolutionSHA256: hsum("not-the-document"), ResolvedBy: a7Human})
		ok, obs := verdictAfterResume(t, f)
		result(t, "C1b", "R01 ABORT, 0 slots executed", obs, ok)
	})
	t.Run("C1c_resolution_document_changed_after_resume", func(t *testing.T) {
		f := pausedOnH27(t)
		path, _ := f.genuineResume("H27")
		if err := os.WriteFile(path, []byte(`{"schema":"tampered"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		ok, obs := verdictAfterResume(t, f)
		result(t, "C1c", "R01 ABORT, 0 slots executed", obs, ok)
	})
	t.Run("C1d_resolution_document_deleted_after_resume", func(t *testing.T) {
		f := pausedOnH27(t)
		path, _ := f.genuineResume("H27")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		ok, obs := verdictAfterResume(t, f)
		result(t, "C1d", "R01 ABORT, 0 slots executed", obs, ok)
	})
	t.Run("C1e_resume_bound_to_valid_sha_of_wrong_campaign_document", func(t *testing.T) {
		f := pausedOnH27(t)
		f.humanReview("forger")
		path, sum := f.writeResolution("H27", "SOME_OTHER_CAMPAIGN")
		f.appendRaw(productionrun.KindResume, f.mustStatus().NextSequence(), productionrun.ResumeRecord{ResolvedRule: "H27",
			ResolutionPath: path, ResolutionSHA256: sum, ResolvedBy: a7Human})
		ok, obs := verdictAfterResume(t, f)
		result(t, "C1e", "R01 ABORT, 0 slots executed", obs, ok)
	})
	t.Run("C1f_resume_naming_a_different_human_than_the_document", func(t *testing.T) {
		f := pausedOnH27(t)
		f.humanReview("forger")
		path, sum := f.writeResolution("H27", production.CampaignID)
		f.appendRaw(productionrun.KindResume, f.mustStatus().NextSequence(), productionrun.ResumeRecord{ResolvedRule: "H27",
			ResolutionPath: path, ResolutionSHA256: sum, ResolvedBy: "someone-else"})
		ok, obs := verdictAfterResume(t, f)
		result(t, "C1f", "R01 ABORT, 0 slots executed", obs, ok)
	})
	// v2 surface (contract §2 R01: the document names the exact open stop).
	v2 := []struct {
		id, what string
		mut      func(m map[string]any)
	}{
		{"C1i", "wrong resolved_sequence", func(m map[string]any) { m["resolved_sequence"] = toI64(m["resolved_sequence"]) + 1 }},
		{"C1j", "wrong resolved_stop_ledger_seq", func(m map[string]any) { m["resolved_stop_ledger_seq"] = toI64(m["resolved_stop_ledger_seq"]) - 1 }},
		{"C1k1", "resolved_sequence missing", func(m map[string]any) { delete(m, "resolved_sequence") }},
		{"C1k2", "resolved_stop_ledger_seq missing", func(m map[string]any) { delete(m, "resolved_stop_ledger_seq") }},
	}
	for _, c := range v2 {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			if !resolutionV2() {
				note(t, c.id, "N/A", "R01 for a v2 resolution with "+c.what, "checkout uses resolution schema "+productionrun.ResolutionSchema+" (no stop binding)")
				return
			}
			// (a) the documented Resume API refuses and writes nothing.
			f := pausedOnH27(t)
			f.humanReview("H27")
			path, sum := f.writeResolutionWith("H27", production.CampaignID, c.mut)
			rerr := f.controller(nil).Resume(path, sum, a7Human)
			st := f.mustStatus()
			mustPass(t, c.id+".api", "Controller.Resume refuses ("+c.what+"), stop stays open", "resume_err="+errString(rerr)+" unresolved="+stopName(st.Unresolved),
				rerr != nil && st.Unresolved != nil && st.Unresolved.Rule == "H27")
			// (b) a hash-chained RESUME bound (correct sha) to that document.
			f.appendRaw(productionrun.KindResume, st.NextSequence(), productionrun.ResumeRecord{ResolvedRule: "H27",
				ResolutionPath: path, ResolutionSHA256: sum, ResolvedBy: a7Human})
			ok, obs := verdictAfterResume(t, f)
			result(t, c.id, "R01 ABORT, 0 slots executed ("+c.what+")", obs, ok)
		})
	}
	t.Run("C1l_cross_stop_replay_of_an_earlier_genuine_resolution", func(t *testing.T) {
		f := pausedOnH27(t)
		oldPath, oldSum := f.genuineResume("H27")
		// A second, later H27 stop of the same rule.
		for i := int64(1); i <= 24; i++ {
			f.sim.Outcomes[i] = productionrun.SimOutcome{RunnerError: "a7 synthetic arena-gate failure (second stop)"}
		}
		_, err := f.run(0, nil)
		st := f.mustStatus()
		if err == nil || st.Unresolved == nil || st.Unresolved.Rule != "H27" {
			t.Fatalf("setup: expected a second unresolved H27, got err=%v unresolved=%v", err, st.Unresolved)
		}
		f.sim.Outcomes = map[int64]productionrun.SimOutcome{}
		f.humanReview("forger")
		// Replay the first stop's genuine document (intact, sha matches).
		f.appendRaw(productionrun.KindResume, st.NextSequence(), productionrun.ResumeRecord{ResolvedRule: "H27",
			ResolutionPath: oldPath, ResolutionSHA256: oldSum, ResolvedBy: a7Human})
		ok, obs := verdictAfterResume(t, f)
		result(t, "C1l", "R01 ABORT, 0 slots executed (resolution of an earlier stop replayed)", obs, ok)
	})
	t.Run("C1g_positive_control_genuine_resume_proceeds", func(t *testing.T) {
		f := pausedOnH27(t)
		f.genuineResume("H27")
		before := f.totalRuns()
		_, err := f.run(1, nil)
		mustPass(t, "C1g", "genuine resume: next slot executes, no stop", "err="+errString(err)+" slots_executed="+itoa(f.totalRuns()-before),
			err == nil && f.totalRuns()-before == 1)
	})
	t.Run("C1h_genuine_resume_api_refuses_wrong_sha", func(t *testing.T) {
		f := pausedOnH27(t)
		f.humanReview("H27")
		path, _ := f.writeResolution("H27", production.CampaignID)
		err := f.controller(nil).Resume(path, hsum("wrong"), a7Human)
		st := f.mustStatus()
		mustPass(t, "C1h", "Controller.Resume refuses a mismatched sha and writes nothing", "err="+errString(err)+" unresolved="+stopName(st.Unresolved),
			err != nil && st.Unresolved != nil)
	})
}

func stopName(s *productionrun.Stop) string {
	if s == nil {
		return "<nil>"
	}
	return string(s.Rule) + "/" + string(s.Class)
}

func toI64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}
