package d9live

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// LaunchSchema is the Day 8 launcher-v2 configuration that the pinned,
// unchanged launch_v2.py reads (the sealed Day 8 C2 LAUNCH.json key set).
const LaunchSchema = "day8-live02.launch-v2.v1"

// StageRunner is the live D9 episode Runner (productionrun.Runner). LW-2:
// it runs the slot's one episode exactly as the Day 8 C2 stages ran theirs,
// so the episode stage carries the evidence the external DQ judges.
// runner.py (guard v4 from its first instant, E4) runs the pinned Day 8
// launcher launch_v2.py as its experiment; the launcher builds the receipt
// bundle from the controller-admitted credential copy, runs the real
// offline admission (d8lv3-tool admit: receipt load, live.LoadConfig, the
// scenario build, worldgen, capacity/trace contract, AdmitPlan) and then
// execv's the candidate `arena-gate run <scenario> <bundle> <episode>
// <seed> [fault]` with the D7 gateRunner's environment. The stage is the
// slot's episode directory (run/ is the arena-gate run tree). One run, no
// retry.
type StageRunner struct {
	L *Launcher
	// MaxEpisode bounds the guard's wall clock (the controller's episode
	// bound; the controller also cancels the run at it).
	MaxEpisode time.Duration
	// Pilot is the sealed pilot authority. The slot's world bundle is read
	// from the sealed schedule the plan names, never from the plan's own
	// targets, so the launcher's admission is bound to the scheduled world.
	Pilot production.PilotAuthority
	// GateBuild is the measured arena-gate build (the admission binding;
	// the Gate-A receipt is bound to the same build).
	GateBuild qualification.BuildIdentity
}

// runEvidenceRoots are the arena-gate output roots (cmd gateRunner).
var runEvidenceRoots = []string{"world-artifacts", "telemetry", "logs", "proof"}

// launchRoot / launchReceipt are launch_v2.py's roots[] and receipts[].
type launchRoot struct {
	Actuator string         `json:"actuator"`
	Kind     string         `json:"kind"`
	Service  string         `json:"service"`
	Slot     string         `json:"slot"`
	Params   map[string]any `json:"params"`
}

type launchReceipt struct {
	Actuator         string         `json:"actuator"`
	SourcePath       string         `json:"source_path"`
	SHA256           string         `json:"sha256"`
	Params           map[string]any `json:"params"`
	AttemptID        string         `json:"attempt_id"`
	TargetRef        string         `json:"target_ref"`
	GateStage        string         `json:"gate_stage"`
	GateService      string         `json:"gate_service"`
	GateSlot         string         `json:"gate_slot"`
	GateResultSHA256 string         `json:"gate_result_sha256"`
}

type launchBinding struct {
	ExecutableSHA256 string `json:"executable_sha256"`
	GoVersion        string `json:"go_version"`
	VCSRevision      string `json:"vcs_revision"`
	KubeContext      string `json:"kube_context"`
	ClusterUID       string `json:"cluster_uid"`
}

// launchConfig is launch_v2.py's configuration: exactly the Day 8 keys.
type launchConfig struct {
	Schema             string          `json:"schema"`
	Classification     string          `json:"classification"`
	Stage              string          `json:"stage"`
	EpisodeID          string          `json:"episode_id"`
	EpisodeSeed        int64           `json:"episode_seed"`
	Command            []string        `json:"command"`
	ArenaGate          string          `json:"arena_gate"`
	ArenaGateSHA256    string          `json:"arena_gate_sha256"`
	AdmitTool          string          `json:"admit_tool"`
	AdmitToolSHA256    string          `json:"admit_tool_sha256"`
	Targets            string          `json:"targets"`
	TargetsSHA256      string          `json:"targets_sha256"`
	ExpectedBinding    launchBinding   `json:"expected_binding"`
	ExpectedWorldSHA   string          `json:"expected_world_bundle_sha256"`
	ExpectedWorld      json.RawMessage `json:"expected_world"`
	EvidenceRoot       string          `json:"evidence_root"`
	ReceiptBundleDir   string          `json:"receipt_bundle_dir"`
	Roots              []launchRoot    `json:"roots"`
	Receipts           []launchReceipt `json:"receipts"`
	RefusedReceiptDirs []string        `json:"refused_receipt_dirs"`
}

