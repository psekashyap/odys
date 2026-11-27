package d9live

import (
	"context"
	"errors"
	"fmt"
	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotbudget"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// Scope is what one invocation may do.
type Scope string

const (
	// ScopeCheck builds every dependency and runs the controller's D9
	// preflight; it executes nothing and touches no cluster (d9-check).
	ScopeCheck Scope = "CHECK_OFFLINE"
	// ScopeGateA runs exactly one fault slot's Gate-A, then S01 (d9-gatea;
	// first-live runbook step 1).
	ScopeGateA Scope = "GATE_A_ONLY"
	// ScopePilot runs the authorized pilot slots (d9-run / d9-resume). It
	// needs the recorded first-stage dq_v4 validation (R1-F12).
	ScopePilot Scope = "PILOT"
)

// Invocation are the inputs of one command beyond the sealed run
// configuration.
type Invocation struct {
	ConfigPath, ConfigSHA256 string
	Scope                    Scope
	// AuthorizationSHA256 and Operator (live scopes) go into every stage GO.
	AuthorizationSHA256, Operator string
	// SelfPath is this executable (default os.Executable).
	SelfPath string
	// ObserveClusterUID reads the kube-system UID (live scopes; never
	// called by ScopeCheck). Nil is refused for a live scope.
	ObserveClusterUID func(ctx context.Context, kubectl, kubeContext string) (string, error)
	// Test seams (nil in the CLI).
	Now     func() time.Time
	Exec    ExecFunc
	Process externaldq.ProcessRunner
	Measure func(path string) (qualification.BuildIdentity, error)
	Procs   func() ([]productionrun.Proc, error)
	// Getenv reads this process's environment (nil: os.Getenv); only the
	// diagnostic-switch refusal reads it.
	Getenv func(string) string
}

// DiagnosticSwitches are the nine-family DIAGNOSTIC-only environment
// switches (liveworld.EnvDiagnosticMinIOImage; fault/live.EnvEpisodePGRoute,
// the unapproved DEF-009 route v2). A Day 9 scientific command refuses to
// build while either is set, and every stage it launches gets them cleared,
// so a diagnostic substitute or route can never reach a scientific stage.
var DiagnosticSwitches = []string{liveworld.EnvDiagnosticMinIOImage, "ARENA_EPISODE_PG_ROUTE"}

// Check is one readiness item.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // PASS | REFUSED | NOT_OBSERVED_OFFLINE | HUMAN_GATE
	Detail string `json:"detail,omitempty"`
}

// Report is the machine-readable readiness record of one build.
type Report struct {
	Schema               string                        `json:"schema"`
	Scope                Scope                         `json:"scope"`
	ConfigSHA256         string                        `json:"run_config_sha256"`
	PilotAuthoritySHA256 string                        `json:"pilot_authority_sha256,omitempty"`
	CampaignID           string                        `json:"campaign_id,omitempty"`
	DQAuthority          string                        `json:"dq_authority,omitempty"`
	DQAdoptionSHA256     string                        `json:"dq_adoption_sha256,omitempty"`
	Binaries             productionrun.Binaries        `json:"binaries"`
	GateBuild            qualification.BuildIdentity   `json:"gate_build"`
	Checks               []Check                       `json:"checks"`
	Seams                map[string]string             `json:"seams"`
	Verdict              string                        `json:"verdict"`
	Budget               *slotbudget.Budget            `json:"budget,omitempty"`
	Reference            map[string]string             `json:"reference,omitempty"`
	Families             map[string]slotgatea.SlotRule `json:"families,omitempty"`
}

// ReportSchema names the readiness record.
const ReportSchema = "arena.day9.lw1-readiness.v1"

// Built is a constructed D9 controller and its report.
type Built struct {
	Config     RunConfig
	Pilot      production.PilotSealed
	Controller *productionrun.Controller
	Launcher   *Launcher
	DQ         externaldq.Authority
	Report     Report
}

