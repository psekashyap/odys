package d9live_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/fault/live"
)

// NF-GATE Track B (SYNTHETIC offline fixtures; nothing here is live).

// nfPilot is newPilot with a configuration edit before the build.
func nfPilot(t *testing.T, stopAfter int, edit func(*d9livetest.Fixture)) *pilot {
	t.Helper()
	f := d9livetest.New(t)
	fsv := f.WriteFirstStageValidation()
	f.Cfg.DQ.FirstStageValidation = &fsv
	edit(f)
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

// d9-run end to end: every episode stage hands arena-gate the pinned pilot
// authority (the fixture's is not the embedded anchor), re-hashed by the
// runner preflight; the approved PostgreSQL route and the provider opt-in
// reach no stage whose target is not PostgreSQL / a provider (here a
// HEALTHY and a workload_control fault episode, and the Gate-A stage).
func TestNFGateEpisodeStagesCarryThePinnedAuthorityAndNothingElse(t *testing.T) {
	pl := nfPilot(t, 3, func(f *d9livetest.Fixture) {
		f.Cfg.EpisodePGRoute = d9live.EpisodePGRoutePortForward
		f.Cfg.GateAPolicy.AllowProviderUnverified = true
		f.Cfg.Stage.ProviderQualifyOperator = "SYNTHETIC provider operator"
	})
	checkStatus(t, pl.b, "episode_pg_route", "PASS")
	// C6 M5: values inherited from the operator shell (runner.py overlays
	// experiment_env on its own environment) must be overridden in every
	// stage: each key is always present in experiment_env.
	const ambient = "INHERITED-FROM-OPERATOR-SHELL"
	scoped := []string{pilotgate.EnvPilotAuthority, pilotgate.EnvPilotAuthoritySHA256, pilotgate.EnvAllowProviderUnverified,
		pilotgate.EnvProviderQualifyOperator, pilotgate.EnvClusterUID, pilotgate.EnvSlotGateAReceipt}
	for _, k := range scoped {
		t.Setenv(k, ambient)
	}
	st, runErr := pl.run(t)
	if !errors.Is(runErr, productionrun.ErrStopped) || len(st.Stops) != 1 || st.Stops[0].Rule != "Q01" {
		t.Fatalf("run: %v; stops %+v", runErr, st.Stops)
	}
	ref := pl.f.Cfg.PilotAuthority
	episodes, receipts, nonEpisodes := 0, 0, 0
	for _, call := range pl.runner.Calls {
		step := call.Config["step"].(string)
		env := call.Config["experiment_env"].(map[string]any)
		pins := call.Config["preflight"].(map[string]any)["file_sha256"].(map[string]any)
		if env[live.EnvEpisodePGRoute] != "" {
			t.Fatalf("%s: route %v reached a non-PostgreSQL stage", step, env[live.EnvEpisodePGRoute])
		}
		for _, k := range scoped {
			if v, set := env[k]; !set || v == ambient {
				t.Fatalf("%s: %s is not overridden in the stage env (set=%t %v)", step, k, set, v)
			}
		}
		if !strings.HasSuffix(step, "-EPISODE") {
			nonEpisodes++
			for _, k := range scoped {
				if env[k] != "" {
					t.Fatalf("%s: a non-episode stage carries %s=%v", step, k, env[k])
				}
			}
			continue
		}
		episodes++
		if env[pilotgate.EnvPilotAuthority] != ref.Path || env[pilotgate.EnvPilotAuthoritySHA256] != ref.SHA256 || pins[ref.Path] != ref.SHA256 {
			t.Fatalf("%s: authority env %v pins %v, want %s %s", step, env, pins, ref.Path, ref.SHA256)
		}
		if env[pilotgate.EnvAllowProviderUnverified] != "" || env[pilotgate.EnvProviderQualifyOperator] != "" {
			t.Fatalf("%s: provider opt-in reached a non-provider episode: %v", step, env)
		}
		// The fault episode carries its admitted slot Gate-A receipt and the
		// named cluster UID; the HEALTHY episode carries neither.
		if r := env[pilotgate.EnvSlotGateAReceipt]; r != "" {
			receipts++
			if env[pilotgate.EnvClusterUID] != pl.f.Cfg.Environment.ClusterUID {
				t.Fatalf("%s: receipt %v with cluster UID %v, want %s", step, r, env[pilotgate.EnvClusterUID], pl.f.Cfg.Environment.ClusterUID)
			}
		} else if env[pilotgate.EnvClusterUID] != "" {
			t.Fatalf("%s: cluster UID %v without a Gate-A receipt", step, env[pilotgate.EnvClusterUID])
		}
	}
	if episodes != 2 || receipts != 1 || nonEpisodes == 0 {
		t.Fatalf("%d episode stages (%d with a Gate-A receipt), %d other stages", episodes, receipts, nonEpisodes)
	}
}

func TestNFGateRunConfigEpisodePGRoute(t *testing.T) {
	for _, v := range []string{"", d9live.EpisodePGRoutePortForward} {
		f := d9livetest.New(t)
		f.Cfg.EpisodePGRoute = v
		f.Save()
		inv := f.Invocation(d9live.ScopeCheck)
		inv.Getenv = func(string) string { return "" }
		b, err := d9live.Build(context.Background(), inv)
		if err != nil {
			t.Fatalf("%q refused: %v", v, err)
		}
		has := false
		for _, c := range b.Report.Checks {
			has = has || c.Name == "episode_pg_route"
		}
		if has != (v != "") {
			t.Fatalf("%q: episode_pg_route recorded %t", v, has)
		}
	}
	for _, v := range []string{"hostroute", "PORTFORWARD", "portforward ", "clusterip"} {
		f := d9livetest.New(t)
		f.Cfg.EpisodePGRoute = v
		f.Save()
		inv := f.Invocation(d9live.ScopeCheck)
		inv.Getenv = func(string) string { return "" }
		b, err := d9live.Build(context.Background(), inv)
		if !errors.Is(err, d9live.ErrRefused) {
			t.Fatalf("%q accepted", v)
		}
		checkStatus(t, b, "run_config", "REFUSED")
	}
	// The approved field never legitimises the ambient switch (NF14).
	f := d9livetest.New(t)
	f.Cfg.EpisodePGRoute = d9live.EpisodePGRoutePortForward
	f.Save()
	inv := f.Invocation(d9live.ScopeCheck)
	inv.Getenv = func(k string) string {
		if k == live.EnvEpisodePGRoute {
			return d9live.EpisodePGRoutePortForward
		}
		return ""
	}
	b, err := d9live.Build(context.Background(), inv)
	if !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("ambient route accepted under an approved field: %v", err)
	}
	checkStatus(t, b, "diagnostic_switches", "REFUSED")
}

