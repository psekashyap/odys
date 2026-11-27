package d9live

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate"
)

// NF-GATE Track B items 1, 2, 4 and 5 on the d9live side (SYNTHETIC
// configurations; nothing runs).

func faultPlan(id string) production.SlotPlan { return production.SlotPlan{FaultIDs: []string{id}} }

func TestNFGateEpisodePGRouteOnlyInApprovedPostgresEpisodeStages(t *testing.T) {
	on := &StageRunner{L: &Launcher{Cfg: RunConfig{EpisodePGRoute: EpisodePGRoutePortForward}}}
	off := &StageRunner{L: &Launcher{Cfg: RunConfig{}}}
	if o := on.optIns(faultPlan("F-PG-LOCK-CONTENTION"), "postgresql"); o.PGRoute != EpisodePGRoutePortForward {
		t.Fatalf("approved route not set for the PostgreSQL episode: %+v", o)
	}
	for name, o := range map[string]episodeOptIns{
		"route not approved": off.optIns(faultPlan("F-PG-LOCK-CONTENTION"), "postgresql"),
		"redis target":       on.optIns(faultPlan("F-REDIS-LATENCY"), "redis"),
		"workload target":    on.optIns(faultPlan("F-SERVICE-LATENCY"), "workload_control"),
		"healthy episode":    on.optIns(production.SlotPlan{FaultIDs: []string{}}, ""),
	} {
		if o.PGRoute != "" {
			t.Fatalf("%s: route %q", name, o.PGRoute)
		}
	}
	// The stage environment: the ambient (or experiment-supplied) switch is
	// always cleared; only the approved stage field sets it.
	l := &Launcher{Cfg: RunConfig{EpisodePGRoute: EpisodePGRoutePortForward}}
	ambient := map[string]string{envEpisodePGRoute: EpisodePGRoutePortForward, DiagnosticSwitches[0]: "registry/minio:diag", "KEEP": "x"}
	env := l.runnerConfig(stageSpec{ExperimentEnv: ambient}, 60, "/go")["experiment_env"].(map[string]string)
	if env[envEpisodePGRoute] != "" || env[DiagnosticSwitches[0]] != "" || env["KEEP"] != "x" {
		t.Fatalf("stage env without the approved route %v", env)
	}
	env = l.runnerConfig(stageSpec{ExperimentEnv: ambient, EpisodePGRoute: EpisodePGRoutePortForward}, 60, "/go")["experiment_env"].(map[string]string)
	if env[envEpisodePGRoute] != EpisodePGRoutePortForward || env[DiagnosticSwitches[0]] != "" {
		t.Fatalf("stage env with the approved route %v", env)
	}
	// launch refuses a stage route the run configuration did not approve,
	// before anything else.
	for name, c := range map[string]struct{ cfg, sp string }{
		"not approved": {"", EpisodePGRoutePortForward},
		"other route":  {EpisodePGRoutePortForward, "hostroute"},
	} {
		l := &Launcher{Cfg: RunConfig{EpisodePGRoute: c.cfg}}
		if _, err := l.launch(context.Background(), stageSpec{EpisodePGRoute: c.sp}); !errors.Is(err, ErrStage) || !strings.Contains(err.Error(), "episode_pg_route") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestNFGateProviderOptInReachesOnlyProviderEpisodes(t *testing.T) {
	cfg := RunConfig{GateAPolicy: GateAPolicyConfig{AllowProviderUnverified: true}, Stage: StageConfig{ProviderQualifyOperator: "Named Operator"}}
	on, off := &StageRunner{L: &Launcher{Cfg: cfg}}, &StageRunner{L: &Launcher{Cfg: RunConfig{}}}
	for _, k := range []struct{ id, kind string }{{"F-KAFKA-CONSUMER-SLOWDOWN", "kafka"}, {"F-RABBIT-CONSUMER-SLOWDOWN", "rabbitmq"}, {"F-MINIO-LATENCY", "minio"}} {
		o := on.optIns(faultPlan(k.id), k.kind)
		env := map[string]string{}
		o.nfGateEnv(env, "", "")
		if o.Provider != k.id || env[pilotgate.EnvAllowProviderUnverified] != "true" || env[pilotgate.EnvProviderQualifyOperator] != "Named Operator" {
			t.Fatalf("%s: %+v %v", k.id, o, env)
		}
		o = off.optIns(faultPlan(k.id), k.kind)
		env = map[string]string{pilotgate.EnvAllowProviderUnverified: "true", pilotgate.EnvProviderQualifyOperator: "ambient"}
		o.nfGateEnv(env, "", "")
		if o.Provider != "" || env[pilotgate.EnvAllowProviderUnverified] != "" || env[pilotgate.EnvProviderQualifyOperator] != "" {
			t.Fatalf("%s without the opt-in: %+v %v", k.id, o, env)
		}
	}
	for name, o := range map[string]episodeOptIns{
		"non-provider fault": on.optIns(faultPlan("F-SERVICE-LATENCY"), "workload_control"),
		"healthy":            on.optIns(production.SlotPlan{}, ""),
	} {
		env := map[string]string{}
		o.nfGateEnv(env, "", "")
		if o.Provider != "" || env[pilotgate.EnvAllowProviderUnverified] != "" {
			t.Fatalf("%s: %+v %v", name, o, env)
		}
		if _, set := env[pilotgate.EnvAllowProviderUnverified]; !set {
			t.Fatalf("%s: the opt-in keys are not always set (an inherited value would pass through)", name)
		}
	}
}

func TestNFGatePilotAuthorityEnv(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, raw []byte) FileRef {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, raw, 0o444); err != nil {
			t.Fatal(err)
		}
		return FileRef{Path: p, SHA256: sha256Hex(raw)}
	}
	base, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(base.Raw, &m)
	m["authority_revision"] = production.PilotAuthorityRevisionCasePartitioned
	m["selector_version"] = production.PilotCaseSelectorVersion
	m["case_partition"] = map[string]any{"case_id": "nfgate-synthetic", "case_index": 0, "case_count": 2}
	raw3, _ := json.MarshalIndent(m, "", "  ")
	rev2, rev3 := write("rev2.json", base.Raw), write("rev3.json", raw3)
	plan := func(sha string) production.SlotPlan {
		return production.SlotPlan{Context: factory.CampaignContext{CampaignAuthoritySHA256: sha}}
	}
	run := func(ref FileRef) *StageRunner { return &StageRunner{L: &Launcher{Cfg: RunConfig{PilotAuthority: ref}}} }
	// The embedded anchor's bytes: arena-gate loads the embedded authority.
	if p, s, err := run(rev2).pilotAuthorityEnv(plan(rev2.SHA256)); err != nil || p != "" || s != "" {
		t.Fatalf("embedded bytes: %q %q %v", p, s, err)
	}
	// A revision-3 authority is passed by its pinned path and sha256.
	if p, s, err := run(rev3).pilotAuthorityEnv(plan(rev3.SHA256)); err != nil || p != rev3.Path || s != rev3.SHA256 {
		t.Fatalf("rev-3: %q %q %v", p, s, err)
	}
	if _, _, err := run(rev3).pilotAuthorityEnv(plan(rev2.SHA256)); err == nil {
		t.Fatal("an authority that is not the plan context's was passed")
	}
	moved := rev3
	moved.Path = filepath.Join(dir, "absent.json")
	if _, _, err := run(moved).pilotAuthorityEnv(plan(rev3.SHA256)); err == nil {
		t.Fatal("an unreadable authority was passed")
	}
	if err := os.Chmod(rev3.Path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rev3.Path, append(raw3, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run(rev3).pilotAuthorityEnv(plan(rev3.SHA256)); err == nil {
		t.Fatal("a changed authority file was passed")
	}
}

const nfRev = "fd139d4fa89e2925922474641e66d5c8f5c0aa37"

func nfBadDeployCfg() RunConfig {
	repo := "registry.example.invalid/retired-project/arena-dependencies/arena-runtime"
	bad := "sha256:" + strings.Repeat("1", 64)
	return RunConfig{
		Runtime: production.Runtime{GeneratorSHA: nfRev, ArenaImageRepository: repo, ArenaImageDigest: "sha256:" + strings.Repeat("2", 64)},
		Stage: StageConfig{Families: map[string]FamilyProfile{"F-BAD-DEPLOY": {TargetContainer: "arena-node",
			BadDeployAllow: map[string]string{"deployment": "svc-003", "container": "arena-node", "image_reference": repo + "@" + bad, "image_digest": bad},
			QualExtra: map[string]any{"bad_deploy": map[string]any{
				"bad_images":   map[string]any{"1": repo + "@" + bad},
				"variants":     map[string]any{"1": map[string]any{"variant": "bad-v1", "recipe_sha256": strings.Repeat("e", 64), "source_revision": nfRev}},
				"min_replicas": float64(1), "image_verify": "/x/IMAGE-VERIFY.json", "image_verify_sha256": strings.Repeat("a", 64)}}}}},
	}
}

func TestNFGateEpisodeBadDeployFromTheApprovedAllowance(t *testing.T) {
	if b, err := EpisodeBadDeploy(RunConfig{}); b != nil || err != nil {
		t.Fatalf("no allowance: %+v %v", b, err)
	}
	cfg := nfBadDeployCfg()
	b, err := EpisodeBadDeploy(cfg)
	if err != nil || b == nil {
		t.Fatal(err)
	}
	if b.Number != "1" || b.GoodImage != cfg.Runtime.ArenaImageRepository+"@"+cfg.Runtime.ArenaImageDigest ||
		b.BadImage != cfg.Stage.Families["F-BAD-DEPLOY"].BadDeployAllow["image_reference"] || b.Variant != "bad-v1" || b.MinReplicas != 1 || b.SourceRevision != nfRev {
		t.Fatalf("binding %+v", b)
	}
	qe := func(c *RunConfig) map[string]any {
		return c.Stage.Families["F-BAD-DEPLOY"].QualExtra["bad_deploy"].(map[string]any)
	}
	for name, mut := range map[string]func(*RunConfig){
		"no qual_extra": func(c *RunConfig) {
			p := c.Stage.Families["F-BAD-DEPLOY"]
			p.QualExtra = nil
			c.Stage.Families["F-BAD-DEPLOY"] = p
		},
		"allowance key missing":     func(c *RunConfig) { delete(c.Stage.Families["F-BAD-DEPLOY"].BadDeployAllow, "container") },
		"allowance extra key":       func(c *RunConfig) { c.Stage.Families["F-BAD-DEPLOY"].BadDeployAllow["namespace_uid"] = "x" },
		"allowance other container": func(c *RunConfig) { c.Stage.Families["F-BAD-DEPLOY"].BadDeployAllow["container"] = "sidecar" },
		"allowance other repository": func(c *RunConfig) {
			c.Stage.Families["F-BAD-DEPLOY"].BadDeployAllow["image_reference"] = "docker.io/library/x@" + c.Stage.Families["F-BAD-DEPLOY"].BadDeployAllow["image_digest"]
		},
		"allowance is the good image": func(c *RunConfig) {
			a := c.Stage.Families["F-BAD-DEPLOY"].BadDeployAllow
			a["image_digest"], a["image_reference"] = c.Runtime.ArenaImageDigest, c.Runtime.ArenaImageRepository+"@"+c.Runtime.ArenaImageDigest
		},
		"bad_images not the allowance": func(c *RunConfig) {
			qe(c)["bad_images"] = map[string]any{"1": c.Runtime.ArenaImageRepository + "@sha256:" + strings.Repeat("3", 64)}
		},
		"two variants": func(c *RunConfig) {
			qe(c)["variants"].(map[string]any)["2"] = map[string]any{"variant": "bad-v1"}
		},
		"variant number differs": func(c *RunConfig) {
			v := qe(c)["variants"].(map[string]any)
			v["2"] = v["1"]
			delete(v, "1")
		},
		"unregistered variant": func(c *RunConfig) { qe(c)["variants"].(map[string]any)["1"].(map[string]any)["variant"] = "bad-v9" },
		"other source revision": func(c *RunConfig) {
			qe(c)["variants"].(map[string]any)["1"].(map[string]any)["source_revision"] = strings.Repeat("9", 40)
		},
		"min replicas missing":    func(c *RunConfig) { delete(qe(c), "min_replicas") },
		"min replicas fractional": func(c *RunConfig) { qe(c)["min_replicas"] = 1.5 },
		"min replicas 0":          func(c *RunConfig) { qe(c)["min_replicas"] = float64(0) },
	} {
		c := nfBadDeployCfg()
		mut(&c)
		if b, err := EpisodeBadDeploy(c); err == nil || b != nil {
			t.Errorf("%s accepted: %+v", name, b)
		}
	}
}

// C6 M5: every stage env sets the stage-scoped D9 keys (empty unless the
// stage itself sets them), so runner.py's overlay never lets an inherited
// operator-shell value through; a stage that sets one keeps its value.
func TestNFGateStageEnvClearsStageScopedKeys(t *testing.T) {
	l := &Launcher{}
	env := l.runnerConfig(stageSpec{ExperimentEnv: map[string]string{"KEEP": "x"}}, 60, "/go")["experiment_env"].(map[string]string)
	for _, k := range stageScopedKeys {
		if v, set := env[k]; !set || v != "" {
			t.Fatalf("Gate-A-like stage: %s set=%t %q", k, set, v)
		}
	}
	if env["KEEP"] != "x" {
		t.Fatalf("stage env lost its own key: %v", env)
	}
	if env = l.runnerConfig(stageSpec{}, 60, "/go")["experiment_env"].(map[string]string); len(env) != len(stageScopedKeys)+len(DiagnosticSwitches)+1 { // +1: the MinIO image contract (C10)
		t.Fatalf("nil stage env: %v", env)
	}
	own := map[string]string{pilotgate.EnvSlotGateAReceipt: "/r/gate-a-receipt-envelope.json", pilotgate.EnvClusterUID: "uid-1"}
	episodeOptIns{Provider: "F-KAFKA-CONSUMER-SLOWDOWN", Operator: "Named Operator"}.nfGateEnv(own, "/a/authority.json", strings.Repeat("a", 64))
	env = l.runnerConfig(stageSpec{ExperimentEnv: own}, 60, "/go")["experiment_env"].(map[string]string)
	for k, v := range own {
		if env[k] != v {
			t.Fatalf("episode stage lost %s=%q: %v", k, v, env)
		}
	}
	if len(own) != len(stageScopedKeys) {
		t.Fatalf("the episode env sets %d of %d stage-scoped keys", len(own), len(stageScopedKeys))
	}
}
