//go:build a7d9

package day9adversarial

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/datasetsplit"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotbudget"
)

// firstHealthyD9 runs a HEALTHY-only D9 root once (stopAfter slots) and
// reports the first HEALTHY slot.
func (d *d9fx) healthySeq() int64 { return d.pilotSeq(factory.EpisodeModeHealthy, "") }

func (d *d9fx) obsSlot(o outcome, seq int64) string {
	return o.String() + " | slot P" + itoa(int(seq)) + " closing=" + d.closing(seq) + " kinds=" + strings.Join(d.kinds(seq), ",")
}

// TestA7D9_E3_ExternalDQ: the external DQ + eligibility verdict decides.
func TestA7D9_E3_ExternalDQ(t *testing.T) {
	t.Run("E3.pos_external_ELIGIBLE_is_INCLUDE", func(t *testing.T) {
		d := newD9Fx(t, nil)
		seq := d.healthySeq()
		o := d.outcomeD9(t, 1, nil)
		var r productionrun.ExternalDQRecord
		e, has := d.entry(seq, productionrun.KindExternalDQ)
		if has {
			_ = e.Decode(&r)
		}
		ok := o.err == nil && strings.HasPrefix(d.closing(seq), productionrun.OutcomeAccepted+"/"+productionrun.ClassInclude) && has && r.Verdict.Eligible &&
			contains(d.kinds(seq), productionrun.KindStageSealed)
		mustPass(t, "E3.pos", "STAGE_SEALED + EXTERNAL_DQ_VERDICT eligible -> ACCEPTED/INCLUDE", d.obsSlot(o, seq), ok)
	})
	cases := []struct {
		id, what, want string
		set            func(d *d9fx)
		strictOK       bool
	}{
		{"E3a", "external outputs missing", "X01", func(d *d9fx) { d.inv.mode = "missing" }, true},
		{"E3b", "invoker error", "X01", func(d *d9fx) { d.inv.mode = "error" }, true},
		{"E3c", "pinned tool file modified (tool sha mismatch)", "X02", func(d *d9fx) {
			dir := filepath.Join(d.t.TempDir(), "tools")
			copyDir(d.t, d.d9.DQToolDir, dir)
			name := externaldq.AuthorityV1().FileNames[externaldq.ToolDQ]
			p := filepath.Join(dir, name)
			raw, err := os.ReadFile(p)
			if err != nil {
				d.t.Fatalf("tool %s: %v", p, err)
			}
			_ = os.Chmod(p, 0o600)
			if err := os.WriteFile(p, append(raw, []byte("\n# a7 tampered\n")...), 0o600); err != nil {
				d.t.Fatal(err)
			}
			d.d9.DQToolDir = dir
		}, true},
		{"E3d", "internal TRAINABLE vs external INELIGIBLE", "X03", func(d *d9fx) { d.inv.mode = "ineligible" }, true},
		{"E3e", "internal NOT_TRAINABLE vs external ELIGIBLE", "X03", func(d *d9fx) {
			for i := int64(1); i <= 6; i++ {
				d.sim.Outcomes[i] = productionrun.SimOutcome{Disposition: string(dataset.NotTrainable)}
			}
		}, false},
	}
	for _, c := range cases {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			d := newD9Fx(t, nil)
			seq := d.healthySeq()
			c.set(d)
			o := d.outcomeD9(t, 1, nil)
			notInclude := !strings.Contains(d.closing(seq), "/"+productionrun.ClassInclude+"/")
			ok := o.err != nil && string(o.last.Rule) == c.want && notInclude && contains(d.kinds(seq), productionrun.KindExternalDQ)
			exp := c.want + " recorded (EXTERNAL_DQ_VERDICT), slot never INCLUDE (external decides)"
			if c.strictOK {
				mustPass(t, c.id, exp, d.obsSlot(o, seq), ok)
			} else {
				result(t, c.id, exp, d.obsSlot(o, seq), ok)
			}
		})
	}
	t.Run("E3f_internal_admission_cannot_decide", func(t *testing.T) {
		// Same internal (manifest) TRAINABLE in both roots; only the external
		// verdict differs. The outcome must follow the external verdict.
		a := newD9Fx(t, nil)
		sa := a.healthySeq()
		oa := a.outcomeD9(t, 1, nil)
		b := newD9Fx(t, nil)
		b.inv.mode = "ineligible"
		ob := b.outcomeD9(t, 1, nil)
		var adm productionrun.AdmissionRecord
		if e, ok := b.entry(sa, productionrun.KindAdmission); ok {
			_ = e.Decode(&adm)
		}
		ok := oa.err == nil && strings.Contains(a.closing(sa), productionrun.ClassInclude) && ob.err != nil &&
			!strings.Contains(b.closing(sa), productionrun.ClassInclude) && adm.Disposition == string(dataset.Trainable)
		mustPass(t, "E3f", "identical internal ADMISSION (TRAINABLE): external ELIGIBLE -> INCLUDE, external INELIGIBLE -> not INCLUDE",
			"A: "+a.closing(sa)+" | B: internal="+adm.Disposition+" closing="+b.closing(sa)+" stop="+string(ob.last.Rule), ok)
	})
	t.Run("E3g_E7_split_from_ledger_and_leak_refusal", func(t *testing.T) {
		d := newD9Fx(t, nil)
		if _, err := d.runD9(6, nil); err != nil {
			note(t, "E3g.run", "OBSERVATION", "6 pilot slots", "run ended: "+errString(err))
		}
		var recs []datasetsplit.Record
		ents, _ := os.ReadDir(d.ledgerDir())
		for _, e := range ents {
			fh, err := os.Open(filepath.Join(d.ledgerDir(), e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			r, err := datasetsplit.ReadJSONL(fh, e.Name(), datasetsplit.LedgerSlotPaths)
			fh.Close()
			if err != nil {
				t.Fatalf("ReadJSONL: %v", err)
			}
			recs = append(recs, r...)
		}
		allWorld := len(recs) > 0
		for _, r := range recs {
			allWorld = allWorld && len(r.WorldBundleSHA256) == 64
		}
		pol := datasetsplit.Policy{Seed: "a7", Splits: []datasetsplit.Split{{Name: "train", Fraction: 500}, {Name: "test", Fraction: 500}}}
		m, berr := datasetsplit.Build(recs, pol)
		leaks := datasetsplit.CheckManifest(m)
		mustPass(t, "E3g", "every SLOT_SELECTED carries world_bundle_sha256; the split builds from the ledger with no leak",
			"records="+itoa(len(recs))+" all_world="+btoa(allWorld)+" build_err="+errString(berr)+" leaks="+itoa(len(leaks)), allWorld && berr == nil && len(leaks) == 0)
		// Leak: two episodes of one world in two splits.
		w := hsum("a7-world")
		syn := []datasetsplit.Record{{EpisodeID: "ep-a7-1", WorldBundleSHA256: w}, {EpisodeID: "ep-a7-2", WorldBundleSHA256: w}}
		lk := datasetsplit.CheckAssignment(map[string]string{"ep-a7-1": "train", "ep-a7-2": "test"}, syn)
		found := false
		for _, l := range lk {
			found = found || l.Kind == datasetsplit.LeakGroupInManySplits
		}
		mustPass(t, "E3g.leak", "an assignment putting one world in two splits is refused", "leaks="+itoa(len(lk)), found)
		// A world group with an episode missing its world is refused.
		_, merr := datasetsplit.Build([]datasetsplit.Record{{EpisodeID: "ep-a7-3"}, {EpisodeID: "ep-a7-4", WorldBundleSHA256: w}}, pol)
		mustPass(t, "E3g.nogroup", "an episode without world_bundle_sha256 is refused at Build", "build_err="+errString(merr), merr != nil)
	})
}

// TestA7D9_E5E4_BudgetAndGuard: slotbudget (B01/B02) and guardbridge (B03/B04).
func TestA7D9_E5E4_BudgetAndGuard(t *testing.T) {
	loose := []struct {
		id, what string
		mut      func(b *slotbudget.Budget)
	}{
		{"E5a", "Gate-A bound above the authority's pre-registered value", func(b *slotbudget.Budget) { b.GateAMax = (a7TestOnlyGateAMaxS + 100) * time.Second }},
		{"E5b", "episode bound above the authority's pre-registered value", func(b *slotbudget.Budget) { b.SlotMax = (a7TestOnlySlotMaxS + 100) * time.Second }},
		{"E5c", "epoch cap above the authority's pre-registered value", func(b *slotbudget.Budget) { b.EpochMax = (a7TestOnlyEpochMaxS + 3600) * time.Second }},
		{"E5d", "disk pause floor below the sealed floor", func(b *slotbudget.Budget) { b.Disk.PauseAtBoundaryBytes = 1 << 30 }},
		{"E5i", "inter-slot bound above the authority's pre-registered value", func(b *slotbudget.Budget) { b.InterSlotMax = (a7TestOnlyInterSlotMaxS + 60) * time.Second }},
	}
	for _, c := range loose {
		c := c
		t.Run(c.id+"_looser_budget_"+c.what, func(t *testing.T) {
			d := newD9Fx(t, nil)
			c.mut(&d.d9.Budget)
			o := d.outcomeD9(t, 1, nil)
			mustPass(t, c.id, "refused before any ledger record, 0 runner calls ("+c.what+")",
				o.String()+" ledger_len="+itoa(d.ledgerLen()), o.err != nil && o.runs == 0 && d.ledgerLen() <= 0)
		})
	}
	t.Run("E5e_sealed_bounds_refuse_a_fault_authorization", func(t *testing.T) {
		d := newD9Fx(t, []string{famLat})
		d.d9.Budget = slotbudget.Budget{}
		o := d.outcomeD9(t, 1, nil)
		authorized := false
		if st, _, err := d.status(); err == nil {
			authorized = len(st.Authorizations) > 0
		}
		mustPass(t, "E5e", "ErrAuthorization (B02) under the sealed bounds, nothing AUTHORIZED, 0 runner calls",
			o.String()+" authorized="+btoa(authorized), errors.Is(o.err, productionrun.ErrAuthorization) && !authorized && o.runs == 0)
	})
	advance := func(by time.Duration) func(d *d9fx) {
		return func(d *d9fx) {
			d.Runner = runnerHook{inner: d.Runner, fn: func(production.SlotPlan) { <-d.sim.Clock.After(by) }}
		}
	}
	stops := []struct {
		id, what string
		want     []string
		set      func(d *d9fx)
	}{
		{"E4a", "guard ceiling breach (episode)", []string{"B03"}, func(d *d9fx) {
			d.guard.verdicts[productionrun.GuardStepEpisode] = guardbridge.Verdict{RuleID: guardbridge.RuleCeilingBreach, Outcome: guardbridge.OutcomeAborted}
		}},
		{"E4b", "guard verdict missing (episode)", []string{"B04"}, func(d *d9fx) {
			d.guard.verdicts[productionrun.GuardStepEpisode] = guardbridge.Verdict{RuleID: guardbridge.RuleVerdictMissing}
		}},
		{"E4c", "guard heartbeat lost mid-episode", []string{"B04"}, func(d *d9fx) { d.guard.live = errors.New("a7: guard heartbeat stale") }},
	}
	for _, c := range stops {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			d := newD9Fx(t, nil)
			seq := d.healthySeq()
			c.set(d)
			o := d.outcomeD9(t, 1, nil)
			m := false
			for _, w := range c.want {
				m = m || string(o.last.Rule) == w
			}
			ok := o.err != nil && m && o.runs == 1 && strings.HasPrefix(d.closing(seq), productionrun.OutcomeStopped)
			mustPass(t, c.id, strings.Join(c.want, "|")+", slot consumed (closed STOPPED), no retry", d.obsSlot(o, seq), ok)
		})
	}
	// Sustained overrun across polls (the Sim's own clock with a scripted
	// logical episode length): B01 must fire while the episode runs.
	sustained := func(d *d9fx, slotMax, logical time.Duration) func(*productionrun.Config) {
		d.d9.Budget.SlotMax = slotMax
		for i := int64(1); i <= 6; i++ {
			o := d.sim.Outcomes[i]
			o.LogicalDuration = logical
			d.sim.Outcomes[i] = o
		}
		return func(c *productionrun.Config) { c.After = d.sim.After }
	}
	t.Run("E5f_sustained_overrun_of_the_slot_bound", func(t *testing.T) {
		d := newD9Fx(t, nil)
		seq := d.healthySeq()
		mut := sustained(d, 1800*time.Second, 2400*time.Second)
		o := d.outcomeD9(t, 1, mut)
		ok := o.err != nil && o.last.Rule == "B01" && o.runs == 1 && strings.HasPrefix(d.closing(seq), productionrun.OutcomeStopped)
		mustPass(t, "E5f", "B01 while the episode runs, slot consumed (closed STOPPED)", d.obsSlot(o, seq), ok)
	})
	jumps := []struct {
		id, what string
		by       time.Duration
	}{
		{"E5g1", "slot bound exceeded between two polls (clock jump; runner then returns)", 3600*time.Second + time.Minute},
		{"E5g2", "epoch cap exceeded between two polls (clock jump; runner then returns)", 8*time.Hour + time.Minute},
	}
	for _, c := range jumps {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			d := newD9Fx(t, nil)
			seq := d.healthySeq()
			advance(c.by)(d)
			o := d.outcomeD9(t, 1, nil)
			refused := o.err != nil && (o.last.Rule == "B01" || o.last.Rule == "B02") && !strings.Contains(d.closing(seq), productionrun.ClassInclude)
			result(t, c.id, "B01|B02: a slot whose bound was exceeded is not closed INCLUDE (budget re-checked after the runner returns / before close)",
				d.obsSlot(o, seq), refused)
		})
	}
	t.Run("E4d_guard_breach_in_the_GateA_step", func(t *testing.T) {
		g := runGated(t, func(d *d9fx) {
			d.guard.verdicts[productionrun.GuardStepGateA] = guardbridge.Verdict{RuleID: guardbridge.RuleCeilingBreach, Outcome: guardbridge.OutcomeAborted}
		}, nil)
		ok := g.o.last.Rule == "B03" && g.beforeStart() && strings.HasPrefix(g.d.closing(g.seq), productionrun.OutcomeStopped)
		mustPass(t, "E4d", "B03 after Gate-A, slot consumed, episode never started", g.obs(), ok)
	})
	// Cleanup after a mid-episode budget/guard stop (A5 STOP-CLEANUP-SPEC
	// section 6: a budget stop never skips cleanup verification).
	cleanup := []struct {
		id, what string
		set      func(d *d9fx) func(*productionrun.Config)
	}{
		{"E5h", "B01 sustained slot overrun", func(d *d9fx) func(*productionrun.Config) { return sustained(d, 1800*time.Second, 2400*time.Second) }},
		{"E4e", "B04 guard heartbeat loss", func(d *d9fx) func(*productionrun.Config) {
			d.guard.live = errors.New("a7: guard heartbeat stale")
			return nil
		}},
	}
	for _, c := range cleanup {
		c := c
		t.Run(c.id+"_cleanup_verified_before_close_after_"+c.what, func(t *testing.T) {
			d := newD9Fx(t, nil)
			seq := d.healthySeq()
			mut := c.set(d)
			for i := int64(1); i <= 6; i++ {
				o := d.sim.Outcomes[i]
				o.LeakWorld = true
				d.sim.Outcomes[i] = o
			}
			o := d.outcomeD9(t, 1, mut)
			k := d.kinds(seq)
			verified := contains(k, productionrun.KindCleanupVerified) || o.last.Rule == "H09" || o.last.Rule == "H08"
			worlds := d.sim.Observe(context.Background(), canary.PhasePostflight, "", false).Canary.Worlds
			result(t, c.id, "world teardown verified (CLEANUP_VERIFIED, or H09/H08) before the stopped slot is closed",
				d.obsSlot(o, seq)+" | worlds still present after close="+strings.Join(worlds, ","), verified)
			// Consequence: is the leftover world caught before the next slot
			// starts? (fail-safe H06 at the next preflight)
			d.genuineResume(o.last.Rule)
			d.guard.live = nil
			for i := int64(1); i <= 6; i++ {
				d.sim.Outcomes[i] = productionrun.SimOutcome{}
			}
			before := d.totalRuns()
			o2 := d.outcomeD9(t, 2, nil) // slot 2 is a skipped fault slot; slot 3 is the next HEALTHY preflight
			note(t, c.id+".next", map[bool]string{true: "PASS", false: "FINDING"}[o2.last.Rule == "H06" && d.totalRuns() == before],
				"the next slot's preflight refuses on the leftover world (H06) before any START",
				"next run: "+o2.String()+" new_runner_calls="+itoa(d.totalRuns()-before))
		})
	}
}

