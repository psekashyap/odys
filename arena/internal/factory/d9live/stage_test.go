package d9live_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

// The Day 8 configuration key sets (from the sealed Day 8 packages
// day8-live05-c2-pkg-v1 S1-G1 / S1-G2 RUNNER.json and QUAL-DRIVER.json):
// the generated configurations must be exactly what the unchanged tools
// read.
var (
	day8RunnerKeys = []string{"classification", "consecutive", "experiment_argv", "experiment_env", "front_door_service", "guard", "heartbeat_stale_s",
		"image_digest", "image_reference", "interval_s", "kube_context", "kubectl", "live", "make_dirs", "min_running_containers", "namespace", "operator_go",
		"preflight", "prometheus_portforward", "prometheus_url", "runtime_containers", "state_dir", "step", "system_namespaces", "thresholds"}
	day8ThresholdKeys = []string{"abort_wait_s", "cleanup_wait_s", "cumulative_http_requests_max", "disk_floor_gib", "downstream_retry_rps_max", "ingress_rps_max",
		"internal_http_rps_max", "mem_available_floor_gib", "queue_depth_max", "startup_timeout_s", "teardown_timeout_s", "trace_max_spans",
		"trace_retained_fraction_max", "wall_clock_s"}
	day8PreflightKeys = []string{"cluster_uid", "disk_free_floor_gib", "file_sha256", "image_on_nodes", "no_other_arena_processes", "nodes"}
	day8L1A3Keys      = []string{"actuator", "arena_ctl", "arena_ctl_sha256", "arena_gate", "arena_gate_sha256", "candidate_revision", "child_unwind_s", "cluster_uid",
		"deploy_args", "deploy_timeout_s", "destroy_timeout_s", "evidence_root", "expected_build_provenance", "expected_world_bundle_sha256", "family",
		"gatea_authority_sha256", "gatea_tool", "gatea_tool_sha256", "image_digest", "image_repository", "kube_context", "kubectl", "namespace", "note", "out_dir",
		"params", "phase_sec", "ready_poll_s", "ready_polls", "receipt_dir", "regime", "seed", "target_deployment", "target_fact", "target_ref"}
	day8V5Extra = []string{"d8lv3_tool", "d8lv3_tool_sha256", "operator_go", "pg_dsn_env", "pg_service", "probe_mode", "provider_opt_in", "replacement_timeout_sec",
		"target_container", "target_kind", "target_slot"}
)

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

func sorted(xs ...[]string) []string {
	var out []string
	for _, x := range xs {
		out = append(out, x...)
	}
	sort.Strings(out)

	return out
}

func readJSONMap(t *testing.T, p string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}

	return m
}

// stageCase is one slot Gate-A request over the fixture.
type stageCase struct {
	f      *d9livetest.Fixture
	b      *d9live.Built
	q      *d9live.StageQualifier
	runner *d9livetest.Runner
	req    slotgatea.Request
	policy slotgatea.Policy
}

func newStage(t *testing.T, actuatorID, family string, mode string) *stageCase {
	t.Helper()
	f := d9livetest.New(t)
	if actuatorID == "F-KAFKA-CONSUMER-SLOWDOWN" {
		f.Cfg.GateAPolicy.AllowProviderUnverified = true
		f.Save()
	}
	runner := &d9livetest.Runner{Mode: mode}
	inv := f.Invocation(d9live.ScopeGateA)
	inv.Exec = runner.Exec
	b, err := d9live.Build(context.Background(), inv)
	if err != nil {
		t.Fatalf("build: %v %+v", err, b.Report.Checks)
	}
	q := b.Controller.Cfg.D9.GateA.(*d9live.StageQualifier)
	q.Judge = d9livetest.Judge{}
	w := slotgatea.World{EpisodeID: "ep-0123456789abcdef0123", Seed: 91000123, Regime: "small_sparse", LoadProfile: "HEALTHY_NORMAL"}
	j, _ := d9livetest.Judge{}.Judge(w.Regime, w.Seed, w.LoadProfile, w.EpisodeID)
	fam, ok := slotgatea.FamilyFor(actuatorID)
	if !ok {
		t.Fatal(actuatorID)
	}
	var svc, slot string
	for _, x := range j.Targets {
		if x.Family == family || (family == "KAFKA_CONSUMER_SLOWDOWN" && x.Family == "SERVICE_ERROR") {
			svc, slot = x.Service, x.Slot
			if family == "KAFKA_CONSUMER_SLOWDOWN" {
				slot = ""
			}
			break
		}
	}
	params := map[string]int64{}
	if pf, ok := f.Pilot.Authority.Family(family); ok {
		for k, v := range pf.Ladder[0] {
			params[k] = v
		}
	} else {
		for name, p := range fam.Params {
			params[name] = p.Min
		}
	}
	gb := b.Controller.Cfg.GateBuild
	want := slotgatea.Binding{BuildSHA256: gb.ExecutableSHA256, GoVersion: gb.GoVersion, Revision: gb.VCSRevision, KubeContext: f.Cfg.Environment.KubeContext,
		ClusterUID: f.Cfg.Environment.ClusterUID, WorldBundleSHA256: j.WorldBundleSHA256, ActuatorID: actuatorID, Family: family,
		Target: slotgatea.Target{Kind: fam.TargetKind, Service: svc, Slot: slot}, Params: params}
	dir := filepath.Join(f.Cfg.Root, "episodes", "P000002", "gate-a")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pol := slotgatea.DefaultPolicy()
	pol.AllowProviderUnverified = f.Cfg.GateAPolicy.AllowProviderUnverified

	return &stageCase{f: f, b: b, q: q, runner: runner, policy: pol,
		req: slotgatea.Request{Want: want, EvidenceDir: dir, Deadline: time.Now().Add(50 * time.Minute), World: w}}
}

