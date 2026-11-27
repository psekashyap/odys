package productionrun

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/datasetsplit"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

const famLatency = "LATENCY_DEGRADATION"

// assertStop requires the run's last stop to be rule at seq.
func (d *d9Harness) assertStop(err error, rule RuleID, seq int64) Stop {
	d.t.Helper()
	st := d.state()
	s := lastStop(st)
	if !errors.Is(err, ErrStopped) || s.Rule != rule || s.Sequence != seq {
		d.t.Fatalf("stop %v / %+v, want %s at P%06d", err, s, rule, seq)
	}

	return s
}

func (d *d9Harness) closing(seq int64) *ClosedRecord {
	d.t.Helper()
	g := d.state().Gen(seq)
	if g == nil || !g.Closed || g.Closing == nil {
		d.t.Fatalf("P%06d not closed: %+v", seq, g)
	}

	return g.Closing
}

// End to end under the sealed D9 pilot authority (offline): the HEALTHY
// slot runs through custody seal + re-verify, the external DQ decides
// eligibility, the slot is uploaded and read back before the next slot,
// and the fault slot's own Gate-A (NotExecuted, the only qualifier)
// closes it GATE_A_NOT_QUALIFIED (G01): consumed, never run, no retry.
func TestDay9A1P2EndToEndPilotHealthyCustodyExternalDQThenG01(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	healthy, fault := d.slotSeq(factory.EpisodeModeHealthy, ""), d.slotSeq(factory.EpisodeModeControlledFault, famLatency)
	if healthy != 1 || fault != 2 {
		t.Fatalf("pilot template: healthy P%06d fault P%06d", healthy, fault)
	}
	_, err := d.runD9(0, nil)
	s := d.assertStop(err, "G01", fault)
	if s.Class != ClassPause {
		t.Fatalf("G01 class %s", s.Class)
	}
	// HEALTHY: external eligibility decided INCLUDE; custody sealed both trees.
	hc := d.closing(healthy)
	if hc.Outcome != OutcomeAccepted || hc.OutcomeClass != ClassInclude || hc.Disposition != "TRAINABLE" ||
		hc.EpisodeManifestSHA256 == "" || hc.PrivateManifestSHA256 == "" || hc.WorldBundleSHA256 == "" {
		t.Fatalf("healthy closing %+v", hc)
	}
	l := d.layout()
	for dir, sha := range map[string]string{l.EpisodeDir(healthy): hc.EpisodeManifestSHA256, l.PrivateDir(healthy): hc.PrivateManifestSHA256} {
		raw, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
		if err != nil || hx2(raw) != sha {
			t.Fatalf("custody manifest of %s: %v", dir, err)
		}
	}
	ext := d.entries(KindExternalDQ)
	if len(ext) != 1 || ext[0].Sequence != healthy {
		t.Fatalf("external DQ records %d", len(ext))
	}
	var er ExternalDQRecord
	if err := ext[0].Decode(&er); err != nil || !er.Verdict.Eligible || er.Verdict.RuleID != "" || er.VerdictSHA256 != er.Verdict.SHA256() || er.Verdict.DQSHA256 == "" {
		t.Fatalf("external verdict %+v %v", er, err)
	}
	if !d.state().Uploaded[healthy] || len(d.entries(KindUploadVerified)) != 1 {
		t.Fatal("the HEALTHY slot was not uploaded and read back before the next slot")
	}
	// FAULT: Gate-A NOT_QUALIFIED, consumed, never run.
	fc := d.closing(fault)
	if fc.Outcome != OutcomeGateANotQualified || fc.StopRule != "G01" || d.sim.Runs[fault] != 0 || fc.EpisodeManifestSHA256 == "" {
		t.Fatalf("fault closing %+v runs=%d", fc, d.sim.Runs[fault])
	}
	g := d.state().Gen(fault)
	if !g.GateAStarted || g.GateA == nil || g.GateA.RuleID != "G01" || len(g.GateA.Reasons) == 0 {
		t.Fatalf("Gate-A verdict not ledgered in full: %+v", g.GateA)
	}
	// E7: the ledger alone yields the world-group split records.
	seg, err := os.Open(SegmentPath(filepath.Join(d.root, "ledger"), 1))
	if err != nil {
		t.Fatal(err)
	}
	defer seg.Close()
	recs, err := datasetsplit.ReadJSONL(seg, "ledger", datasetsplit.LedgerSlotPaths)
	if err != nil || len(recs) != 2 || recs[0].WorldBundleSHA256 == "" {
		t.Fatalf("world-group split records from the ledger: %v %+v", err, recs)
	}
	// No retry: running again stops at the open G01 and never re-runs P2.
	if _, err := d.runD9(0, nil); !errors.Is(err, ErrStopped) || d.sim.Runs[fault] != 0 {
		t.Fatalf("rerun after G01: %v", err)
	}
}

