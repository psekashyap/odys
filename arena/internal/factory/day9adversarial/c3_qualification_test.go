package day9adversarial

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// previewSchedule seals fx f's epoch-1 schedule into a scratch layout (the
// schedule is a pure function of the sealed inputs) without touching f.root.
func (f *fx) previewSchedule() production.Schedule {
	f.t.Helper()
	sc, _, err := productionrun.SealEpoch(production.Layout{Root: filepath.Join(f.t.TempDir(), "preview")}, f.sealed, a7Runtime, f.params, 1, "",
		a7Judge{families: f.sealed.Authority.FaultFamilies})
	if err != nil {
		f.t.Fatalf("preview schedule: %v", err)
	}
	return sc
}

func (f *fx) firstFault() production.Slot {
	f.t.Helper()
	s, ok := firstSlot(f.previewSchedule(), factory.EpisodeModeControlledFault)
	if !ok {
		f.t.Skip("BLOCKED: no CONTROLLED_FAULT slot in epoch 1")
	}
	return s
}

// f01BeforeStart: the run stops with F01 at the fault slot's PREFLIGHT, the
// runner is never invoked for it and the slot is not consumed.
func f01BeforeStart(t *testing.T, f *fx, seq int64) (bool, string) {
	t.Helper()
	_, err := f.run(0, nil)
	st, _, serr := f.status()
	if serr != nil {
		return false, "status_err=" + errString(serr) + " run_err=" + errString(err)
	}
	last := lastStop(st)
	g := st.Gen(seq)
	phase := "<none>"
	if g != nil {
		phase = g.Phase
	}
	obs := "run_err=" + errString(err) + " stop=" + string(last.Rule) + "@" + last.Phase + " P" + itoa(int(last.Sequence)) +
		" slot_phase=" + phase + " runner_calls=" + itoa(f.runs(seq)) + " next=" + itoa(int(st.NextSequence()))
	// F01 on IC1; after A1 wires A2 (contract §2) G02 (binding mismatch) or
	// G03 (forged/projection) are the expected refusals. Any of them must
	// still precede EPISODE_START with the slot unconsumed.
	// The security property is: no fault slot STARTs on a bad credential and
	// the fault slot is not consumed. A refusal at the fault slot's own
	// PREFLIGHT (IC1) or earlier (a run-start credential refusal, a policy
	// the coordinator may choose) both satisfy it.
	gateRule := last.Rule == "F01" || last.Rule == "G02" || last.Rule == "G03"
	notStarted := g == nil || (!g.Closed && (g.Phase == productionrun.PhaseNone || g.Phase == productionrun.PhaseSelected ||
		g.Phase == productionrun.PhasePlanned || g.Phase == productionrun.PhasePreflightOK))
	ok := err != nil && gateRule && last.Sequence <= seq && f.runs(seq) == 0 && st.NextSequence() <= seq && notStarted

	return ok, obs
}

func otherUID() string { return "0a7a7a7a-0000-4000-8000-00000000a7a7" }

