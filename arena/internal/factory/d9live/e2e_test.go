package d9live_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// bounded is a controller-run context that fails a hung run fast (R3-F6).
func bounded(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)

	return ctx
}

// e2e is the built controller with only the host/cluster observation
// replaced by the offline Sim (and the epoch judge by the SYNTHETIC judge):
// every D9 seam is the d9live implementation.
type e2e struct {
	f      *d9livetest.Fixture
	b      *d9live.Built
	sim    *productionrun.Sim
	runner *d9livetest.Runner
}

func newE2E(t *testing.T, scope d9live.Scope, mutate func(*d9livetest.Fixture)) *e2e {
	t.Helper()
	f := d9livetest.New(t)
	if mutate != nil {
		mutate(f)
		f.Save()
	}
	view := productionrun.PilotView(f.Pilot)
	sim := productionrun.NewSim(view, f.Cfg.Runtime, f.Cfg.Canary)
	sim.Pilot = &f.Pilot.Authority
	runner := &d9livetest.Runner{Now: sim.Clock.Now}
	inv := f.Invocation(scope)
	inv.Exec, inv.Now = runner.Exec, sim.Clock.Now
	b, err := d9live.Build(context.Background(), inv)
	if err != nil {
		t.Fatalf("build: %v %+v", err, b.Report.Checks)
	}
	c := b.Controller
	c.Observer, c.Cfg.Disk, c.Cfg.After = sim, sim.Disk, sim.After
	c.Cfg.Alive = func(campaignrun.LockInfo) bool { return false }
	c.Cfg.Judge = d9livetest.Judge{}
	c.Cfg.D9.GateA.(*d9live.StageQualifier).Judge = d9livetest.Judge{}

	return &e2e{f: f, b: b, sim: sim, runner: runner}
}

func (e *e2e) authorization(modes []factory.EpisodeMode, families []string) (productionrun.Authorization, string) {
	a := productionrun.Authorization{Schema: productionrun.AuthorizationSchema, Mode: productionrun.ModeLive, CampaignID: e.f.Pilot.Authority.CampaignID,
		ProductionAuthoritySHA256: e.f.Pilot.SHA256, Runtime: e.f.Cfg.Runtime, Binaries: e.b.Controller.Cfg.Binaries, EpisodeModes: modes,
		FaultFamilies: families, ControlledFaultSlotPolicy: production.SlotPolicySkipRecorded, CanaryReviewRef: "d9-pilot-authority/canary/REVIEW.md",
		QualificationMode: "NONE", FirstSequence: 1, AuthorizedBy: "SYNTHETIC test human", AuthorizedAt: time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)}
	raw, _ := json.Marshal(a)

	return a, sha(raw)
}

// gateAModes: every production authorization names HEALTHY; under the
// Gate-A-only scope HEALTHY slots are skipped, never run.
var gateAModes = []factory.EpisodeMode{factory.EpisodeModeHealthy, factory.EpisodeModeControlledFault}

func entries(t *testing.T, root, kind string) []productionrun.Entry {
	t.Helper()
	_, l, err := productionrun.Status(root, productionrun.ModeLive)
	if err != nil {
		t.Fatal(err)
	}
	var out []productionrun.Entry
	for _, x := range l.Entries() {
		if x.Kind == kind {
			out = append(out, x)
		}
	}

	return out
}