// P1-A3-9: the embedded pilot authority's slot budget is
// UNSET_PENDING_HUMAN_PREREGISTRATION: no D9 run starts (refused before the
// first ledger record). E5: a pre-registered budget whose worst case for the
// authorized slots exceeds the epoch cap is refused at authorization (B02).
func TestDay9A1P3PilotRefusesWhileTheBudgetIsUnsetOrTooLoose(t *testing.T) {
	t.Run("unset", func(t *testing.T) {
		d := newD9Harness(t, []string{famLatency})
		real, err := production.LoadPilot()
		if err != nil {
			t.Fatal(err)
		}
		if real.Authority.SlotBudget.Set() {
			t.Fatal("fixture: the embedded authority now carries a budget; update this test")
		}
		d.d9.Pilot = real
		d.s = PilotView(real)
		d.sim = NewSim(d.s, testRuntime, testCanary)
		d.sim.Pilot = &real.Authority
		d.auth.ProductionAuthoritySHA256 = real.SHA256
		d.raw, _ = json.Marshal(d.auth)
		d.sha = hx2(d.raw)
		_, err = d.runD9(0, nil)
		if !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "P1-A3-9") || !strings.Contains(err.Error(), production.SlotBudgetUnset) {
			t.Fatalf("UNSET budget ran: %v", err)
		}
		if _, err := os.Stat(filepath.Join(d.root, "ledger")); !os.IsNotExist(err) {
			t.Fatal("an UNSET-budget pilot wrote the ledger")
		}
	})
	t.Run("worst-case-above-the-cap", func(t *testing.T) {
		d := newD9Harness(t, []string{famLatency})
		loose := preregisteredPilot(t, 4200, 6000, 600, 28800) // 3 HEALTHY + 1 gated = 31800 s worst case
		d.d9.Pilot, d.s = loose, PilotView(loose)
		d.sim = NewSim(d.s, testRuntime, testCanary)
		d.sim.Pilot = &loose.Authority
		d.auth.ProductionAuthoritySHA256 = loose.SHA256
		d.raw, _ = json.Marshal(d.auth)
		d.sha = hx2(d.raw)
		_, err := d.runD9(0, nil)
		if !errors.Is(err, ErrAuthorization) || !strings.Contains(err.Error(), "B02") {
			t.Fatalf("over-cap pilot authorized: %v", err)
		}
		if st := d.state(); len(st.Authorizations) != 0 || totalRuns(d.harness) != 0 {
			t.Fatal("refused authorization was recorded or ran")
		}
	})
}

