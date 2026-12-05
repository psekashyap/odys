package d9live_test

// LW-1 offline tests of the Day 9 command path. Every live dependency is a
// SYNTHETIC stand-in (d9livetest); the stage tools, guard v4, dq_v4 tools,
// reference set and pilot authority base are the real repository files.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

func build(t *testing.T, f *d9livetest.Fixture, scope d9live.Scope) (*d9live.Built, error) {
	t.Helper()

	return d9live.Build(context.Background(), f.Invocation(scope))
}

func checkStatus(t *testing.T, b *d9live.Built, name, status string) d9live.Check {
	t.Helper()
	for _, c := range b.Report.Checks {
		if c.Name == name {
			if c.Status != status {
				t.Fatalf("check %s is %s (%s), want %s", name, c.Status, c.Detail, status)
			}
			return c
		}
	}
	t.Fatalf("no check %s in %+v", name, b.Report.Checks)

	return d9live.Check{}
}

// The positive offline control: a complete sealed configuration builds a
// D9 controller whose every seam is the real (non-test) implementation,
// the DQ authority is AUTHORITATIVE only through the recorded adoption,
// and the controller's own D9 preflight (checkPaths + checkD9) passes.
func TestLW1BuildCheckScopeConstructsEveryRealSeam(t *testing.T) {
	f := d9livetest.New(t)
	b, err := build(t, f, d9live.ScopeCheck)
	if err != nil {
		t.Fatalf("build: %v\n%+v", err, b.Report.Checks)
	}
	if b.Report.Verdict != "PASS" || b.Report.CampaignID != "D9_MULTISEED_PILOT_V1" {
		t.Fatalf("report %+v", b.Report)
	}
	checkStatus(t, b, "cluster_uid_observed", "NOT_OBSERVED_OFFLINE")
	checkStatus(t, b, "controller_d9_preflight", "PASS")
	checkStatus(t, b, "dq_authority", "PASS")
	c := b.Controller
	d := c.Cfg.D9
	if d == nil || c.Cfg.Params != nil || c.Cfg.Mode != productionrun.ModeLive || c.Cfg.Sealed.SHA256 != f.Pilot.SHA256 {
		t.Fatalf("controller config %+v", c.Cfg)
	}
	if _, ok := d.GateA.(*d9live.StageQualifier); !ok {
		t.Fatalf("Gate-A qualifier %T", d.GateA)
	}
	if _, ok := d.Guard.(*d9live.Guards); !ok {
		t.Fatalf("guard source %T", d.Guard)
	}
	if _, ok := d.ExternalDQ.(externaldq.CommandInvoker); !ok {
		t.Fatalf("external DQ %T", d.ExternalDQ)
	}
	if _, ok := d.Uploader.(d9live.CommandUploader); !ok {
		t.Fatalf("uploader %T", d.Uploader)
	}
	if _, ok := c.Runner.(*d9live.StageRunner); !ok {
		t.Fatalf("runner %T", c.Runner)
	}
	if d.DQAuthority.Status != externaldq.StatusAuthoritative || d.DQAuthority.Name != d9live.DQAuthorityV4 || !d.DQAuthority.ScenarioBound ||
		d.DQAuthority.Tools[externaldq.ToolDQ] != externaldq.AuthorityV4Proposed().Tools[externaldq.ToolDQ] {
		t.Fatalf("DQ authority %+v", d.DQAuthority)
	}
	if d.StopAfterGateA || d.QuiescenceTolerances != nil || d.Uploader.Principal() == d.Reader.Principal() {
		t.Fatalf("D9 %+v", d)
	}
	if c.Cfg.Binaries.ArenaGateSHA256 != f.Cfg.Binaries.ArenaGate.SHA256 || c.Cfg.GateBuild.VCSRevision != d9livetest.Revision {
		t.Fatalf("binaries %+v build %+v", c.Cfg.Binaries, c.Cfg.GateBuild)
	}
	if len(b.Report.Families) != 9 {
		t.Fatalf("families %v (the configuration profiles all nine)", b.Report.Families)
	}
	// The Gate-A-only scope sets the controller's stop-after-Gate-A.
	b2, err := build(t, f, d9live.ScopeGateA)
	if err != nil || !b2.Controller.Cfg.D9.StopAfterGateA {
		t.Fatalf("gate-a scope: %v %+v", err, b2.Report.Checks)
	}
	checkStatus(t, b2, "cluster_uid_observed", "PASS")
}