// d9-gatea end to end (offline): the HEALTHY slot never runs, the first
// LATENCY_DEGRADATION fault slot runs its own world-bound Gate-A through the
// live Qualifier, the real slotgatea admission QUALIFIES it, the guard
// verdict is read from the stage, Q01 is recorded, the admitted envelope is
// written for arena-gate, and the slot closes consumed with S01 before any
// episode. The runbook step 8 validator then runs on the sealed stage.
func TestLW1GateAOnlyEndToEndOffline(t *testing.T) {
	e := newE2E(t, d9live.ScopeGateA, nil)
	if err := e.b.Bind(false); err != nil {
		t.Fatal(err)
	}
	auth, authSHA := e.authorization(gateAModes, []string{"LATENCY_DEGRADATION"})
	_, runErr := e.b.Controller.Run(bounded(t), auth, authSHA)
	st, _, err := productionrun.Status(e.f.Cfg.Root, productionrun.ModeLive)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(runErr, productionrun.ErrStopped) || len(st.Stops) == 0 || st.Stops[len(st.Stops)-1].Rule != "S01" || st.Stops[len(st.Stops)-1].Sequence != 2 {
		t.Fatalf("run: %v stops %+v", runErr, st.Stops)
	}
	h, g := st.Gen(1), st.Gen(2)
	if !h.Closed || h.Closing.Outcome != productionrun.OutcomeSkippedNotAuth || e.sim.Runs[1] != 0 {
		t.Fatalf("HEALTHY slot under the Gate-A-only scope: %+v runs=%d", h.Closing, e.sim.Runs[1])
	}
	if !g.Closed || !g.GateAStarted || g.GateA == nil || g.GateA.RuleID != "" || g.GateA.State != "QUALIFIED" || g.Closing.StopRule != "S01" {
		t.Fatalf("fault slot: %+v gate %+v", g.Closing, g.GateA)
	}
	if len(e.runner.Calls) != 1 {
		t.Fatalf("%d stages ran (one Gate-A only, no episode)", len(e.runner.Calls))
	}
	for _, k := range []string{productionrun.KindGateAStarted, productionrun.KindGateAVerdict, productionrun.KindQuiescence, productionrun.KindGateAAdmitted} {
		if n := len(entries(t, e.f.Cfg.Root, k)); n != 1 {
			t.Fatalf("%s recorded %d times", k, n)
		}
	}
	if n := len(entries(t, e.f.Cfg.Root, productionrun.KindStart)); n != 0 {
		t.Fatalf("an episode started (%d)", n)
	}
	run := filepath.Join(e.f.Cfg.Root, "episodes", "P000002", "run")
	if _, err := os.Stat(productionrun.GateAEnvelopePath(run)); err != nil {
		t.Fatalf("admitted envelope: %v", err)
	}
	if _, err := os.Stat(productionrun.GateAVerdictPath(productionrun.GateAEvidenceDir(run))); err != nil {
		t.Fatalf("controller verdict copy beside the stage: %v", err)
	}
	if _, err := os.Stat(filepath.Join(productionrun.GateAEvidenceDir(run), productionrun.GateAVerdictFile)); err == nil {
		t.Fatal("the controller wrote into the sealed stage")
	}
	// Step 8 on the sealed stage.
	seq, dir, binding, err := d9live.LastGateAStage(e.f.Cfg.Root)
	if err != nil || seq != 2 || dir != productionrun.GateAEvidenceDir(run) || binding.ActuatorID != "F-SERVICE-LATENCY" {
		t.Fatalf("last Gate-A stage %d %s %v %v", seq, dir, binding.ActuatorID, err)
	}
	var argv []string
	gv, err := e.b.ValidateFirstGateStage(context.Background(), func(_ context.Context, a []string) ([]byte, []byte, error) {
		argv = a
		return nil, nil, os.WriteFile(a[len(a)-1], []byte(`{"SYNTHETIC":"report"}`), 0o600)
	}, seq, dir, binding.ActuatorID)
	if err != nil || gv.Exit != 0 || !strings.HasSuffix(gv.Report, "validation/P000002-gate-a-dq-v4.json") {
		t.Fatalf("step 8: %+v %v", gv, err)
	}
	if argv[4] != dir || argv[5] != "gate" || argv[3] != filepath.Join(e.f.Cfg.DQ.ToolDir, "stage_evidence_dq_v4.py") ||
		!strings.Contains(strings.Join(argv, " "), "--expect-actuator F-SERVICE-LATENCY") {
		t.Fatalf("step 8 argv %v", argv)
	}
	// The root cannot be continued under another scope.
	other := *e.b
	other.Report.Scope = d9live.ScopePilot
	if err := other.Bind(false); !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("pilot scope on the Gate-A root: %v", err)
	}
	// A second d9-gatea on the same root resumes nothing: the S01 stop is
	// unresolved until a human resolution is recorded (R01).
	if _, err := e.b.Controller.Run(bounded(t), auth, authSHA); !errors.Is(err, productionrun.ErrStopped) || len(e.runner.Calls) != 1 {
		t.Fatalf("restart after S01: %v calls=%d", err, len(e.runner.Calls))
	}
}