// ErrRefused reports a build in which some check refused.
var ErrRefused = errors.New("d9live: Day 9 command path refused (fail closed)")

// Build constructs the D9 controller for inv. It returns the report even
// when it refuses; the error is non-nil iff some check REFUSED.
func Build(ctx context.Context, inv Invocation) (*Built, error) {
	b := &Built{Report: Report{Schema: ReportSchema, Scope: inv.Scope, ConfigSHA256: inv.ConfigSHA256, Seams: map[string]string{}}}
	measureBuild := inv.Measure
	if measureBuild == nil {
		measureBuild = qualification.ExecutableBuild
	}
	r := &b.Report
	add := func(name, status, format string, args ...any) {
		r.Checks = append(r.Checks, Check{Name: name, Status: status, Detail: fmt.Sprintf(format, args...)})
	}
	refuse := func(name string, err error) { add(name, "REFUSED", "%v", err) }
	finish := func() (*Built, error) {
		r.Verdict = "PASS"
		var why []string
		for _, c := range r.Checks {
			if c.Status == "REFUSED" {
				r.Verdict = "REFUSED"
				why = append(why, c.Name)
			}
		}
		if len(why) > 0 {
			return b, fmt.Errorf("%w: %s", ErrRefused, strings.Join(why, ", "))
		}

		return b, nil
	}
	switch inv.Scope {
	case ScopeCheck, ScopeGateA, ScopePilot:
	default:
		refuse("scope", fmt.Errorf("unknown scope %q", inv.Scope))

		return finish()
	}
	getenv := inv.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, k := range DiagnosticSwitches {
		if v := getenv(k); v != "" {
			refuse("diagnostic_switches", fmt.Errorf("%s is set (%q): a DIAGNOSTIC-only switch never reaches a scientific command", k, v))
		}
	}
	// FACTORY_AUTO_REMEDIATION reaches an episode only from the sealed run
	// configuration, never from the operator's environment (runner.py
	// overlays experiment_env on its own environment).
	if v := getenv(remediation.EnvMode); v != "" {
		refuse(remediation.ConfigKey, fmt.Errorf("%s is set (%q) in the environment: the mode comes only from the run configuration", remediation.EnvMode, v))
	}
	if v := getenv(remediation.EnvCatalogue); v != "" {
		refuse(remediation.CatalogueConfigKey, fmt.Errorf("%s is set (%q) in the environment: the catalogue comes only from the run configuration", remediation.EnvCatalogue, v))
	}
	cfg, _, err := Load(inv.ConfigPath, inv.ConfigSHA256)
	if err != nil {
		refuse("run_config", err)

		return finish()
	}
	b.Config = cfg
	add("run_config", "PASS", "%s sha256 %s", inv.ConfigPath, inv.ConfigSHA256)

	// Pilot authority: the Day 9 pilot campaign only (never D7F4/H27).
	pilot, err := loadPilot(cfg.PilotAuthority)
	if err == nil && pilot.Authority.Cohort.KubeSystemUID != cfg.Environment.ClusterUID {
		err = fmt.Errorf("authority cohort cluster %s is not the named environment %s", pilot.Authority.Cohort.KubeSystemUID, cfg.Environment.ClusterUID)
	}
	if err == nil {
		err = rev3CohortBinding(pilot.Authority, cfg)
	}
	if err != nil {
		refuse("pilot_authority", err)

		return finish()
	}
	b.Pilot = pilot
	r.PilotAuthoritySHA256, r.CampaignID = pilot.SHA256, pilot.Authority.CampaignID
	add("pilot_authority", "PASS", "%s %s", pilot.Authority.CampaignID, pilot.SHA256)
	if _, err := productionrun.SealedBudget(pilot.Authority, productionrun.PilotView(pilot).Authority.Controller.Disk); err != nil {
		refuse("slot_budget", err)
	}

	// Binaries: measured, never declared.
	gb, err := measureBuild(cfg.Binaries.ArenaGate.Path)
	switch {
	case err != nil:
		refuse("arena_gate", err)
	case gb.ExecutableSHA256 != cfg.Binaries.ArenaGate.SHA256 || gb.VCSModified || gb.VCSRevision != cfg.Runtime.GeneratorSHA:
		refuse("arena_gate", fmt.Errorf("measured %s revision %q vcs_modified=%t, pinned %s revision %s", gb.ExecutableSHA256, gb.VCSRevision, gb.VCSModified,
			cfg.Binaries.ArenaGate.SHA256, cfg.Runtime.GeneratorSHA))
	default:
		add("arena_gate", "PASS", "%s %s %s", gb.ExecutableSHA256, gb.VCSRevision, gb.GoVersion)
	}
	r.GateBuild = gb
	if err := cfg.Binaries.ArenaCtl.Verify(); err != nil {
		refuse("arena_ctl", err)
	}
	self := inv.SelfPath
	if self == "" {
		self, _ = os.Executable()
	}
	sb, err := measureBuild(self)
	switch {
	case err != nil:
		refuse("arena_factory_production", err)
	case sb.ExecutableSHA256 != cfg.Binaries.ArenaFactoryProductionSHA256 || sb.VCSModified || sb.VCSRevision != cfg.Runtime.GeneratorSHA:
		refuse("arena_factory_production", fmt.Errorf("this executable is %s revision %q vcs_modified=%t, pinned %s revision %s", sb.ExecutableSHA256,
			sb.VCSRevision, sb.VCSModified, cfg.Binaries.ArenaFactoryProductionSHA256, cfg.Runtime.GeneratorSHA))
	default:
		add("arena_factory_production", "PASS", "%s", sb.ExecutableSHA256)
	}
	r.Binaries = productionrun.Binaries{ArenaGateSHA256: gb.ExecutableSHA256, ArenaCtlSHA256: cfg.Binaries.ArenaCtl.SHA256, ArenaProductionSHA256: sb.ExecutableSHA256}

	// Stage toolchain: compiled pins, re-hashed now and before every stage.
	tc := Toolchain{Python: cfg.Stage.Python, Tools: map[Tool]FileRef{}, GateATool: cfg.Stage.GateATool, D8LV3Tool: cfg.Stage.D8LV3Tool, Measure: inv.Measure}
	for t, pin := range ToolPins {
		tc.Tools[t] = FileRef{Path: cfg.Stage.Tools[t], SHA256: pin}
	}
	if err := tc.Verify(cfg.Runtime.GeneratorSHA); err != nil {
		refuse("stage_toolchain", err)
	} else {
		add("stage_toolchain", "PASS", "runner, guard v4, exporter, 4 drivers, launcher v2, d8lv2-gatea, d8lv3-tool")
	}

	// External DQ: dq_v4 only, AUTHORITATIVE only through a recorded human
	// adoption; v1/v2/v3 are never selected.
	dq, adoptionSHA, err := ResolveDQAuthority(cfg.DQ.Authority, cfg.DQ.Adoption, cfg.DQ.ToolDir)
	b.DQ = dq
	r.DQAuthority = dq.Name + "/" + string(dq.Status)
	if err != nil {
		refuse("dq_authority", err)
	} else {
		r.DQAdoptionSHA256 = adoptionSHA
		add("dq_authority", "PASS", "%s AUTHORITATIVE by adoption %s", dq.Name, adoptionSHA)
	}
	expect := externaldq.Expectation{SourceRevision: cfg.Runtime.GeneratorSHA, GateSHA256: cfg.Binaries.ArenaGate.SHA256,
		ImageDigest: cfg.Runtime.ArenaImageDigest, ClusterUID: cfg.Environment.ClusterUID}
	if inv.Scope == ScopePilot {
		if err := FirstStageValidation(cfg.DQ.FirstStageValidation, dq, expect); err != nil {
			refuse("dq_first_stage_validation", err)
		} else {
			add("dq_first_stage_validation", "PASS", "%s", cfg.DQ.FirstStageValidation.SHA256)
		}
	}

	// Custody: pinned commands, distinct principals; or (C11) the local
	// research custodian, explicitly not independent.
	if l := cfg.LocalResearch; l != nil {
		if err := CheckLocalCustody(*l, cfg.Root, cfg.Host.ProtectedRoots); err != nil {
			refuse("local_research", err)
		} else {
			add("local_research", "PASS", "%s: custody is a local copy under %s (NOT independent off-VM custody); a slot every canonical gate passes closes REVIEW_CONTINUE with the withheld-INCLUDE reason, never INCLUDE",
				productionrun.LocalResearchSchemaV1, l.CustodyRoot)
		}
	} else {
		for name, c := range map[string]CommandSpec{"custody_uploader": cfg.Custody.Uploader, "custody_reader": cfg.Custody.Reader} {
			if err := c.Binary.Verify(); err != nil {
				refuse(name, err)
			}
		}
	}

	// Live environment: the observed cluster must be the named one.
	if inv.Scope == ScopeCheck {
		add("cluster_uid_observed", "NOT_OBSERVED_OFFLINE", "d9-check never calls the cluster; d9-gatea/d9-run observe it before any ledger record")
	} else {
		switch {
		case inv.ObserveClusterUID == nil:
			refuse("cluster_uid_observed", errors.New("no cluster observer"))
		case inv.AuthorizationSHA256 == "" || strings.TrimSpace(inv.Operator) == "":
			refuse("authorization", errors.New("a live scope needs the pinned authorization and a named operator"))
		default:
			uid, err := inv.ObserveClusterUID(ctx, cfg.Environment.Kubectl, cfg.Environment.KubeContext)
			if err != nil || uid != cfg.Environment.ClusterUID {
				refuse("cluster_uid_observed", fmt.Errorf("observed kube-system UID %q (%v), named %s", uid, err, cfg.Environment.ClusterUID))
			} else {
				add("cluster_uid_observed", "PASS", "%s on %s", uid, cfg.Environment.KubeContext)
			}
		}
	}

	now := inv.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	layout := production.Layout{Root: cfg.Root}
	guards := &Guards{Layout: layout, HeartbeatStale: secs(cfg.Stage.HeartbeatStaleSeconds), StartGrace: secs(cfg.Stage.GuardStartGraceSeconds),
		MaxAge: secs(cfg.Stage.GuardVerdictMaxAgeSeconds), Now: now}
	l := &Launcher{Cfg: cfg, Toolchain: tc, Guards: guards, AuthorizationSHA256: inv.AuthorizationSHA256, Operator: inv.Operator, Exec: inv.Exec, Now: now, Procs: inv.Procs}
	b.Launcher = l
	view := productionrun.PilotView(pilot)
	judge := pilot.Authority.WorldJudge(cfg.Runtime)
	timeout := secs(cfg.Custody.TimeoutSeconds)
	var budget slotbudget.Budget
	if ob := cfg.Budget; ob != nil {
		sealed, err := productionrun.SealedBudget(pilot.Authority, view.Authority.Controller.Disk)
		if err == nil {
			budget = slotbudget.Budget{GateAMax: time.Duration(ob.GateAMax) * time.Second, SlotMax: time.Duration(ob.SlotMax) * time.Second,
				InterSlotMax: time.Duration(ob.InterSlotMax) * time.Second, EpochMax: time.Duration(ob.EpochMax) * time.Second, Disk: sealed.Disk}
		}
	}
	d9 := &productionrun.D9{Pilot: pilot, KubeContext: cfg.Environment.KubeContext,
		GateA: &StageQualifier{L: l, Pilot: pilot, Judge: judge},
		GateAPolicy: slotgatea.Policy{MaxAge: time.Duration(cfg.GateAPolicy.MaxAgeSeconds) * time.Second,
			MaxFutureSkew: time.Duration(cfg.GateAPolicy.MaxFutureSkewSeconds) * time.Second, AllowProviderUnverified: cfg.GateAPolicy.AllowProviderUnverified},
		ExternalDQ: externaldq.CommandInvoker{Runner: inv.Process, Timeout: secs(cfg.DQ.ToolTimeoutSeconds)}, DQAuthority: dq,
		Python: cfg.DQ.Python, DQToolDir: cfg.DQ.ToolDir, Budget: budget, Guard: guards,
		Uploader:     custody.Uploader(CommandUploader{Spec: cfg.Custody.Uploader, Timeout: timeout, Run: inv.Process}),
		Reader:       custody.Reader(CommandReader{Spec: cfg.Custody.Reader, Timeout: timeout, Run: inv.Process, MaxBytes: 1 << 30}),
		UploadPrefix: cfg.Custody.UploadPrefix, EvaluatorPrivatePrefix: cfg.Custody.EvaluatorPrivatePrefix,
		StopAfterGateA: inv.Scope == ScopeGateA}
	if l := cfg.LocalResearch; l != nil {
		d9.Uploader, d9.Reader = LocalUploader{Root: l.CustodyRoot}, LocalReader{Root: l.CustodyRoot}
		d9.LocalResearch = &productionrun.LocalResearch{Schema: l.Schema, Notice: l.Notice}
	}
	if m := cfg.FactoryAutoRemediation; m != nil {
		d9.FactoryAutoRemediation = *m
		catalogue := remediation.CatalogueVersion
		if v := cfg.FactoryRemediationCatalogue; v != nil {
			catalogue = *v
		}
		add(remediation.ConfigKey, "PASS", "%s=%s from the run configuration (episode stages only; catalogue %s %s)",
			remediation.ModeKey, *m, catalogue, remediation.CatalogueDigestFor(catalogue))
	}
	host, _ := os.Hostname()
	ctl := &productionrun.Controller{
		Cfg: productionrun.Config{Root: cfg.Root, Mode: productionrun.ModeLive, Sealed: view, Runtime: cfg.Runtime, Binaries: r.Binaries,
			Canary: cfg.Canary, ProtectedRoots: cfg.Host.ProtectedRoots, Reference: cfg.Reference, GateBuild: gb, Judge: judge,
			Disk: func() (float64, error) { return productionrun.StatfsFreeGiB(cfg.Host.DiskPath) }, PID: os.Getpid(), Host: host, D9: d9},
		Observer: productionrun.HostProbeObserver{Probe: &campaignrun.HostProbe{Cfg: cfg.Host}},
		Runner: &StageRunner{L: l, MaxEpisode: time.Duration(view.Authority.Controller.MaxEpisodeDurationSeconds) * time.Second,
			Pilot: pilot.Authority, GateBuild: gb},
		Evidence: productionrun.FileEvidence{},
	}
	if inv.Now != nil {
		ctl.Cfg.Now = inv.Now
	}
	b.Controller = ctl
	r.Seams = map[string]string{
		"gate_a_qualifier": "d9live.StageQualifier (runner.py + guard v4 + pinned driver; admission by slotgatea.AdmitStageDir)",
		"episode_runner":   "d9live.StageRunner (launch_v2.py admission + arena-gate run under runner.py + guard v4, LW-2)",
		"external_dq":      "externaldq.CommandInvoker under " + dq.Name + "/" + string(dq.Status),
		"guard_source":     "d9live.Guards (guardbridge.Read + heartbeat)",
		"custody":          custodySeam(cfg),
		"budget":           "authority slot_budget (E5)" + map[bool]string{true: " tightened by the operator budget", false: ""}[cfg.Budget != nil],
		"quiescence":       "no tolerances pre-registered: every gated episode REVIEW (Q01)",
	}
	// C10 Q01: the pinned, human pre-registered tolerance record (refused
	// unless it is the pinned regular file, PREREGISTERED, complete and
	// bound to this campaign and cluster).
	if q := cfg.QuiescenceTolerances; q != nil && pilot.Authority.IsDependentCompound() {
		// C14-COMPOUND: a revision-4 compound authority is judged by the
		// q01c record its compound block pins (q01 is never used for it).
		if raw, err := ReadPinned(q.Path, q.SHA256); err != nil {
			refuse("q01c_record", fmt.Errorf("%s is not the pinned regular file %s (%v)", q.Path, q.SHA256, err))
		} else if q.SHA256 != pilot.Authority.Compound.QuiescenceRecordSHA256 {
			refuse("q01c_record", fmt.Errorf("quiescence_tolerances %s is not the authority's compound.quiescence_record_sha256 %s", q.SHA256, pilot.Authority.Compound.QuiescenceRecordSHA256))
		} else if rec, err := productionrun.ParseCompoundQuiescence(raw, q.SHA256); err != nil {
			refuse("q01c_record", err)
		} else if rec.CampaignID != view.Authority.CampaignID || rec.ClusterUID != cfg.Environment.ClusterUID {
			refuse("q01c_record", fmt.Errorf("the record is bound to campaign %q / cluster %q, the run is %q / %q", rec.CampaignID, rec.ClusterUID,
				view.Authority.CampaignID, cfg.Environment.ClusterUID))
		} else {
			d9.CompoundQuiescence = &rec
			linked := map[bool]string{true: "linked", false: "NOT LINKED in this build: every compound slot is REVIEW"}[productionrun.CompoundContractLinked]
			r.Seams["quiescence"] = fmt.Sprintf("%s over the sealed compound episode stage at SLOT_ACCEPT (record %s; q01c %s)", productionrun.CompoundQuiescenceContract, q.SHA256, linked)
			add("q01c_record", "PASS", "%s record %s (q01c %s)", productionrun.CompoundQuiescenceContract, q.SHA256, linked)
		}
	} else if pilot.Authority.IsDependentCompound() {
		refuse("q01c_record", fmt.Errorf("a revision-4 compound authority needs its pinned q01c record as quiescence_tolerances"))
	} else if q := cfg.QuiescenceTolerances; q != nil {
		if raw, err := ReadPinned(q.Path, q.SHA256); err != nil {
			refuse("q01_tolerances", fmt.Errorf("%s is not the pinned regular file %s (%v)", q.Path, q.SHA256, err))
		} else if rec, err := q01.ParseTolerances(raw); err != nil {
			refuse("q01_tolerances", err)
		} else if rec.CampaignID != view.Authority.CampaignID || rec.ClusterUID != cfg.Environment.ClusterUID {
			refuse("q01_tolerances", fmt.Errorf("the record is bound to campaign %q / cluster %q, the run is %q / %q", rec.CampaignID, rec.ClusterUID,
				view.Authority.CampaignID, cfg.Environment.ClusterUID))
		} else {
			d9.QuiescenceTolerances = &productionrun.QuiescenceTolerances{PreRegistrationSHA256: q.SHA256, Record: rec}
			r.Seams["quiescence"] = fmt.Sprintf("%s over the sealed episode stage at SLOT_ACCEPT (tolerances %s, pre-registered by %s at %s)",
				rec.Contract, q.SHA256, rec.PreregisteredBy, rec.PreregisteredAt)
			add("q01_tolerances", "PASS", "%s record %s pre-registered by %s at %s, %d families", rec.Contract, q.SHA256, rec.PreregisteredBy, rec.PreregisteredAt, len(rec.Families))
		}
	}
	// NF-GATE: the F-BAD-DEPLOY episode binding (from the human-approved
	// allowance) and the approved episode PostgreSQL route.
	if bd, err := EpisodeBadDeploy(cfg); err != nil {
		refuse("bad_deploy_episode_binding", err)
	} else if bd != nil {
		d9.EpisodeBadDeploy = bd
		add("bad_deploy_episode_binding", "PASS", "F-BAD-DEPLOY episodes bind bad_variant %s %s (%s) against %s", bd.Number, bd.BadImage, bd.Variant, bd.GoodImage)
	}
	if cfg.MinIOImageContract != "" {
		img, _ := liveworld.MinIOImageForContract(cfg.MinIOImageContract)
		add("minio_image_contract", "PASS", "%s: every stage deploys MinIO worlds with %s (F09-MINIO-CONTRACT-1, approved in the run configuration)", cfg.MinIOImageContract, img)
	}
	// F04-ROUTE-1 (C10 review MINOR-1): a pilot whose authority admits the
	// PostgreSQL family runs its episodes only over the approved route, so
	// a missing route refuses the run here, not after a slot's Gate-A.
	if err := checkPilotPGRoute(inv.Scope, cfg, pilot.Authority); err != nil {
		refuse("episode_pg_route", err)
	}
	if cfg.EpisodePGRoute != "" {
		add("episode_pg_route", "PASS", "%s (DEF-009 route v2, approved in the run configuration): set only in d9-run PostgreSQL-target episode stages; the ambient %s stays refused",
			cfg.EpisodePGRoute, envEpisodePGRoute)
	}
	r.Families = map[string]slotgatea.SlotRule{}
	for _, f := range slotgatea.Families() {
		if _, ok := cfg.Stage.Families[f.ActuatorID]; ok {
			r.Families[f.ActuatorID] = f.Slot
		}
	}
	if err := ctl.PreflightD9(); err != nil {
		refuse("controller_d9_preflight", err)
	} else {
		add("controller_d9_preflight", "PASS", "checkPaths + checkD9 (every seam present, budget pre-registered, Z12 reference, custody disjoint)")
	}
	if sbud, err := productionrun.SealedBudget(pilot.Authority, view.Authority.Controller.Disk); err == nil {
		r.Budget = &sbud
	}
	if len(cfg.Environment.ImageOnNodes) == 0 {
		add("human_gate", "HUMAN_GATE", "image_on_nodes is empty: runner.py does not check the candidate image on the nodes of this (non-kind) cluster; the operator verifies it")
	}
	for _, g := range []string{"execution isolation (P0-A5-1)", "independent off-VM custody and reader (P0-A5-2)", "seal witness/signer",
		"named human scientific authorization (G7)", "spend ceiling"} {
		if cfg.LocalResearch != nil && g == "independent off-VM custody and reader (P0-A5-2)" {
			add("human_gate", "HUMAN_GATE", "%s: NOT PROVIDED (local-research mode: custody is local to this VM; no canonical admission is possible)", g)
			continue
		}
		add("human_gate", "HUMAN_GATE", "%s: not decidable by this command", g)
	}

	return finish()
}

