package qualsup_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/qualsup"
)

type capture struct {
	inner *d9live.StageRunner
	plan  production.SlotPlan
}

func (c *capture) Run(ctx context.Context, p production.SlotPlan) error {
	c.plan = p

	return c.inner.Run(ctx, p)
}

// pilotRoot runs the d9live pilot end to end offline (the d9live e2e
// harness: every seam the d9live implementation, SYNTHETIC stand-ins for
// runner.py/guard/arena-gate/DQ tools/custody) and returns its real root.
func pilotRoot(t *testing.T, mutate func(*d9livetest.Runner)) string {
	t.Helper()
	f := d9livetest.New(t)
	fsv := f.WriteFirstStageValidation()
	f.Cfg.DQ.FirstStageValidation = &fsv
	f.Save()
	view := productionrun.PilotView(f.Pilot)
	sim := productionrun.NewSim(view, f.Cfg.Runtime, f.Cfg.Canary)
	sim.Pilot = &f.Pilot.Authority
	dq := &d9livetest.DQ{Repo: f.Repo}
	runner := &d9livetest.Runner{Now: sim.Clock.Now}
	if mutate != nil {
		mutate(runner)
	}
	inv := f.Invocation(d9live.ScopePilot)
	inv.Exec, inv.Now, inv.Process = runner.Exec, sim.Clock.Now, f.Process(dq)
	b, err := d9live.Build(context.Background(), inv)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	c := b.Controller
	c.Observer, c.Evidence, c.Cfg.Disk, c.Cfg.After = sim, sim, sim.Disk, sim.After
	c.Cfg.Alive = func(campaignrun.LockInfo) bool { return false }
	c.Cfg.Judge = d9livetest.Judge{}
	c.Cfg.D9.GateA.(*d9live.StageQualifier).Judge = d9livetest.Judge{}
	c.Cfg.StopAfter = 3
	cp := &capture{inner: c.Runner.(*d9live.StageRunner)}
	c.Runner = cp
	runner.Episode = func(ctx context.Context) error {
		p := cp.plan
		p.RunDir = filepath.Join(p.RunDir, "sim")

		return sim.Run(ctx, p)
	}
	if err := b.Bind(false); err != nil {
		t.Fatal(err)
	}
	a := productionrun.Authorization{Schema: productionrun.AuthorizationSchema, Mode: productionrun.ModeLive, CampaignID: f.Pilot.Authority.CampaignID,
		ProductionAuthoritySHA256: f.Pilot.SHA256, Runtime: f.Cfg.Runtime, Binaries: c.Cfg.Binaries,
		EpisodeModes: []factory.EpisodeMode{factory.EpisodeModeHealthy, factory.EpisodeModeControlledFault}, FaultFamilies: []string{"LATENCY_DEGRADATION"},
		ControlledFaultSlotPolicy: production.SlotPolicySkipRecorded, CanaryReviewRef: "d9-pilot-authority/canary/REVIEW.md", QualificationMode: "NONE", FirstSequence: 1,
		AuthorizedBy: "SYNTHETIC test human", AuthorizedAt: time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)}
	raw, _ := json.Marshal(a)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := c.Run(ctx, a, sha(raw)); err != nil && !errors.Is(err, productionrun.ErrStopped) {
		t.Fatalf("pilot run: %v", err)
	}

	return f.Cfg.Root
}

// The supervisor's classification of a REAL controller ledger: the pilot's
// HEALTHY episode and its gated fault episode (Q01 REVIEW) is a PASS with
// two eligible episodes, one of them REVIEW; the closing seals and the
// controller's own uploads are read as recorded.
func TestStatusInspectorOnARealCaseRoot(t *testing.T) {
	root := pilotRoot(t, nil)
	cs, err := qualsup.StatusInspector{}.Inspect(root)
	if err != nil {
		t.Fatal(err)
	}
	c := qualsup.Classify(qualsup.KindPilot, cs, nil)
	if c.Outcome != qualsup.OutcomePass || c.ScientificEligible != 2 || c.ScientificReview != 1 || len(c.Rules) != 1 || c.Rules[0] != "Q01" {
		t.Fatalf("classification %+v state %+v", c, cs)
	}
	if len(cs.Slots) < 2 || !cs.Slots[0].Uploaded || cs.Slots[1].Uploaded || cs.Slots[1].EpisodeSeal == "" || cs.Slots[1].Seed == 0 || cs.Slots[1].WorldBundle == "" {
		t.Fatalf("slots %+v (D9-037: the controller uploads slot 1 at the boundary before slot 2; nothing uploads the last slot)", cs.Slots)
	}
	ns := qualsup.CaseNamespaces(root)
	if len(ns) != 3 {
		t.Fatalf("case namespaces %v (two episodes and one Gate-A world)", ns)
	}
}

func TestStatusInspectorRefusesANonRoot(t *testing.T) {
	if _, err := (qualsup.StatusInspector{}).Inspect(t.TempDir()); err == nil {
		t.Fatal("a directory without a root binding was inspected")
	}
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