// The live Qualifier's stage, judged by the real slotgatea admission:
// QUALIFIED for the exact binding, sealed by custody, configurations in the
// exact Day 8 key sets, the guard verdict accepted by the real guardbridge.
func TestLW1StageQualifierProducesAnAdmissibleSealedStage(t *testing.T) {
	s := newStage(t, "F-SERVICE-LATENCY", "LATENCY_DEGRADATION", "")
	v := slotgatea.RunSlot(context.Background(), s.q, s.req, s.policy, time.Now)
	if !v.Admitted() || v.State != slotgatea.GateAQualified || v.SealSHA256 == "" {
		t.Fatalf("verdict %+v", v)
	}
	dir := s.req.EvidenceDir
	pin, err := os.ReadFile(d9live.SealPinPath(dir))
	if err != nil || strings.TrimSpace(string(pin)) != v.SealSHA256 {
		t.Fatalf("seal pin %q, verdict seal %s: %v", pin, v.SealSHA256, err)
	}
	if cv := custody.Reverify(dir, v.SealSHA256); !cv.OK() {
		t.Fatalf("custody re-verify %+v", cv)
	}
	if len(s.runner.Calls) != 1 {
		t.Fatalf("%d runner calls (one attempt only)", len(s.runner.Calls))
	}
	rc := readJSONMap(t, filepath.Join(dir, "config", "RUNNER.json"))
	if got := keys(rc); !reflect.DeepEqual(got, day8RunnerKeys) {
		t.Fatalf("runner config keys\n got %v\nwant %v", got, day8RunnerKeys)
	}
	th := rc["thresholds"].(map[string]any)
	if got := keys(th); !reflect.DeepEqual(got, day8ThresholdKeys) {
		t.Fatalf("threshold keys %v", got)
	}
	if got := keys(rc["preflight"].(map[string]any)); !reflect.DeepEqual(got, day8PreflightKeys) {
		t.Fatalf("preflight keys %v", got)
	}
	if !strings.HasPrefix(rc["namespace"].(string), "arena-ep-") {
		t.Fatalf("Gate-A world namespace %v is not in the pilot's observed form", rc["namespace"])
	}
	if rc["guard"] != s.f.Cfg.Stage.Tools[d9live.ToolGuard] || rc["live"] != true || rc["interval_s"] != 15.0 || rc["consecutive"] != 2.0 ||
		rc["namespace"] != "arena-"+d9live.GateAWorldEpisodeID(s.req.World.EpisodeID) || rc["step"] != "D9-P000002-GATE-A" {
		t.Fatalf("runner config %v", rc)
	}
	if w := th["wall_clock_s"].(float64); w <= 0 || w > 50*60 {
		t.Fatalf("guard wall clock %v is not the slot's remaining Gate-A budget", w)
	}
	q := readJSONMap(t, filepath.Join(dir, "config", "QUAL-DRIVER.json"))
	if got := keys(q); !reflect.DeepEqual(got, day8L1A3Keys) {
		t.Fatalf("workload_control driver keys\n got %v\nwant %v", got, day8L1A3Keys)
	}
	argv := toS(rc["experiment_argv"])
	if len(argv) != 4 || argv[2] != s.f.Cfg.Stage.Tools[d9live.ToolDriverL1A3] || argv[3] != filepath.Join(dir, "config", "QUAL-DRIVER.json") {
		t.Fatalf("experiment argv %v", argv)
	}
	spec := production.EpisodeSpec(s.f.Pilot.Authority.JudgeAuthority(), s.f.Cfg.Runtime, "small_sparse", 91000123, "HEALTHY_NORMAL", d9live.GateAWorldEpisodeID(s.req.World.EpisodeID))
	if !reflect.DeepEqual(toS(q["deploy_args"]), spec.Args()) || q["expected_world_bundle_sha256"] != s.req.Want.WorldBundleSHA256 ||
		q["cluster_uid"] != s.f.Cfg.Environment.ClusterUID || q["arena_gate_sha256"] != s.f.Cfg.Binaries.ArenaGate.SHA256 {
		t.Fatalf("driver config %v", q)
	}
	pins := rc["preflight"].(map[string]any)["file_sha256"].(map[string]any)
	for _, p := range []string{s.f.Cfg.Stage.Tools[d9live.ToolRunner], s.f.Cfg.Stage.Tools[d9live.ToolGuard], s.f.Cfg.Stage.Tools[d9live.ToolDriverL1A3],
		s.f.Cfg.Binaries.ArenaGate.Path, s.f.Cfg.Binaries.ArenaCtl.Path, filepath.Join(dir, "config", "QUAL-DRIVER.json")} {
		if _, ok := pins[p]; !ok {
			t.Fatalf("runner preflight does not re-hash %s", p)
		}
	}
	gv := s.b.Controller.Cfg.D9.Guard.Verdict(2, productionrun.GuardStepGateA, time.Now().Add(-time.Hour), time.Now().Add(time.Minute))
	if !gv.OK() || gv.Outcome != guardbridge.OutcomeExited || !gv.CleanupVerified {
		t.Fatalf("guard verdict %+v", gv)
	}
	// A second Qualify of the same slot never re-runs the stage.
	if err := s.q.Qualify(context.Background(), s.req); err == nil || len(s.runner.Calls) != 1 {
		t.Fatalf("second attempt: %v calls=%d", err, len(s.runner.Calls))
	}
}