// The Gate-A-only scope refuses an authorization that admits more than one
// family's Gate-A, a HEALTHY episode or the PAUSE policy.
func TestLW1GateAOnlyRefusesWiderAuthorizations(t *testing.T) {
	for name, a := range map[string]struct {
		modes    []factory.EpisodeMode
		families []string
		policy   string
	}{
		"no fault mode":     {[]factory.EpisodeMode{factory.EpisodeModeHealthy}, nil, ""},
		"two families":      {gateAModes, []string{"LATENCY_DEGRADATION", "SERVICE_ERROR"}, ""},
		"pause at the slot": {gateAModes, []string{"LATENCY_DEGRADATION"}, production.SlotPolicyPause},
	} {
		t.Run(name, func(t *testing.T) {
			e := newE2E(t, d9live.ScopeGateA, nil)
			auth, _ := e.authorization(a.modes, a.families)
			if a.policy != "" {
				auth.ControlledFaultSlotPolicy = a.policy
			}
			raw, _ := json.Marshal(auth)
			_, err := e.b.Controller.Run(bounded(t), auth, sha(raw))
			if !errors.Is(err, productionrun.ErrAuthorization) {
				t.Fatalf("run: %v", err)
			}
			if len(e.runner.Calls) != 0 {
				t.Fatal("a stage ran")
			}
		})
	}
}

// capture records the slot plan the controller hands the runner, so the
// SYNTHETIC arena-gate (the productionrun Sim) produces that episode's
// content inside the stage the d9live StageRunner launched.
type capture struct {
	inner *d9live.StageRunner
	plan  production.SlotPlan
}

func (c *capture) Run(ctx context.Context, p production.SlotPlan) error {
	c.plan = p

	return c.inner.Run(ctx, p)
}

// d9-run end to end (offline): a HEALTHY episode and a gated fault
// episode, each launched by the d9live StageRunner under runner.py + guard
// v4 (stand-ins), the fault slot's Gate-A by the live Qualifier, the
// external verdict by externaldq.CommandInvoker under the adopted dq_v4
// authority (stand-in tools), custody by the pinned commands (stand-in
// store) with the read-back by the distinct principal. LW-2: each episode
// runs through the Day 8 launcher (stand-in port) in the Day 8 stage layout
// (the episode directory), which the external DQ judges and custody seals
// exactly once.
// pilot is the d9-run controller of the offline end-to-end tests.
type pilot struct {
	*e2e
	dq *d9livetest.DQ
	cp *capture
}

func newPilot(t *testing.T, stopAfter int) *pilot {
	t.Helper()

	return newPilotWith(t, stopAfter, nil)
}

// newPilotWith is newPilot with an edit of the run configuration before it
// is sealed (nil: newPilot).
func newPilotWith(t *testing.T, stopAfter int, edit func(*d9livetest.Fixture)) *pilot {
	t.Helper()
	f := d9livetest.New(t)
	fsv := f.WriteFirstStageValidation()
	f.Cfg.DQ.FirstStageValidation = &fsv
	if edit != nil {
		edit(f)
	}
	f.Save()
	view := productionrun.PilotView(f.Pilot)
	sim := productionrun.NewSim(view, f.Cfg.Runtime, f.Cfg.Canary)
	sim.Pilot = &f.Pilot.Authority
	dq := &d9livetest.DQ{Repo: f.Repo}
	runner := &d9livetest.Runner{Now: sim.Clock.Now}
	inv := f.Invocation(d9live.ScopePilot)
	inv.Exec, inv.Now, inv.Process = runner.Exec, sim.Clock.Now, f.Process(dq)
	b, err := d9live.Build(context.Background(), inv)
	if err != nil {
		t.Fatalf("build: %v %+v", err, b.Report.Checks)
	}
	c := b.Controller
	c.Observer, c.Evidence, c.Cfg.Disk, c.Cfg.After = sim, sim, sim.Disk, sim.After
	c.Cfg.Alive = func(campaignrun.LockInfo) bool { return false }
	c.Cfg.Judge = d9livetest.Judge{}
	c.Cfg.D9.GateA.(*d9live.StageQualifier).Judge = d9livetest.Judge{}
	c.Cfg.StopAfter = stopAfter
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

	return &pilot{e2e: &e2e{f: f, b: b, sim: sim, runner: runner}, dq: dq, cp: cp}
}

func (p *pilot) run(t *testing.T) (*productionrun.State, error) {
	t.Helper()
	auth, authSHA := p.authorization(gateAModes, []string{"LATENCY_DEGRADATION"})
	_, runErr := p.b.Controller.Run(bounded(t), auth, authSHA)
	st, _, err := productionrun.Status(p.f.Cfg.Root, productionrun.ModeLive)
	if err != nil {
		t.Fatal(err)
	}

	return st, runErr
}

