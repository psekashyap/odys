// Package d9live is the Day 9 live wiring (LW-1): it builds
// productionrun.Config.D9 from a sealed, sha256-pinned Day 9 run
// configuration, with a real implementation behind every seam:
//
//   - the per-slot Gate-A Qualifier (StageQualifier) runs one Day 8-lineage
//     Gate-A stage on the slot's own world: the pinned runner.py, guard v4
//     and the family's pinned qual driver, then seals the stage. Admission is
//     not the stage's: slotgatea.AdmitStageDir judges the sealed evidence;
//   - the episode Runner (StageRunner) runs arena-gate under the same runner
//     and guard, so every episode has an independent guard (E4);
//   - the GuardSource (Guards) reads the guard v4 evidence of each step
//     (guardbridge) and its heartbeat;
//   - externaldq.CommandInvoker runs the pinned external DQ tools under an
//     authority that is AUTHORITATIVE only through a recorded human
//     adoption of dq_v4 (ResolveDQAuthority; v1, v2 and v3 are refused);
//   - the custody Uploader and Reader are pinned commands with distinct
//     principals (CommandUploader, CommandReader).
//
// Nothing here decides admission, relaxes a bound or defaults a human
// decision: a missing or unsafe input refuses before any ledger record.
// Live execution of any of it is NOT_EXECUTED on the candidate; offline
// tests drive the same code with stand-in processes.
package d9live

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// RunConfigSchema names the Day 9 run configuration.
const RunConfigSchema = "arena.day9.run-config.v1"

// ErrConfig reports a run configuration refused before anything ran.
var ErrConfig = errors.New("d9live: run configuration refused")

// RunConfig is the sealed Day 9 run configuration. It is not an
// authorization: the human authorization is a separate pinned file.
type RunConfig struct {
	Schema string `json:"schema"`
	// Root is the Day 9 production root (absolute, outside every protected
	// and historical root).
	Root string `json:"root"`
	// PilotAuthority is the sealed pilot authority file (rev 3 once a human
	// commits it). Its campaign must be the Day 9 pilot.
	PilotAuthority FileRef            `json:"pilot_authority"`
	Runtime        production.Runtime `json:"runtime"`
	// RuntimeImageSource is the image's source repository as the build
	// provenance records it (the Gate-A drivers compare it).
	RuntimeImageSource string                        `json:"runtime_image_source"`
	Binaries           BinariesConfig                `json:"binaries"`
	Canary             canary.Authority              `json:"canary"`
	Host               campaignrun.HostProbeConfig   `json:"host"`
	Reference          factory.ReferenceSetSelection `json:"reference"`
	Environment        Environment                   `json:"environment"`
	DQ                 DQConfig                      `json:"dq"`
	Stage              StageConfig                   `json:"stage"`
	Custody            CustodyConfig                 `json:"custody"`
	// Budget optionally tightens the authority's pre-registered slot
	// budget; it can never loosen it (the controller refuses that).
	Budget      *BudgetSeconds    `json:"budget,omitempty"`
	GateAPolicy GateAPolicyConfig `json:"gate_a_policy"`
	// QuiescenceTolerances pins the human pre-registered Q01 record
	// (q01.ContractV1, C10, q01.ContractV2, C12, or q01.ContractV3, C13). Absent: every gated episode is REVIEW (Q01),
	// as in C9. Present: it needs stage.export_prom (Q01 judges the stage's
	// own Prometheus export).
	QuiescenceTolerances *FileRef `json:"quiescence_tolerances,omitempty"`
	// EpisodePGRoute is the human-approved episode PostgreSQL route (NF-GATE,
	// DEF-009): "" keeps the ClusterIP route; EpisodePGRoutePortForward
	// selects route v2 (a loopback kubectl port-forward, the Gate-A method)
	// in the d9-run episode stage of a PostgreSQL-target fault slot
	// (F-PG-LOCK-CONTENTION) and nowhere else. Any other value is refused.
	// The ambient ARENA_EPISODE_PG_ROUTE stays a refused DIAGNOSTIC switch.
	EpisodePGRoute string `json:"episode_pg_route,omitempty"`
	// MinIOImageContract is the human-approved MinIO image contract
	// (F09-MINIO-CONTRACT-1): "" or liveworld.MinIOImageContractV1 keeps
	// the Day 8 GAR pin; liveworld.MinIOImageContractV2 selects the pinned
	// Chainguard build. Every stage's environment carries it (empty when
	// unset), so an inherited value never reaches a stage.
	MinIOImageContract string `json:"minio_image_contract,omitempty"`
	// LocalResearch (C11 LOCAL-RESEARCH-1) runs the canonical pipeline in
	// local-research mode: custody is a local copy (not independent) and no
	// canonical INCLUDE is ever recorded. Absent: canonical.
	LocalResearch *LocalResearchConfig `json:"local_research,omitempty"`
	// FactoryAutoRemediation (V2) is the optional FACTORY_AUTO_REMEDIATION
	// mode, exactly "true" or "false" (remediation.ParseMode; anything
	// else refuses the configuration). Absent: no remediation controller,
	// today's behaviour and today's bytes. Present, it is part of the
	// sealed configuration bytes and reaches only the episode stage
	// (remediation.EnvMode).
	FactoryAutoRemediation *string `json:"factory_auto_remediation,omitempty"`
	// FactoryRemediationCatalogue (V2) explicitly selects the remediation
	// catalogue version (remediation.CatalogueVersion or
	// remediation.CatalogueVersionV2), sealed into each episode's scenario.
	// It needs factory_auto_remediation. Absent: v1, today's bytes.
	FactoryRemediationCatalogue *string `json:"factory_remediation_catalogue,omitempty"`
}