// Every D9 seam is required; a missing or unsafe one refuses before any
// ledger record (E6 uploader precondition, Z12 reference set, budget
// tighter-only, guard, external DQ).
func TestDay9A1P2MissingSeamsFailClosed(t *testing.T) {
	for name, mutate := range map[string]func(*d9Harness, *Config){
		"no-uploader":    func(d *d9Harness, _ *Config) { d.d9.Uploader = nil },
		"same-principal": func(d *d9Harness, _ *Config) { d.d9.Reader = sameReader{memReader{d.store}} },
		"no-guard":       func(d *d9Harness, _ *Config) { d.d9.Guard = nil },
		"no-external-dq": func(d *d9Harness, _ *Config) { d.d9.ExternalDQ = nil },
		"proposed-dq":    func(d *d9Harness, _ *Config) { d.d9.DQAuthority = externaldq.AuthorityV2Proposed() },
		"empty-reference": func(_ *d9Harness, c *Config) {
			c.Reference = factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty}
		},
		"looser-budget": func(d *d9Harness, c *Config) {
			b, err := sealedBudget(d.pilot.Authority, d.s.Authority.Controller.Disk)
			if err != nil {
				panic(err)
			}
			b.EpochMax += time.Hour
			d.d9.Budget = b
		},
		"no-kube-context": func(d *d9Harness, _ *Config) { d.d9.KubeContext = "" },
		"private-prefix-extends-training": func(d *d9Harness, _ *Config) {
			d.d9.EvaluatorPrivatePrefix = d.d9.UploadPrefix + "-evaluator-private"
		},
		"default-private-prefix-overlaps": func(d *d9Harness, _ *Config) {
			d.d9.EvaluatorPrivatePrefix, d.d9.UploadPrefix = "", "evaluator-private"
		},
		"tolerances-unused": func(d *d9Harness, _ *Config) { d.d9.QuiescenceTolerances = &QuiescenceTolerances{} },
	} {
		t.Run(name, func(t *testing.T) {
			d := newD9Harness(t, []string{famLatency})
			_, err := d.run(0, d.cfg(func(c *Config) { mutate(d, c) }))
			if !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "D9 configuration refused") {
				t.Fatalf("%s accepted: %v", name, err)
			}
			if _, err := os.Stat(filepath.Join(d.root, "ledger")); !os.IsNotExist(err) {
				t.Fatal("a refused D9 configuration wrote the ledger")
			}
		})
	}
}

type sameReader struct{ memReader }

func (sameReader) Principal() string { return "a1-synthetic-writer" }

// E2: G02 (preflight) refuses before any Gate-A world, slot not consumed;
// G03 (stage seal broken) closes the slot STOPPED, consumed.
func TestDay9A1P2GateABindingAndForgery(t *testing.T) {
	t.Run("G02-preflight", func(t *testing.T) {
		d := newD9Harness(t, []string{famLatency})
		d.d9.GateAPolicy = slotgatea.Policy{MaxAge: 2 * time.Hour, MaxFutureSkew: time.Hour}
		_, err := d.runD9(0, nil)
		s := d.assertStop(err, "G02", 2)
		g := d.state().Gen(2)
		if s.Phase != "GATE_A_PREFLIGHT" || g.Consumed() || g.Closed || g.Phase != PhaseSelected || len(d.entries(KindGateAStarted)) != 0 {
			t.Fatalf("G02 consumed the slot: %+v %+v", s, g)
		}
	})
	t.Run("G03-forged-stage", func(t *testing.T) {
		d := newD9Harness(t, []string{famLatency})
		d.d9.GateA = &stageQualifier{clock: d.sim.Clock, corrupt: true}
		_, err := d.runD9(0, nil)
		s := d.assertStop(err, "G03", 2)
		if c := d.closing(2); s.Class != ClassAbort || c.Outcome != OutcomeStopped || c.StopRule != "G03" || d.sim.Runs[2] != 0 {
			t.Fatalf("G03: %+v %+v", s, c)
		}
	})
	t.Run("crash-after-GATE_A_STARTED-is-H30-never-rerun", func(t *testing.T) {
		d := newD9Harness(t, []string{famLatency})
		if _, err := d.runD9(0, func(c *Config) { c.CrashAfter, c.CrashAfterSequence = KindGateAStarted, 2 }); !errors.Is(err, errCrash) {
			t.Fatalf("no crash: %v", err)
		}
		d.humanResolve("")
		_, err := d.runD9(0, nil)
		d.assertStop(err, "H30", 2)
		if c := d.closing(2); c.Outcome != OutcomeInterrupted || d.sim.Runs[2] != 0 {
			t.Fatalf("crashed Gate-A slot: %+v", c)
		}
	})
}