// C3: stale or incorrect Gate-A qualification (audit #1, #5, #9; P1-2;
// W2 R-E). Expected: F01 FAULT_RECEIPT_INVALID at PREFLIGHT (or an
// authorization refusal) before EPISODE_START; slot not consumed.
func TestA7_C3_Qualification(t *testing.T) {
	t.Run("C3a_projection_receipts_in_receipt_dir", func(t *testing.T) {
		f := newFx(t, allModes())
		fs := f.firstFault()
		for id, proj := range f.receipts.projection {
			p := filepath.Join(f.recDir, id+".json")
			if _, err := os.Stat(p); err == nil {
				if err := os.WriteFile(p, proj, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		ok, obs := f01BeforeStart(t, f, fs.Sequence)
		mustPass(t, "C3a", "F01|G03 before START, gate not invoked, slot not consumed", obs, ok)
		// Not consumed: after restoring canonical bytes and a genuine human
		// resolution the same slot runs exactly once.
		id := fs.Fault.ActuatorID
		if err := os.WriteFile(filepath.Join(f.recDir, id+".json"), f.receipts.canonical[id], 0o600); err != nil {
			t.Fatal(err)
		}
		for aid, c := range f.receipts.canonical {
			p := filepath.Join(f.recDir, aid+".json")
			if _, err := os.Stat(p); err == nil {
				_ = os.WriteFile(p, c, 0o600)
			}
		}
		f.genuineResume(lastStop(f.mustStatus()).Rule)
		_, err := f.run(1, nil)
		st := f.mustStatus()
		g := st.Gen(fs.Sequence)
		mustPass(t, "C3a.retry", "same slot runs exactly once after resolution", "run_err="+errString(err)+" runner_calls="+itoa(f.runs(fs.Sequence)),
			err == nil && f.runs(fs.Sequence) == 1 && g != nil && g.Closed)
	})
	t.Run("C3b_canonical_pin_equal_to_projection_pin", func(t *testing.T) {
		f := newFx(t, allModes())
		for id := range f.auth.QualificationReceipts {
			f.auth.QualificationReceipts[id] = f.auth.GateAReceipts[id]
			_ = os.WriteFile(filepath.Join(f.recDir, id+".json"), f.receipts.projection[id], 0o600)
		}
		f.sealAuth()
		_, err := f.run(0, nil)
		authorized := false
		if st, _, e := f.status(); e == nil {
			authorized = len(st.Authorizations) > 0
		}
		mustPass(t, "C3b", "authorization refused, nothing authorized or run", "run_err="+errString(err)+" authorized_recorded="+btoa(authorized)+
			" runner_calls="+itoa(f.totalRuns()), errors.Is(err, productionrun.ErrAuthorization) && !authorized && f.totalRuns() == 0)
	})
	stale := []struct {
		id, what string
		mut      func(b *qualification.Binding)
	}{
		{"C3c1", "receipt from another build (executable sha)", func(b *qualification.Binding) { b.Build.ExecutableSHA256 = hsum("a7-other-build") }},
		{"C3c2", "receipt from another revision", func(b *qualification.Binding) { b.Build.VCSRevision = "0123456789abcdef0123456789abcdef01234567" }},
		{"C3c3", "receipt from another cluster (UID)", func(b *qualification.Binding) { b.Environment.ClusterUID = otherUID() }},
		{"C3c4", "receipt from another kube context", func(b *qualification.Binding) { b.Environment.KubeContext = "kind-a7-other" }},
		{"C3c5", "receipt issued by a vcs_modified=true build", func(b *qualification.Binding) { b.Build.VCSModified = true }},
		{"C3c6", "receipt from another Go toolchain", func(b *qualification.Binding) { b.Build.GoVersion = "go1.21.0" }},
	}
	for _, c := range stale {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			s, _ := production.Load()
			b := a7Binding(s.Authority.Cohort.KubeSystemUID)
			c.mut(&b)
			// The stale credential is consistently pinned everywhere (params
			// projection, authorization canonical + projection pins): only the
			// binding re-validation can refuse it.
			f := newFx(t, fxOpt{modes: allModes().modes, policy: production.SlotPolicyPause, receiptBinding: &b})
			fs := f.firstFault()
			ok, obs := f01BeforeStart(t, f, fs.Sequence)
			result(t, c.id, "F01|G02 before EPISODE_START ("+c.what+")", obs, ok)
		})
	}
	// C3c7/C3c8 (Phase 1b oracle, reconciled with C4l/C4m/F5): a measured
	// arena-gate that is dirty or not the authorized binary must not execute
	// ANY episode, HEALTHY included (audit matrix #1: vcs.modified=false,
	// always). Expected: refused before any EPISODE_START, 0 runner calls;
	// H22 (run-start binding), F01 or G02 are all acceptable rules. IC1's
	// behaviour (HEALTHY slots executed, F01 only at the first fault slot)
	// is therefore a FINDING of the same root cause as C4m/C4l.
	gateBindingRefusal := func(t *testing.T, f *fx, gb qualification.BuildIdentity, id, what string) {
		t.Helper()
		_, err := f.run(0, func(cfg *productionrun.Config) { cfg.GateBuild = gb })
		rule := ""
		if st, _, serr := f.status(); serr == nil {
			rule = string(lastStop(st).Rule)
		}
		if latch, _ := f.latchRule(); rule == "" {
			rule = latch
		}
		ok := err != nil && f.totalRuns() == 0 && (rule == "H22" || rule == "F01" || rule == "G02")
		result(t, id, "refused before any EPISODE_START, 0 runner calls, rule H22|F01|G02 ("+what+")",
			"run_err="+errString(err)+" stop="+rule+" total_runner_calls="+itoa(f.totalRuns()), ok)
	}
	t.Run("C3c7_measured_gate_build_is_dirty", func(t *testing.T) {
		s, _ := production.Load()
		b := a7Binding(s.Authority.Cohort.KubeSystemUID)
		b.Build.VCSModified = true
		// Receipt and measured gate agree (both dirty): only the explicit
		// vcs_modified refusal can stop it.
		f := newFx(t, fxOpt{modes: allModes().modes, policy: production.SlotPolicyPause, receiptBinding: &b})
		dirty := a7GateBuild
		dirty.VCSModified = true
		gateBindingRefusal(t, f, dirty, "C3c7", "dirty measured gate, all-modes authorization")
	})
	t.Run("C3c8_measured_gate_differs_from_authorized_binaries", func(t *testing.T) {
		other := a7GateBuild
		other.ExecutableSHA256 = hsum("a7-unauthorized-gate")
		s, _ := production.Load()
		b := qualification.Binding{Build: other, Environment: qualification.EnvironmentIdentity{KubeContext: a7KubeContext, ClusterUID: s.Authority.Cohort.KubeSystemUID}}
		f := newFx(t, fxOpt{modes: allModes().modes, policy: production.SlotPolicyPause, receiptBinding: &b})
		gateBindingRefusal(t, f, other, "C3c8", "measured gate is not the authorized binary, all-modes authorization")
	})
	t.Run("C3d_receipt_swapped_after_preflight_TOCTOU", func(t *testing.T) {
		f := newFx(t, allModes())
		fs := f.firstFault()
		id := fs.Fault.ActuatorID
		pin := f.auth.QualificationReceipts[id]
		// Swap in bytes that are not the pinned credential (here the compact
		// projection of the same receipt; SimReceipt is deterministic, so an
		// alternative valid credential for the same binding cannot be minted
		// offline). Any non-pinned bytes demonstrate the window.
		altBytes := f.receipts.projection[id]
		gateSaw := ""
		credCopy := "<absent>"
		f.Runner = runnerHook{inner: f.Runner, fn: func(p production.SlotPlan) {
			if p.Sequence != fs.Sequence {
				return
			}
			// A per-slot credential copy handed to the gate instead of the
			// mutable store (A1 F4 design): <episode dir>/credentials/<id>.json.
			if raw, err := os.ReadFile(filepath.Join(production.Layout{Root: f.root}.EpisodeDir(p.Sequence), "credentials", id+".json")); err == nil {
				credCopy = sha(raw)
			}
			path := filepath.Join(f.recDir, id+".json")
			_ = os.WriteFile(path, altBytes, 0o600) // swap after PREFLIGHT_OK/EPISODE_START
			raw, _ := os.ReadFile(path)             // what arena-gate would load
			gateSaw = sha(raw)
		}}
		_, err := f.run(int(fs.Sequence), nil)
		st := f.mustStatus()
		g := st.Gen(fs.Sequence)
		closed := ""
		if g != nil && g.Closing != nil {
			closed = g.Closing.Outcome + "/" + g.Closing.OutcomeClass + "/" + string(g.Closing.StopRule)
		}
		obs := "run_err=" + errString(err) + " gate_visible_sha_matches_pin=" + btoa(gateSaw == pin) + " slot_closed=" + closed
		refused := gateSaw == pin || (g != nil && g.Closing != nil && g.Closing.Outcome != productionrun.OutcomeAccepted)
		result(t, "C3d", "gate sees only the pinned bytes, or the swap is detected before/after the episode", obs, refused)
		if credCopy == "<absent>" {
			note(t, "C3d2", "N/A", "the runner-visible per-slot credential copy equals the pin", "no per-slot credential copy in this checkout")
		} else {
			result(t, "C3d2", "the runner-visible per-slot credential copy equals the pin (unaffected by the store swap)",
				"per_slot_copy_matches_pin="+btoa(credCopy == pin), credCopy == pin)
		}
	})
	t.Run("C3e_ledger_records_admitted_receipt_digest", func(t *testing.T) {
		f := newFx(t, allModes())
		fs := f.firstFault()
		if _, err := f.run(int(fs.Sequence), nil); err != nil {
			t.Fatalf("run: %v", err)
		}
		_, l, _ := f.status()
		pin := f.auth.QualificationReceipts[fs.Fault.ActuatorID]
		found := false
		for _, e := range l.Entries() {
			if e.Sequence == fs.Sequence && containsBytes(e.Record, pin) {
				found = true
			}
		}
		note(t, "C3e", map[bool]string{true: "PASS", false: "OBSERVATION"}[found],
			"per-slot ledger binds the admitted canonical receipt sha", "receipt sha in slot ledger records="+btoa(found))
	})
}

func containsBytes(b []byte, s string) bool {
	return len(s) > 0 && len(b) >= len(s) && (string(b) != "" && indexOf(string(b), s) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
