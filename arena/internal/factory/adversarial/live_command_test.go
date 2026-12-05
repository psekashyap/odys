// LW-1 controls for the pilot command path (d9live). AUTHORED BY THE LW-1
// IMPLEMENTER (COORD), not by the independent A7 agent: they are negative
// controls in the A7 format, to be reviewed by a non-author. Black-box:
// only exported d9live, d9livetest, productionrun, production and slotgatea
// API. Every live dependency is a SYNTHETIC stand-in; nothing runs a
// process or touches a cluster.

package adversarial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

func lw1Build(f *d9livetest.Fixture, scope d9live.Scope) (*d9live.Built, error) {
	return d9live.Build(context.Background(), f.Invocation(scope))
}

func lw1Check(b *d9live.Built, name string) string {
	if b == nil {
		return "NO_REPORT"
	}
	for _, c := range b.Report.Checks {
		if c.Name == name {
			return c.Status
		}
	}

	return "ABSENT"
}

// lw1Refused builds f after edit and reports whether check name refused.
func lw1Refused(t *testing.T, scope d9live.Scope, check string, edit func(*d9livetest.Fixture)) (bool, string) {
	t.Helper()
	f := d9livetest.New(t)
	edit(f)
	f.Save()
	b, err := lw1Build(f, scope)
	_, statErr := os.Stat(filepath.Join(f.Cfg.Root, "ledger"))

	return errors.Is(err, d9live.ErrRefused) && lw1Check(b, check) == "REFUSED" && statErr != nil, fmt.Sprintf("err=%v %s=%s", err, check, lw1Check(b, check))
}

func TestLiveCommandPathConstructsRealSeams(t *testing.T) {
	f := d9livetest.New(t)
	b, err := lw1Build(f, d9live.ScopeCheck)
	ok := err == nil && b.Controller.Cfg.D9 != nil && b.Controller.Cfg.Params == nil
	if ok {
		d := b.Controller.Cfg.D9
		_, q := d.GateA.(*d9live.StageQualifier)
		_, g := d.Guard.(*d9live.Guards)
		_, x := d.ExternalDQ.(externaldq.CommandInvoker)
		_, u := d.Uploader.(d9live.CommandUploader)
		_, r := b.Controller.Runner.(*d9live.StageRunner)
		ok = q && g && x && u && r && d.DQAuthority.Status == externaldq.StatusAuthoritative && lw1Check(b, "cluster_uid_observed") == "NOT_OBSERVED_OFFLINE"
	}
	mustPass(t, "LW1-01", "a complete sealed config builds Config.D9 with every d9live seam, AUTHORITATIVE dq_v4 only by adoption, no cluster observed offline",
		fmt.Sprintf("err=%v", err), ok)
}

func TestLiveRefusalsBeforeAnyLedger(t *testing.T) {
	cases := []struct {
		id, expect, check string
		scope             d9live.Scope
		edit              func(*d9livetest.Fixture)
	}{
		{"LW1-02", "dq_v4 PROPOSED without a recorded human adoption refuses (no fallback)", "dq_authority", d9live.ScopeCheck,
			func(f *d9livetest.Fixture) { f.Cfg.DQ.Adoption = nil }},
		{"LW1-03a", "v1 tools (every D9 slot X01) are not selectable", "run_config", d9live.ScopeCheck,
			func(f *d9livetest.Fixture) { f.Cfg.DQ.Authority = externaldq.AuthorityV1().Name }},
		{"LW1-03b", "v2 tools (missing evidence passes) are not selectable", "run_config", d9live.ScopeCheck,
			func(f *d9livetest.Fixture) { f.Cfg.DQ.Authority = externaldq.AuthorityV2Proposed().Name }},
		{"LW1-04", "an adoption restating other pins (missing DQ pins) refuses", "dq_authority", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			a := f.WriteAdoption(func(a *d9live.Adoption) { delete(a.Tools, externaldq.ToolCorpusBuild) })
			f.Cfg.DQ.Adoption = &a
		}},
		{"LW1-05", "an observed cluster UID other than the named one refuses", "cluster_uid_observed", d9live.ScopeGateA,
			func(f *d9livetest.Fixture) { f.ObservedUID = "44444444-4444-4444-4444-444444444444" }},
		{"LW1-06", "an UNSET slot budget (incomplete authority) refuses", "slot_budget", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			raw := d9livetest.PreregisteredPilotRaw(t, false)
			p := filepath.Join(f.Dir, "authority", "unset.json")
			_ = os.WriteFile(p, raw, 0o644)
			f.Cfg.PilotAuthority = d9live.FileRef{Path: p, SHA256: sha(raw)}
		}},
		{"LW1-07", "a stage guard other than the pinned guard v4 (guard v2) refuses", "stage_toolchain", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.Stage.Tools[d9live.ToolGuard] = filepath.Join(f.Repo, "day8eng", "regress", "cp-prep", "tools", "guard.py")
		}},
		{"LW1-10a", "an unavailable custody uploader refuses", "custody_uploader", d9live.ScopeCheck,
			func(f *d9livetest.Fixture) { f.Cfg.Custody.Uploader.Binary.Path = filepath.Join(f.Dir, "absent") }},
		{"LW1-10b", "uploader and reader principals equal refuses", "run_config", d9live.ScopeCheck,
			func(f *d9livetest.Fixture) { f.Cfg.Custody.Reader.Principal = f.Cfg.Custody.Uploader.Principal }},
		{"LW1-13", "the D7/H27 authority as the pilot authority refuses", "pilot_authority", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			raw, _ := os.ReadFile(filepath.Join(f.Repo, "arena", "internal", "factory", "production", "configs", production.CampaignID+".json"))
			p := filepath.Join(f.Dir, "authority", "d7.json")
			_ = os.WriteFile(p, raw, 0o644)
			f.Cfg.PilotAuthority = d9live.FileRef{Path: p, SHA256: sha(raw)}
		}},
		{"LW1-14", "a root inside the historical Day 7 state refuses", "run_config", d9live.ScopeCheck,
			func(f *d9livetest.Fixture) { f.Cfg.Root = "/home/odys/arena-day7-state/lw1-probe" }},
		{"LW1-15", "a pilot run without the recorded first-stage dq_v4 validation (R1-F12) refuses", "dq_first_stage_validation", d9live.ScopePilot,
			func(*d9livetest.Fixture) {}},
		{"LW1-18", "quiescence tolerances without an absolute path and sha256 pin refuse (Q01 fails closed)", "run_config", d9live.ScopeCheck,
			func(f *d9livetest.Fixture) {
				f.Cfg.QuiescenceTolerances = &d9live.FileRef{Path: "q01.json", SHA256: "unpinned"}
			}},
	}
	for _, c := range cases {
		ok, obs := lw1Refused(t, c.scope, c.check, c.edit)
		mustPass(t, c.id, c.expect, obs, ok)
	}
}