// Q01: an admitted gated episode runs with exactly the admitted credential
// and is closed REVIEW_CONTINUE (never INCLUDE); the production stops Q01.
func TestDay9A1P2AdmittedGatedEpisodeIsQ01Review(t *testing.T) {
	d := newD9Harness(t, []string{famLatency})
	q := &stageQualifier{clock: d.sim.Clock}
	d.d9.GateA = q
	_, err := d.runD9(0, nil)
	s := d.assertStop(err, "Q01", 2)
	c := d.closing(2)
	if s.Class != ClassReview || c.Outcome != OutcomeAccepted || c.OutcomeClass != ClassReviewContinue || d.sim.Runs[2] != 1 || q.calls != 1 {
		t.Fatalf("Q01: %+v closing %+v runs=%d calls=%d", s, c, d.sim.Runs[2], q.calls)
	}
	g := d.state().Gen(2)
	if g.GateA == nil || g.GateA.RuleID != "" || g.Quiescence == nil || g.Quiescence.Established {
		t.Fatalf("gate-A/quiescence records %+v %+v", g.GateA, g.Quiescence)
	}
	handed, err := os.ReadFile(filepath.Join(CredentialDir(g.Planned.RunDir), "F-SERVICE-LATENCY.json"))
	if err != nil || hx2(handed) != g.GateA.QualificationReceiptSHA256 {
		t.Fatalf("the gate was not handed the admitted qualification receipt: %v", err)
	}
}

// E5: B01 (Gate-A over its bound) and B02 (epoch cap) close the gated slot
// STOPPED, consumed, never retried.
func TestDay9A1P2BudgetStops(t *testing.T) {
	for rule, advance := range map[RuleID]time.Duration{"B01": 3001 * time.Second, "B02": 8*time.Hour + time.Second} {
		t.Run(string(rule), func(t *testing.T) {
			d := newD9Harness(t, []string{famLatency})
			d.d9.GateA = &stageQualifier{clock: d.sim.Clock, advance: advance}
			_, err := d.runD9(0, nil)
			d.assertStop(err, rule, 2)
			if c := d.closing(2); c.Outcome != OutcomeStopped || c.StopRule != rule || d.sim.Runs[2] != 0 {
				t.Fatalf("%s closing %+v", rule, c)
			}
		})
	}
}

// E4: a guard breach (B03) or a missing verdict / lost heartbeat (B04)
// stops the HEALTHY episode; the slot is consumed (closed STOPPED).
func TestDay9A1P2GuardStops(t *testing.T) {
	t.Run("B03-breach", func(t *testing.T) {
		d := newD9Harness(t, nil)
		d.guard.verdicts[GuardStepEpisode] = guardbridge.Verdict{RuleID: "B03", Outcome: "ABORTED"}
		_, err := d.runD9(0, nil)
		d.assertStop(err, "B03", 1)
		if c := d.closing(1); c.Outcome != OutcomeStopped || c.StopRule != "B03" {
			t.Fatalf("B03 closing %+v", c)
		}
	})
	t.Run("B04-verdict-missing", func(t *testing.T) {
		d := newD9Harness(t, nil)
		d.guard.verdicts[GuardStepEpisode] = guardbridge.Verdict{RuleID: "B04"}
		_, err := d.runD9(0, nil)
		d.assertStop(err, "B04", 1)
	})
	t.Run("B04-heartbeat-lost", func(t *testing.T) {
		d := newD9Harness(t, nil)
		d.guard.live = errors.New("synthetic: guard process gone")
		_, err := d.runD9(0, nil)
		s := d.assertStop(err, "B04", 1)
		if s.Phase != "EPISODE_RUNNING" {
			t.Fatalf("heartbeat stop phase %s", s.Phase)
		}
	})
}