func toS(v any) []string {
	xs, _ := v.([]any)
	out := []string{}
	for _, x := range xs {
		s, _ := x.(string)
		out = append(out, s)
	}

	return out
}

// The v5 (redis) and Kafka drivers get the Day 8 v4 field set; a provider
// family needs and records the named human opt-in.
func TestLW1StageQualifierDriverConfigsForOtherFamilies(t *testing.T) {
	s := newStage(t, "F-REDIS-LATENCY", "REDIS_SLOW", "")
	if v := slotgatea.RunSlot(context.Background(), s.q, s.req, s.policy, time.Now); !v.Admitted() {
		t.Fatalf("redis verdict %+v", v)
	}
	q := readJSONMap(t, filepath.Join(s.req.EvidenceDir, "config", "QUAL-DRIVER.json"))
	if got := keys(q); !reflect.DeepEqual(got, sorted(day8L1A3Keys, day8V5Extra)) {
		t.Fatalf("v5 driver keys %v", got)
	}
	if q["probe_mode"] != "pod" || q["target_kind"] != "redis" || q["provider_opt_in"] != false {
		t.Fatalf("v5 driver %v", q)
	}
	rc := readJSONMap(t, filepath.Join(s.req.EvidenceDir, "config", "RUNNER.json"))
	if toS(rc["experiment_argv"])[2] != s.f.Cfg.Stage.Tools[d9live.ToolDriverV5] {
		t.Fatalf("redis uses %v", rc["experiment_argv"])
	}
	k := newStage(t, "F-KAFKA-CONSUMER-SLOWDOWN", "KAFKA_CONSUMER_SLOWDOWN", "")
	_ = k.q.Qualify(context.Background(), k.req)
	kq := readJSONMap(t, filepath.Join(k.req.EvidenceDir, "config", "QUAL-DRIVER.json"))
	if kq["provider_opt_in"] != true || toS(readJSONMap(t, filepath.Join(k.req.EvidenceDir, "config", "RUNNER.json"))["experiment_argv"])[2] !=
		k.f.Cfg.Stage.Tools[d9live.ToolDriverKafka] {
		t.Fatalf("kafka driver %v", kq)
	}
	g := readJSONMap(t, filepath.Join(k.req.EvidenceDir, "config", "OPERATOR-GO.json"))
	if g["provider_actuator"] != "F-KAFKA-CONSUMER-SLOWDOWN" {
		t.Fatalf("GO %v", g)
	}
	// The GO record binds the step to its configuration; it names no
	// person and carries no approval.
	for _, k := range []string{"provider_qualify_operator", "operator", "authorization_sha256"} {
		if _, ok := g[k]; ok {
			t.Fatalf("GO record carries %s: %v", k, g)
		}
	}
}

