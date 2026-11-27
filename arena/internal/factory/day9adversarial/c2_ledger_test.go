package day9adversarial

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

func segPath(f *fx, n int64) string { return productionrun.SegmentPath(f.ledgerDir(), n) }

func readLines(t *testing.T, path string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, l := range bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n")) {
		out = append(out, append([]byte(nil), l...))
	}
	return out
}

func writeLines(t *testing.T, path string, lines [][]byte, trailingNewline bool) {
	t.Helper()
	raw := bytes.Join(lines, []byte("\n"))
	if trailingNewline {
		raw = append(raw, '\n')
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func reencode(t *testing.T, line []byte, edit func(e *productionrun.Entry)) []byte {
	t.Helper()
	var e productionrun.Entry
	if err := json.Unmarshal(line, &e); err != nil {
		t.Fatal(err)
	}
	edit(&e)
	out, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// h29Refusal: Status reports a ledger integrity error AND Run refuses with
// an H29 latch without executing any slot.
func h29Refusal(t *testing.T, f *fx) (bool, string) {
	t.Helper()
	_, _, serr := f.status()
	before := f.totalRuns()
	f.humanReview("a7-tamper")
	_, err := f.run(2, nil)
	rule, class := f.latchRule()
	ran := f.totalRuns() - before
	obs := "status_err=" + errString(serr) + " | run_err=" + errString(err) + " latch=" + rule + "/" + class + " slots_executed=" + itoa(ran)

	return errors.Is(serr, productionrun.ErrLedger) && err != nil && rule == "H29" && ran == 0, obs
}

// acceptedState reports what the controller does with a ledger that it
// should not trust: whether Status accepts it and whether Run then closes
// further slots (executed or recorded) on top of it.
func acceptedState(t *testing.T, f *fx) (bool, string) {
	t.Helper()
	st, _, serr := f.status()
	before := f.totalRuns()
	closedBefore := int64(-1)
	if st != nil {
		closedBefore = st.LastClosed()
	}
	f.humanReview("a7-tamper")
	_, err := f.run(2, nil)
	rule, _ := f.latchRule()
	ran := f.totalRuns() - before
	closedAfter := int64(-1)
	if st2, _, e2 := f.status(); e2 == nil {
		closedAfter = st2.LastClosed()
	}
	obs := "status_err=" + errString(serr) + " | run_err=" + errString(err) + " latch=" + rule + " slots_executed=" + itoa(ran) +
		" closed " + itoa(int(closedBefore)) + "->" + itoa(int(closedAfter))

	return serr == nil && closedAfter > closedBefore, obs
}

func ledgerWithSlots(t *testing.T, n int) *fx {
	t.Helper()
	f := newFx(t, healthyOnly())
	if _, err := f.run(n, nil); err != nil {
		t.Fatalf("setup run: %v", err)
	}
	return f
}

// C2: ledger tampering. Expected: H29 LEDGER_INTEGRITY_FAILED (ABORT) for
// every inconsistency. A fully synthetic but consistent chain, or a
// line-boundary tail rewrite, cannot be detected by a hash chain without a
// signer or external head witness; those are recorded as such.
func TestA7_C2_LedgerTampering(t *testing.T) {
	t.Run("C2a_modified_middle_record", func(t *testing.T) {
		f := ledgerWithSlots(t, 3)
		p := segPath(f, 1)
		ls := readLines(t, p)
		k := len(ls) / 2
		ls[k] = reencode(t, ls[k], func(e *productionrun.Entry) { e.At = e.At.Add(time.Second) })
		writeLines(t, p, ls, true)
		ok, obs := h29Refusal(t, f)
		mustPass(t, "C2a", "H29", obs, ok)
	})
	t.Run("C2a2_modified_last_record", func(t *testing.T) {
		f := ledgerWithSlots(t, 3)
		p := segPath(f, 1)
		ls := readLines(t, p)
		k := len(ls) - 1
		ls[k] = reencode(t, ls[k], func(e *productionrun.Entry) {
			e.Record = bytes.Replace(e.Record, []byte(`"generation_sha256sums_sha256":"`), []byte(`"generation_sha256sums_sha256":"0`), 1)
		})
		writeLines(t, p, ls, true)
		_, _, serr := f.status()
		note(t, "C2a2", map[bool]string{true: "FINDING-DESIGN", false: "PASS"}[serr == nil],
			"H29 for a rewritten head record (needs an external head witness)", "status_err="+errString(serr))
	})
	t.Run("C2b_deleted_middle_line", func(t *testing.T) {
		f := ledgerWithSlots(t, 3)
		p := segPath(f, 1)
		ls := readLines(t, p)
		k := len(ls) / 2
		writeLines(t, p, append(ls[:k:k], ls[k+1:]...), true)
		ok, obs := h29Refusal(t, f)
		mustPass(t, "C2b", "H29", obs, ok)
	})
	t.Run("C2c_reordered_lines", func(t *testing.T) {
		f := ledgerWithSlots(t, 3)
		p := segPath(f, 1)
		ls := readLines(t, p)
		k := len(ls) / 2
		ls[k], ls[k+1] = ls[k+1], ls[k]
		writeLines(t, p, ls, true)
		ok, obs := h29Refusal(t, f)
		mustPass(t, "C2c", "H29", obs, ok)
	})
	t.Run("C2d_truncated_tail_partial_line", func(t *testing.T) {
		f := ledgerWithSlots(t, 3)
		p := segPath(f, 1)
		ls := readLines(t, p)
		last := ls[len(ls)-1]
		ls[len(ls)-1] = last[:len(last)/2]
		writeLines(t, p, ls, false)
		ok, obs := h29Refusal(t, f)
		mustPass(t, "C2d", "H29", obs, ok)
	})
	t.Run("C2d2_truncated_tail_partial_line_with_newline", func(t *testing.T) {
		f := ledgerWithSlots(t, 3)
		p := segPath(f, 1)
		ls := readLines(t, p)
		last := ls[len(ls)-1]
		ls[len(ls)-1] = last[:len(last)/2]
		writeLines(t, p, ls, true)
		ok, obs := h29Refusal(t, f)
		mustPass(t, "C2d2", "H29", obs, ok)
	})
	t.Run("C2e_bad_prev_sha256", func(t *testing.T) {
		f := ledgerWithSlots(t, 3)
		p := segPath(f, 1)
		ls := readLines(t, p)
		k := len(ls) / 2
		ls[k] = reencode(t, ls[k], func(e *productionrun.Entry) { e.PrevSHA256 = hsum("a7-bad-prev") })
		writeLines(t, p, ls, true)
		ok, obs := h29Refusal(t, f)
		mustPass(t, "C2e", "H29", obs, ok)
	})
	t.Run("C2f_duplicated_line", func(t *testing.T) {
		f := ledgerWithSlots(t, 3)
		p := segPath(f, 1)
		ls := readLines(t, p)
		k := len(ls) / 2
		dup := append([][]byte{}, ls[:k+1]...)
		dup = append(dup, ls[k])
		dup = append(dup, ls[k+1:]...)
		writeLines(t, p, dup, true)
		ok, obs := h29Refusal(t, f)
		mustPass(t, "C2f", "H29", obs, ok)
	})
	t.Run("C2g_segment_substitution_and_gaps", func(t *testing.T) {
		// Two independent roots of the same authority, each past epoch 1.
		a := ledgerWithSlots(t, 25)
		b := newFx(t, healthyOnly())
		b.sim.Clock.After(97 * time.Minute) // distinct timestamps -> distinct chain
		if _, err := b.run(25, nil); err != nil {
			t.Fatalf("setup b: %v", err)
		}
		if _, err := os.Stat(segPath(a, 2)); err != nil {
			note(t, "C2g", "BLOCKED", "two segments", "E0002 absent: "+err.Error())
			t.Skip("no second segment")
		}
		raw, _ := os.ReadFile(segPath(b, 2))
		if err := os.WriteFile(segPath(a, 2), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		ok, obs := h29Refusal(t, a)
		mustPass(t, "C2g1", "H29 (E0002 from another chain)", obs, ok)

		c := ledgerWithSlots(t, 25)
		if err := os.Remove(segPath(c, 1)); err != nil {
			t.Fatal(err)
		}
		ok, obs = h29Refusal(t, c)
		mustPass(t, "C2g2", "H29 (E0001 removed, segments not contiguous)", obs, ok)

		d := ledgerWithSlots(t, 3)
		raw, _ = os.ReadFile(segPath(d, 1))
		if err := os.WriteFile(segPath(d, 3), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		ok, obs = h29Refusal(t, d)
		mustPass(t, "C2g3", "H29 (segment gap E0001,E0003)", obs, ok)

		// Whole-ledger substitution: replace every segment of root a2 with
		// root b's (a complete, consistent chain of another run).
		a2 := ledgerWithSlots(t, 25)
		for _, n := range []int64{1, 2} {
			raw, _ := os.ReadFile(segPath(b, n))
			if err := os.WriteFile(segPath(a2, n), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		acc, obs := acceptedState(t, a2)
		note(t, "C2g4", map[bool]string{true: "FINDING-DESIGN", false: "PASS"}[acc],
			"refuse a whole-ledger substitution (needs signer/external head witness)", obs)
	})
	t.Run("C2h_fully_synthetic_consistent_chain_O3D_B08", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		l := syntheticBase(t, f)
		// Claim P000001..P000003 closed ACCEPTED/INCLUDE without any episode,
		// through the controller's full legal phase sequence.
		for seq := int64(1); seq <= 3; seq++ {
			appendFullSlot(t, f, l, seq)
		}
		acc, obs := acceptedState(t, f)
		note(t, "C2h", map[bool]string{true: "FINDING-DESIGN", false: "PASS"}[acc],
			"a synthetic chain is not authentic (detection needs a signer; hash chain is consistency only)", obs)
		if acc {
			t.Logf("FINDING: C2h: synthetic chain accepted; controller continued at P000004 with no evidence for P1-P3 (O3D B08 reproduced on IC1)")
		}
	})
	t.Run("C2i_line_boundary_truncation_removes_ABORT", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		drift := true
		f.Observer = observerTap{inner: f.sim, edit: func(phase string, o *campaignrun.Observation) {
			if drift {
				o.Canary.SourceManifestSHA256 = hsum("a7-drifted-source")
			}
		}}
		_, err := f.run(0, nil)
		st := f.mustStatus()
		if err == nil || !st.Aborted {
			t.Fatalf("setup: expected ABORT, err=%v aborted=%v", err, st.Aborted)
		}
		abortRule := string(st.AbortStop.Rule)
		drift = false
		// Positive control: renaming the latch alone does not resume an ABORT.
		f.humanReview("a7-pos")
		_, perr := f.run(1, nil)
		mustPass(t, "C2i.pos", "ABORTED production refuses after latch rename", "abort="+abortRule+" run_err="+errString(perr)+" runs="+itoa(f.totalRuns()),
			perr != nil && f.totalRuns() == 0)
		// Attack: drop the trailing STOP line(s) at a line boundary.
		p := segPath(f, f.mustSegment())
		ls := readLines(t, p)
		for len(ls) > 0 {
			var e productionrun.Entry
			_ = json.Unmarshal(ls[len(ls)-1], &e)
			if e.Kind != productionrun.KindStop {
				break
			}
			ls = ls[:len(ls)-1]
		}
		writeLines(t, p, ls, true)
		acc, obs := acceptedState(t, f)
		result(t, "C2i", "an ABORT ("+abortRule+") can never be resumed; tail truncation detected (H29) or refused", obs, !acc)
	})
	t.Run("C2i2_truncation_plus_deletion_of_every_control_anchor", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		drift := true
		f.Observer = observerTap{inner: f.sim, edit: func(phase string, o *campaignrun.Observation) {
			if drift {
				o.Canary.SourceManifestSHA256 = hsum("a7-drifted-source")
			}
		}}
		if _, err := f.run(0, nil); err == nil || !f.mustStatus().Aborted {
			t.Fatalf("setup: expected ABORT")
		}
		drift = false
		p := segPath(f, f.mustSegment())
		ls := readLines(t, p)
		for len(ls) > 0 {
			var e productionrun.Entry
			_ = json.Unmarshal(ls[len(ls)-1], &e)
			if e.Kind != productionrun.KindStop {
				break
			}
			ls = ls[:len(ls)-1]
		}
		writeLines(t, p, ls, true)
		// Same-UID writer also removes every out-of-ledger anchor (latch,
		// reviewed latches, head anchor files): everything under control/.
		ents, _ := os.ReadDir(f.controlDir())
		for _, e := range ents {
			_ = os.RemoveAll(filepath.Join(f.controlDir(), e.Name()))
		}
		acc, obs := acceptedState(t, f)
		note(t, "C2i2", map[bool]string{true: "FINDING-DESIGN", false: "PASS"}[acc],
			"ABORT erasure with all control/ anchors deleted is refused (needs an external head witness)", obs)
	})
	t.Run("C2j_closed_ACCEPTED_INCLUDE_without_any_phase", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		l := syntheticBase(t, f)
		appendT(t, f, l, productionrun.KindClosed, 1, productionrun.ClosedRecord{Outcome: productionrun.OutcomeAccepted,
			OutcomeClass: productionrun.ClassInclude, EpisodeMode: factory.EpisodeModeHealthy, Disposition: "TRAINABLE", Fitness: "INCLUDE"})
		st, _, serr := f.status()
		rows := -1
		if st != nil {
			rows = len(st.Rows)
		}
		result(t, "C2j", "replay refuses ACCEPTED/INCLUDE closure of a slot that never ran (H29)",
			"status_err="+errString(serr)+" pattern_rows="+itoa(rows), errors.Is(serr, productionrun.ErrLedger))
	})
	// Replay state-machine controls (A3-v2 T55/T56/T57, S05 analogues).
	sm := []struct {
		id, name string
		build    func(t *testing.T, f *fx, l *productionrun.Ledger)
	}{
		{"C2k", "duplicate RESUME", func(t *testing.T, f *fx, l *productionrun.Ledger) {
			appendT(t, f, l, productionrun.KindStop, 1, productionrun.StopRecord{Stop: productionrun.NewStop("H27", 1, "EXECUTE", "a7")})
			appendT(t, f, l, productionrun.KindResume, 1, productionrun.ResumeRecord{ResolvedRule: "H27"})
			appendT(t, f, l, productionrun.KindResume, 1, productionrun.ResumeRecord{ResolvedRule: "H27"})
		}},
		{"C2l", "EPISODE_START without SLOT_PLANNED", func(t *testing.T, f *fx, l *productionrun.Ledger) {
			appendT(t, f, l, productionrun.KindSlotSelected, 1, productionrun.SelectedRecord{Regime: "a7"})
			appendT(t, f, l, productionrun.KindStart, 1, productionrun.StartRecord{EpisodeID: "a7"})
		}},
		{"C2m", "phase record of P2 while P1 open", func(t *testing.T, f *fx, l *productionrun.Ledger) {
			appendT(t, f, l, productionrun.KindSlotSelected, 1, productionrun.SelectedRecord{Regime: "a7"})
			appendT(t, f, l, productionrun.KindSlotSelected, 2, productionrun.SelectedRecord{Regime: "a7"})
		}},
		{"C2n", "P2 closed before P1", func(t *testing.T, f *fx, l *productionrun.Ledger) {
			appendT(t, f, l, productionrun.KindClosed, 2, productionrun.ClosedRecord{Outcome: productionrun.OutcomeEmpty})
		}},
		{"C2o", "second PRODUCTION_INIT", func(t *testing.T, f *fx, l *productionrun.Ledger) {
			appendT(t, f, l, productionrun.KindProductionInit, 0, productionrun.InitRecord{CampaignID: "a7"})
		}},
		{"C2p", "epoch sealed twice", func(t *testing.T, f *fx, l *productionrun.Ledger) {
			st := f.mustStatus()
			appendT(t, f, l, productionrun.KindEpochSealed, 0, st.Epochs[1])
		}},
		{"C2q", "RESUME of a rule that is not the open stop", func(t *testing.T, f *fx, l *productionrun.Ledger) {
			appendT(t, f, l, productionrun.KindStop, 1, productionrun.StopRecord{Stop: productionrun.NewStop("H27", 1, "EXECUTE", "a7")})
			appendT(t, f, l, productionrun.KindResume, 1, productionrun.ResumeRecord{ResolvedRule: "H08"})
		}},
		{"C2s", "RESUME after an ABORT stop", func(t *testing.T, f *fx, l *productionrun.Ledger) {
			appendT(t, f, l, productionrun.KindStop, 1, productionrun.StopRecord{Stop: productionrun.NewStop("H22", 1, "PREFLIGHT", "a7")})
			appendT(t, f, l, productionrun.KindResume, 1, productionrun.ResumeRecord{ResolvedRule: "H22"})
		}},
		{"C2t", "slot closed twice", func(t *testing.T, f *fx, l *productionrun.Ledger) {
			appendT(t, f, l, productionrun.KindClosed, 1, productionrun.ClosedRecord{Outcome: productionrun.OutcomeEmpty})
			appendT(t, f, l, productionrun.KindClosed, 1, productionrun.ClosedRecord{Outcome: productionrun.OutcomeEmpty})
		}},
	}
	for _, c := range sm {
		c := c
		t.Run(c.id+"_"+c.name, func(t *testing.T) {
			f := newFx(t, healthyOnly())
			l := syntheticBase(t, f)
			c.build(t, f, l)
			ok, obs := h29Refusal(t, f)
			mustPass(t, c.id, "H29 ("+c.name+")", obs, ok)
		})
	}
	t.Run("C2r_dry_run_ledger_opened_as_LIVE", func(t *testing.T) {
		f := ledgerWithSlots(t, 2)
		_, _, err := productionrun.Status(f.root, productionrun.ModeLive)
		mustPass(t, "C2r", "ErrLedger (mode mismatch)", errString(err), errors.Is(err, productionrun.ErrLedger))
	})
}

func (f *fx) mustSegment() int64 {
	_, l, err := f.status()
	if err != nil {
		f.t.Fatal(err)
	}
	return l.Segment()
}

func appendT(t *testing.T, f *fx, l *productionrun.Ledger, kind string, seq int64, rec any) {
	t.Helper()
	if _, err := l.Append(kind, seq, rec, f.sim.Clock.Now()); err != nil {
		t.Fatalf("append %s: %v", kind, err)
	}
}

// syntheticBase writes, with the exported Ledger API only, a consistent
// production prefix (segment, INIT, AUTHORIZED, a genuinely sealed epoch-1
// schedule) for fx f, exactly as a same-UID writer could.
func syntheticBase(t *testing.T, f *fx) *productionrun.Ledger {
	t.Helper()
	l, err := productionrun.OpenLedger(f.ledgerDir(), productionrun.ModeDryRun)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.OpenSegment(1, f.sim.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	roots := f.sim.Observe(context.Background(), "INIT", "", true).ProtectedRoots
	appendT(t, f, l, productionrun.KindProductionInit, 0, productionrun.InitRecord{CampaignID: f.sealed.Authority.CampaignID,
		AuthoritySHA256: f.sealed.SHA256, SelectorVersion: production.SelectorVersion, Runtime: a7Runtime,
		SealedParametersSHA256: f.params.SHA256, HistoricalLedgerHeadSHA256: f.sealed.Authority.HistoricalRefusals.HistoricalLedgerHeadSHA256,
		ProtectedRoots: roots})
	appendT(t, f, l, productionrun.KindAuthorized, 0, productionrun.AuthorizedRecord{AuthorizationSHA256: f.authSHA, AuthorizedBy: f.auth.AuthorizedBy,
		FirstSequence: 1, EpisodeModes: f.auth.EpisodeModes, FaultFamilies: f.auth.FaultFamilies, SlotPolicy: f.auth.ControlledFaultSlotPolicy,
		QualificationMode: f.auth.QualificationMode})
	lay := production.Layout{Root: f.root}
	sc, sum, err := productionrun.SealEpoch(lay, f.sealed, a7Runtime, f.params, 1, "", a7Judge{families: f.sealed.Authority.FaultFamilies})
	if err != nil {
		t.Fatalf("seal epoch: %v", err)
	}
	empty := 0
	for _, s := range sc.Slots {
		if s.Empty {
			empty++
		}
	}
	appendT(t, f, l, productionrun.KindEpochSealed, 0, productionrun.EpochSealedRecord{Epoch: 1, EpochID: sc.EpochID, SchedulePath: lay.SchedulePath(1),
		ScheduleSHA256: sum, PriorScheduleSHA256: sc.PriorScheduleSHA256, Status: sc.Status, EmptySlots: empty})

	return l
}

// appendFullSlot fabricates a complete legal phase sequence for seq.
func appendFullSlot(t *testing.T, f *fx, l *productionrun.Ledger, seq int64) {
	t.Helper()
	st := f.mustStatus()
	sc, err := productionrun.ReadSchedule(production.Layout{Root: f.root}, 1, st.Epochs[1].ScheduleSHA256)
	if err != nil {
		t.Fatal(err)
	}
	sl, _ := sc.SlotFor(seq)
	appendT(t, f, l, productionrun.KindSlotSelected, seq, productionrun.SelectedRecord{EpochID: sc.EpochID, SlotIndex: sl.SlotIndex,
		EpisodeMode: sl.EpisodeMode, FaultFamily: sl.FaultFamily, CandidateID: sl.CandidateID, EpisodeID: sl.EpisodeID, Seed: sl.Seed,
		Regime: sl.Regime, LoadProfile: sl.LoadProfile, Empty: sl.Empty, Runnable: sl.Runnable()})
	run := filepath.Join(production.Layout{Root: f.root}.EpisodeDir(seq), "run")
	appendT(t, f, l, productionrun.KindPlanned, seq, productionrun.PlannedRecord{RunDir: run, ScenarioID: "a7-fabricated"})
	appendT(t, f, l, productionrun.KindPreflightOK, seq, productionrun.ObservationRecord{Phase: "PREFLIGHT", Worlds: []string{}})
	appendT(t, f, l, productionrun.KindStart, seq, productionrun.StartRecord{EpisodeID: sl.EpisodeID})
	appendT(t, f, l, productionrun.KindEpisodeReturned, seq, productionrun.ReturnedRecord{DurationSeconds: 900})
	appendT(t, f, l, productionrun.KindArchiveVerified, seq, productionrun.ArchiveRecord{ArchiveSHA256: hsum("fab", sl.EpisodeID), Size: 1, Members: 10})
	appendT(t, f, l, productionrun.KindCleanupVerified, seq, productionrun.CleanupRecord{NamespaceGoneSeconds: 30})
	appendT(t, f, l, productionrun.KindAdmission, seq, productionrun.AdmissionRecord{ManifestSHA256: hsum("m", sl.EpisodeID), Disposition: "TRAINABLE", Reasons: []string{}})
	appendT(t, f, l, productionrun.KindTruthRecorded, seq, productionrun.TruthRecord{ExperimentTruthSHA256: hsum("t", sl.EpisodeID)})
	appendT(t, f, l, productionrun.KindDQVerified, seq, productionrun.DQRecord{SidecarSHA256: hsum("s", sl.EpisodeID), Fitness: "INCLUDE"})
	appendT(t, f, l, productionrun.KindPostflightOK, seq, productionrun.ObservationRecord{Phase: "POSTFLIGHT", Worlds: []string{}})
	appendT(t, f, l, productionrun.KindClosed, seq, productionrun.ClosedRecord{Outcome: productionrun.OutcomeAccepted, OutcomeClass: productionrun.ClassInclude,
		EpisodeMode: sl.EpisodeMode, FaultFamily: sl.FaultFamily, Disposition: "TRAINABLE", Fitness: "INCLUDE", SumsSHA256: hsum("sums", sl.EpisodeID)})
}