func TestLiveGuardAndGateAFailClosed(t *testing.T) {
	g := &d9live.Guards{Layout: production.Layout{Root: t.TempDir()}, HeartbeatStale: 45 * time.Second, StartGrace: time.Second, MaxAge: time.Minute}
	v := g.Verdict(3, productionrun.GuardStepEpisode, time.Now().Add(-time.Hour), time.Now())
	mustPass(t, "LW1-07b", "a step with no launched guard has no verdict (B04)", v.RuleID, v.RuleID == guardbridge.RuleVerdictMissing)

	stage := func(runnerNow func() time.Time) (*d9live.StageQualifier, slotgatea.Request, *d9livetest.Runner) {
		f := d9livetest.New(t)
		r := &d9livetest.Runner{Now: runnerNow}
		inv := f.Invocation(d9live.ScopeGateA)
		inv.Exec = r.Exec
		b, err := d9live.Build(context.Background(), inv)
		if err != nil {
			t.Fatal(err)
		}
		q := b.Controller.Cfg.D9.GateA.(*d9live.StageQualifier)
		q.Judge = d9livetest.Judge{}
		w := slotgatea.World{EpisodeID: "ep-0123456789abcdef0123", Seed: 91000123, Regime: "small_sparse", LoadProfile: "HEALTHY_NORMAL"}
		j, _ := d9livetest.Judge{}.Judge(w.Regime, w.Seed, w.LoadProfile, w.EpisodeID)
		var svc string
		for _, x := range j.Targets {
			if x.Family == "LATENCY_DEGRADATION" {
				svc = x.Service
				break
			}
		}
		pf, _ := f.Pilot.Authority.Family("LATENCY_DEGRADATION")
		gb := b.Controller.Cfg.GateBuild
		dir := filepath.Join(f.Cfg.Root, "episodes", "P000002", "gate-a")
		_ = os.MkdirAll(dir, 0o700)
		want := slotgatea.Binding{BuildSHA256: gb.ExecutableSHA256, GoVersion: gb.GoVersion, Revision: gb.VCSRevision, KubeContext: f.Cfg.Environment.KubeContext,
			ClusterUID: f.Cfg.Environment.ClusterUID, WorldBundleSHA256: j.WorldBundleSHA256, ActuatorID: "F-SERVICE-LATENCY", Family: "LATENCY_DEGRADATION",
			Target: slotgatea.Target{Kind: "workload_control", Service: svc}, Params: pf.Ladder[0]}

		return q, slotgatea.Request{Want: want, EvidenceDir: dir, Deadline: time.Now().Add(40 * time.Minute), World: w}, r
	}
	q, req, _ := stage(func() time.Time { return time.Now().Add(-3 * time.Hour) })
	v1 := slotgatea.RunSlot(context.Background(), q, req, slotgatea.DefaultPolicy(), time.Now)
	mustPass(t, "LW1-08", "a stale Gate-A receipt (older than the policy max age) is refused G02", v1.RuleID, !v1.Admitted() && v1.RuleID == "G02")

	q2, req2, _ := stage(nil)
	v2 := slotgatea.RunSlot(context.Background(), q2, req2, slotgatea.DefaultPolicy(), time.Now)
	_ = os.Chmod(filepath.Join(req2.EvidenceDir, "qual"), 0o700)
	p := filepath.Join(req2.EvidenceDir, "qual", "live-TARGET.json")
	_ = os.Chmod(p, 0o600)
	raw, _ := os.ReadFile(p)
	_ = os.WriteFile(p, append(raw, ' '), 0o600)
	v3 := slotgatea.AdmitStageDir(req2.EvidenceDir, req2.Want, slotgatea.DefaultPolicy(), time.Now())
	mustPass(t, "LW1-09", "a qualified stage edited after its seal is FORGED (G03)", fmt.Sprintf("before=%s after=%s", v2.State, v3.RuleID),
		v2.Admitted() && v3.RuleID == "G03")

	q4, req4, r4 := stage(nil)
	req4.World.Seed++
	v4 := slotgatea.RunSlot(context.Background(), q4, req4, slotgatea.DefaultPolicy(), time.Now)
	mustPass(t, "LW1-19", "a request whose world re-judges to another bundle deploys nothing", fmt.Sprintf("%s calls=%d", v4.RuleID, len(r4.Calls)),
		!v4.Admitted() && len(r4.Calls) == 0)
}