// TestA7D9_E6_Custody: per-slot seal (C01) and off-VM read-back (C02).
func TestA7D9_E6_Custody(t *testing.T) {
	t.Run("E6.pos_upload_and_readback_with_separate_private_prefix", func(t *testing.T) {
		d := newD9Fx(t, nil)
		seq := d.healthySeq()
		if _, err := d.runD9(1, nil); err != nil {
			t.Fatalf("first slot: %v", err)
		}
		o := d.outcomeD9(t, 1, nil)
		keys := d.store.keys()
		train := d.d9.UploadPrefix + "/"
		privUnderTrain := false
		nTrain, nPriv := 0, 0
		for _, k := range keys {
			if strings.HasPrefix(k, train) {
				nTrain++
				if strings.Contains(k, "evaluator-private") || strings.Contains(k, "experiment-truth") {
					privUnderTrain = true
				}
			} else {
				nPriv++
			}
		}
		ok := o.err == nil && contains(d.kinds(seq), productionrun.KindUploadVerified) && nTrain > 0 && nPriv > 0 && !privUnderTrain
		mustPass(t, "E6.pos", "UPLOAD_VERIFIED for the closed slot; the evaluator-private tree is never under the training prefix",
			o.String()+" train_objects="+itoa(nTrain)+" other_objects="+itoa(nPriv)+" private_under_train="+btoa(privUnderTrain), ok)
		strPrefix := false
		for _, k := range keys {
			if !strings.HasPrefix(k, train) && strings.HasPrefix(k, d.d9.UploadPrefix) {
				strPrefix = true
			}
		}
		ex := ""
		for _, k := range keys {
			if !strings.HasPrefix(k, train) {
				ex = k
				break
			}
		}
		result(t, "E6.prefix", "no evaluator-private object key starts with the bare training prefix string (A7-P2-F3)",
			"private_key_shares_training_string_prefix="+btoa(strPrefix)+" example_private_key="+ex, !strPrefix)
	})
	tamper := []struct {
		id, what string
		path     func(d *d9fx, seq int64) string
	}{
		{"E6a", "closed slot's episode tree tampered before upload", func(d *d9fx, seq int64) string {
			return production.Layout{Root: d.root}.EpisodeDir(seq)
		}},
		{"E6b", "closed slot's evaluator-private tree tampered before upload", func(d *d9fx, seq int64) string {
			return production.Layout{Root: d.root}.PrivateDir(seq)
		}},
	}
	for _, c := range tamper {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			d := newD9Fx(t, nil)
			seq := d.healthySeq()
			if _, err := d.runD9(1, nil); err != nil {
				t.Fatalf("first slot: %v", err)
			}
			changed := ""
			_ = filepath.Walk(c.path(d, seq), func(p string, info os.FileInfo, err error) error {
				if err != nil || info.IsDir() || changed != "" || info.Name() == "SHA256SUMS" {
					return nil
				}
				_ = os.Chmod(p, 0o600)
				raw, _ := os.ReadFile(p)
				if os.WriteFile(p, append(raw, []byte("a7")...), 0o600) == nil {
					changed = p
				}
				return nil
			})
			before := d.totalRuns()
			o := d.outcomeD9(t, 1, nil)
			ok := o.err != nil && o.last.Rule == "C01" && d.totalRuns() == before && !contains(d.kinds(seq), productionrun.KindUploadVerified)
			mustPass(t, c.id, "C01 at the boundary, nothing uploaded as verified, next slot not run", o.String()+" changed="+filepath.Base(changed), ok)
		})
	}
	reads := []struct {
		id, what string
		set      func(s *a7Store)
	}{
		{"E6c", "read-back returns different bytes", func(s *a7Store) { s.corruptRead = true }},
		{"E6d", "writer acknowledges but stores nothing", func(s *a7Store) { s.dropPut = true }},
	}
	for _, c := range reads {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			d := newD9Fx(t, nil)
			seq := d.healthySeq()
			if _, err := d.runD9(1, nil); err != nil {
				t.Fatalf("first slot: %v", err)
			}
			c.set(d.store)
			before := d.totalRuns()
			o := d.outcomeD9(t, 1, nil)
			ok := o.err != nil && o.last.Rule == "C02" && d.totalRuns() == before && !contains(d.kinds(seq), productionrun.KindUploadVerified)
			mustPass(t, c.id, "C02 PAUSE before the next slot, not UPLOAD_VERIFIED", o.String(), ok)
		})
	}
}