// E3: X01 (verdict missing, REVIEW), X02 (tool identity, ABORT), X03
// (internal TRAINABLE vs external INELIGIBLE, REVIEW, external wins). The
// internal ADMISSION_RECORDED never decides.
func TestDay9A1P2ExternalDQRules(t *testing.T) {
	t.Run("X01-missing", func(t *testing.T) {
		d := newD9Harness(t, nil)
		d.invoker.mode = "missing"
		_, err := d.runD9(0, nil)
		s := d.assertStop(err, "X01", 1)
		if s.Class != ClassReview || d.closing(1).StopRule != "X01" {
			t.Fatalf("X01 %+v", s)
		}
	})
	t.Run("X02-tool-identity", func(t *testing.T) {
		d := newD9Harness(t, nil)
		fake := t.TempDir()
		for _, n := range externaldq.AuthorityV1().FileNames {
			if err := os.WriteFile(filepath.Join(fake, n), []byte("not the pinned tool"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		d.d9.DQToolDir = fake
		_, err := d.runD9(0, nil)
		if s := d.assertStop(err, "X02", 1); s.Class != ClassAbort {
			t.Fatalf("X02 class %s", s.Class)
		}
	})
	t.Run("X03-disagreement", func(t *testing.T) {
		d := newD9Harness(t, nil)
		d.invoker.mode = "ineligible"
		_, err := d.runD9(0, nil)
		s := d.assertStop(err, "X03", 1)
		g := d.state().Gen(1)
		if s.Class != ClassReview || g.Admission == nil || g.Admission.Disposition != "TRAINABLE" || g.ExternalDQ == nil || g.ExternalDQ.Verdict.Eligible {
			t.Fatalf("X03: %+v admission %+v external %+v", s, g.Admission, g.ExternalDQ)
		}
	})
}

// E6: C01 (the stage cannot be sealed or re-verified: a symlink in the
// evidence) and C02 (off-VM upload fails before the next slot).
func TestDay9A1P2CustodyStops(t *testing.T) {
	t.Run("C01-seal", func(t *testing.T) {
		d := newD9Harness(t, nil)
		runDir := filepath.Join(d.layout().EpisodeDir(1), "run")
		d.sim.Outcomes[1] = SimOutcome{OnRun: func() { _ = os.Symlink("/etc/hostname", filepath.Join(runDir, "planted-link")) }}
		_, err := d.runD9(0, nil)
		d.assertStop(err, "C01", 1)
		if c := d.closing(1); c.Outcome != OutcomeStopped || c.StopRule != "C01" {
			t.Fatalf("C01 closing %+v", c)
		}
	})
	t.Run("C02-upload", func(t *testing.T) {
		d := newD9Harness(t, nil)
		d.store.failKey = production.ProductionID(1)
		_, err := d.runD9(0, nil)
		d.assertStop(err, "C02", 2)
		if c := d.closing(1); c.Outcome != OutcomeAccepted || d.state().Uploaded[1] || d.state().Gen(2) != nil {
			t.Fatalf("C02: P1 %+v uploaded=%t, P2 selected=%t", c, d.state().Uploaded[1], d.state().Gen(2) != nil)
		}
	})
}

// Z12 at the DQ gate: under D9 a sidecar whose novelty reference set is
// absent or EMPTY is H34 (D7 keeps its behaviour).
func TestDay9A1P2ReferenceSetRequiredAtTheDQGate(t *testing.T) {
	base := dqBase(t)
	in := base()
	if _, stops := EvaluateDQ(in); len(stops) != 0 {
		t.Fatalf("D7 control stopped: %v", stops)
	}
	in.RequireReferenceSet = true
	_, stops := EvaluateDQ(in)
	if len(stops) == 0 || stops[0].Rule != "H34" {
		t.Fatalf("EMPTY reference set under D9: %v", stops)
	}
	in.Sidecar.TopologyReferenceSet = nil
	if _, stops := EvaluateDQ(in); len(stops) == 0 || stops[0].Rule != "H34" {
		t.Fatalf("absent reference set under D9: %v", stops)
	}
}