// EpisodePGRoutePortForward is the only selectable non-default episode
// PostgreSQL route (fault/live.EnvEpisodePGRoute's "portforward").
const EpisodePGRoutePortForward = "portforward"

// BinariesConfig pins the candidate binaries the run executes.
type BinariesConfig struct {
	ArenaGate FileRef `json:"arena_gate"`
	ArenaCtl  FileRef `json:"arena_ctl"`
	// ArenaFactoryProduction is this executable; it is measured, and must
	// equal the pin.
	ArenaFactoryProductionSHA256 string `json:"arena_factory_production_sha256"`
}

// Environment is the named live environment.
type Environment struct {
	KubeContext string `json:"kube_context"`
	// ClusterUID is the kube-system namespace UID the human named; it must
	// equal the authority's cohort UID and, before any live step, the
	// observed one.
	ClusterUID       string   `json:"cluster_uid"`
	Kubectl          string   `json:"kubectl"`
	Nodes            int      `json:"nodes"`
	ImageOnNodes     []string `json:"image_on_nodes"`
	SystemNamespaces []string `json:"system_namespaces"`
	PrometheusURL    string   `json:"prometheus_url"`
	// PrometheusPortForward, when set, is started by the runner.
	PrometheusPortForward *PortForward `json:"prometheus_portforward,omitempty"`
	FrontDoorService      string       `json:"front_door_service"`
	// DiskFreeFloorGiB is the runner preflight's free-disk floor.
	DiskFreeFloorGiB float64 `json:"disk_free_floor_gib"`
}

// PortForward is the runner's Prometheus port-forward.
type PortForward struct {
	Namespace string `json:"namespace"`
	Service   string `json:"service"`
	Ports     string `json:"ports"`
}

// DQConfig selects the external DQ generation.
type DQConfig struct {
	Python  string `json:"python"`
	ToolDir string `json:"tool_dir"`
	// Authority must be DQAuthorityV4 (v1 rejects every D9 slot, D9-025; v2
	// accepts missing evidence, A4-P1-3; v3 rejects every D9 healthy slot,
	// LW-2).
	Authority string `json:"authority"`
	// Adoption is the recorded human adoption of that authority. Without it
	// the run refuses (fail closed).
	Adoption *FileRef `json:"adoption,omitempty"`
	// FirstStageValidation is the recorded runbook step 8 report (the pinned
	// validator on the first real Day 9 Gate-A stage). d9-run refuses
	// without it (R1-F12); d9-gatea produces it.
	FirstStageValidation *FileRef `json:"first_stage_validation,omitempty"`
	ToolTimeoutSeconds   int      `json:"tool_timeout_seconds"`
}

