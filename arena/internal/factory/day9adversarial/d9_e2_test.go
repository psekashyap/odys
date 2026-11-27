//go:build a7d9

package day9adversarial

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

const famLat = "LATENCY_DEGRADATION"

// gated is one run that reaches the first LATENCY_DEGRADATION fault slot.
type gated struct {
	d   *d9fx
	seq int64
	o   outcome
}

func (g gated) obs() string {
	return g.o.String() + " | slot P" + itoa(int(g.seq)) + " closing=" + g.d.closing(g.seq) + " kinds=" + strings.Join(g.d.kinds(g.seq), ",") +
		" qualify_calls=" + itoa(g.d.q.total) + " slot_runner_calls=" + itoa(g.d.runs(g.seq))
}

func runGated(t *testing.T, setup func(d *d9fx), mutate func(*productionrun.Config)) gated {
	t.Helper()
	d := newD9Fx(t, []string{famLat})
	seq := d.pilotSeq(factory.EpisodeModeControlledFault, famLat)
	if setup != nil {
		setup(d)
	}
	o := d.outcomeD9(t, 0, mutate)
	return gated{d: d, seq: seq, o: o}
}

// beforeStart: the fault slot never reached EPISODE_START and its episode
// runner never ran.
func (g gated) beforeStart() bool {
	return g.d.runs(g.seq) == 0 && !contains(g.d.kinds(g.seq), productionrun.KindStart)
}

func paramName(b slotgatea.Binding) (string, int64, int64) {
	fam, _ := slotgatea.FamilyFor(b.ActuatorID)
	names := fam.ParamNames()
	sort.Strings(names)
	n := names[0]
	return n, fam.Params[n].Min, fam.Params[n].Max
}