func TestLW1PilotEndToEndOffline(t *testing.T) {
	pl := newPilot(t, 3)
	f, sim, dq, runner := pl.f, pl.sim, pl.dq, pl.runner
	st, runErr := pl.run(t)
	// Q01: no quiescence tolerances are pre-registered, so the gated
	// episode is REVIEW and the run stops for a human (fail closed).
	if !errors.Is(runErr, productionrun.ErrStopped) || len(st.Stops) != 1 || st.Stops[0].Rule != "Q01" || st.Stops[0].Sequence != 2 {
		t.Fatalf("run: %v; stops %+v", runErr, st.Stops)
	}
	h, g := st.Gen(1), st.Gen(2)
	if h == nil || !h.Closed || h.Closing.Outcome != productionrun.OutcomeAccepted || h.Closing.Disposition != "TRAINABLE" || h.Closing.EpisodeManifestSHA256 == "" {
		t.Fatalf("HEALTHY slot %+v", h)
	}
	if g == nil || !g.Closed || g.GateA == nil || g.GateA.State != "QUALIFIED" || sim.Runs[2] != 1 {
		t.Fatalf("fault slot %+v gate %+v runs %d", g, g.GateA, sim.Runs[2])
	}
	if len(entries(t, f.Cfg.Root, productionrun.KindExternalDQ)) != 2 {
		t.Fatalf("external DQ records %d", len(entries(t, f.Cfg.Root, productionrun.KindExternalDQ)))
	}
	if !st.Uploaded[1] {
		t.Fatal("the HEALTHY slot was not uploaded and read back before the next slot")
	}
	var faultDQ, healthyDQ []string
	for _, a := range dq.Calls {
		if strings.HasSuffix(a[3], "stage_evidence_dq_v4.py") && a[5] == "fault" {
			faultDQ = a
		}
		if strings.HasSuffix(a[3], "stage_evidence_dq_v4.py") && a[5] == "healthy" {
			healthyDQ = a
		}
	}
	if !strings.Contains(strings.Join(faultDQ, " "), "--expect-actuator F-SERVICE-LATENCY --expect-scenario E2 ") ||
		faultDQ[4] != filepath.Join(f.Cfg.Root, "episodes", "P000002") {
		t.Fatalf("fault-kind DQ argv %v", faultDQ)
	}
	if !strings.Contains(strings.Join(healthyDQ, " "), "--expect-scenario E1 ") || healthyDQ[4] != filepath.Join(f.Cfg.Root, "episodes", "P000001") {
		t.Fatalf("healthy-kind DQ argv %v", healthyDQ)
	}
	lw2Stage(t, f, st, 1, "E1", nil)
	lw2Stage(t, f, st, 2, "E2", []string{"F-SERVICE-LATENCY"})
	var steps []string
	for _, call := range runner.Calls {
		steps = append(steps, call.Config["step"].(string))
	}
	if strings.Join(steps, ",") != "D9-P000001-EPISODE,D9-P000002-GATE-A,D9-P000002-EPISODE" {
		t.Fatalf("stages %v", steps)
	}
	keys := map[string]bool{}
	for k := range f.Store.Objects {
		keys[strings.SplitN(k, "/", 2)[0]] = true
	}
	// C10 TRAIN-ROOT-LEAK-1: every sealed slot tree (episode stage and
	// private tree) is evaluator-class; the training root receives nothing.
	if keys["train-d9-synthetic"] || !keys["evaluator-private-d9-synthetic"] || len(keys) != 1 {
		t.Fatalf("custody prefixes %v", keys)
	}
}

// LW-2: the slot's episode stage is sealed once, before the external DQ
// judges it; a stage edited after the judged seal never closes ACCEPTED:
// the close re-verifies that seal (C01), it never seals the edited tree.
func TestLW2StageEditedAfterTheJudgedSealIsC01(t *testing.T) {
	pl := newPilot(t, 1)
	pl.dq.AfterJudging = func(stage string) {
		_ = os.WriteFile(filepath.Join(stage, "state", "LATE.txt"), []byte("written after the seal"), 0o600)
	}
	st, runErr := pl.run(t)
	g := st.Gen(1)
	if !errors.Is(runErr, productionrun.ErrStopped) || g == nil || !g.Closed || g.Closing.Outcome != productionrun.OutcomeStopped || g.Closing.StopRule != "C01" ||
		g.Closing.EpisodeManifestSHA256 != "" || g.StageSeal == "" || st.Uploaded[1] {
		t.Fatalf("run %v closing %+v", runErr, g)
	}
}