// LaunchPath is the episode stage's launcher configuration.
func LaunchPath(stage string) string { return filepath.Join(stage, "config", "LAUNCH.json") }

// ReceiptBundleDir is the receipt bundle launch_v2.py creates inside the
// stage (arena-gate's receipt store for the episode).
func ReceiptBundleDir(stage string) string { return filepath.Join(stage, "receipts") }

func planFile(p production.SlotPlan, path string) ([]byte, bool) {
	for _, f := range p.Files {
		if f.Path == path {
			return f.Raw, true
		}
	}

	return nil, false
}

// scheduledSlot is the plan's slot in the sealed pilot schedule it names.
func (r *StageRunner) scheduledSlot(p production.SlotPlan) (production.Slot, error) {
	sel := p.Context.ProductionSelection
	if sel == nil || sel.Sequence != p.Sequence {
		return production.Slot{}, fmt.Errorf("the plan names no schedule selection for %s", p.ProductionID)
	}
	raw, err := os.ReadFile(sel.SchedulePath)
	if err != nil {
		return production.Slot{}, err
	}
	sched, err := production.DecodePilotSchedule(raw, sel.ScheduleSHA256, r.Pilot)
	if err != nil {
		return production.Slot{}, err
	}
	s, ok := sched.SlotFor(p.Sequence)
	if !ok || s.EpisodeID != p.EpisodeID || s.Seed != p.Seed || s.WorldBundleSHA256 == "" {
		return production.Slot{}, fmt.Errorf("the sealed schedule's %s is not this plan's episode (%s seed %d)", p.ProductionID, p.EpisodeID, p.Seed)
	}

	return s, nil
}