// Fail-closed stage refusals: nothing is deployed (no runner call, the
// evidence directory is untouched) for an unsafe request; a stage that ran
// and failed is sealed and never qualifies.
func TestLW1StageQualifierRefusesBeforeDeploy(t *testing.T) {
	for name, edit := range map[string]func(s *stageCase){
		"the request's world re-judges to another bundle": func(s *stageCase) { s.req.Want.WorldBundleSHA256 = strings.Repeat("b", 64) },
		"the request names another world (seed)":          func(s *stageCase) { s.req.World.Seed++ },
		"no sealed world in the request":                  func(s *stageCase) { s.req.World = slotgatea.World{} },
		"binding for another cluster":                     func(s *stageCase) { s.req.Want.ClusterUID = "22222222-2222-2222-2222-222222222222" },
		"binding for another build":                       func(s *stageCase) { s.req.Want.BuildSHA256 = strings.Repeat("e", 64) },
		"deadline already passed (no wall clock)":         func(s *stageCase) { s.req.Deadline = time.Now().Add(-time.Second) },
		"no target fact for the target":                   func(s *stageCase) { s.req.Want.Target.Service = "svc-999" },
		"no family profile in the run configuration":      func(s *stageCase) { delete(s.q.L.Cfg.Stage.Families, "F-SERVICE-LATENCY") },
		"a Gate-A world the host observation cannot see":  func(s *stageCase) { s.q.L.Cfg.Host.WorldNamespaceRE = "^arena-d6-" },
		"a stage tool changed after the configuration was built": func(s *stageCase) {
			if err := os.WriteFile(s.f.Cfg.Stage.GateATool.Path, []byte("drift"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"the evidence directory is not empty": func(s *stageCase) {
			_ = os.WriteFile(filepath.Join(s.req.EvidenceDir, "stale.json"), []byte("{}"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStage(t, "F-SERVICE-LATENCY", "LATENCY_DEGRADATION", "")
			edit(s)
			before, _ := os.ReadDir(s.req.EvidenceDir)
			v := slotgatea.RunSlot(context.Background(), s.q, s.req, s.policy, time.Now)
			if v.Admitted() || len(s.runner.Calls) != 0 {
				t.Fatalf("verdict %+v calls=%d", v, len(s.runner.Calls))
			}
			after, _ := os.ReadDir(s.req.EvidenceDir)
			if len(after) != len(before) {
				t.Fatalf("the refused stage wrote %d entries", len(after)-len(before))
			}
		})
	}
	// A provider family without the named human opt-in.
	s := newStage(t, "F-SERVICE-LATENCY", "LATENCY_DEGRADATION", "")
	s.req.Want.ActuatorID, s.req.Want.Family, s.req.Want.Target.Kind = "F-MINIO-LATENCY", "MINIO_LATENCY", "minio"
	if err := s.q.Qualify(context.Background(), s.req); !errors.Is(err, d9live.ErrQualify) || len(s.runner.Calls) != 0 {
		t.Fatalf("provider family without opt-in: %v", err)
	}
}

func TestLW1StageQualifierFailedStagesNeverQualify(t *testing.T) {
	for mode, want := range map[string]struct {
		rule  string
		guard string
	}{
		"abort":       {"G01", guardbridge.RuleCeilingBreach},
		"cleanup":     {"G01", guardbridge.RuleCeilingBreach},
		"runner-fail": {"G01", guardbridge.RuleVerdictMissing},
		"wrong-world": {"G02", ""},
	} {
		t.Run(mode, func(t *testing.T) {
			s := newStage(t, "F-SERVICE-LATENCY", "LATENCY_DEGRADATION", mode)
			v := slotgatea.RunSlot(context.Background(), s.q, s.req, s.policy, time.Now)
			if v.Admitted() || v.RuleID != want.rule {
				t.Fatalf("verdict %+v, want %s", v, want.rule)
			}
			if _, err := os.Stat(filepath.Join(s.req.EvidenceDir, custody.ManifestName)); err != nil {
				t.Fatalf("a stage that ran was not sealed: %v", err)
			}
			if want.guard != "" {
				gv := s.b.Controller.Cfg.D9.Guard.Verdict(2, productionrun.GuardStepGateA, time.Now().Add(-time.Hour), time.Now().Add(time.Minute))
				if gv.RuleID != want.guard {
					t.Fatalf("guard verdict %+v, want %s", gv, want.guard)
				}
			}
		})
	}
}

// The guard source: no registered step is never a verdict (B04); the
// heartbeat check tolerates only the start grace and then the stale bound.
func TestLW1GuardsFailClosed(t *testing.T) {
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	g := &d9live.Guards{Layout: production.Layout{Root: t.TempDir()}, HeartbeatStale: 45 * time.Second, StartGrace: 300 * time.Second,
		MaxAge: 15 * time.Minute, Now: func() time.Time { return now }}
	if v := g.Verdict(7, productionrun.GuardStepEpisode, now.Add(-time.Hour), now); v.RuleID != guardbridge.RuleVerdictMissing {
		t.Fatalf("unregistered verdict %+v", v)
	}
	if err := g.Live(7, productionrun.GuardStepEpisode); err != nil {
		t.Fatalf("first check within grace: %v", err)
	}
	now = now.Add(301 * time.Second)
	if err := g.Live(7, productionrun.GuardStepEpisode); err == nil {
		t.Fatal("no guard after the start grace was accepted")
	}
	if _, err := g.StageDir(7, "other"); err == nil {
		t.Fatal("unknown step accepted")
	}
}

// LW-2: the episode runner runs the pinned Day 8 launcher as runner.py's
// experiment, in the Day 8 stage layout (the episode directory), with the
// D7 gateRunner's environment and a launcher configuration derived from
// the controller's own inputs (plan targets bytes, the sealed schedule's
// world bundle, the measured build); empty directories are recorded and
// removed so the controller's custody seal never refuses a real stage.
func TestLW2StageRunnerRunsTheEpisodeThroughTheLauncher(t *testing.T) {
	pl := newPilot(t, 1)
	pl.runner.Mode = "empty-dirs"
	st, runErr := pl.run(t)
	if runErr != nil || st.Gen(1) == nil || !st.Gen(1).Closed || st.Gen(1).Closing.Disposition != "TRAINABLE" {
		t.Fatalf("healthy slot: %v %+v", runErr, st.Gen(1))
	}
	f, p := pl.f, pl.cp.plan
	stage := productionrun.EpisodeStageDir(p.RunDir)
	rc := readJSONMap(t, filepath.Join(stage, "config", "RUNNER.json"))
	launch := filepath.Join(stage, "config", "LAUNCH.json")
	want := []string{f.Cfg.Stage.Python, "-I", "-B", f.Cfg.Stage.Tools[d9live.ToolLaunchV2], launch}
	if argv := toS(rc["experiment_argv"]); !reflect.DeepEqual(argv, want) || rc["namespace"] != "arena-"+p.EpisodeID || rc["state_dir"] != filepath.Join(stage, "state") {
		t.Fatalf("episode runner config %v", rc)
	}
	pins := rc["preflight"].(map[string]any)["file_sha256"].(map[string]any)
	for _, q := range []string{f.Cfg.Stage.Tools[d9live.ToolLaunchV2], f.Cfg.Stage.D8LV3Tool.Path, launch, p.TargetsPath} {
		if pins[q] == nil {
			t.Fatalf("runner preflight does not re-hash %s: %v", q, pins)
		}
	}
	env := rc["experiment_env"].(map[string]any)
	if env["ARENA_FACTORY_V4_CONTEXT"] != p.ContextPath || env["ARENA_EPISODE_ARCHIVE_DIR"] != filepath.Join(p.RunDir, "archive") ||
		env["ARENA_KUBECTL_CONTEXT"] != f.Cfg.Environment.KubeContext || env["ARENA_D9_SLOT_GATE_A_RECEIPT"] != "" || env["ARENA_D9_CLUSTER_UID"] != "" {
		t.Fatalf("episode env %v", env)
	}
	for _, k := range d9live.DiagnosticSwitches {
		if v, ok := env[k]; !ok || v != "" {
			t.Fatalf("stage env does not clear the diagnostic switch %s: %v", k, env)
		}
	}
	lc := readJSONMap(t, launch)
	if keys := sortedKeys(lc); !reflect.DeepEqual(keys, day8LaunchKeys) {
		t.Fatalf("launcher configuration keys %v, the Day 8 launcher reads %v", keys, day8LaunchKeys)
	}
	sched, _ := os.ReadFile(p.Context.ProductionSelection.SchedulePath)
	if lc["expected_world_bundle_sha256"] == "" || !strings.Contains(string(sched), lc["expected_world_bundle_sha256"].(string)) ||
		lc["targets"] != p.TargetsPath || lc["stage"] != "P000001" || lc["admit_tool"] != f.Cfg.Stage.D8LV3Tool.Path {
		t.Fatalf("launcher configuration %v", lc)
	}
	b := lc["expected_binding"].(map[string]any)
	if b["executable_sha256"] != f.Cfg.Binaries.ArenaGate.SHA256 || b["go_version"] != "go1.22.12" || b["vcs_revision"] != f.Cfg.Runtime.GeneratorSHA ||
		b["cluster_uid"] != f.Cfg.Environment.ClusterUID {
		t.Fatalf("admission binding %v", b)
	}
	rec := readJSONMap(t, filepath.Join(stage, d9live.EmptyDirsFile))
	got := toS(rec["removed_before_seal"])
	for _, d := range []string{"receipts", "run/archive/staging/ep-synthetic", "run/journal"} {
		if !contains(got, d) {
			t.Fatalf("empty dirs %v lack %s", got, d)
		}
	}
	// The controller already took the episode guard verdict from this stage
	// (the slot closed TRAINABLE only with an OK verdict, B03/B04).
	if dir, err := pl.b.Controller.Cfg.D9.Guard.(*d9live.Guards).StageDir(1, productionrun.GuardStepEpisode); err != nil || dir != stage {
		t.Fatalf("guard stage %s %v, want the episode stage %s", dir, err, stage)
	}
	r := pl.cp.inner
	calls := len(pl.runner.Calls)
	fresh := func(id string) production.SlotPlan {
		q := p
		q.ProductionID, q.RunDir = id, filepath.Join(f.Cfg.Root, "episodes", id, "run")
		_ = os.MkdirAll(filepath.Join(filepath.Dir(q.RunDir), "plan"), 0o700)

		return q
	}
	// Refused before any directory or stage: a fault slot without its
	// admitted envelope, targets that are not the plan's bytes, a plan the
	// sealed schedule does not name, a measured build that is not the pin.
	refusals := map[string]func(*production.SlotPlan){
		"fault slot without envelope": func(q *production.SlotPlan) { q.FaultIDs = []string{"F-SERVICE-LATENCY"} },
		"targets not the plan bytes": func(q *production.SlotPlan) {
			raw, _ := os.ReadFile(q.TargetsPath)
			q.Files = append([]production.PlanFile{{Path: q.TargetsPath, Raw: append(raw, '\n')}}, q.Files...)
		},
		"seed not the scheduled slot":    func(q *production.SlotPlan) { q.Seed++ },
		"episode not the scheduled slot": func(q *production.SlotPlan) { q.EpisodeID = "ep-00000000000000000bad" },
		"no schedule selection":          func(q *production.SlotPlan) { q.Context.ProductionSelection = nil },
		"schedule sha is not the sealed one": func(q *production.SlotPlan) {
			sel := *q.Context.ProductionSelection
			sel.ScheduleSHA256 = strings.Repeat("0", 64)
			q.Context.ProductionSelection = &sel
		},
	}
	n := 3
	for name, mut := range refusals {
		n++
		q := fresh(production.ProductionID(int64(n)))
		mut(&q)
		if err := r.Run(context.Background(), q); !errors.Is(err, d9live.ErrStage) || len(pl.runner.Calls) != calls {
			t.Fatalf("%s: %v calls=%d", name, err, len(pl.runner.Calls))
		}
		if _, err := os.Stat(q.RunDir); err == nil {
			t.Fatalf("%s: a directory was made", name)
		}
	}
	bad := *r
	bad.GateBuild.VCSModified = true
	if err := bad.Run(context.Background(), fresh("P000020")); !errors.Is(err, d9live.ErrStage) {
		t.Fatalf("modified gate build: %v", err)
	}
	// R4-F5: the episode directory holds only what the controller wrote
	// there; anything planted before the episode would be sealed into the
	// judged stage, so it refuses.
	for name, plant := range map[string]func(dir string){
		"a planted state file":     func(dir string) { _ = os.MkdirAll(filepath.Join(dir, "state"), 0o700) },
		"a planted receipt bundle": func(dir string) { _ = os.MkdirAll(filepath.Join(dir, "receipts"), 0o700) },
		"a planted top-level file": func(dir string) { _ = os.WriteFile(filepath.Join(dir, "ADMISSION-SPEC.json"), []byte("{}"), 0o600) },
		"an extra plan file":       func(dir string) { _ = os.WriteFile(filepath.Join(dir, "plan", "extra.json"), []byte("{}"), 0o600) },
		"a foreign credential": func(dir string) {
			_ = os.MkdirAll(filepath.Join(dir, "credentials"), 0o700)
			_ = os.WriteFile(filepath.Join(dir, "credentials", "F-ERROR-RATE.json"), []byte("{}"), 0o600)
		},
		"a symlink in the stage": func(dir string) { _ = os.Symlink("/etc", filepath.Join(dir, "gate-a")) },
	} {
		n++
		q := fresh(production.ProductionID(int64(n)))
		plant(filepath.Dir(q.RunDir))
		if err := r.Run(context.Background(), q); !errors.Is(err, d9live.ErrStage) || len(pl.runner.Calls) != calls {
			t.Fatalf("%s: %v calls=%d", name, err, len(pl.runner.Calls))
		}
	}
	// A stage is never reused.
	if err := r.Run(context.Background(), p); err == nil {
		t.Fatal("the slot's stage was launched twice")
	}
	// A guard abort is a runner failure.
	pl.runner.Mode = "abort"
	if err := r.Run(context.Background(), fresh("P000021")); err == nil || !strings.Contains(err.Error(), "ABORTED") {
		t.Fatalf("aborted episode: %v", err)
	}
}

// LW-2: a fault episode's launcher configuration names exactly the
// receipt the controller admitted: the per-slot credential copy whose bytes
// are the admitted envelope's receipt, with the envelope's attempt, target
// and Gate-A result. A tampered or absent copy is refused before any stage.
func TestLW2FaultLaunchBindsTheAdmittedReceipt(t *testing.T) {
	pl := newPilot(t, 3)
	if _, err := pl.run(t); !errors.Is(err, productionrun.ErrStopped) {
		t.Fatalf("pilot run: %v", err)
	}
	f, p := pl.f, pl.cp.plan
	if len(p.FaultIDs) != 1 || p.ProductionID != "P000002" {
		t.Fatalf("last plan %+v", p)
	}
	stage := productionrun.EpisodeStageDir(p.RunDir)
	lc := readJSONMap(t, filepath.Join(stage, "config", "LAUNCH.json"))
	rcs := lc["receipts"].([]any)
	roots := lc["roots"].([]any)
	if len(rcs) != 1 || len(roots) != 1 {
		t.Fatalf("receipts %v roots %v", rcs, roots)
	}
	rc, root := rcs[0].(map[string]any), roots[0].(map[string]any)
	cred, _ := os.ReadFile(filepath.Join(stage, "credentials", "F-SERVICE-LATENCY.json"))
	var receipt map[string]any
	_ = json.Unmarshal(cred, &receipt)
	if rc["source_path"] != filepath.Join(stage, "credentials", "F-SERVICE-LATENCY.json") || rc["sha256"] != sha(cred) ||
		rc["attempt_id"] != receipt["qualification_episode_id"] || rc["target_ref"] != receipt["target_ref"] || root["kind"] != receipt["provider_kind"] ||
		rc["gate_stage"] != productionrun.GateAEvidenceDir(p.RunDir) || rc["gate_service"] != root["service"] {
		t.Fatalf("receipt entry %v root %v receipt %v", rc, root, receipt)
	}
	env, _ := os.ReadFile(productionrun.GateAEnvelopePath(p.RunDir))
	pin, _ := os.ReadFile(d9live.SealPinPath(productionrun.GateAEvidenceDir(p.RunDir)))
	// validStage builds a complete pre-episode fault stage (what the
	// controller writes: plan dir, the sealed Gate-A sub-stage and its pin,
	// the admitted envelope, the credential copy); each case below breaks
	// exactly one thing, so exactly one check decides it (L32: g15 survived
	// because a missing plan dir refused the "tampered credential" case).
	validStage := func(id string) production.SlotPlan {
		q := p
		q.ProductionID, q.RunDir = id, filepath.Join(f.Cfg.Root, "episodes", id, "run")
		dir := filepath.Dir(q.RunDir)
		copyTree(t, productionrun.GateAEvidenceDir(p.RunDir), filepath.Join(dir, "gate-a"))
		_ = os.WriteFile(filepath.Join(dir, "gate-a.SEAL.sha256"), pin, 0o600)
		_ = os.MkdirAll(filepath.Join(dir, "plan"), 0o700)
		_ = os.WriteFile(productionrun.GateAEnvelopePath(q.RunDir), env, 0o600)
		_ = os.MkdirAll(productionrun.CredentialDir(q.RunDir), 0o700)
		_ = os.WriteFile(filepath.Join(productionrun.CredentialDir(q.RunDir), "F-SERVICE-LATENCY.json"), cred, 0o600)

		return q
	}
	calls := len(pl.runner.Calls)
	n := 30
	for name, edit := range map[string]func(dir string){
		"tampered credential": func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, "credentials", "F-SERVICE-LATENCY.json"), append(append([]byte{}, cred...), ' '), 0o600)
		},
		"no credential": func(dir string) { _ = os.RemoveAll(filepath.Join(dir, "credentials")) },
		// R4b-N2: the Gate-A sub-stage must still verify against its pin.
		"a file planted inside the sealed Gate-A sub-stage": func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, "gate-a", "PLANTED.json"), []byte("{}"), 0o600)
		},
		"no Gate-A sub-stage": func(dir string) {
			_ = os.RemoveAll(filepath.Join(dir, "gate-a"))
			_ = os.Remove(filepath.Join(dir, "gate-a.SEAL.sha256"))
		},
	} {
		n++
		q := validStage(production.ProductionID(int64(n)))
		edit(filepath.Dir(q.RunDir))
		if err := pl.cp.inner.Run(context.Background(), q); !errors.Is(err, d9live.ErrStage) || len(pl.runner.Calls) != calls {
			t.Fatalf("%s: %v calls=%d", name, err, len(pl.runner.Calls))
		}
	}
	// Positive control: the same complete stage, unbroken, passes every
	// pre-launch check and is launched (the runner is called).
	if err := pl.cp.inner.Run(context.Background(), validStage("P000039")); errors.Is(err, d9live.ErrStage) || len(pl.runner.Calls) != calls+1 {
		t.Fatalf("a complete stage was refused: %v calls=%d", err, len(pl.runner.Calls))
	}
}

