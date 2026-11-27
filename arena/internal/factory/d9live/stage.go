package d9live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// Classification is written into every Day 9 stage record. runner.py
// writes its own DIAGNOSTIC/UNQUALIFIED classification into RESULT.json
// (unchanged Day 8 tool); this one marks the controller's own records.
const Classification = "DAY9/LW-1 controller-launched stage (not an H27 approval)"

// OperatorGoSchema is the per-step GO record runner.py requires in live
// mode (config_sha256 and step must match the runner configuration).
const OperatorGoSchema = "arena.day9.operator-go.v1"

// ExecFunc runs one supervised process: on ctx cancellation the process
// receives SIGINT and, after grace, SIGKILL (liveworld.RunArenaGateProcess).
type ExecFunc func(ctx context.Context, binary string, args, env []string, out io.Writer, grace time.Duration) error

// Launcher launches Day 8-lineage stages: runner.py supervising one
// experiment process and the guard v4. It is shared by the Gate-A
// Qualifier and the episode Runner.
type Launcher struct {
	Cfg       RunConfig
	Toolchain Toolchain
	Guards    *Guards
	// AuthorizationSHA256 / Operator are the human authorization and the
	// named operator of this invocation; they are written into every GO.
	AuthorizationSHA256 string
	Operator            string
	// Exec runs the runner (nil: liveworld.RunArenaGateProcess).
	Exec ExecFunc
	Now  func() time.Time
	// Procs lists host processes (nil: productionrun.ProcScan).
	Procs func() ([]productionrun.Proc, error)
	// Parent is this process's parent pid (nil: os.Getppid).
	Parent func() int
}

func arenaBinary(name string) bool {
	return name == "arena-gate" || name == "arena-ctl" || name == productionrun.ControllerBinary
}

// readOnlySubcommands are arena-factory-production subcommands that never
// start a world or a stage (they may run beside a stage).
var readOnlySubcommands = map[string]bool{"watch": true, "status": true, "d9-status": true, "d9-check": true, "qual-check": true, "qual-status": true}

// SupervisorSubcommand is the qualification supervisor (qualsup). It starts
// no world and no stage itself: it starts one case process at a time and
// waits for it, so a stage tolerates exactly its own parent when that
// parent is the supervisor, and nothing else.
const SupervisorSubcommand = "qual-run"

// otherArenaProcesses is runner.py's no_other_arena_processes check, done
// by the controller (R3-F1): runner.py's own pgrep would match this
// controller. Any arena-gate, arena-ctl or other arena-factory-production
// process (but a read-only subcommand) refuses the stage.
func (l *Launcher) otherArenaProcesses() ([]string, error) {
	scan := l.Procs
	if scan == nil {
		scan = productionrun.ProcScan
	}
	procs, err := scan()
	if err != nil {
		return nil, err
	}
	self, parent := os.Getpid(), os.Getppid()
	if l.Parent != nil {
		parent = l.Parent()
	}
	var out []string
	for _, p := range procs {
		base := p.Exe
		if len(p.Argv) > 0 && !arenaBinary(base) {
			base = filepath.Base(p.Argv[0])
		}
		if p.PID == self || !arenaBinary(base) {
			continue
		}
		if base == productionrun.ControllerBinary && len(p.Argv) > 1 && readOnlySubcommands[p.Argv[1]] {
			continue
		}
		if p.PID == parent && parent > 1 && base == productionrun.ControllerBinary && len(p.Argv) > 1 && p.Argv[1] == SupervisorSubcommand {
			continue
		}
		out = append(out, fmt.Sprintf("pid %d %s", p.PID, strings.Join(p.Argv, " ")))
	}

	return out, nil
}

func (l *Launcher) now() time.Time {
	if l.Now != nil {
		return l.Now().UTC()
	}

	return time.Now().UTC()
}

// stageSpec is one stage launch.
type stageSpec struct {
	// Dir is the stage directory (it exists and is empty for Gate-A; the
	// episode runner creates it).
	Dir       string
	Step      string
	Namespace string
	// Deadline bounds the stage; the guard's wall clock is derived from it.
	Deadline       time.Time
	ExperimentArgv []string
	ExperimentEnv  map[string]string
	// Pins are extra files the runner preflight re-hashes.
	Pins map[string]string
	// Provider is the provider actuator of a provider-family Gate-A ("").
	Provider string
	// Extra configs written before the runner config (path -> bytes).
	Extra map[string][]byte
	// BadDeployAllow is the F-BAD-DEPLOY guard allowance (nil otherwise).
	BadDeployAllow map[string]string
	// EpisodePGRoute is the human-approved episode PostgreSQL route
	// (RunConfig.EpisodePGRoute) of a d9-run episode stage; "" everywhere
	// else. It is the only way ARENA_EPISODE_PG_ROUTE reaches a stage: the
	// stage environment clears every DIAGNOSTIC switch first.
	EpisodePGRoute string
}