// TestA7D9_Config_FailClosed: every missing or unsafe seam refuses before
// the first ledger record; Z12 at configuration and at the DQ gate.
func TestA7D9_Config_FailClosed(t *testing.T) {
	cases := []struct {
		id, what string
		set      func(d *d9fx)
		cfg      func(c *productionrun.Config)
	}{
		{"K01", "no kube context", func(d *d9fx) { d.d9.KubeContext = "" }, nil},
		{"K02", "no external DQ invoker", func(d *d9fx) { d.d9.ExternalDQ = nil }, nil},
		{"K03", "no interpreter", func(d *d9fx) { d.d9.Python = "" }, nil},
		{"K04", "no tool directory", func(d *d9fx) { d.d9.DQToolDir = "" }, nil},
		{"K05", "PROPOSED (non-authoritative) DQ pins", func(d *d9fx) { d.d9.DQAuthority = externaldq.AuthorityV2Proposed() }, nil},
		{"K06", "no guard source", func(d *d9fx) { d.d9.Guard = nil }, nil},
		{"K07", "no uploader", func(d *d9fx) { d.d9.Uploader = nil }, nil},
		{"K08", "no reader", func(d *d9fx) { d.d9.Reader = nil }, nil},
		{"K09", "no upload prefix", func(d *d9fx) { d.d9.UploadPrefix = "" }, nil},
		{"K10", "uploader and reader share one principal", func(d *d9fx) { d.store.readerName = d.store.writerName }, nil},
		{"K11", "unreviewed quiescence tolerances", func(d *d9fx) {
			d.d9.QuiescenceTolerances = &productionrun.QuiescenceTolerances{PreRegistrationSHA256: hsum("a7")}
		}, nil},
		{"K12", "a D7 sealed-parameters file under D9", nil, func(c *productionrun.Config) { c.Params = &production.SealedParametersFile{} }},
		{"K13", "D7 authority in place of the pilot view", nil, func(c *productionrun.Config) {
			s, _ := production.Load()
			c.Sealed = s
		}},
		{"K14", "Z12: empty novelty reference set", nil, func(c *productionrun.Config) {
			c.Reference = factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty}
		}},
		{"K15", "reference set with a wrong sha", nil, func(c *productionrun.Config) { c.Reference.SHA256 = hsum("a7-wrong") }},
		{"K16", "invalid budget (zero inter-slot bound)", func(d *d9fx) { d.d9.Budget.InterSlotMax = 0; d.d9.Budget.EpochMax = 0 }, nil},
	}
	for _, c := range cases {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			d := newD9Fx(t, nil)
			if c.set != nil {
				c.set(d)
			}
			o := d.outcomeD9(t, 1, c.cfg)
			ok := o.err != nil && o.runs == 0 && d.ledgerLen() <= 0
			mustPass(t, c.id, "refused before the first ledger record, 0 runner calls ("+c.what+")", o.String()+" ledger_len="+itoa(d.ledgerLen()), ok)
		})
	}
	t.Run("K18_embedded_authority_with_UNSET_slot_budget_is_refused", func(t *testing.T) {
		_, embedded := testOnlyPilot(t)
		if embedded.Authority.SlotBudget.Set() {
			note(t, "K18", "N/A", "embedded authority slot_budget UNSET", "embedded slot_budget is "+embedded.Authority.SlotBudget.Status+" (a human pre-registration exists)")
			return
		}
		d := newD9FxWith(t, nil, embedded)
		o := d.outcomeD9(t, 1, nil)
		mentions := o.err != nil && (strings.Contains(o.err.Error(), "slot budget") || strings.Contains(o.err.Error(), "P1-A3-9"))
		mustPass(t, "K18", "embedded authority (slot_budget "+embedded.Authority.SlotBudget.Status+") refused before the first ledger record, 0 runner calls (P1-A3-9)",
			o.String()+" ledger_len="+itoa(d.ledgerLen()), o.err != nil && o.runs == 0 && d.ledgerLen() <= 0 && mentions)
	})
	t.Run("K19_private_prefix_sharing_a_string_prefix_with_the_training_prefix", func(t *testing.T) {
		for _, pp := range []string{"a7-synthetic-offvm-private", "a7-synthetic-offvm/evaluator-private"} {
			d := newD9Fx(t, nil)
			d.d9.EvaluatorPrivatePrefix = pp
			o := d.outcomeD9(t, 1, nil)
			mustPass(t, "K19:"+pp, "refused before the first ledger record (private prefix overlaps the training prefix)",
				o.String()+" ledger_len="+itoa(d.ledgerLen()), o.err != nil && o.runs == 0 && d.ledgerLen() <= 0)
		}
	})
	t.Run("K17_Z12_empty_reference_set_at_the_DQ_gate", func(t *testing.T) {
		d := newD9Fx(t, nil)
		seq := d.healthySeq()
		d.Evidence = evidenceTap{inner: d.sim, sidecar: func(s *factory.DQSidecar) error { s.TopologyReferenceSet = nil; return nil }}
		o := d.outcomeD9(t, 1, nil)
		ok := o.err != nil && o.last.Rule == "H34" && !strings.Contains(d.closing(seq), productionrun.ClassInclude)
		mustPass(t, "K17", "H34 (Z12) when the sidecar's novelty reference set is absent", d.obsSlot(o, seq), ok)
	})
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(out, 0o700)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, raw, 0o600)
	})
	if err != nil {
		t.Fatalf("copy %s: %v", src, err)
	}
}