// copyTree copies a directory of regular files (writable copies).
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), raw, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// day8LaunchKeys is the sealed Day 8 C2 LAUNCH.json key set
// (day8-live-diagnostics-c2/plan/finalize/*/LAUNCH.json): what the
// unchanged launch_v2.py reads.
var day8LaunchKeys = []string{"admit_tool", "admit_tool_sha256", "arena_gate", "arena_gate_sha256", "classification", "command", "episode_id", "episode_seed",
	"evidence_root", "expected_binding", "expected_world", "expected_world_bundle_sha256", "receipt_bundle_dir", "receipts", "refused_receipt_dirs", "roots",
	"schema", "stage", "targets", "targets_sha256"}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}

	return false
}

// The custody commands under custody.UploadSealed: write-once, read back by
// the distinct principal, a corrupt read-back is C02.
func TestLW1CommandCustodyRoundTrip(t *testing.T) {
	f := d9livetest.New(t)
	b, err := d9live.Build(context.Background(), f.Invocation(d9live.ScopeCheck))
	if err != nil {
		t.Fatal(err)
	}
	up, rd := b.Controller.Cfg.D9.Uploader, b.Controller.Cfg.D9.Reader
	dir := filepath.Join(t.TempDir(), "slot")
	_ = os.MkdirAll(filepath.Join(dir, "a"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "a", "x.json"), []byte(`{"x":1}`), 0o600)
	_, sum, err := custody.SealSlot(dir)
	if err != nil {
		t.Fatal(err)
	}
	v := custody.UploadSealed(context.Background(), up, rd, dir, sum, "train-d9-synthetic/P000001/episode")
	if !v.OK() || len(v.Receipts) != 2 || !v.Receipts[0].Durable || v.Receipts[0].ReaderPrincipal != d9livetest.Reader {
		t.Fatalf("upload %+v", v)
	}
	if v := custody.UploadSealed(context.Background(), up, rd, dir, sum, "train-d9-synthetic/P000001/episode"); v.RuleID != custody.RuleReadbackFailed {
		t.Fatalf("second upload over existing objects: %+v", v)
	}
	f.Store.Corrupt = "P000009"
	if v := custody.UploadSealed(context.Background(), up, rd, dir, sum, "train-d9-synthetic/P000009/episode"); v.RuleID != custody.RuleReadbackFailed {
		t.Fatalf("corrupt read-back: %+v", v)
	}
	if err := up.Put(context.Background(), "bad/{key}", filepath.Join(dir, "a", "x.json"), 7, sum); err == nil {
		t.Fatal("a placeholder in the key was substituted")
	}
	if up.Principal() == rd.Principal() {
		t.Fatal("principals equal")
	}
}