// lw2Stage checks one episode stage of the pilot run (LW-2): the episode
// directory holds the Day 8 C2 stage layout (runner and guard state, the
// launcher configuration, its admission spec and receipt bundle, run/),
// the receipt bundle is the controller-admitted credential, the launched
// command is the contract scenario, and the stage was sealed once: the
// judged seal is the custody seal.
func lw2Stage(t *testing.T, f *d9livetest.Fixture, st *productionrun.State, seq int64, scenario string, faults []string) {
	t.Helper()
	stage := filepath.Join(f.Cfg.Root, "episodes", production.ProductionID(seq))
	for _, p := range []string{"state/RESULT.json", "state/GUARD-LEDGER.jsonl", "state/experiment.log", "config/RUNNER.json", "config/LAUNCH.json",
		"config/OPERATOR-GO.json", "ADMISSION-SPEC.json", "RUNNER-START-TIME", "RUNNER-END-TIME", "plan/targets.json", "SHA256SUMS"} {
		if _, err := os.Stat(filepath.Join(stage, p)); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(stage, "run", "state")); err == nil {
		t.Fatal("runner state inside the arena-gate run tree (the L28 layout)")
	}
	var lc map[string]any
	raw, _ := os.ReadFile(filepath.Join(stage, "config", "LAUNCH.json"))
	if err := json.Unmarshal(raw, &lc); err != nil {
		t.Fatal(err)
	}
	cmd, _ := json.Marshal(lc["command"])
	if want, _ := json.Marshal(append([]string{"run", scenario}, faults...)); string(cmd) != string(want) || lc["evidence_root"] != stage ||
		lc["receipt_bundle_dir"] != filepath.Join(stage, "receipts") || lc["schema"] != d9live.LaunchSchema {
		t.Fatalf("launcher configuration %s", raw)
	}
	logRaw, _ := os.ReadFile(filepath.Join(stage, "state", "experiment.log"))
	if !strings.Contains(string(logRaw), "LAUNCH_V2_ADMITTED ") || !strings.Contains(string(logRaw), "RECEIPT_BUNDLE_READY ") {
		t.Fatalf("experiment log %s", logRaw)
	}
	for _, id := range faults {
		a, err1 := os.ReadFile(filepath.Join(stage, "receipts", id+".json"))
		b, err2 := os.ReadFile(filepath.Join(stage, "credentials", id+".json"))
		if err1 != nil || err2 != nil || string(a) != string(b) {
			t.Fatalf("receipt bundle %s is not the admitted credential: %v %v", id, err1, err2)
		}
	}
	g := st.Gen(seq)
	if g == nil || g.StageSeal == "" || g.ExternalDQ == nil || g.ExternalDQ.StageSeal != g.StageSeal || g.Closing.EpisodeManifestSHA256 != g.StageSeal {
		t.Fatalf("%s: the judged seal is not the custody seal: %+v", production.ProductionID(seq), g)
	}
}