// launchSpec derives launch_v2.py's configuration from the controller's
// own inputs: the plan's targets bytes, the sealed schedule's world bundle,
// the measured gate build, and, for a fault slot, the controller-admitted
// Gate-A receipt envelope (attempt, target and stage result) and the
// per-slot credential copy the controller wrote from it (the receipt
// source). It reads, never writes.
func (r *StageRunner) launchSpec(p production.SlotPlan, stage, envelope string) (launchConfig, []byte, error) {
	cfg := r.L.Cfg
	var lc launchConfig
	targetsRaw, ok := planFile(p, p.TargetsPath)
	if !ok {
		return lc, nil, fmt.Errorf("the plan has no targets file %s", p.TargetsPath)
	}
	if onDisk, err := os.ReadFile(p.TargetsPath); err != nil || sha256Hex(onDisk) != sha256Hex(targetsRaw) {
		return lc, nil, fmt.Errorf("targets %s is not the plan's bytes (%v)", p.TargetsPath, err)
	}
	var targets struct {
		Episode struct {
			Faults map[string]struct {
				Ref     string         `json:"ref"`
				Service string         `json:"service"`
				Slot    string         `json:"slot"`
				Params  map[string]any `json:"params"`
			} `json:"faults"`
			World json.RawMessage `json:"world"`
		} `json:"episode"`
		Targets map[string]struct {
			Kind string `json:"kind"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(targetsRaw, &targets); err != nil {
		return lc, nil, fmt.Errorf("targets: %v", err)
	}
	slot, err := r.scheduledSlot(p)
	if err != nil {
		return lc, nil, err
	}
	gb := r.GateBuild
	if gb.ExecutableSHA256 != cfg.Binaries.ArenaGate.SHA256 || gb.VCSModified || gb.VCSRevision != cfg.Runtime.GeneratorSHA || gb.GoVersion == "" {
		return lc, nil, fmt.Errorf("measured arena-gate %s revision %q modified=%t is not the pinned candidate", gb.ExecutableSHA256, gb.VCSRevision, gb.VCSModified)
	}
	lc = launchConfig{Schema: LaunchSchema, Classification: Classification, Stage: p.ProductionID, EpisodeID: p.EpisodeID, EpisodeSeed: p.Seed,
		Command:   append([]string{"run", p.ScenarioID}, p.FaultIDs...),
		ArenaGate: cfg.Binaries.ArenaGate.Path, ArenaGateSHA256: cfg.Binaries.ArenaGate.SHA256,
		AdmitTool: r.L.Toolchain.D8LV3Tool.Path, AdmitToolSHA256: r.L.Toolchain.D8LV3Tool.SHA256,
		Targets: p.TargetsPath, TargetsSHA256: sha256Hex(targetsRaw),
		ExpectedBinding: launchBinding{ExecutableSHA256: gb.ExecutableSHA256, GoVersion: gb.GoVersion, VCSRevision: gb.VCSRevision,
			KubeContext: cfg.Environment.KubeContext, ClusterUID: cfg.Environment.ClusterUID},
		ExpectedWorldSHA: slot.WorldBundleSHA256, ExpectedWorld: targets.Episode.World,
		EvidenceRoot: stage, ReceiptBundleDir: ReceiptBundleDir(stage), Roots: []launchRoot{}, Receipts: []launchReceipt{},
		// The only receipt source is the per-slot copy the controller
		// admitted (pinned by path and sha256 below); there is no shared
		// receipt store to refuse.
		RefusedReceiptDirs: []string{}}
	if len(targets.Episode.World) == 0 {
		return lc, nil, fmt.Errorf("targets name no episode world")
	}
	if len(p.FaultIDs) != len(targets.Episode.Faults) {
		return lc, nil, fmt.Errorf("targets name %d faults, the plan %d", len(targets.Episode.Faults), len(p.FaultIDs))
	}
	for _, id := range p.FaultIDs {
		f, ok := targets.Episode.Faults[id]
		if !ok {
			return lc, nil, fmt.Errorf("targets name no binding for %s", id)
		}
		kind := targets.Targets[f.Ref].Kind
		lc.Roots = append(lc.Roots, launchRoot{Actuator: id, Kind: kind, Service: f.Service, Slot: f.Slot, Params: f.Params})
		// C14-COMPOUND: member B's receipt is in its own envelope from its
		// own Gate-A stage (a receipt is never read from the other's).
		env, gateStage := envelope, productionrun.GateAEvidenceDir(p.RunDir)
		if slot.IsCompound() && slot.FaultB != nil && id == slot.FaultB.ActuatorID {
			env, gateStage = productionrun.GateABEnvelopePath(p.RunDir), productionrun.GateABEvidenceDir(p.RunDir)
		}
		rc, err := envelopeReceipt(env, id)
		if err != nil {
			return lc, nil, fmt.Errorf("admitted Gate-A envelope: %v", err)
		}
		src := filepath.Join(productionrun.CredentialDir(p.RunDir), id+".json")
		raw, err := os.ReadFile(src)
		if err != nil || sha256Hex(raw) != rc.receiptSHA {
			return lc, nil, fmt.Errorf("credential copy %s is not the admitted receipt (%v)", src, err)
		}
		lc.Receipts = append(lc.Receipts, launchReceipt{Actuator: id, SourcePath: src, SHA256: rc.receiptSHA, Params: f.Params, AttemptID: rc.attemptID,
			TargetRef: rc.targetRef, GateStage: gateStage, GateService: rc.service, GateSlot: rc.slot, GateResultSHA256: rc.resultSHA})
	}
	raw, err := encodeJSON(lc)

	return lc, raw, err
}

type admittedReceipt struct {
	receiptSHA, attemptID, targetRef, service, slot, resultSHA string
}

// envelopeReceipt reads the controller-admitted slot receipt envelope (the
// bytes slotgatea admitted and arena-gate re-admits).
func envelopeReceipt(path, actuatorID string) (admittedReceipt, error) {
	var a admittedReceipt
	raw, err := os.ReadFile(path)
	if err != nil {
		return a, err
	}
	var env struct {
		Schema    string            `json:"schema"`
		Documents map[string]string `json:"documents"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Schema != slotgatea.SlotReceiptSchema {
		return a, fmt.Errorf("not a slot receipt envelope (%v)", err)
	}
	receipt, ok1 := env.Documents[slotgatea.ReceiptDoc(actuatorID)]
	result, ok2 := env.Documents[slotgatea.DocResult]
	var att struct {
		AttemptID string `json:"attempt_id"`
		Binding   struct {
			TargetRef string `json:"target_ref"`
		} `json:"binding"`
	}
	var tgt struct {
		Target struct {
			Deployment string `json:"deployment"`
			Slot       string `json:"slot"`
		} `json:"target"`
	}
	if !ok1 || !ok2 || json.Unmarshal([]byte(env.Documents[slotgatea.DocAttemptBinding]), &att) != nil ||
		json.Unmarshal([]byte(env.Documents[slotgatea.DocTarget]), &tgt) != nil || att.AttemptID == "" || att.Binding.TargetRef == "" {
		return a, fmt.Errorf("the envelope lacks the %s receipt, result, attempt binding or target", actuatorID)
	}

	return admittedReceipt{receiptSHA: sha256Hex([]byte(receipt)), attemptID: att.AttemptID, targetRef: att.Binding.TargetRef,
		service: tgt.Target.Deployment, slot: tgt.Target.Slot, resultSHA: sha256Hex([]byte(result))}, nil
}

// Run runs the episode. An error is an episode-runner failure (H27 in the
// controller): the run did not complete under its guard.
func (r *StageRunner) Run(ctx context.Context, p production.SlotPlan) error {
	if !productionIDRE.MatchString(p.ProductionID) || filepath.Base(p.RunDir) != "run" {
		return fmt.Errorf("%w: run dir %s is not a slot run directory", ErrStage, p.RunDir)
	}
	cfg := r.L.Cfg
	stage := productionrun.EpisodeStageDir(p.RunDir)
	// D9 fault slot: arena-gate re-admits exactly the slot Gate-A receipt
	// envelope the controller admitted (A3 pilotgate). The envelope and the
	// launcher configuration are checked before any directory is made
	// (R3-F10).
	envelope := productionrun.GateAEnvelopePath(p.RunDir)
	if !regular(envelope) && len(p.FaultIDs) > 0 {
		return fmt.Errorf("%w: fault slot %s has no admitted Gate-A envelope", ErrStage, p.ProductionID)
	}
	lc, launchRaw, err := r.launchSpec(p, stage, envelope)
	if err != nil {
		return fmt.Errorf("%w: launcher configuration for %s: %v", ErrStage, p.ProductionID, err)
	}
	// NF-GATE: the pinned pilot authority, the provider opt-in and the
	// episode PostgreSQL route, all from the sealed run configuration.
	authPath, authSHA, err := r.pilotAuthorityEnv(p)
	if err != nil {
		return fmt.Errorf("%w: pilot authority for %s: %v", ErrStage, p.ProductionID, err)
	}
	kind := ""
	if len(lc.Roots) == 1 {
		kind = lc.Roots[0].Kind
	}
	opt := r.optIns(p, kind)
	if err := checkEpisodePGRoute(lc, opt); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrStage, p.ProductionID, err)
	}
	if err := preEpisodeStage(p, stage); err != nil {
		return fmt.Errorf("%w: %v", ErrStage, err)
	}
	if err := os.Mkdir(p.RunDir, 0o700); err != nil {
		return fmt.Errorf("run dir %s must not exist yet: %w", p.RunDir, err)
	}
	for _, d := range runEvidenceRoots {
		if err := os.Mkdir(filepath.Join(p.RunDir, d), 0o700); err != nil {
			return err
		}
	}
	gate := cfg.Binaries.ArenaGate.Path
	env := map[string]string{
		"PATH":                         filepath.Dir(gate) + ":" + os.Getenv("PATH"),
		"ARENA_QUALIFY_TARGETS":        p.TargetsPath,
		"ARENA_QUALIFY_KUBE_CONTEXT":   cfg.Environment.KubeContext,
		"ARENA_KUBECTL_CONTEXT":        cfg.Environment.KubeContext,
		"ARENA_WORLD_ARTIFACT_ROOT":    filepath.Join(p.RunDir, "world-artifacts"),
		"ARENA_EPISODE_TELEMETRY_ROOT": filepath.Join(p.RunDir, "telemetry"),
		"ARENA_EPISODE_LOG_ROOT":       filepath.Join(p.RunDir, "logs"),
		"ARENA_EPISODE_PROOF_ROOT":     filepath.Join(p.RunDir, "proof"),
		"ARENA_EPISODE_JOURNAL_DIR":    filepath.Join(p.RunDir, "journal"),
		"ARENA_EPISODE_ARCHIVE_DIR":    filepath.Join(p.RunDir, "archive"),
		"ARENA_DATASET_DIR":            filepath.Join(p.RunDir, "dataset"),
		"ARENA_PROMETHEUS_URL":         cfg.Environment.PrometheusURL,
		"ARENA_FACTORY_V4_CONTEXT":     p.ContextPath,
	}
	if regular(envelope) {
		env["ARENA_D9_SLOT_GATE_A_RECEIPT"], env["ARENA_D9_CLUSTER_UID"] = envelope, cfg.Environment.ClusterUID
	}
	// V2 FACTORY_AUTO_REMEDIATION: only when the run configuration names it
	// (absent: the key is not set and the stage bytes are today's).
	if m := cfg.FactoryAutoRemediation; m != nil {
		env[remediation.EnvMode] = *m
	}
	if v := cfg.FactoryRemediationCatalogue; v != nil {
		env[remediation.EnvCatalogue] = *v
	}
	// C14-COMPOUND: member B's admitted envelope (compound plan only).
	if compoundPlan(p) {
		envB := productionrun.GateABEnvelopePath(p.RunDir)
		if !regular(envB) {
			return fmt.Errorf("%w: compound slot %s has no admitted member-B Gate-A envelope", ErrStage, p.ProductionID)
		}
		env["ARENA_D9_SLOT_GATE_A_RECEIPT_B"] = envB
	}
	opt.nfGateEnv(env, authPath, authSHA)
	launcher := r.L.Toolchain.Tools[ToolLaunchV2]
	argv := []string{r.L.Toolchain.Python, "-I", "-B", launcher.Path, LaunchPath(stage)}
	// runner.py re-hashes everything the launcher reads (the Day 8 C2
	// preflight file_sha256 set).
	pins := map[string]string{launcher.Path: launcher.SHA256, lc.AdmitTool: lc.AdmitToolSHA256, LaunchPath(stage): sha256Hex(launchRaw), lc.Targets: lc.TargetsSHA256}
	for _, x := range lc.Receipts {
		pins[x.SourcePath] = x.SHA256
	}
	if authPath != "" {
		pins[authPath] = authSHA
	}
	deadline := r.L.now().Add(r.MaxEpisode)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	extra := map[string][]byte{LaunchPath(stage): launchRaw}
	// BAD-DEPLOY-SLOT-TARGET-1: the episode's guard allowance names the
	// plan's sealed target, which must be the target its admitted Gate-A
	// receipt was bound to.
	allow, allowRec, err := episodeBadDeployAllow(cfg, p, lc, authSHA)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStage, err)
	}
	if allowRec != nil {
		extra[BadDeployAllowancePath(stage)] = allowRec
	}
	res, err := r.L.launch(ctx, stageSpec{Dir: stage, Step: stepName(p.ProductionID, "episode"), Namespace: "arena-" + p.EpisodeID,
		Deadline: deadline, ExperimentArgv: argv, ExperimentEnv: env, BadDeployAllow: allow, Pins: pins, Provider: opt.Provider, EpisodePGRoute: opt.PGRoute,
		Extra: extra})
	if err != nil {
		_, _ = normalizeEmptyDirs(stage) // R3-F10: a refused launch must not leave an unsealable stage
		return err
	}
	if res.GuardAlive {
		return fmt.Errorf("episode stage %s: the guard is still running after its cleanup bound: %s", p.ProductionID, res.summary())
	}
	var problems []string
	if !res.complete() {
		problems = append(problems, res.summary())
	}
	if err := r.L.exportProm(ctx, stage, "arena-"+p.EpisodeID); err != nil {
		problems = append(problems, "prometheus export: "+err.Error())
	}
	// The controller seals this stage next (E3/E6); make it sealable.
	if _, err := normalizeEmptyDirs(stage); err != nil {
		problems = append(problems, "empty directories: "+err.Error())
	}
	if len(problems) > 0 {
		return fmt.Errorf("episode stage %s: %s", p.ProductionID, strings.Join(problems, "; "))
	}

	return nil
}