// envEpisodePGRoute is fault/live.EnvEpisodePGRoute (DiagnosticSwitches[1]).
const envEpisodePGRoute = "ARENA_EPISODE_PG_ROUTE"

// runnerConfig is runner.py's (and guard v4's) configuration: exactly the
// keys make_stages_c4.py runner_config writes.
func (l *Launcher) runnerConfig(sp stageSpec, wall int64, goPath string) map[string]any {
	e, s := l.Cfg.Environment, l.Cfg.Stage
	th := map[string]any{}
	for k, v := range guardbridge.Ceilings {
		th[k] = v
	}
	for k, v := range s.Floors {
		th[k] = v
	}
	for k, v := range s.Operational {
		th[k] = v
	}
	th["wall_clock_s"] = wall
	pins := map[string]string{}
	for t, ref := range l.Toolchain.Tools {
		if t == ToolGuard || t == ToolRunner {
			pins[ref.Path] = ref.SHA256
		}
	}
	pins[l.Cfg.Binaries.ArenaGate.Path] = l.Cfg.Binaries.ArenaGate.SHA256
	pins[l.Cfg.Binaries.ArenaCtl.Path] = l.Cfg.Binaries.ArenaCtl.SHA256
	for p, h := range sp.Pins {
		pins[p] = h
	}
	rc := map[string]any{
		"step": sp.Step, "live": true, "state_dir": filepath.Join(sp.Dir, "state"), "namespace": sp.Namespace,
		"kube_context": e.KubeContext, "kubectl": e.Kubectl, "prometheus_url": e.PrometheusURL, "front_door_service": e.FrontDoorService,
		"image_reference": l.Cfg.Runtime.ArenaImageRepository + "@" + l.Cfg.Runtime.ArenaImageDigest, "image_digest": l.Cfg.Runtime.ArenaImageDigest,
		"runtime_containers": s.RuntimeContainers, "min_running_containers": s.MinRunningContainers, "system_namespaces": e.SystemNamespaces,
		"interval_s": guardbridge.LiveIntervalS, "consecutive": guardbridge.LiveConsecutive, "heartbeat_stale_s": s.HeartbeatStaleSeconds,
		"guard": l.Toolchain.Tools[ToolGuard].Path, "thresholds": th,
		"experiment_argv": sp.ExperimentArgv, "experiment_env": l.stageEnvWithContracts(sp), "make_dirs": []string{}, "operator_go": goPath,
		// no_other_arena_processes is false: runner.py's pgrep would match
		// this controller. The controller makes the check itself
		// (otherArenaProcesses, immediately before the runner) and runs the
		// host preflight (H06/H07) before the Gate-A world and the episode.
		"preflight": map[string]any{"cluster_uid": e.ClusterUID, "nodes": e.Nodes, "file_sha256": pins, "image_on_nodes": nonNilS(e.ImageOnNodes),
			"disk_free_floor_gib": e.DiskFreeFloorGiB, "no_other_arena_processes": false},
		"classification": Classification,
	}
	if pf := e.PrometheusPortForward; pf != nil {
		rc["prometheus_portforward"] = map[string]any{"namespace": pf.Namespace, "service": pf.Service, "ports": pf.Ports}
	}
	if sp.BadDeployAllow != nil {
		rc["bad_deploy_allow"] = sp.BadDeployAllow
	}

	return rc
}

// clearDiagnostic is the stage environment with every DiagnosticSwitches
// key set empty (runner.py overlays it on the inherited environment, so an
// inherited diagnostic switch is cleared, not passed through).
func clearDiagnostic(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	for _, k := range DiagnosticSwitches {
		out[k] = ""
	}

	return out
}