// Negative controls: each unsafe or incomplete input refuses the build
// (fail closed) with the named check, before any ledger record.
func TestLW1BuildRefusesUnsafeInputs(t *testing.T) {
	cases := []struct {
		name  string
		scope d9live.Scope
		edit  func(f *d9livetest.Fixture)
		check string
	}{
		{"no dq_v4 adoption recorded (PROPOSED stays non-deciding)", d9live.ScopeCheck, func(f *d9livetest.Fixture) { f.Cfg.DQ.Adoption = nil }, "dq_authority"},
		{"adoption restates another pin", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			a := f.WriteAdoption(func(a *d9live.Adoption) {
				a.Tools = map[externaldq.Tool]string{externaldq.ToolDQ: strings.Repeat("0", 64), externaldq.ToolEligibility: a.Tools[externaldq.ToolEligibility],
					externaldq.ToolCorpusBuild: a.Tools[externaldq.ToolCorpusBuild]}
			})
			f.Cfg.DQ.Adoption = &a
		}, "dq_authority"},
		{"adoption by no named human", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			a := f.WriteAdoption(func(a *d9live.Adoption) { a.ApproverIsHuman = false })
			f.Cfg.DQ.Adoption = &a
		}, "dq_authority"},
		{"adoption does not require the first-stage validation", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			a := f.WriteAdoption(func(a *d9live.Adoption) { a.FirstStageValidationRequired = false })
			f.Cfg.DQ.Adoption = &a
		}, "dq_authority"},
		{"v1 tools (reject every D9 slot) are not selectable", d9live.ScopeCheck, func(f *d9livetest.Fixture) { f.Cfg.DQ.Authority = "day8-session-v5-v1" }, "run_config"},
		{"v2 tools (accept missing evidence) are not selectable", d9live.ScopeCheck, func(f *d9livetest.Fixture) { f.Cfg.DQ.Authority = "c7-agent-b-dq-v2-PROPOSED" }, "run_config"},
		{"dq tool dir is not the pinned v4 bytes", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.DQ.ToolDir = filepath.Join(f.Repo, "tools", "day9", "dq3")
		}, "dq_authority"},
		{"v3 tools (refuse every D9 healthy slot, LW-2) are not selectable", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.DQ.Authority, f.Cfg.DQ.ToolDir = d9live.DQAuthorityV3, filepath.Join(f.Repo, "tools", "day9", "dq3")
		}, "run_config"},
		{"an adoption of the v3 pins is not an adoption of v4", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			v3 := externaldq.AuthorityV3Proposed()
			a := f.WriteAdoption(func(a *d9live.Adoption) {
				a.Adopts, a.Tools, a.FileNames, a.DQSchema, a.EligibilitySchema = v3.Name, v3.Tools, v3.FileNames, v3.DQSchema, v3.EligibilitySchema
			})
			f.Cfg.DQ.Adoption = &a
		}, "dq_authority"},
		{"the stage toolchain has no launcher (LW-2)", d9live.ScopeCheck, func(f *d9livetest.Fixture) { delete(f.Cfg.Stage.Tools, d9live.ToolLaunchV2) }, "run_config"},
		{"the launcher is not a readable regular file (measured, not pinned)", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.Stage.Tools[d9live.ToolLaunchV2] = filepath.Join(f.Cfg.Root, "no-such-launcher.py")
		}, "stage_toolchain"},
		{"named cluster is not the authority's cohort", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.Environment.ClusterUID = "00000000-0000-0000-0000-000000000000"
		}, "pilot_authority"},
		{"observed cluster UID differs (wrong cluster)", d9live.ScopeGateA, func(f *d9livetest.Fixture) {
			f.ObservedUID = "11111111-1111-1111-1111-111111111111"
		}, "cluster_uid_observed"},
		{"slot budget UNSET (no human pre-registration)", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			raw := d9livetest.PreregisteredPilotRaw(t, false)
			p := filepath.Join(f.Dir, "authority", "embedded-unset.json")
			if err := os.WriteFile(p, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			f.Cfg.PilotAuthority = d9live.FileRef{Path: p, SHA256: sha(raw)}
		}, "slot_budget"},
		{"tampered stage tool", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.Stage.Tools[d9live.ToolGuard] = filepath.Join(f.Repo, "day8eng", "regress", "cp-prep", "tools", "guard.py")
		}, "stage_toolchain"},
		{"arena-gate vcs_modified", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			b := f.Builds[f.Cfg.Binaries.ArenaGate.Path]
			b.VCSModified = true
			f.Builds[f.Cfg.Binaries.ArenaGate.Path] = b
		}, "arena_gate"},
		{"arena-gate is another revision", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			b := f.Builds[f.Cfg.Binaries.ArenaGate.Path]
			b.VCSRevision = strings.Repeat("a", 40)
			f.Builds[f.Cfg.Binaries.ArenaGate.Path] = b
		}, "arena_gate"},
		{"this executable is not the pinned one", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.Binaries.ArenaFactoryProductionSHA256 = strings.Repeat("9", 64)
		}, "arena_factory_production"},
		{"custody reader binary drifted", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			if err := os.WriteFile(f.Cfg.Custody.Reader.Binary.Path, []byte("drift"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "custody_reader"},
		{"custody principals equal", d9live.ScopeCheck, func(f *d9livetest.Fixture) { f.Cfg.Custody.Reader.Principal = d9livetest.Writer }, "run_config"},
		{"custody prefixes overlap (truth isolation)", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.Custody.EvaluatorPrivatePrefix = f.Cfg.Custody.UploadPrefix + "-private"
		}, "run_config"},
		{"quiescence tolerances without the export (C10)", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.QuiescenceTolerances, f.Cfg.Stage.ExportProm = &d9live.FileRef{Path: "/q01/tolerances.json", SHA256: strings.Repeat("a", 64)}, false
		}, "run_config"},
		{"quiescence tolerances not the pinned file (C10)", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.QuiescenceTolerances, f.Cfg.Stage.ExportProm = &d9live.FileRef{Path: "/q01/absent.json", SHA256: strings.Repeat("a", 64)}, true
		}, "q01_tolerances"},
		{"guard wall clock configured", d9live.ScopeCheck, func(f *d9livetest.Fixture) { f.Cfg.Stage.Operational["wall_clock_s"] = 99999 }, "run_config"},
		{"guard floor weakened", d9live.ScopeCheck, func(f *d9livetest.Fixture) { f.Cfg.Stage.Floors["disk_floor_gib"] = 1 }, "run_config"},
		{"root inside H27/Day 7 state", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			f.Cfg.Root = "/home/odys/arena-day7-state/factory-v4-production-v1"
		}, "run_config"},
		{"root inside a relocated historical tree", d9live.ScopeCheck, func(f *d9livetest.Fixture) { f.Cfg.Root = "/Users/x/arena-day7-state/p" }, "run_config"},
		{"pilot scope without the first-stage validation (R1-F12)", d9live.ScopePilot, func(*d9livetest.Fixture) {}, "dq_first_stage_validation"},
		{"the D7/H27 authority as the pilot authority", d9live.ScopeCheck, func(f *d9livetest.Fixture) {
			raw, err := os.ReadFile(filepath.Join(f.Repo, "arena", "internal", "factory", "production", "configs", "D7F4_CONTINUOUS_PRODUCTION_V1.json"))
			if err != nil {
				t.Skipf("D7 authority file: %v", err)
			}
			p := filepath.Join(f.Dir, "authority", "d7.json")
			if err := os.WriteFile(p, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			f.Cfg.PilotAuthority = d9live.FileRef{Path: p, SHA256: sha(raw)}
		}, "pilot_authority"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := d9livetest.New(t)
			tc.edit(f)
			f.Save()
			b, err := build(t, f, tc.scope)
			if !errors.Is(err, d9live.ErrRefused) || b.Report.Verdict != "REFUSED" {
				t.Fatalf("not refused: %v %+v", err, b.Report)
			}
			checkStatus(t, b, tc.check, "REFUSED")
			if _, err := os.Stat(filepath.Join(f.Cfg.Root, "ledger")); err == nil {
				t.Fatal("a refused build wrote a ledger")
			}
		})
	}
}