func TestNFGateBuildBindsTheApprovedBadDeploy(t *testing.T) {
	bad := "sha256:" + strings.Repeat("1", 64)
	set := func(f *d9livetest.Fixture, withRecord bool) {
		p := f.Cfg.Stage.Families["F-BAD-DEPLOY"]
		p.BadDeployAllow = map[string]string{"deployment": "svc-003", "container": "arena-node", "image_reference": d9livetest.ImageRepo + "@" + bad, "image_digest": bad}
		if withRecord {
			p.QualExtra = map[string]any{"bad_deploy": map[string]any{"bad_images": map[string]any{"1": d9livetest.ImageRepo + "@" + bad},
				"variants":     map[string]any{"1": map[string]any{"variant": "bad-v1", "recipe_sha256": strings.Repeat("e", 64), "source_revision": d9livetest.Revision}},
				"min_replicas": 1}}
		}
		f.Cfg.Stage.Families["F-BAD-DEPLOY"] = p
		f.Save()
	}
	build := func(f *d9livetest.Fixture) (*d9live.Built, error) {
		inv := f.Invocation(d9live.ScopeCheck)
		inv.Getenv = func(string) string { return "" }
		return d9live.Build(context.Background(), inv)
	}
	f := d9livetest.New(t)
	f.Save()
	if b, err := build(f); err != nil || b.Controller.Cfg.D9.EpisodeBadDeploy != nil {
		t.Fatalf("no allowance: %v %+v", err, b.Controller.Cfg.D9.EpisodeBadDeploy)
	}
	set(f, true)
	b, err := build(f)
	if err != nil {
		t.Fatal(err)
	}
	checkStatus(t, b, "bad_deploy_episode_binding", "PASS")
	want := production.EpisodeBadDeploy{Number: "1", GoodImage: d9livetest.ImageRepo + "@" + d9livetest.ImageDigest, BadImage: d9livetest.ImageRepo + "@" + bad,
		Variant: "bad-v1", RecipeSHA256: strings.Repeat("e", 64), SourceRevision: d9livetest.Revision, MinReplicas: 1, AllowDeployment: "svc-003"}
	if got := b.Controller.Cfg.D9.EpisodeBadDeploy; got == nil || *got != want {
		t.Fatalf("controller binding %+v", got)
	}
	g := d9livetest.New(t)
	set(g, false)
	b, err = build(g)
	if !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("an allowance without its bad build record was accepted: %v", err)
	}
	checkStatus(t, b, "bad_deploy_episode_binding", "REFUSED")
}

// C6 M6: the provider operator name is validated with arena-gate's rule
// (exactly its trimmed form), so a padded name is refused at configuration
// time instead of at every provider episode after its Gate-A.
func TestNFGateRunConfigProviderOperatorIsExactlyTrimmed(t *testing.T) {
	f := d9livetest.New(t)
	f.Cfg.GateAPolicy.AllowProviderUnverified, f.Cfg.Stage.ProviderQualifyOperator = true, "SYNTHETIC provider operator"
	if err := f.Cfg.Validate(); err != nil {
		t.Fatalf("named operator refused: %v", err)
	}
	for _, op := range []string{"", " ", "SYNTHETIC provider operator ", " SYNTHETIC provider operator", "SYNTHETIC provider operator\n", "\tX"} {
		for _, allow := range []bool{true, false} {
			c := f.Cfg
			c.GateAPolicy.AllowProviderUnverified, c.Stage.ProviderQualifyOperator = allow, op
			err := c.Validate()
			if op == "" && !allow {
				if err != nil {
					t.Fatalf("no opt-in and no operator refused: %v", err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), "provider_qualify_operator") {
				t.Fatalf("operator %q (allow=%t) accepted: %v", op, allow, err)
			}
		}
	}
}