// stageScopedKeys are the arena-gate D9 keys only the stage that sets them
// may carry: the NF-GATE pilot authority and provider opt-in (episode
// stages, nfGateEnv) and the slot Gate-A receipt / cluster UID (fault
// episode stages). Every other stage sets them empty, so a value inherited
// from the operator shell (runner.py overlays experiment_env on its own
// environment) never reaches it.
var stageScopedKeys = []string{
	pilotgate.EnvPilotAuthority, pilotgate.EnvPilotAuthoritySHA256,
	pilotgate.EnvAllowProviderUnverified, pilotgate.EnvProviderQualifyOperator,
	pilotgate.EnvClusterUID, pilotgate.EnvSlotGateAReceipt,
}

// stageEnv is clearDiagnostic(sp.ExperimentEnv), with every stageScopedKeys
// key the stage does not set itself set empty, plus, for an episode stage
// whose run configuration approved it, the episode PostgreSQL route.
func stageEnv(sp stageSpec) map[string]string {
	out := clearDiagnostic(sp.ExperimentEnv)
	for _, k := range stageScopedKeys {
		if _, set := out[k]; !set {
			out[k] = ""
		}
	}
	if sp.EpisodePGRoute != "" {
		out[envEpisodePGRoute] = sp.EpisodePGRoute
	}

	return out
}

// stageEnvWithContracts is stageEnv(sp) plus the run configuration's
// dependency contracts every stage deploys a world under: the MinIO image
// contract (F09-MINIO-CONTRACT-1), always set, empty when unselected.
func (l *Launcher) stageEnvWithContracts(sp stageSpec) map[string]string {
	out := stageEnv(sp)
	out[liveworld.EnvMinIOImageContract] = l.Cfg.MinIOImageContract

	return out
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}

	return m
}

func nonNilS(s []string) []string {
	if s == nil {
		return []string{}
	}

	return s
}

// ErrStage reports a stage refused before its runner started.
var ErrStage = errors.New("d9live: stage refused")

// encodeJSON is the stage records' encoding (sorted keys, 2-space indent).
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func writeOnce(path string, raw []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()

		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()

		return err
	}

	return f.Close()
}

// stageResult is what launch observed.
type stageResult struct {
	RunnerConfigSHA256 string
	RunnerErr          error
	Result             map[string]any
	// GuardAlive: the guard (own session) had not exited within its own
	// cleanup bound; the stage is then never sealed or judged complete.
	GuardAlive bool
}

// guardBound is how long the guard may still verify cleanup after the
// runner returned (runner.py waits cleanup_wait_s*2 + abort_wait_s + 120).
func (l *Launcher) guardBound() time.Duration {
	op := l.Cfg.Stage.Operational

	return time.Duration(2*op["cleanup_wait_s"]+op["abort_wait_s"]+120) * time.Second
}

// waitGuardExit waits, bounded, until the guard process recorded in
// state/PIDS.json has exited. It reports whether it is still alive. A
// guard that never registered is not alive (its verdict is then B04).
func waitGuardExit(ctx context.Context, stateDir string, bound time.Duration) bool {
	raw, err := os.ReadFile(filepath.Join(stateDir, "PIDS.json"))
	if err != nil {
		return false
	}
	var pids struct {
		Guard int `json:"guard"`
	}
	if json.Unmarshal(raw, &pids) != nil || pids.Guard <= 1 {
		return false
	}
	deadline := time.Now().Add(bound)
	for {
		if err := syscall.Kill(pids.Guard, 0); errors.Is(err, syscall.ESRCH) {
			return false
		}
		if time.Now().After(deadline) {
			return true
		}
		// A cancelled controller stops waiting and reports the guard alive
		// (R3b-N2): the stage is then never sealed (fail closed).
		select {
		case <-ctx.Done():
			return true
		case <-time.After(time.Second):
		}
	}
}