// Runbook step 8 / R1-F12: the gate-layout argv, the tool-error rule and
// the recorded first-stage validation check.
func TestLW1FirstStageValidation(t *testing.T) {
	v4 := measuredV4(t, d9livetest.RepoRoot(t))
	x := externaldq.Expectation{SourceRevision: d9livetest.Revision, GateSHA256: strings.Repeat("1", 64), ImageDigest: d9livetest.ImageDigest,
		ClusterUID: "5e5e0006-0000-4000-8000-5e5e00000006"}
	argv := d9live.GateValidationArgv("/usr/bin/python3", v4, "/t/dq4", "/r/gate-a", "/r/gate-a.SEAL.sha256", "F-SERVICE-LATENCY", "/r/v.json", x)
	want := []string{"/usr/bin/python3", "-I", "-B", "/t/dq4/stage_evidence_dq_v4.py", "/r/gate-a", "gate", "--seal-file", "/r/gate-a.SEAL.sha256",
		"--expect-source", x.SourceRevision, "--expect-gate-sha", x.GateSHA256, "--expect-image", x.ImageDigest, "--expect-cluster-uid", x.ClusterUID,
		"--expect-actuator", "F-SERVICE-LATENCY", "--out", "/r/v.json"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv %v", argv)
	}
	dir := t.TempDir()
	report := func(edit func(m map[string]any)) *d9live.FileRef {
		reqs := map[string]any{}
		for _, id := range []string{"SEAL", "SEAL_PIN", "ID_CLUSTER", "ID_GATE_SHA", "ID_IMAGE", "ID_SOURCE", "ID_ACTUATOR", "PROM_EXPORT"} {
			reqs[id] = map[string]any{"status": "PASS"}
		}
		reqs["TRACE_BUDGET"] = map[string]any{"status": "NOT_APPLICABLE"}
		m := map[string]any{"schema": v4.DQSchema, "kind": "gate", "tool_sha256": v4.Tools[externaldq.ToolDQ], "exit_code": 0,
			"technical_outcome": "QUALIFIED", "seal_ok": true, "identities": map[string]any{"gate_sha256": x.GateSHA256, "cluster_uid": x.ClusterUID,
				"image_digest": x.ImageDigest, "source_revision": x.SourceRevision}, "requirements": reqs}
		if edit != nil {
			edit(m)
		}
		raw, _ := json.Marshal(m)
		p := filepath.Join(dir, sha(raw)[:12]+".json")
		_ = os.WriteFile(p, raw, 0o444)
		return &d9live.FileRef{Path: p, SHA256: sha(raw)}
	}
	if err := d9live.FirstStageValidation(report(nil), v4, x); err != nil {
		t.Fatalf("valid report: %v", err)
	}
	for name, edit := range map[string]func(m map[string]any){
		"not QUALIFIED (exit 3)": func(m map[string]any) { m["exit_code"] = 3 },
		"episode layout":         func(m map[string]any) { m["kind"] = "fault" },
		"another validator":      func(m map[string]any) { m["tool_sha256"] = strings.Repeat("0", 64) },
		"another arena-gate":     func(m map[string]any) { m["identities"].(map[string]any)["gate_sha256"] = strings.Repeat("2", 64) },
		"another cluster (R3-F3)": func(m map[string]any) {
			m["identities"].(map[string]any)["cluster_uid"] = "55555555-5555-5555-5555-555555555555"
		},
		"another image (R3-F3)": func(m map[string]any) {
			m["identities"].(map[string]any)["image_digest"] = "sha256:" + strings.Repeat("6", 64)
		},
		"another revision (R3-F3)":   func(m map[string]any) { m["identities"].(map[string]any)["source_revision"] = strings.Repeat("7", 40) },
		"not QUALIFIED outcome":      func(m map[string]any) { m["technical_outcome"] = "NOT_QUALIFIED" },
		"seal not verified":          func(m map[string]any) { m["seal_ok"] = false },
		"cluster identity not bound": func(m map[string]any) { delete(m["requirements"].(map[string]any), "ID_CLUSTER") },
		"a failed requirement": func(m map[string]any) {
			m["requirements"].(map[string]any)["SEAL"] = map[string]any{"status": "FAIL"}
		},
		"v2 schema": func(m map[string]any) { m["schema"] = "day8-eng.c3.stage-evidence-dq.v2" },
	} {
		if err := d9live.FirstStageValidation(report(edit), v4, x); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if err := d9live.FirstStageValidation(nil, v4, x); err == nil {
		t.Fatal("no validation accepted")
	}
	// ValidateGateStage: 0/3/5 are verdicts, anything else a tool error;
	// an existing report is never reused.
	out := filepath.Join(dir, "gv.json")
	run := func(code int) externaldq.ProcessRunner {
		return func(_ context.Context, a []string) ([]byte, []byte, error) {
			_ = os.WriteFile(a[len(a)-1], []byte(`{"exit_code":0}`), 0o600)
			if code == 0 {
				return nil, nil, nil
			}
			return nil, []byte("SYNTHETIC"), exitCode(code)
		}
	}
	if gv, err := d9live.ValidateGateStage(context.Background(), run(0), append(argv[:len(argv)-1:len(argv)-1], out), out); err != nil || gv.Exit != 0 || gv.ReportSH == "" {
		t.Fatalf("exit 0: %+v %v", gv, err)
	}
	if _, err := d9live.ValidateGateStage(context.Background(), run(0), append(argv[:len(argv)-1:len(argv)-1], out), out); err == nil {
		t.Fatal("an existing report was reused")
	}
	out1 := filepath.Join(dir, "gv1.json")
	if _, err := d9live.ValidateGateStage(context.Background(), run(1), append(argv[:len(argv)-1:len(argv)-1], out1), out1); err == nil {
		t.Fatal("tool error (exit 1) accepted")
	}
	out5 := filepath.Join(dir, "gv5.json")
	if gv, err := d9live.ValidateGateStage(context.Background(), run(5), append(argv[:len(argv)-1:len(argv)-1], out5), out5); err != nil || gv.Exit != 5 {
		t.Fatalf("exit 5 is a verdict: %+v %v", gv, err)
	}
}

type exitCode int

func (e exitCode) Error() string { return "exit status" }
func (e exitCode) ExitCode() int { return int(e) }

// A stale receipt (issued longer ago than the policy's max age) is never
// admitted: G02, the slot is consumed (no retry).
func TestLW1StaleGateAReceiptIsRefused(t *testing.T) {
	s := newStage(t, "F-SERVICE-LATENCY", "LATENCY_DEGRADATION", "")
	s.runner.Now = func() time.Time { return time.Now().Add(-3 * time.Hour) }
	v := slotgatea.RunSlot(context.Background(), s.q, s.req, s.policy, time.Now)
	if v.Admitted() || v.RuleID != "G02" || !strings.Contains(strings.Join(v.Reasons, " "), "stale") {
		t.Fatalf("stale receipt verdict %+v", v)
	}
}

// Unavailable custody: a missing uploader refuses the build; an unreachable
// read-back is C02 (no retry, no pass).
func TestLW1UnavailableCustodyFailsClosed(t *testing.T) {
	f := d9livetest.New(t)
	f.Cfg.Custody.Uploader.Binary.Path = filepath.Join(f.Dir, "bin", "absent-uploader")
	f.Save()
	b, err := d9live.Build(context.Background(), f.Invocation(d9live.ScopeCheck))
	if !errors.Is(err, d9live.ErrRefused) {
		t.Fatalf("missing uploader: %v", err)
	}
	checkStatus(t, b, "custody_uploader", "REFUSED")
	g := d9livetest.New(t)
	b2, err := d9live.Build(context.Background(), g.Invocation(d9live.ScopeCheck))
	if err != nil {
		t.Fatal(err)
	}
	rd := d9live.CommandReader{Spec: g.Cfg.Custody.Reader, Run: func(context.Context, []string) ([]byte, []byte, error) {
		return nil, []byte("SYNTHETIC unreachable"), exitCode(1)
	}}
	dir := filepath.Join(t.TempDir(), "slot")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "x"), []byte("x"), 0o600)
	_, sum, _ := custody.SealSlot(dir)
	if v := custody.UploadSealed(context.Background(), b2.Controller.Cfg.D9.Uploader, rd, dir, sum, "train-d9-synthetic/P1"); v.RuleID != custody.RuleReadbackFailed || v.Receipts[0].Durable {
		t.Fatalf("unreachable read-back: %+v", v)
	}
}