func secs(n int) time.Duration { return time.Duration(n) * time.Second }

// loadPilot verifies and decodes the pilot authority file.
func loadPilot(ref FileRef) (production.PilotSealed, error) {
	if err := ref.Verify(); err != nil {
		return production.PilotSealed{}, err
	}
	raw, err := os.ReadFile(ref.Path)
	if err != nil || sha256Hex(raw) != ref.SHA256 {
		return production.PilotSealed{}, fmt.Errorf("%s changed or unreadable", ref.Path)
	}
	p, err := production.DecodePilot(raw, production.EmbeddedNovelty)
	if err != nil {
		return p, err
	}
	if p.Authority.CampaignID != production.PilotCampaignID || p.Authority.CampaignID == production.CampaignID {
		return p, fmt.Errorf("campaign %q is not the Day 9 pilot %s", p.Authority.CampaignID, production.PilotCampaignID)
	}

	return p, nil
}

// rev3CohortBinding: a revision-3 (case-partitioned) pilot authority binds
// its cohort exactly: the named kube context, node count and the host
// probe's node names are the authority's (revision 2 is checked as before,
// by cluster UID only).
func rev3CohortBinding(a production.PilotAuthority, cfg RunConfig) error {
	if a.AuthorityRevision < production.PilotAuthorityRevisionCasePartitioned {
		return nil
	}
	c := a.Cohort
	if c.KubeContext != cfg.Environment.KubeContext || len(c.Nodes) != cfg.Environment.Nodes {
		return fmt.Errorf("authority cohort %s (%d nodes) is not the named environment %s (%d nodes)", c.KubeContext, len(c.Nodes), cfg.Environment.KubeContext, cfg.Environment.Nodes)
	}
	want := append([]string(nil), c.Nodes...)
	have := append([]string(nil), cfg.Host.Nodes...)
	sort.Strings(want)
	sort.Strings(have)
	if strings.Join(want, ",") != strings.Join(have, ",") {
		return fmt.Errorf("authority cohort nodes %v are not the host probe's nodes %v", c.Nodes, cfg.Host.Nodes)
	}

	return nil
}

