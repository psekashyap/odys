package d9live

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

// StageQualifier is the live slotgatea.Qualifier: one Day 8-lineage Gate-A
// stage on the slot's own world (deploy, qualify, restore, destroy by the
// family's pinned driver, supervised by runner.py and guard v4), then the
// stage seal. It never admits: the caller's AdmitStageDir judges the sealed
// evidence against the slot's binding. One attempt, no retry, no
// substitute world or target.
type StageQualifier struct {
	L     *Launcher
	Pilot production.PilotSealed
	// Judge recomputes the slot world's static target facts and bundle
	// (production.WorldJudge over the pilot's judge authority).
	Judge production.Judge
}

var productionIDRE = regexp.MustCompile(`^P[0-9]{6}$`)

// GateAWorldEpisodeID is the Gate-A world's episode ID: a fresh namespace
// derived (domain-separated) from the slot's episode ID, never the
// episode's own. It has the pilot episode ID form (ep-<20 hex>), so the
// world namespace arena-ep-... is one the controller's host observation
// sees: a leaked Gate-A world is a world (H06/H08/H09), never invisible.
func GateAWorldEpisodeID(slotEpisodeID string) string {
	s := sha256.Sum256([]byte("arena.day9.gate-a-world.v1\x00" + slotEpisodeID))

	return "ep-" + hex.EncodeToString(s[:])[:20]
}

// GateABWorldEpisodeID is member B's Gate-A world episode ID of a
// C14-COMPOUND compound slot: domain-separated from member A's (and from
// the episode's), of the same ep-<20 hex> form, so its namespace is a world
// the host observation sees (H06/H08/H09).
func GateABWorldEpisodeID(slotEpisodeID string) string {
	s := sha256.Sum256([]byte("arena.day9.gate-a-world.compound-b.v1\x00" + slotEpisodeID))

	return "ep-" + hex.EncodeToString(s[:])[:20]
}

// ErrQualify reports a Gate-A stage refused before its world was deployed.
var ErrQualify = errors.New("d9live: Gate-A stage refused")

// Qualify runs the stage. Any error leaves the stage evidence sealed (when
// anything ran) and returns; the slot then closes GATE_A_NOT_QUALIFIED.
func (q *StageQualifier) Qualify(ctx context.Context, req slotgatea.Request) error {
	plan, err := q.plan(req)
	if err != nil {
		return err
	}
	// E5: the stage process itself is bounded too. The guard enforces the
	// wall clock on the experiment; past the deadline plus its abort and
	// cleanup allowances the runner is interrupted (it then stops the
	// experiment once and writes its RESULT).
	// R3-F2: the allowance covers the guard's own abort and cleanup bound.
	// Measured on the controller's clock (the deadline's), not the host's.
	ctx, cancel := context.WithTimeout(ctx, req.Deadline.Sub(q.L.now())+q.L.guardBound()+30*time.Second)
	defer cancel()
	res, err := q.L.launch(ctx, plan.spec)
	if err != nil {
		return err
	}
	var problems []string
	if res.GuardAlive {
		// Never seal a stage its guard is still writing (R3-F2).
		return fmt.Errorf("Gate-A stage %s: the guard is still running after its cleanup bound; the stage is not sealed: %s", plan.spec.Step, res.summary())
	}
	if !res.complete() {
		problems = append(problems, "stage not complete: "+res.summary())
	}
	if err := q.L.exportProm(ctx, req.EvidenceDir, plan.spec.Namespace); err != nil {
		problems = append(problems, "prometheus export: "+err.Error())
	}
	if _, err := normalizeEmptyDirs(req.EvidenceDir); err != nil {
		problems = append(problems, "empty directories: "+err.Error())
	}
	if _, err := seal(req.EvidenceDir); err != nil {
		problems = append(problems, "seal: "+err.Error())
	}
	if len(problems) > 0 {
		return fmt.Errorf("Gate-A stage %s: %s", plan.spec.Step, strings.Join(problems, "; "))
	}

	return nil
}

type gatePlan struct {
	spec   stageSpec
	driver map[string]any
}