// StageConfig is the Day 8-lineage stage toolchain and the guard policy.
type StageConfig struct {
	Python string `json:"python"`
	// Tools maps every Tool to its absolute path (the pins are compiled).
	Tools     map[Tool]string `json:"tools"`
	GateATool FileRef         `json:"gatea_tool"`
	D8LV3Tool FileRef         `json:"d8lv3_tool"`
	// RuntimeContainers / MinRunningContainers are the guard's workload
	// checks for this environment's worlds.
	RuntimeContainers    []string `json:"runtime_containers"`
	MinRunningContainers int      `json:"min_running_containers"`
	// HeartbeatStaleSeconds is the runner's monitor-lost bound; the
	// GuardSource applies the same bound to the controller's heartbeat
	// check after GuardStartGraceSeconds.
	HeartbeatStaleSeconds     int `json:"heartbeat_stale_seconds"`
	GuardStartGraceSeconds    int `json:"guard_start_grace_seconds"`
	GuardVerdictMaxAgeSeconds int `json:"guard_verdict_max_age_seconds"`
	// Floors are the guard host floors (never below guardbridge.MinFloors).
	Floors map[string]float64 `json:"floors"`
	// Operational are the guard operational bounds (each > 0;
	// wall_clock_s is derived from the slot's budget, never configured).
	Operational map[string]float64 `json:"operational"`
	GateA       GateADriver        `json:"gate_a"`
	// Families are the per-actuator Gate-A target profiles; an actuator
	// without one cannot be qualified (fail closed).
	Families map[string]FamilyProfile `json:"families"`
	// ExportProm runs the pinned Prometheus exporter after the stage, bound
	// to the environment's kube context and cluster UID (ExportPromArgv).
	ExportProm bool `json:"export_prom"`
	// ProviderQualifyOperator is the named human provider opt-in (Kafka,
	// RabbitMQ, MinIO). Empty: no provider family can run.
	ProviderQualifyOperator string `json:"provider_qualify_operator,omitempty"`
}

// GateADriver are the Gate-A drivers' timing knobs (make_stages_c4.py).
type GateADriver struct {
	PhaseSec        int `json:"phase_sec"`
	DeployTimeoutS  int `json:"deploy_timeout_s"`
	DestroyTimeoutS int `json:"destroy_timeout_s"`
	ReadyPolls      int `json:"ready_polls"`
	ReadyPollS      int `json:"ready_poll_s"`
	ChildUnwindS    int `json:"child_unwind_s"`
}

// FamilyProfile is one actuator's Gate-A target profile.
type FamilyProfile struct {
	TargetContainer string `json:"target_container"`
	// ReplacementTimeoutSec defaults to the make_stages_c4.py rule (180 s
	// for a kubernetes target, else 0) only when absent.
	ReplacementTimeoutSec *int           `json:"replacement_timeout_sec,omitempty"`
	PGService             string         `json:"pg_service,omitempty"`
	QualExtra             map[string]any `json:"qual_extra,omitempty"`
	// BadDeployAllow is guard v4's one F-BAD-DEPLOY image allowance
	// (deployment, container, image_reference, image_digest), written into
	// that family's runner configurations only; the guard refuses to start
	// on a malformed one. It needs the candidate-specific bad image (a human
	// build decision).
	BadDeployAllow map[string]string `json:"bad_deploy_allow,omitempty"`
	// BadDeployAllowPolicy is the versioned allowance policy. Under
	// production.BadDeployAllowPolicySlotTargetV1 the approved deployment is
	// production.BadDeploySlotTarget and each stage's guard allowance names
	// exactly that slot's sealed target (BAD-DEPLOY-SLOT-TARGET-1); absent,
	// the allowance names one static deployment (the C9 form), which every
	// F-BAD-DEPLOY slot's target must equal or the slot is refused before
	// its Gate-A.
	BadDeployAllowPolicy string `json:"bad_deploy_allow_policy,omitempty"`
}