func TestLiveResumeAndScope(t *testing.T) {
	f := d9livetest.New(t)
	b, err := lw1Build(f, d9live.ScopeGateA)
	if err != nil {
		t.Fatal(err)
	}
	e1 := b.Bind(true)
	_ = b.Bind(false)
	f.Cfg.Stage.HeartbeatStaleSeconds++
	f.Save()
	b2, _ := lw1Build(f, d9live.ScopeGateA)
	e2 := b2.Bind(false)
	mustPass(t, "LW1-11", "an unbound resume and a root continued under another configuration both refuse", fmt.Sprintf("%v / %v", e1, e2),
		errors.Is(e1, d9live.ErrRefused) && errors.Is(e2, d9live.ErrRefused))

	// Gate-A-only scope end to end: HEALTHY never runs, one stage, S01;
	// a restart after S01 refuses while the stop is unresolved.
	g := d9livetest.New(t)
	view := productionrun.PilotView(g.Pilot)
	sim := productionrun.NewSim(view, g.Cfg.Runtime, g.Cfg.Canary)
	sim.Pilot = &g.Pilot.Authority
	r := &d9livetest.Runner{Now: sim.Clock.Now}
	inv := g.Invocation(d9live.ScopeGateA)
	inv.Exec, inv.Now = r.Exec, sim.Clock.Now
	bg, err := d9live.Build(context.Background(), inv)
	if err != nil {
		t.Fatal(err)
	}
	c := bg.Controller
	c.Observer, c.Cfg.Disk, c.Cfg.After, c.Cfg.Judge = sim, sim.Disk, sim.After, d9livetest.Judge{}
	c.Cfg.Alive = func(campaignrun.LockInfo) bool { return false }
	c.Cfg.D9.GateA.(*d9live.StageQualifier).Judge = d9livetest.Judge{}
	a := productionrun.Authorization{Schema: productionrun.AuthorizationSchema, Mode: productionrun.ModeLive, CampaignID: g.Pilot.Authority.CampaignID,
		ProductionAuthoritySHA256: g.Pilot.SHA256, Runtime: g.Cfg.Runtime, Binaries: c.Cfg.Binaries,
		EpisodeModes: []factory.EpisodeMode{factory.EpisodeModeHealthy, factory.EpisodeModeControlledFault}, FaultFamilies: []string{"LATENCY_DEGRADATION"},
		ControlledFaultSlotPolicy: production.SlotPolicySkipRecorded, CanaryReviewRef: "d9-pilot-authority/canary/REVIEW.md", QualificationMode: "NONE",
		FirstSequence: 1, AuthorizedBy: "SYNTHETIC human", AuthorizedAt: time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)}
	raw, _ := json.Marshal(a)
	_, runErr := c.Run(context.Background(), a, sha(raw))
	st, _, _ := productionrun.Status(g.Cfg.Root, productionrun.ModeLive)
	last := ""
	if st != nil && len(st.Stops) > 0 {
		last = string(st.Stops[len(st.Stops)-1].Rule)
	}
	ok := errors.Is(runErr, productionrun.ErrStopped) && last == "S01" && len(r.Calls) == 1 && sim.Runs[1] == 0 &&
		st.Gen(1).Closing.Outcome == productionrun.OutcomeSkippedNotAuth
	mustPass(t, "LW1-12", "d9-gatea runs exactly one Gate-A stage, never a HEALTHY episode, and stops S01", fmt.Sprintf("err=%v last=%s stages=%d", runErr, last, len(r.Calls)), ok)
	_, again := c.Run(context.Background(), a, sha(raw))
	mustPass(t, "LW1-16", "a restart after the S01 stop refuses until a human resolution", errString(again),
		errors.Is(again, productionrun.ErrStopped) && len(r.Calls) == 1)
	mustPass(t, "LW1-17", "a D7 controller (D9 == nil) is never treated as a D9 run", errString((&productionrun.Controller{}).PreflightD9()),
		errors.Is((&productionrun.Controller{}).PreflightD9(), productionrun.ErrD9))
}