// TestLW1ExportStagesForTheV3Probe is off by default. With
// D9_LW1_EXPORT=<dir> it runs the pilot end to end and copies the Day 9
// root (the Gate-A stage and both episode stages, SYNTHETIC content) to dir,
// so the real pinned dq_v3 validator can be run on the d9live layouts
// outside Go (the R1-F12 offline probe; Python is not in the Go image).
func TestLW1ExportStagesForTheV3Probe(t *testing.T) {
	dst := os.Getenv("D9_LW1_EXPORT")
	if dst == "" {
		t.Skip("D9_LW1_EXPORT not set")
	}
	TestLW1PilotEndToEndOffline(t)
	src := ""
	_ = filepath.WalkDir(os.TempDir(), func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == "d9-root" && strings.Contains(p, "TestLW1ExportStagesForTheV3Probe") {
			src = p
			return filepath.SkipAll
		}
		return nil
	})
	if src == "" {
		t.Fatal("no root")
	}
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, raw, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestLW2ExportLaunchConfigsForTheRealLauncher is off by default (R4-F6).
// With D9_LW2_EXPORT=<dir> it runs the pilot end to end (a HEALTHY and a
// gated fault episode) and copies the whole fixture directory (SYNTHETIC
// binaries, the Day 9 root with the Go-generated config/LAUNCH.json of each
// episode stage) to dir, with EXPORT.json naming the original prefix, so
// the real pinned launch_v2.py can be run on those configurations outside
// Go (tools/day9/dq4/tests/test_launcher_go_config.py; Python is not in the
// Go image).
func TestLW2ExportLaunchConfigsForTheRealLauncher(t *testing.T) {
	dst := os.Getenv("D9_LW2_EXPORT")
	if dst == "" {
		t.Skip("D9_LW2_EXPORT not set")
	}
	pl := newPilot(t, 3)
	if _, err := pl.run(t); !errors.Is(err, productionrun.ErrStopped) {
		t.Fatalf("pilot run: %v", err)
	}
	src := pl.f.Dir
	var launches []string
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, "fixture", rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if d.Name() == "LAUNCH.json" {
			launches = append(launches, rel)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, raw, 0o644)
	})
	if err != nil || len(launches) != 2 {
		t.Fatalf("export: %v launches %v", err, launches)
	}
	raw, _ := json.MarshalIndent(map[string]any{"fixture_dir": src, "launches": launches, "classification": "SYNTHETIC fixture (d9livetest)"}, "", "  ")
	if err := os.WriteFile(filepath.Join(dst, "EXPORT.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// R3-F1: the host preflight runs before the Gate-A world: another
// controller (H07) stops the run before any stage, the slot not consumed.
func TestLW1GateAPreflightSeesOtherControllers(t *testing.T) {
	e := newE2E(t, d9live.ScopeGateA, nil)
	e.sim.Others = []string{"pid 99 arena-factory-production d9-run"}
	auth, authSHA := e.authorization(gateAModes, []string{"LATENCY_DEGRADATION"})
	_, err := e.b.Controller.Run(bounded(t), auth, authSHA)
	st, _, _ := productionrun.Status(e.f.Cfg.Root, productionrun.ModeLive)
	if !errors.Is(err, productionrun.ErrStopped) || len(e.runner.Calls) != 0 || st == nil || st.Gen(2) == nil || st.Gen(2).GateAStarted {
		t.Fatalf("run: %v stages=%d gen=%+v", err, len(e.runner.Calls), st.Gen(2))
	}
	if last := st.Stops[len(st.Stops)-1]; last.Rule != "H07" || last.Sequence != 2 {
		t.Fatalf("stop %+v, want H07 at P000002", last)
	}
}

// leakObs reports a world that never goes away after the stage (a Gate-A
// world whose teardown cannot be verified).
type leakObs struct{ *productionrun.Sim }

func (o leakObs) Observe(ctx context.Context, phase, floors string, roots bool) campaignrun.Observation {
	ob := o.Sim.Observe(ctx, phase, floors, roots)
	if phase == canary.PhasePostflight {
		ob.Canary.Worlds = append(ob.Canary.Worlds, "arena-ep-0000000000000000leak")
	}

	return ob
}

// R3b-N1: a G01 whose world teardown is not verified closes the slot
// STOPPED with the cleanup rule, a record the ledger replay admits, so the
// root stays readable (status, resume, step 8).
func TestLW1GateAG01WithUnverifiedTeardownStaysReplayable(t *testing.T) {
	e := newE2E(t, d9live.ScopeGateA, nil)
	e.runner.Mode = "runner-fail"
	e.b.Controller.Observer = leakObs{e.sim}
	auth, authSHA := e.authorization(gateAModes, []string{"LATENCY_DEGRADATION"})
	_, runErr := e.b.Controller.Run(bounded(t), auth, authSHA)
	st, _, err := productionrun.Status(e.f.Cfg.Root, productionrun.ModeLive)
	if err != nil {
		t.Fatalf("the root no longer replays: %v (run: %v)", err, runErr)
	}
	g := st.Gen(2)
	if g == nil || !g.Closed || g.Closing.Outcome != productionrun.OutcomeStopped || (g.Closing.StopRule != "H08" && g.Closing.StopRule != "H09") {
		t.Fatalf("closing %+v (run: %v)", g, runErr)
	}
	if _, _, _, err := d9live.LastGateAStage(e.f.Cfg.Root); err != nil {
		t.Fatalf("step 8 cannot read the root: %v", err)
	}
}