// CustodyConfig is the off-VM custody path.
type CustodyConfig struct {
	UploadPrefix           string      `json:"upload_prefix"`
	EvaluatorPrivatePrefix string      `json:"evaluator_private_prefix"`
	Uploader               CommandSpec `json:"uploader"`
	Reader                 CommandSpec `json:"reader"`
	TimeoutSeconds         int         `json:"timeout_seconds"`
}

// CommandSpec is one custody command. Argv[0] is replaced by Binary.Path;
// the placeholders {key}, {local}, {sha256} and {size} are substituted
// whole-argument or inside an argument (e.g. "gs://bucket/{key}").
type CommandSpec struct {
	Principal string   `json:"principal"`
	Binary    FileRef  `json:"binary"`
	Args      []string `json:"args"`
}

// BudgetSeconds is an operator budget, in seconds.
type BudgetSeconds struct {
	GateAMax     int64 `json:"gate_a_max_seconds"`
	SlotMax      int64 `json:"slot_max_seconds"`
	InterSlotMax int64 `json:"inter_slot_max_seconds"`
	EpochMax     int64 `json:"epoch_max_seconds"`
}

// GateAPolicyConfig is the slot Gate-A admission policy.
type GateAPolicyConfig struct {
	MaxAgeSeconds        int64 `json:"max_age_seconds"`
	MaxFutureSkewSeconds int64 `json:"max_future_skew_seconds"`
	// AllowProviderUnverified needs StageConfig.ProviderQualifyOperator.
	AllowProviderUnverified bool `json:"allow_provider_unverified"`
}

// protectedRoots may never hold or contain a Day 9 root (H27 and the
// frozen Day 7 corpus).
var protectedRoots = []string{
	"/home/odys/arena-day7-state",
	"/home/odys/arena-day8-state",
	campaignrun.Day7BRoot,
}

// hostProtectedRoots adds the historical state trees under the running
// user's home: the compiled list names the original VM's home only, so on a
// host with another account (historical-lab-vm-3: /home/odys) it
// protected nothing there.
func hostProtectedRoots() []string {
	out := append([]string(nil), protectedRoots...)
	if home, err := os.UserHomeDir(); err == nil && absClean(home) && home != "/" {
		out = append(out, filepath.Join(home, "arena-day7-state"), filepath.Join(home, "arena-day8-state"))
	}

	return out
}

// Load reads the run configuration, checks its sha256 pin and decodes it
// strictly (unknown fields refused, no trailing data).
func Load(path, pin string) (RunConfig, []byte, error) {
	var rc RunConfig
	if !hex64.MatchString(pin) {
		return rc, nil, fmt.Errorf("%w: run configuration pin %q is not a sha256", ErrConfig, pin)
	}
	got, err := HashRegular(path)
	if err != nil {
		return rc, nil, fmt.Errorf("%w: %v", ErrConfig, err)
	}
	if got != pin {
		return rc, nil, fmt.Errorf("%w: %s sha256 %s, pinned %s", ErrConfig, path, got, pin)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return rc, nil, fmt.Errorf("%w: %v", ErrConfig, err)
	}
	if sha256Hex(raw) != pin {
		return rc, nil, fmt.Errorf("%w: %s changed while read", ErrConfig, path)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rc); err != nil {
		return rc, nil, fmt.Errorf("%w: %v", ErrConfig, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return rc, nil, fmt.Errorf("%w: trailing data", ErrConfig)
	}

	return rc, raw, rc.Validate()
}

var (
	contextRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,252}$`)
	clusterUIDs = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	prefixRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,200}[a-z0-9]$`)
	sha256RE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func absClean(p string) bool { return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p }

func under(p, root string) bool { return p == root || strings.HasPrefix(p, root+"/") }