// preEpisodeStage checks the slot's episode directory before the episode
// (R4-F5): it may hold only what the controller and the Gate-A qualifier
// wrote there (the plan files, the per-slot credential copy, the sealed
// Gate-A sub-stage, its pin, the admitted envelope and the controller's
// verdict copy), each a plain file or directory; the plan files must be the
// plan's bytes, and a fault slot's Gate-A sub-stage must still verify
// against its seal pin (R4b-N2). Anything else would be sealed into the
// judged stage.
func preEpisodeStage(p production.SlotPlan, stage string) error {
	allowed := map[string]bool{"plan": true, "credentials": true, "gate-a": true, "gate-a.SEAL.sha256": true,
		filepath.Base(productionrun.GateAEnvelopePath(p.RunDir)): true, "gate-a-" + productionrun.GateAVerdictFile: true}
	compound := compoundPlan(p)
	if compound {
		// C14-COMPOUND: member B's sealed Gate-A sub-stage, its pin, its
		// admitted envelope and the controller's verdict copy.
		for _, n := range []string{"gate-a-b", "gate-a-b.SEAL.sha256", filepath.Base(productionrun.GateABEnvelopePath(p.RunDir)), "gate-a-b-" + productionrun.GateAVerdictFile} {
			allowed[n] = true
		}
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return fmt.Errorf("episode stage %s: %v", stage, err)
	}
	for _, e := range entries {
		if !allowed[e.Name()] || !(e.Type().IsDir() || e.Type().IsRegular()) {
			return fmt.Errorf("episode stage %s holds %q before the episode (a stage is never reused or pre-filled)", stage, e.Name())
		}
	}
	want := map[string][]byte{}
	for _, f := range p.Files {
		if filepath.Dir(f.Path) == filepath.Join(stage, "plan") {
			want[filepath.Base(f.Path)] = f.Raw
		}
	}
	plan, err := os.ReadDir(filepath.Join(stage, "plan"))
	if err != nil {
		return fmt.Errorf("episode stage %s has no plan: %v", stage, err)
	}
	for _, e := range plan {
		raw, err := os.ReadFile(filepath.Join(stage, "plan", e.Name()))
		w, ok := want[e.Name()]
		if !e.Type().IsRegular() || !ok || err != nil || sha256Hex(raw) != sha256Hex(w) {
			return fmt.Errorf("plan/%s is not a plan file of %s", e.Name(), p.ProductionID)
		}
	}
	if creds, err := os.ReadDir(productionrun.CredentialDir(p.RunDir)); err == nil {
		for _, e := range creds {
			ok := len(p.FaultIDs) == 1 && e.Name() == p.FaultIDs[0]+".json"
			if compound {
				ok = e.Name() == p.FaultIDs[0]+".json" || e.Name() == p.FaultIDs[1]+".json"
			}
			if !ok || !e.Type().IsRegular() {
				return fmt.Errorf("credentials/%s is not the slot's credential copy", e.Name())
			}
		}
	}
	gate := productionrun.GateAEvidenceDir(p.RunDir)
	if _, err := os.Lstat(gate); err == nil || len(p.FaultIDs) > 0 {
		pin, err := os.ReadFile(SealPinPath(gate))
		if err != nil {
			return fmt.Errorf("the Gate-A sub-stage %s has no seal pin: %v", gate, err)
		}
		if v := custody.Reverify(gate, strings.TrimSpace(string(pin))); !v.OK() {
			return fmt.Errorf("the Gate-A sub-stage %s no longer verifies against its seal: %v", gate, v.Reasons)
		}
	}
	if compound {
		gateB := productionrun.GateABEvidenceDir(p.RunDir)
		pin, err := os.ReadFile(SealPinPath(gateB))
		if err != nil {
			return fmt.Errorf("the member-B Gate-A sub-stage %s has no seal pin: %v", gateB, err)
		}
		if v := custody.Reverify(gateB, strings.TrimSpace(string(pin))); !v.OK() {
			return fmt.Errorf("the member-B Gate-A sub-stage %s no longer verifies against its seal: %v", gateB, v.Reasons)
		}
	}

	return nil
}

func regular(p string) bool {
	st, err := os.Lstat(p)

	return err == nil && st.Mode().IsRegular()
}

// compoundPlan reports a C14-COMPOUND compound slot plan: two faults and
// member B's context plan.
func compoundPlan(p production.SlotPlan) bool {
	return len(p.FaultIDs) == 2 && p.Context.ControlledFaultB != nil
}