// A stale or edited run configuration (its pin no longer matches) and a
// pin that is not a sha256 refuse before anything is read.
func TestLW1BuildRefusesAStaleConfigurationPin(t *testing.T) {
	f := d9livetest.New(t)
	inv := f.Invocation(d9live.ScopeCheck)
	inv.ConfigSHA256 = strings.Repeat("a", 64)
	b, err := d9live.Build(context.Background(), inv)
	if !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("stale pin: %v", err)
	}
	checkStatus(t, b, "run_config", "REFUSED")
	raw, _ := os.ReadFile(f.CfgPath)
	if err := os.WriteFile(f.CfgPath, append(raw, ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d9live.Build(context.Background(), f.Invocation(d9live.ScopeCheck)); !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("edited config: %v", err)
	}
	var unknown map[string]any
	_ = json.Unmarshal(raw, &unknown)
	unknown["extra_field"] = 1
	raw2, _ := json.Marshal(unknown)
	if err := os.WriteFile(f.CfgPath, raw2, 0o644); err != nil {
		t.Fatal(err)
	}
	inv.ConfigSHA256 = sha(raw2)
	if b, err := d9live.Build(context.Background(), inv); !errors.Is(err, d9live.ErrRefused) || !strings.Contains(b.Report.Checks[0].Detail, "unknown field") {
		t.Fatalf("unknown field: %v", err)
	}
}