// Validate is the static check: every field present, well formed and safe.
// It reads nothing (Build hashes and decodes).
func (rc RunConfig) Validate() error {
	var why []string
	bad := func(format string, args ...any) { why = append(why, fmt.Sprintf(format, args...)) }
	if rc.Schema != RunConfigSchema {
		bad("schema %q, want %q", rc.Schema, RunConfigSchema)
	}
	if !absClean(rc.Root) {
		bad("root %q is not an absolute clean path", rc.Root)
	}
	for _, p := range append(hostProtectedRoots(), rc.Host.ProtectedRoots...) {
		if under(rc.Root, p) || under(p, rc.Root) {
			bad("root %s overlaps protected root %s (H27/Day 7/Day 8 state is never a Day 9 root)", rc.Root, p)
		}
	}
	for _, c := range []string{"/arena-day7-state/", "/arena-day8-state/"} {
		if strings.Contains(rc.Root+"/", c) {
			bad("root %s is inside a historical state tree (%s)", rc.Root, strings.Trim(c, "/"))
		}
	}
	for _, f := range []struct {
		name string
		ref  FileRef
	}{{"pilot_authority", rc.PilotAuthority}, {"binaries.arena_gate", rc.Binaries.ArenaGate}, {"binaries.arena_ctl", rc.Binaries.ArenaCtl},
		{"stage.gatea_tool", rc.Stage.GateATool}, {"stage.d8lv3_tool", rc.Stage.D8LV3Tool},
		{"custody.uploader.binary", rc.Custody.Uploader.Binary}, {"custody.reader.binary", rc.Custody.Reader.Binary}} {
		if rc.LocalResearch != nil && strings.HasPrefix(f.name, "custody.") {
			continue // C11: the local custodian replaces the custody commands (checked below)
		}
		if !absClean(f.ref.Path) || !hex64.MatchString(f.ref.SHA256) {
			bad("%s must name an absolute path and a sha256", f.name)
		}
	}
	if !hex64.MatchString(rc.Binaries.ArenaFactoryProductionSHA256) {
		bad("binaries.arena_factory_production_sha256 is not a sha256")
	}
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(rc.Runtime.GeneratorSHA) || rc.Runtime.ArenaImageRepository == "" ||
		!regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(rc.Runtime.ArenaImageDigest) {
		bad("runtime must name a 40-hex generator revision, an image repository and a sha256 image digest")
	}
	if rc.RuntimeImageSource == "" {
		bad("no runtime_image_source")
	}
	e := rc.Environment
	if !contextRE.MatchString(e.KubeContext) || !clusterUIDs.MatchString(e.ClusterUID) || !absClean(e.Kubectl) || e.Nodes < 1 ||
		e.PrometheusURL == "" || e.FrontDoorService == "" || len(e.SystemNamespaces) == 0 || e.DiskFreeFloorGiB < 30 {
		bad("environment needs a kube context, a cluster UID, an absolute kubectl, nodes, system namespaces, a Prometheus URL, the front-door service and a disk floor >= 30 GiB")
	}
	// R3-F9: runner.py checks the candidate image on the nodes it is given
	// (docker exec <node> crictl, kind only); on a kind cluster every node
	// must be named, so the check is never silently empty.
	if strings.HasPrefix(e.KubeContext, "kind-") && len(e.ImageOnNodes) != e.Nodes {
		bad("environment.image_on_nodes names %d of %d kind nodes: the runner's image-on-node check must cover every node", len(e.ImageOnNodes), e.Nodes)
	}
	if rc.Host.KubeContext != e.KubeContext || rc.Host.ArenaGatePath != rc.Binaries.ArenaGate.Path || rc.Host.ArenaCtlPath != rc.Binaries.ArenaCtl.Path {
		bad("host probe context/binaries differ from the environment and the pinned binaries")
	}
	if rc.Canary.ArenaGateSHA256 != rc.Binaries.ArenaGate.SHA256 || rc.Canary.ArenaCtlSHA256 != rc.Binaries.ArenaCtl.SHA256 {
		bad("canary authority gate/ctl differ from the pinned binaries")
	}
	if rc.Reference.Mode != factory.ReferenceSetFile || !absClean(rc.Reference.Path) || !hex64.MatchString(rc.Reference.SHA256) {
		bad("reference must be a pinned reference-set file (Z12)")
	}
	d := rc.DQ
	if d.Authority != DQAuthorityV4 && d.Authority != DQAuthorityV4C {
		bad("dq.authority %q: only %q (or the C14-COMPOUND %q) is selectable (v1 refuses every Day 9 slot, D9-025; v2 accepts missing evidence, A4-P1-3; v3 refuses every Day 9 healthy slot, LW-2)", d.Authority, DQAuthorityV4, DQAuthorityV4C)
	}
	if !absClean(d.Python) || !absClean(d.ToolDir) || d.ToolTimeoutSeconds <= 0 {
		bad("dq needs an absolute interpreter, an absolute tool dir and a tool timeout")
	}
	for name, f := range map[string]*FileRef{"adoption": d.Adoption, "first_stage_validation": d.FirstStageValidation} {
		if f != nil && (!absClean(f.Path) || !hex64.MatchString(f.SHA256)) {
			bad("dq.%s must name an absolute path and a sha256", name)
		}
	}
	s := rc.Stage
	if !absClean(s.Python) {
		bad("stage.python is not absolute")
	}
	for t := range ToolPins {
		if !absClean(s.Tools[t]) {
			bad("stage.tools.%s is not an absolute clean path", t)
		}
	}
	for t := range s.Tools {
		if _, ok := ToolPins[t]; !ok {
			bad("stage.tools.%s is not a stage tool", t)
		}
	}
	if len(s.RuntimeContainers) == 0 || s.MinRunningContainers < 1 || s.HeartbeatStaleSeconds < guardbridge.LiveIntervalS ||
		s.GuardStartGraceSeconds < 1 || s.GuardVerdictMaxAgeSeconds < 1 {
		bad("stage needs runtime containers, a minimum running-container count, a heartbeat bound >= one guard interval, a guard start grace and a verdict max age")
	}
	for k, min := range guardbridge.MinFloors {
		if s.Floors[k] < min {
			bad("stage.floors.%s %v is below the Day 8 live floor %v", k, s.Floors[k], min)
		}
	}
	for _, k := range guardbridge.OperationalKeys {
		if k == "wall_clock_s" {
			if _, set := s.Operational[k]; set {
				bad("stage.operational.wall_clock_s is derived from the slot budget, never configured")
			}
			continue
		}
		if s.Operational[k] <= 0 {
			bad("stage.operational.%s must be > 0", k)
		}
	}
	g := s.GateA
	if g.PhaseSec <= 0 || g.DeployTimeoutS <= 0 || g.DestroyTimeoutS <= 0 || g.ReadyPolls <= 0 || g.ReadyPollS <= 0 || g.ChildUnwindS <= 0 {
		bad("stage.gate_a timing knobs must all be > 0")
	}
	for id, f := range s.Families {
		if f.TargetContainer == "" {
			bad("stage.families.%s has no target container", id)
		}
		if f.BadDeployAllow != nil && id != "F-BAD-DEPLOY" {
			bad("stage.families.%s: a bad-deploy image allowance is only for F-BAD-DEPLOY", id)
		}
		if err := checkBadDeployAllowPolicy(f); err != nil {
			bad("stage.families.%s: %v", id, err)
		}
	}
	if rc.GateAPolicy.MaxAgeSeconds <= 0 || rc.GateAPolicy.MaxFutureSkewSeconds < 0 || rc.GateAPolicy.MaxFutureSkewSeconds > 600 {
		bad("gate_a_policy needs max_age_seconds > 0 and max_future_skew_seconds in [0, 600]")
	}
	if rc.GateAPolicy.AllowProviderUnverified && strings.TrimSpace(s.ProviderQualifyOperator) == "" {
		bad("gate_a_policy.allow_provider_unverified needs a named stage.provider_qualify_operator (human opt-in)")
	}
	// arena-gate's pilotgate.ProviderPolicy admits only an operator name that
	// is exactly its trimmed form; refuse anything else here, before any
	// slot's Gate-A runs (C6 M6).
	if op := s.ProviderQualifyOperator; strings.TrimSpace(op) != op {
		bad("stage.provider_qualify_operator %q has leading or trailing whitespace (arena-gate refuses it)", op)
	}
	if _, err := liveworld.MinIOImageForContract(rc.MinIOImageContract); err != nil {
		bad("minio_image_contract: %v", err)
	}
	if m := rc.FactoryAutoRemediation; m != nil {
		if _, err := remediation.ParseMode(*m); err != nil {
			bad("%s: %v", remediation.ConfigKey, err)
		}
	}
	if v := rc.FactoryRemediationCatalogue; v != nil {
		if err := remediation.CheckCatalogueVersion(*v); err != nil {
			bad("%s: %v", remediation.CatalogueConfigKey, err)
		} else if rc.FactoryAutoRemediation == nil {
			bad("%s needs %s", remediation.CatalogueConfigKey, remediation.ConfigKey)
		}
	}
	c := rc.Custody
	if !prefixRE.MatchString(c.UploadPrefix) || !prefixRE.MatchString(c.EvaluatorPrivatePrefix) ||
		strings.HasPrefix(c.UploadPrefix, c.EvaluatorPrivatePrefix) || strings.HasPrefix(c.EvaluatorPrivatePrefix, c.UploadPrefix) {
		bad("custody prefixes must be clean, non-empty and share no string prefix (A7-P2-F3)")
	}
	if l := rc.LocalResearch; l != nil {
		if err := l.validate(rc); err != nil {
			bad("local_research: %v", err)
		}
	} else {
		if c.Uploader.Principal == "" || c.Reader.Principal == "" || c.Uploader.Principal == c.Reader.Principal {
			bad("custody uploader and reader principals must be named and differ")
		}
		if strings.HasPrefix(c.Uploader.Principal, productionrun.LocalPrincipalPrefix) || strings.HasPrefix(c.Reader.Principal, productionrun.LocalPrincipalPrefix) {
			bad("custody principals %q / %q: the local-research principals are reserved for local_research", c.Uploader.Principal, c.Reader.Principal)
		}
		if c.TimeoutSeconds <= 0 || !hasArg(c.Uploader.Args, "{key}") || !hasArg(c.Uploader.Args, "{local}") || !hasArg(c.Reader.Args, "{key}") {
			bad("custody commands need a timeout, an uploader naming {key} and {local}, and a reader naming {key}")
		}
	}
	if b := rc.Budget; b != nil && (b.GateAMax <= 0 || b.SlotMax <= 0 || b.InterSlotMax <= 0 || b.EpochMax <= 0) {
		bad("an operator budget must set all four bounds > 0")
	}
	if rc.EpisodePGRoute != "" && rc.EpisodePGRoute != EpisodePGRoutePortForward {
		bad("episode_pg_route %q: only \"\" (ClusterIP) or %q (DEF-009 route v2) is selectable", rc.EpisodePGRoute, EpisodePGRoutePortForward)
	}
	if q := rc.QuiescenceTolerances; q != nil {
		if !filepath.IsAbs(q.Path) || filepath.Clean(q.Path) != q.Path || !sha256RE.MatchString(q.SHA256) {
			bad("quiescence_tolerances needs an absolute clean path and its sha256 pin")
		}
		if !rc.Stage.ExportProm {
			bad("quiescence_tolerances needs stage.export_prom: Q01 judges the stage's own Prometheus export")
		}
	}
	if len(why) > 0 {
		return fmt.Errorf("%w: %s", ErrConfig, strings.Join(why, "; "))
	}

	return nil
}

func hasArg(args []string, ph string) bool {
	for _, a := range args {
		if strings.Contains(a, ph) {
			return true
		}
	}

	return false
}