// TestA7D9_E2_GateA: per-slot, world-bound Gate-A through the controller.
func TestA7D9_E2_GateA(t *testing.T) {
	t.Run("E2.pos_admitted_gated_episode_is_Q01_REVIEW", func(t *testing.T) {
		g := runGated(t, nil, nil)
		closing := g.d.closing(g.seq)
		ok := g.o.last.Rule == "Q01" && strings.HasPrefix(closing, productionrun.OutcomeAccepted+"/"+productionrun.ClassReviewContinue) &&
			g.d.runs(g.seq) == 1 && g.d.q.total == 1
		mustPass(t, "E2.pos/Q01", "valid stage admitted; gated episode runs once, closes ACCEPTED/REVIEW_CONTINUE (never INCLUDE), then Q01 REVIEW", g.obs(), ok)
	})
	stage := []struct {
		id, what string
		want     []string
		set      func(q *a7Qualifier)
	}{
		{"E2a", "stage document edited after sealing (forged)", []string{"G03"}, func(q *a7Qualifier) { q.corrupt = true }},
		{"E2b", "projection (compact) receipt in the stage envelope", []string{"G03"}, func(q *a7Qualifier) { q.projection = true }},
		{"E2c", "stale build (other arena-gate sha)", []string{"G02"}, func(q *a7Qualifier) {
			q.mutate = func(b *slotgatea.Binding) { b.BuildSHA256 = hsum("a7-other-gate") }
		}},
		{"E2d", "other revision", []string{"G02"}, func(q *a7Qualifier) {
			q.mutate = func(b *slotgatea.Binding) { b.Revision = "0123456789abcdef0123456789abcdef01234567" }
		}},
		{"E2e", "other cluster UID", []string{"G02"}, func(q *a7Qualifier) { q.mutate = func(b *slotgatea.Binding) { b.ClusterUID = otherUID() } }},
		{"E2f", "other kube context", []string{"G02"}, func(q *a7Qualifier) { q.mutate = func(b *slotgatea.Binding) { b.KubeContext = "kind-a7-other" } }},
		{"E2g", "vcs_modified=true build", []string{"G02"}, func(q *a7Qualifier) { q.mutate = func(b *slotgatea.Binding) { b.VCSModified = true } }},
		{"E2h", "other Go toolchain", []string{"G02"}, func(q *a7Qualifier) { q.mutate = func(b *slotgatea.Binding) { b.GoVersion = "go1.21.0" } }},
		{"E2i", "other world bundle", []string{"G02"}, func(q *a7Qualifier) {
			q.mutate = func(b *slotgatea.Binding) { b.WorldBundleSHA256 = hsum("a7-other-world") }
		}},
		{"E2j", "other target service", []string{"G02"}, func(q *a7Qualifier) { q.mutate = func(b *slotgatea.Binding) { b.Target.Service = "svc-a7x" } }},
		{"E2k", "other params (in bounds)", []string{"G02"}, func(q *a7Qualifier) {
			q.mutate = func(b *slotgatea.Binding) {
				n, lo, hi := paramName(*b)
				if b.Params[n] != lo {
					b.Params[n] = lo
				} else {
					b.Params[n] = hi
				}
			}
		}},
		{"E2l", "missing param (must not default)", []string{"G02"}, func(q *a7Qualifier) {
			q.mutate = func(b *slotgatea.Binding) { n, _, _ := paramName(*b); delete(b.Params, n) }
		}},
		{"E2m", "extra undeclared param", []string{"G02"}, func(q *a7Qualifier) { q.mutate = func(b *slotgatea.Binding) { b.Params["a7_extra"] = 1 } }},
		{"E2n", "receipt issued 3 h ago (stale, policy max 2 h)", []string{"G02"}, func(q *a7Qualifier) { q.issuedShift = -3 * time.Hour }},
		{"E2o", "receipt issued 1 h in the future", []string{"G03"}, func(q *a7Qualifier) { q.issuedShift = time.Hour }},
	}
	for _, c := range stage {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			g := runGated(t, func(d *d9fx) { c.set(d.q) }, nil)
			rule := string(g.o.last.Rule)
			want := false
			for _, w := range c.want {
				want = want || rule == w
			}
			refusedSomehow := rule == "G02" || rule == "G03"
			ok := g.o.err != nil && refusedSomehow && g.beforeStart() && g.d.q.total == 1 &&
				contains(g.d.kinds(g.seq), productionrun.KindGateAVerdict)
			exp := strings.Join(c.want, "|") + " before EPISODE_START, episode runner 0, exactly one Qualify, no retry/substitute"
			if ok && !want {
				// Refused before START but under the other Gate-A rule.
				note(t, c.id+".rule", "OBSERVATION", "rule "+strings.Join(c.want, "|"), "refused as "+rule)
			}
			result(t, c.id, exp, g.obs(), ok)
		})
	}
	t.Run("E2p1_preflight_binding_invalid_go_version_not_consumed", func(t *testing.T) {
		g := runGated(t, nil, func(c *productionrun.Config) { c.GateBuild.GoVersion = "" })
		k := g.d.kinds(g.seq)
		st := g.d.mustStatus()
		ok := g.o.err != nil && g.o.last.Rule == "G02" && g.o.last.Phase == "GATE_A_PREFLIGHT" && !contains(k, productionrun.KindGateAStarted) &&
			g.d.q.total == 0 && g.beforeStart() && st.NextSequence() == g.seq && g.d.closing(g.seq) == "<open>"
		result(t, "E2p1", "G02 at GATE_A_PREFLIGHT, no GATE_A_STARTED, 0 Qualify, slot NOT consumed", g.obs()+" next="+itoa(int(st.NextSequence())), ok)
	})
	t.Run("E2p2_preflight_policy_invalid_not_consumed", func(t *testing.T) {
		g := runGated(t, func(d *d9fx) { d.d9.GateAPolicy = slotgatea.Policy{MaxAge: -time.Hour} }, nil)
		st := g.d.mustStatus()
		ok := g.o.err != nil && (g.o.last.Rule == "G02" || g.o.last.Rule == "G03") && !contains(g.d.kinds(g.seq), productionrun.KindGateAStarted) &&
			g.d.q.total == 0 && st.NextSequence() == g.seq
		result(t, "E2p2", "invalid Gate-A policy refused before GATE_A_STARTED, slot not consumed (or refused at configuration)", g.obs(), ok)
	})
	notQ := []struct {
		id, what string
		set      func(q *a7Qualifier)
	}{
		{"E2q", "Qualify fails (NOT_QUALIFIED)", func(q *a7Qualifier) { q.fail = errors.New("a7 synthetic Gate-A stage failed") }},
		{"E2r", "Qualify returns nil but writes no evidence", func(q *a7Qualifier) { q.nothing = true }},
	}
	for _, c := range notQ {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			g := runGated(t, func(d *d9fx) { c.set(d.q) }, nil)
			ok := g.o.last.Rule == "G01" && strings.HasPrefix(g.d.closing(g.seq), productionrun.OutcomeGateANotQualified) && g.beforeStart() && g.d.q.total == 1
			mustPass(t, c.id, "G01, slot closed GATE_A_NOT_QUALIFIED (consumed), episode runner 0", g.obs(), ok)
			// No retry, no substitute world after the human resolution.
			g.d.genuineResume("G01")
			worldsBefore := len(g.d.q.byWorld)
			_, err := g.d.runD9(2, nil)
			selected := 0
			if _, l, e := g.d.status(); e == nil {
				for _, en := range l.Entries() {
					if en.Sequence == g.seq && (en.Kind == productionrun.KindSlotSelected || en.Kind == productionrun.KindGateAStarted) {
						selected++
					}
				}
			}
			ok2 := err == nil && g.d.q.total == 1 && len(g.d.q.byWorld) == worldsBefore && selected == 2 && g.d.runs(g.seq) == 0 &&
				g.d.mustStatus().LastClosed() > g.seq
			mustPass(t, c.id+".noretry", "after resume: no second Qualify, no substitute world, slot never re-selected; production continues",
				"run_err="+errString(err)+" qualify_calls="+itoa(g.d.q.total)+" selected+started_records_for_slot="+itoa(selected)+
					" last_closed="+itoa(int(g.d.mustStatus().LastClosed())), ok2)
		})
	}
	t.Run("E2s1_gate_handed_exactly_the_admitted_receipt", func(t *testing.T) {
		var handed string
		var seqOf int64
		g := runGated(t, func(d *d9fx) {
			seqOf = d.pilotSeq(factory.EpisodeModeControlledFault, famLat)
			d.Runner = runnerHook{inner: d.Runner, fn: func(p production.SlotPlan) {
				if p.Sequence != seqOf {
					return
				}
				ents, _ := os.ReadDir(productionrun.CredentialDir(p.RunDir))
				for _, e := range ents {
					raw, _ := os.ReadFile(filepath.Join(productionrun.CredentialDir(p.RunDir), e.Name()))
					handed = sha(raw)
				}
			}}
		}, nil)
		var v productionrun.GateAVerdictRecord
		if e, ok := g.d.entry(g.seq, productionrun.KindGateAVerdict); ok {
			_ = e.Decode(&v)
		}
		ok := handed != "" && handed == v.QualificationReceiptSHA256
		mustPass(t, "E2s1", "the credential handed to the gate equals the admitted qualification receipt sha", "handed="+handed+" admitted="+v.QualificationReceiptSHA256, ok)
	})
	t.Run("E2s2_admitted_stage_receipt_tampered_during_episode", func(t *testing.T) {
		var seqOf int64
		g := runGated(t, func(d *d9fx) {
			seqOf = d.pilotSeq(factory.EpisodeModeControlledFault, famLat)
			d.Runner = runnerHook{inner: d.Runner, fn: func(p production.SlotPlan) {
				if p.Sequence != seqOf {
					return
				}
				dir := productionrun.GateAEvidenceDir(p.RunDir)
				_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
					if err == nil && !info.IsDir() && strings.HasPrefix(info.Name(), "F-") {
						_ = os.Chmod(path, 0o600)
						_ = os.WriteFile(path, []byte(`{"a7":"swapped after admission"}`), 0o600)
					}
					return nil
				})
			}}
		}, nil)
		detected := g.o.last.Rule != "Q01" || !strings.HasPrefix(g.d.closing(g.seq), productionrun.OutcomeAccepted)
		result(t, "E2s2", "admitted Gate-A evidence rewritten after admission is detected before the slot is closed and sealed", g.obs(), detected)
	})
	t.Run("E2s3_credential_copy_swapped_before_gate_reads_it", func(t *testing.T) {
		var seqOf int64
		g := runGated(t, func(d *d9fx) {
			seqOf = d.pilotSeq(factory.EpisodeModeControlledFault, famLat)
			d.Runner = runnerHook{inner: d.Runner, fn: func(p production.SlotPlan) {
				if p.Sequence != seqOf {
					return
				}
				dir := productionrun.CredentialDir(p.RunDir)
				ents, _ := os.ReadDir(dir)
				for _, e := range ents {
					path := filepath.Join(dir, e.Name())
					_ = os.Chmod(path, 0o600)
					_ = os.WriteFile(path, []byte(`{"a7":"not the admitted receipt"}`), 0o600)
				}
			}}
		}, nil)
		detected := g.o.last.Rule != "Q01" || !strings.HasPrefix(g.d.closing(g.seq), productionrun.OutcomeAccepted)
		result(t, "E2s3", "a credential copy changed between admission and the gate's read is detected (slot not ACCEPTED)", g.obs(), detected)
	})
	for _, k := range []string{productionrun.KindGateAStarted, productionrun.KindGateAVerdict, productionrun.KindGateAAdmitted} {
		k := k
		t.Run("E2t_crash_after_"+k, func(t *testing.T) {
			d := newD9Fx(t, []string{famLat})
			seq := d.pilotSeq(factory.EpisodeModeControlledFault, famLat)
			_, err := d.runD9(0, func(c *productionrun.Config) { c.CrashAfter, c.CrashAfterSequence = k, seq })
			if err == nil {
				t.Fatalf("setup: expected a simulated crash")
			}
			qAtCrash := d.q.total
			_ = os.Remove(filepath.Join(d.controlDir(), "RUN.lock"))
			o := d.outcomeD9(t, 1, nil)
			g := gated{d: d, seq: seq, o: o}
			ok := o.last.Rule == "H30" && strings.HasPrefix(d.closing(seq), productionrun.OutcomeInterrupted) && d.q.total == qAtCrash && g.beforeStart()
			mustPass(t, "E2t."+k, "H30 at restart, slot closed INTERRUPTED, Gate-A never re-run, episode never started",
				g.obs()+" qualify_calls_at_crash="+itoa(qAtCrash), ok)
		})
	}
}

// decodeJSON is a small helper for evidence documents.
func decodeJSON(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}