// launch writes the stage's configs and GO record (write-once, inside the
// stage so they are sealed with it), registers the guard step, and runs
// runner.py once. It never retries.
func (l *Launcher) launch(ctx context.Context, sp stageSpec) (stageResult, error) {
	var res stageResult
	// BAD-DEPLOY-SLOT-TARGET-1: only a resolved allowance (one concrete
	// deployment) ever reaches the guard; the slot-target placeholder never.
	if sp.BadDeployAllow != nil && !deploymentNameRE.MatchString(sp.BadDeployAllow["deployment"]) {
		return res, fmt.Errorf("%w: bad-deploy allowance deployment %q is not one resolved deployment", ErrStage, sp.BadDeployAllow["deployment"])
	}
	if sp.EpisodePGRoute != "" && (sp.EpisodePGRoute != EpisodePGRoutePortForward || l.Cfg.EpisodePGRoute != sp.EpisodePGRoute) {
		return res, fmt.Errorf("%w: episode PostgreSQL route %q is not the run configuration's approved episode_pg_route %q", ErrStage, sp.EpisodePGRoute, l.Cfg.EpisodePGRoute)
	}
	if err := l.Toolchain.Verify(l.Cfg.Runtime.GeneratorSHA); err != nil {
		return res, fmt.Errorf("%w: %v", ErrStage, err)
	}
	for _, b := range []FileRef{l.Cfg.Binaries.ArenaGate, l.Cfg.Binaries.ArenaCtl} {
		if err := b.Verify(); err != nil {
			return res, fmt.Errorf("%w: %v", ErrStage, err)
		}
	}
	if l.AuthorizationSHA256 == "" || strings.TrimSpace(l.Operator) == "" {
		return res, fmt.Errorf("%w: no human authorization or operator for the GO record", ErrStage)
	}
	if others, err := l.otherArenaProcesses(); err != nil || len(others) > 0 {
		return res, fmt.Errorf("%w: other arena processes before the stage (%v): %v", ErrStage, err, others)
	}
	wall := int64(sp.Deadline.Sub(l.now()) / time.Second)
	if wall <= 0 {
		return res, fmt.Errorf("%w: the stage deadline %s has passed", ErrStage, sp.Deadline.Format(time.RFC3339))
	}
	cfgDir := filepath.Join(sp.Dir, "config")
	extra := make([]string, 0, len(sp.Extra))
	for p := range sp.Extra {
		extra = append(extra, p)
	}
	sort.Strings(extra)
	for _, p := range extra {
		if err := writeOnce(p, sp.Extra[p], 0o444); err != nil {
			return res, fmt.Errorf("%w: %v", ErrStage, err)
		}
	}
	goPath := filepath.Join(cfgDir, "OPERATOR-GO.json")
	rcRaw, err := encodeJSON(l.runnerConfig(sp, wall, goPath))
	if err != nil {
		return res, err
	}
	rcPath := filepath.Join(cfgDir, "RUNNER.json")
	if err := writeOnce(rcPath, rcRaw, 0o444); err != nil {
		return res, fmt.Errorf("%w: %v", ErrStage, err)
	}
	res.RunnerConfigSHA256 = sha256Hex(rcRaw)
	goRec := map[string]any{"schema": OperatorGoSchema, "classification": Classification, "step": sp.Step, "config_sha256": res.RunnerConfigSHA256,
		"config_path": rcPath, "received_at": l.now().Format(time.RFC3339), "authorization_sha256": l.AuthorizationSHA256, "operator": l.Operator,
		"scope": sp.Step + ": one stage under the named Day 9 authorization; never retried"}
	if sp.Provider != "" {
		goRec["provider_actuator"], goRec["provider_qualify_operator"] = sp.Provider, l.Cfg.Stage.ProviderQualifyOperator
	}
	if sp.EpisodePGRoute != "" {
		goRec["episode_pg_route"] = sp.EpisodePGRoute
	}
	if l.Cfg.MinIOImageContract != "" {
		img, _ := liveworld.MinIOImageForContract(l.Cfg.MinIOImageContract)
		goRec["minio_image_contract"], goRec["minio_image"] = l.Cfg.MinIOImageContract, img
	}
	goRaw, err := encodeJSON(goRec)
	if err != nil {
		return res, err
	}
	if err := writeOnce(goPath, goRaw, 0o444); err != nil {
		return res, fmt.Errorf("%w: %v", ErrStage, err)
	}
	guard := l.Toolchain.Tools[ToolGuard]
	l.Guards.register(sp.Dir, guardRun{stateDir: filepath.Join(sp.Dir, "state"), configSHA256: res.RunnerConfigSHA256, guardSHA256: guard.SHA256,
		step: sp.Step, namespace: sp.Namespace, at: l.now()})
	if err := writeOnce(filepath.Join(sp.Dir, "RUNNER-START-TIME"), []byte(l.now().Format("2006-01-02T15:04:05Z")+"\n"), 0o444); err != nil {
		return res, fmt.Errorf("%w: %v", ErrStage, err)
	}
	logf, err := os.OpenFile(filepath.Join(sp.Dir, "runner-stdout.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return res, fmt.Errorf("%w: %v", ErrStage, err)
	}
	exec := l.Exec
	if exec == nil {
		exec = liveworld.RunArenaGateProcess
	}
	// The runner unwinds a SIGINT through its own handler (one SIGTERM to
	// the experiment group, bounded by abort_wait_s); the guard runs in its
	// own session and is never signalled by the controller.
	grace := time.Duration(l.Cfg.Stage.Operational["abort_wait_s"]+120) * time.Second
	res.RunnerErr = exec(ctx, l.Toolchain.Python, []string{"-I", "-B", l.Toolchain.Tools[ToolRunner].Path, rcPath, res.RunnerConfigSHA256}, nil, logf, grace)
	logf.Close()
	// R3-F2: never read, seal or judge the stage while its guard may still
	// be deleting the namespace and writing state/. The wait is bounded by
	// the guard's own cleanup bound and deliberately outlives a cancelled
	// controller (R3b-N2): sealing a tree the guard still writes would break
	// custody; the guard, in its own session, owns the cleanup.
	res.GuardAlive = waitGuardExit(context.WithoutCancel(ctx), filepath.Join(sp.Dir, "state"), l.guardBound())
	_ = writeOnce(filepath.Join(sp.Dir, "RUNNER-END-TIME"), []byte(l.now().Format("2006-01-02T15:04:05Z")+"\n"), 0o444)
	if raw, err := os.ReadFile(filepath.Join(sp.Dir, "state", "RESULT.json")); err == nil {
		_ = json.Unmarshal(raw, &res.Result)
	}

	return res, nil
}

// complete is run_stage_c4.sh's success condition on RESULT.json.
func (r stageResult) complete() bool {
	g, _ := r.Result["guard"].(map[string]any)
	cv, _ := g["cleanup_verified"].(bool)
	present, isBool := r.Result["namespace_present_after"].(bool)
	aborted, _ := r.Result["aborted"].(bool)

	return r.RunnerErr == nil && !r.GuardAlive && r.Result["result"] == "COMPLETE" && g["outcome"] == guardbridge.OutcomeExited && cv && isBool && !present && !aborted
}

func (r stageResult) summary() string {
	g, _ := r.Result["guard"].(map[string]any)

	return fmt.Sprintf("runner err %v, result %v, guard %v cleanup %v, namespace_present_after %v, aborted %v, guard still running %t",
		r.RunnerErr, r.Result["result"], g["outcome"], g["cleanup_verified"], r.Result["namespace_present_after"], r.Result["aborted"], r.GuardAlive)
}

// exportProm runs the pinned exporter (run_stage_c4.sh) when configured.
func (l *Launcher) exportProm(ctx context.Context, dir, namespace string) error {
	if !l.Cfg.Stage.ExportProm {
		return nil
	}
	start, err1 := os.ReadFile(filepath.Join(dir, "RUNNER-START-TIME"))
	end, err2 := os.ReadFile(filepath.Join(dir, "RUNNER-END-TIME"))
	if err1 != nil || err2 != nil {
		return fmt.Errorf("runner times missing")
	}
	logf, err := os.OpenFile(filepath.Join(dir, "export.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	exec := l.Exec
	if exec == nil {
		exec = liveworld.RunArenaGateProcess
	}

	return exec(ctx, l.Toolchain.Python, ExportPromArgv(l.Toolchain.Tools[ToolExportProm].Path, namespace,
		strings.TrimSpace(string(start)), strings.TrimSpace(string(end)), filepath.Join(dir, "prometheus-export"), l.Cfg.Environment), nil, logf, 30*time.Second)
}

// seal seals a finished Gate-A stage (custody.SealSlot: the same seal the
// controller re-verifies) and writes its external pin beside the stage.
func seal(dir string) (string, error) {
	_, sum, err := custody.SealSlot(dir)
	if err != nil {
		return "", err
	}
	if v := custody.Reverify(dir, sum); !v.OK() {
		return "", fmt.Errorf("stage re-verify: %v", v.Reasons)
	}

	return sum, writeOnce(SealPinPath(dir), []byte(sum+"\n"), 0o444)
}

// SealPinPath is the external seal pin of a stage directory (the
// validator's --seal-file): a sibling file, never inside the stage.
func SealPinPath(dir string) string { return dir + ".SEAL.sha256" }