// BindingSchema names the root's run binding.
const BindingSchema = "arena.day9.root-binding.v1"

// RootBinding binds a Day 9 root to one run configuration, scope, pilot
// authority, executable and environment. It is written once by the first
// live invocation; every later invocation (run or resume, after a crash)
// must present exactly the same binding, so a root is never continued
// under another configuration, build, cluster or scope.
type RootBinding struct {
	Schema               string `json:"schema"`
	Scope                Scope  `json:"scope"`
	RunConfigSHA256      string `json:"run_config_sha256"`
	PilotAuthoritySHA256 string `json:"pilot_authority_sha256"`
	ExecutableSHA256     string `json:"arena_factory_production_sha256"`
	ArenaGateSHA256      string `json:"arena_gate_sha256"`
	KubeContext          string `json:"kube_context"`
	ClusterUID           string `json:"cluster_uid"`
	DQAdoptionSHA256     string `json:"dq_adoption_sha256"`
}

// BindingPath is the root's binding file.
func BindingPath(root string) string { return filepath.Join(root, "D9-ROOT-BINDING.json") }

// Bind writes the root binding (first live invocation, resume=false) or
// requires the existing one to be identical. A resume never creates one.
func (b *Built) Bind(resume bool) error {
	want := RootBinding{Schema: BindingSchema, Scope: b.Report.Scope, RunConfigSHA256: b.Report.ConfigSHA256, PilotAuthoritySHA256: b.Pilot.SHA256,
		ExecutableSHA256: b.Report.Binaries.ArenaProductionSHA256, ArenaGateSHA256: b.Report.Binaries.ArenaGateSHA256,
		KubeContext: b.Config.Environment.KubeContext, ClusterUID: b.Config.Environment.ClusterUID, DQAdoptionSHA256: b.Report.DQAdoptionSHA256}
	raw, err := encodeJSON(want)
	if err != nil {
		return err
	}
	p := BindingPath(b.Config.Root)
	have, err := os.ReadFile(p)
	switch {
	case errors.Is(err, os.ErrNotExist) && resume:
		return fmt.Errorf("%w: %s has no root binding: nothing to resume", ErrRefused, b.Config.Root)
	case errors.Is(err, os.ErrNotExist):
		if _, err := os.Stat(filepath.Join(b.Config.Root, "ledger")); err == nil {
			return fmt.Errorf("%w: %s has a ledger but no root binding (not a d9 root)", ErrRefused, b.Config.Root)
		}
		if err := os.MkdirAll(b.Config.Root, 0o700); err != nil {
			return err
		}

		return writeOnce(p, raw, 0o444)
	case err != nil:
		return err
	case string(have) != string(raw):
		return fmt.Errorf("%w: %s is bound to another configuration, scope, build or environment:\nhave %s\nwant %s", ErrRefused, p, have, raw)
	}

	return nil
}

func custodySeam(cfg RunConfig) string {
	if l := cfg.LocalResearch; l != nil {
		return fmt.Sprintf("d9live.LocalUploader / LocalReader under %s: LOCAL RESEARCH, NOT independent off-VM custody (%s)", l.CustodyRoot, productionrun.LocalResearchSchemaV1)
	}

	return fmt.Sprintf("d9live.CommandUploader %q / CommandReader %q; every sealed slot tree under the evaluator-private prefix (TRAIN-ROOT-LEAK-1)",
		cfg.Custody.Uploader.Principal, cfg.Custody.Reader.Principal)
}