// A live scope without an observer or without the authorization refuses.
func TestLW1LiveScopeNeedsTheOwnedCluster(t *testing.T) {
	f := d9livetest.New(t)
	inv := f.Invocation(d9live.ScopeGateA)
	inv.ObserveClusterUID = nil
	if _, err := d9live.Build(context.Background(), inv); !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("no observer: %v", err)
	}
	inv = f.Invocation(d9live.ScopeGateA)
	inv.ObserveClusterUID = func(context.Context, string, string) (string, error) {
		return "33333333-3333-3333-3333-333333333333", nil
	}
	if b, err := d9live.Build(context.Background(), inv); !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("another cluster: %v", err)
	} else {
		checkStatus(t, b, "cluster_uid_observed", "REFUSED")
	}
	inv = f.Invocation(d9live.ScopeGateA)
	inv.ObserveClusterUID = func(context.Context, string, string) (string, error) { return "", errors.New("SYNTHETIC unreachable") }
	if b, err := d9live.Build(context.Background(), inv); !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("unreachable cluster: %v", err)
	} else {
		checkStatus(t, b, "cluster_uid_observed", "REFUSED")
	}
}

// Crash/restart protection: a root is bound once to one configuration,
// scope, build and environment; a resume needs the binding; a foreign
// ledger is never adopted.
func TestLW1RootBindingProtectsRestart(t *testing.T) {
	f := d9livetest.New(t)
	b, err := build(t, f, d9live.ScopeGateA)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Bind(true); !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("resume of an unbound root: %v", err)
	}
	if err := b.Bind(false); err != nil {
		t.Fatal(err)
	}
	if err := b.Bind(true); err != nil {
		t.Fatalf("identical resume binding: %v", err)
	}
	// Another scope on the same root.
	bp, err := build(t, f, d9live.ScopeCheck)
	if err != nil {
		t.Fatal(err)
	}
	bp.Report.Scope = d9live.ScopePilot
	if err := bp.Bind(false); !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("other scope: %v", err)
	}
	// Another configuration (a different cluster context) on the same root.
	f.Cfg.Stage.HeartbeatStaleSeconds = 60
	f.Save()
	b3, err := build(t, f, d9live.ScopeGateA)
	if err != nil {
		t.Fatal(err)
	}
	if err := b3.Bind(false); !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("other configuration: %v", err)
	}
	// A root that has a ledger but no binding.
	g := d9livetest.New(t)
	if err := os.MkdirAll(filepath.Join(g.Cfg.Root, "ledger"), 0o700); err != nil {
		t.Fatal(err)
	}
	bg, err := build(t, g, d9live.ScopeGateA)
	if err != nil {
		t.Fatal(err)
	}
	if err := bg.Bind(false); !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("foreign ledger: %v", err)
	}
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// Running on the cluster ODYS created is the consent: a live scope builds on
// the observed owned cluster with no named operator or authorization, and a
// provider family needs only the run configuration's policy.
func TestLiveScopeNeedsNoNamedOperator(t *testing.T) {
	f := d9livetest.New(t)
	f.Cfg.GateAPolicy.AllowProviderUnverified = true
	f.Save()
	b, err := d9live.Build(context.Background(), f.Invocation(d9live.ScopeGateA))
	if err != nil {
		t.Fatalf("live scope on the owned cluster refused: %v %+v", err, b.Report)
	}
	checkStatus(t, b, "cluster_uid_observed", "PASS")
	for _, c := range b.Report.Checks {
		if c.Name == "authorization" {
			t.Fatalf("an authorization check remains: %+v", c)
		}
	}
	raw, err := os.ReadFile(f.CfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "provider_qualify_operator") {
		t.Fatal("the run configuration still carries a provider operator")
	}
}