// plan builds the stage from the request without touching anything: the
// world is re-judged and must be the slot's bundle; the target fact, the
// driver and every pinned identity are resolved; nothing is defaulted.
func (q *StageQualifier) plan(req slotgatea.Request) (gatePlan, error) {
	var p gatePlan
	w, b := req.World, req.Want
	cfg := q.L.Cfg
	bad := func(format string, args ...any) (gatePlan, error) {
		return p, fmt.Errorf("%w: %s", ErrQualify, fmt.Sprintf(format, args...))
	}
	pid := filepath.Base(filepath.Dir(req.EvidenceDir))
	// C14-COMPOUND: member B's stage (gate-a-b) exists only for member B of
	// a revision-4 compound authority.
	stageName := filepath.Base(req.EvidenceDir)
	memberB := stageName == "gate-a-b" && q.Pilot.Authority.IsDependentCompound() && b.ActuatorID == production.CompoundActuatorB
	if !productionIDRE.MatchString(pid) || (stageName != "gate-a" && !memberB) {
		return bad("evidence dir %s is not a slot Gate-A directory", req.EvidenceDir)
	}
	if ents, err := os.ReadDir(req.EvidenceDir); err != nil || len(ents) != 0 {
		return bad("evidence dir %s must exist and be empty (%v)", req.EvidenceDir, err)
	}
	if w.EpisodeID == "" || w.Regime == "" || w.LoadProfile == "" || w.Seed == 0 {
		return bad("the request names no sealed world (episode, seed, regime, load profile)")
	}
	if b.KubeContext != cfg.Environment.KubeContext || b.ClusterUID != cfg.Environment.ClusterUID ||
		b.BuildSHA256 != cfg.Binaries.ArenaGate.SHA256 || b.Revision != cfg.Runtime.GeneratorSHA || b.VCSModified {
		return bad("binding build/context/cluster %s/%s/%s is not this run's", b.BuildSHA256, b.KubeContext, b.ClusterUID)
	}
	prof, ok := cfg.Stage.Families[b.ActuatorID]
	if !ok {
		return bad("no Gate-A target profile for %s in the run configuration", b.ActuatorID)
	}
	provider := ""
	switch b.Target.Kind {
	case "kafka", "rabbitmq", "minio":
		if !cfg.GateAPolicy.AllowProviderUnverified || cfg.Stage.ProviderQualifyOperator == "" {
			return bad("%s is a provider family: it needs the named human provider opt-in", b.ActuatorID)
		}
		provider = b.ActuatorID
	}
	mode, ok := probeMode[b.Target.Kind]
	if !ok {
		return bad("target kind %q has no Gate-A probe mode", b.Target.Kind)
	}
	j, err := q.Judge.Judge(w.Regime, w.Seed, w.LoadProfile, w.EpisodeID)
	if err != nil {
		return bad("world judge: %v", err)
	}
	if j.WorldBundleSHA256 != b.WorldBundleSHA256 {
		return bad("the sealed world re-judges to bundle %s, the binding is %s", j.WorldBundleSHA256, b.WorldBundleSHA256)
	}
	fact, err := targetFact(j.Targets, b.Family, b.Target.Service, b.Target.Slot)
	if err != nil {
		return bad("%v", err)
	}
	eid := GateAWorldEpisodeID(w.EpisodeID)
	if memberB {
		eid = GateABWorldEpisodeID(w.EpisodeID)
	}
	ns := "arena-" + eid
	if re, err := regexp.Compile(cfg.Host.WorldNamespaceRE); err != nil || !re.MatchString(ns) {
		return bad("the Gate-A world namespace %s is not observed by the host world regex %q (a leaked world would be invisible)", ns, cfg.Host.WorldNamespaceRE)
	}
	spec := production.EpisodeSpec(q.Pilot.Authority.JudgeAuthority(), cfg.Runtime, w.Regime, w.Seed, w.LoadProfile, eid)
	if err := spec.Validate(); err != nil {
		return bad("Gate-A world deploy spec: %v", err)
	}
	tc := q.L.Toolchain
	driver := tc.Tools[driverFor(b.Target.Kind, b.ActuatorID)]
	dir := req.EvidenceDir
	cfgDir := filepath.Join(dir, "config")
	goPath := filepath.Join(cfgDir, "OPERATOR-GO.json")
	rt := cfg.Runtime
	qc := map[string]any{
		"kubectl": cfg.Environment.Kubectl, "kube_context": cfg.Environment.KubeContext, "out_dir": filepath.Join(dir, "qual"),
		"receipt_dir": filepath.Join(dir, "receipts"), "namespace": ns,
		"arena_gate": cfg.Binaries.ArenaGate.Path, "arena_gate_sha256": cfg.Binaries.ArenaGate.SHA256,
		"arena_ctl": cfg.Binaries.ArenaCtl.Path, "arena_ctl_sha256": cfg.Binaries.ArenaCtl.SHA256,
		"candidate_revision": rt.GeneratorSHA, "image_digest": rt.ArenaImageDigest, "expected_world_bundle_sha256": b.WorldBundleSHA256,
		"cluster_uid": cfg.Environment.ClusterUID, "target_deployment": b.Target.Service, "target_ref": "target/" + eid,
		"actuator": b.ActuatorID, "params": b.Params,
		"phase_sec": cfg.Stage.GateA.PhaseSec, "deploy_timeout_s": cfg.Stage.GateA.DeployTimeoutS, "destroy_timeout_s": cfg.Stage.GateA.DestroyTimeoutS,
		"ready_polls": cfg.Stage.GateA.ReadyPolls, "ready_poll_s": cfg.Stage.GateA.ReadyPollS, "child_unwind_s": cfg.Stage.GateA.ChildUnwindS,
		"deploy_args":   spec.Args(),
		"note":          "deploy_args = the slot's sealed world (production.EpisodeSpec) under the Gate-A world episode id " + eid,
		"evidence_root": dir, "gatea_tool": tc.GateATool.Path, "gatea_tool_sha256": tc.GateATool.SHA256,
		"gatea_authority_sha256": q.Pilot.SHA256, "family": b.Family, "target_fact": fact,
		"image_repository": rt.ArenaImageRepository, "regime": w.Regime, "seed": w.Seed,
		"expected_build_provenance": map[string]any{"schema_version": "arena.build.provenance.v1", "generator_revision": rt.GeneratorSHA,
			"runtime_revision": rt.GeneratorSHA, "runtime_image_reference": rt.ArenaImageRepository + "@" + rt.ArenaImageDigest,
			"runtime_image_digest": rt.ArenaImageDigest, "runtime_image_source": cfg.RuntimeImageSource, "verification_status": "verified"},
	}
	pins := map[string]string{driver.Path: driver.SHA256, tc.GateATool.Path: tc.GateATool.SHA256}
	if b.Target.Kind != "workload_control" {
		rto := 0
		if b.Target.Kind == "kubernetes" {
			rto = 180
		}
		if prof.ReplacementTimeoutSec != nil {
			rto = *prof.ReplacementTimeoutSec
		}
		pgEnv := ""
		if b.Target.Kind == "postgresql" {
			pgEnv = "ARENA_GATEA_PG_DSN"
		}
		qc["target_kind"], qc["target_slot"], qc["target_container"], qc["probe_mode"] = b.Target.Kind, b.Target.Slot, prof.TargetContainer, mode
		qc["provider_opt_in"], qc["operator_go"] = provider != "", goPath
		qc["d8lv3_tool"], qc["d8lv3_tool_sha256"] = tc.D8LV3Tool.Path, tc.D8LV3Tool.SHA256
		qc["replacement_timeout_sec"], qc["pg_service"], qc["pg_dsn_env"] = rto, prof.PGService, pgEnv
		pins[tc.D8LV3Tool.Path] = tc.D8LV3Tool.SHA256
	}
	for k, v := range prof.QualExtra {
		if _, set := qc[k]; set {
			return bad("stage.families.%s.qual_extra may not override %q", b.ActuatorID, k)
		}
		qc[k] = v
	}
	qraw, err := encodeJSON(qc)
	if err != nil {
		return p, err
	}
	qpath := filepath.Join(cfgDir, "QUAL-DRIVER.json")
	pins[qpath] = sha256Hex(qraw)
	extra := map[string][]byte{qpath: qraw}
	// BAD-DEPLOY-SLOT-TARGET-1: the guard allowance names the Gate-A
	// target (the binding's sealed slot target), recorded beside the
	// driver configuration.
	allow, allowRec, err := stageBadDeployAllow(cfg, b.ActuatorID, b.Target.Service, map[string]any{"step": stepName(pid, "gate-a"),
		"production_id": pid, "world_bundle_sha256": b.WorldBundleSHA256, "authority_sha256": q.Pilot.SHA256, "target_source": "slot Gate-A binding (slotgatea.Binding.Target)"})
	if err != nil {
		return bad("%v", err)
	}
	if allowRec != nil {
		extra[BadDeployAllowancePath(dir)] = allowRec
	}
	p.driver = qc
	p.spec = stageSpec{Dir: dir, Step: stepName(pid, stageName), Namespace: ns, Deadline: req.Deadline,
		ExperimentArgv: []string{tc.Python, "-I", driver.Path, qpath}, Pins: pins, Provider: provider, Extra: extra,
		BadDeployAllow: allow}

	return p, nil
}

// targetFact selects the target's static fact. Families outside the
// TargetFacts table (POD_CRASH_RESTART, the provider families) use the
// service-level fact of the same service (its SERVICE_ERROR row)
// relabelled, exactly as make_stages_c4.py gate_driver_config does: it
// only enters the attempt-id digest.
func targetFact(facts []production.TargetFact, family, service, slot string) (production.TargetFact, error) {
	var hit []production.TargetFact
	for _, f := range facts {
		if f.Family == family && f.Service == service && f.Slot == slot {
			hit = append(hit, f)
		}
	}
	if len(hit) == 1 {
		return hit[0], nil
	}
	if len(hit) == 0 {
		for _, f := range facts {
			if f.Family == "SERVICE_ERROR" && f.Service == service && f.Slot == "" {
				f.Family, f.Slot = family, slot
				hit = append(hit, f)
			}
		}
		if len(hit) == 1 {
			return hit[0], nil
		}
	}

	return production.TargetFact{}, fmt.Errorf("the world has %d target facts for %s %s %q (want exactly one)", len(hit), family, service, slot)
}
