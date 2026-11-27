// Package d9livetest builds offline fixtures for the Day 9 command path
// (LW-1). It is imported only by tests. Everything it produces is
// SYNTHETIC: placeholder executables with injected build identities, a
// SYNTHETIC pre-registered slot budget, a SYNTHETIC dq_v4 adoption record
// and an in-memory custody store. The stage tools, guard, DQ tools,
// reference set and pilot authority base are the real repository files.
package d9livetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// Fixed SYNTHETIC identities.
const (
	Revision    = "fd139d4fa89e2925922474641e66d5c8f5c0aa37"
	ImageRepo   = "registry.example.invalid/retired-project/arena-dependencies/arena-runtime"
	ImageDigest = "sha256:2c18156dad793e418265f9be04e16673e464448e053d32ca2a0fa924645fc051"
	RefSetSHA   = "c977295f30da395110ffcb069ca73d907c13e823206641a842f2f26d3530842d"
	Writer      = "d9-synthetic-writer@test"
	Reader      = "d9-synthetic-reader@test"
)

// Fixture is one offline Day 9 run configuration.
type Fixture struct {
	T     testing.TB
	Repo  string
	Dir   string
	Cfg   d9live.RunConfig
	Pilot production.PilotSealed
	// CfgPath / CfgSHA are the written configuration and its pin.
	CfgPath, CfgSHA string
	// Builds are the injected build identities by path.
	Builds map[string]qualification.BuildIdentity
	// ObservedUID is what the cluster observer returns.
	ObservedUID string
	Store       *Store
}

// RepoRoot is the repository root.
func RepoRoot(t testing.TB) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	// .../arena/internal/factory/d9live/d9livetest/fixture.go
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", "..", ".."))
}

func hx(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func (f *Fixture) placeholder(name string) d9live.FileRef {
	f.T.Helper()
	p := filepath.Join(f.Dir, "bin", name)
	raw := []byte("SYNTHETIC placeholder executable " + name + "\n")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.T.Fatal(err)
	}
	if err := os.WriteFile(p, raw, 0o755); err != nil {
		f.T.Fatal(err)
	}
	f.Builds[p] = qualification.BuildIdentity{ExecutableSHA256: hx(raw), GoVersion: "go1.22.12", VCSRevision: Revision}

	return d9live.FileRef{Path: p, SHA256: hx(raw)}
}

// PreregisteredPilotRaw is the embedded pilot authority with a SYNTHETIC
// human pre-registered slot budget (the embedded one is UNSET).
func PreregisteredPilotRaw(t testing.TB, set bool) []byte {
	t.Helper()
	base, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	if !set {
		return base.Raw
	}
	var m map[string]any
	if err := json.Unmarshal(base.Raw, &m); err != nil {
		t.Fatal(err)
	}
	m["slot_budget"] = map[string]any{"status": production.SlotBudgetPreregistered, "gate_a_max_seconds": 3000, "slot_max_seconds": 3600,
		"inter_slot_max_seconds": 300, "epoch_max_seconds": 28800, "human_preregistration_sha256": hx([]byte("SYNTHETIC test pre-registration"))}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

// CasePilotRaw turns a pilot authority into a SYNTHETIC revision-3 (case
// partitioned, B-AUTH-1) one: case index of count, named caseID.
func CasePilotRaw(t testing.TB, raw []byte, caseID string, index, count int) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["authority_revision"] = production.PilotAuthorityRevisionCasePartitioned
	m["selector_version"] = production.PilotCaseSelectorVersion
	m["case_partition"] = map[string]any{"case_id": caseID, "case_index": index, "case_count": count}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// UsePilot writes raw under authority/name and makes it the configuration's
// pilot authority (call Save after).
func (f *Fixture) UsePilot(name string, raw []byte) {
	f.T.Helper()
	f.Cfg.PilotAuthority = d9live.FileRef{Path: f.write(filepath.Join("authority", name), raw), SHA256: hx(raw)}
}

// New builds a valid configuration (adoption recorded, budget set).
func New(t testing.TB) *Fixture {
	t.Helper()
	f := &Fixture{T: t, Repo: RepoRoot(t), Dir: t.TempDir(), Builds: map[string]qualification.BuildIdentity{}, Store: &Store{Objects: map[string][]byte{}}}
	pilotRaw := PreregisteredPilotRaw(t, true)
	pilotPath := f.write("authority/D9-PILOT-REV3-SYNTHETIC.json", pilotRaw)
	p, err := production.DecodePilot(pilotRaw, production.EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	f.Pilot = p
	f.ObservedUID = p.Authority.Cohort.KubeSystemUID
	gate, ctl := f.placeholder("arena-gate"), f.placeholder("arena-ctl")
	self := f.placeholder("arena-factory-production")
	gtool, d8 := f.placeholder("d8lv2-gatea"), f.placeholder("d8lv3-tool")
	py := f.placeholder("python3")
	wbin, rbin := f.placeholder("gcloud-writer"), f.placeholder("gcloud-reader")
	tools := map[d9live.Tool]string{
		d9live.ToolRunner: "day8eng/regress/cp-prep/tools/runner.py", d9live.ToolGuard: "day8eng/c4-commander/guard_v5_def010.py",
		d9live.ToolExportProm: "day8eng/regress/cp-prep/tools/export_prom_v3.py", d9live.ToolDriverL1A3: "day8eng/regress/cp-prep/tools/qual_driver_l1a3.py",
		d9live.ToolDriverV5: "day8eng/def026/qual_driver_v5.py", d9live.ToolDriverKafka: "day8eng/kafka/qual_driver_v6_kafka.py",
		d9live.ToolDriverBad: "day8eng/def010/qual_driver_v6_def010.py", d9live.ToolLaunchV2: "day8eng/regress/cp-prep/tools/launch_v2.py"}
	for k, v := range tools {
		tools[k] = filepath.Join(f.Repo, v)
	}
	dqDir := filepath.Join(f.Repo, "tools", "day9", "dq4")
	adoption := f.WriteAdoption(nil)
	families := map[string]d9live.FamilyProfile{}
	for _, id := range []string{"F-POD-CRASH", "F-SERVICE-LATENCY", "F-ERROR-RATE", "F-PG-LOCK-CONTENTION", "F-REDIS-LATENCY", "F-BAD-DEPLOY",
		"F-KAFKA-CONSUMER-SLOWDOWN", "F-RABBIT-CONSUMER-SLOWDOWN", "F-MINIO-LATENCY"} {
		families[id] = d9live.FamilyProfile{TargetContainer: "arena-node"}
	}
	coh := p.Authority.Cohort
	root := filepath.Join(f.Dir, "d9-root")
	f.Cfg = d9live.RunConfig{
		Schema: d9live.RunConfigSchema, Root: root, PilotAuthority: d9live.FileRef{Path: pilotPath, SHA256: hx(pilotRaw)},
		Runtime:            production.Runtime{GeneratorSHA: Revision, ArenaImageRepository: ImageRepo, ArenaImageDigest: ImageDigest},
		RuntimeImageSource: "https://github.com/psekashyap/odys",
		Binaries:           d9live.BinariesConfig{ArenaGate: gate, ArenaCtl: ctl, ArenaFactoryProductionSHA256: self.SHA256},
		Canary: canary.Authority{SourceManifestSHA256: strings.Repeat("4", 64), ArenaGateSHA256: gate.SHA256, ArenaCtlSHA256: ctl.SHA256,
			RuntimeImageID: "sha256:" + strings.Repeat("5", 64), FrozenDatasets: map[string]map[string]string{"dataset-v1": {"SHA256SUMS": "a"}}},
		Host: campaignrun.HostProbeConfig{KubeContext: coh.KubeContext, WorldNamespaceRE: coh.WorldNamespacePattern, Nodes: coh.Nodes,
			ArenaGatePath: gate.Path, ArenaCtlPath: ctl.Path, PrometheusURL: "http://127.0.0.1:19092", DiskPath: f.Dir},
		Reference: factory.ReferenceSetSelection{Mode: factory.ReferenceSetFile,
			Path: filepath.Join(f.Repo, "arena", "internal", "factory", "production", "novelty", "topology-reference-set-pre-v4.json"), SHA256: RefSetSHA},
		Environment: d9live.Environment{KubeContext: coh.KubeContext, ClusterUID: coh.KubeSystemUID, Kubectl: "/usr/local/bin/kubectl", Nodes: len(coh.Nodes),
			ImageOnNodes: coh.Nodes, SystemNamespaces: []string{"default", "kube-system", "kube-public", "kube-node-lease", "arena-observability", "local-path-storage"},
			PrometheusURL: "http://127.0.0.1:19092", PrometheusPortForward: &d9live.PortForward{Namespace: "arena-observability", Service: "svc/arena-prometheus", Ports: "19092:9090"},
			FrontDoorService: "svc-000", DiskFreeFloorGiB: 40},
		DQ: d9live.DQConfig{Python: py.Path, ToolDir: dqDir, Authority: d9live.DQAuthorityV4, Adoption: &adoption, ToolTimeoutSeconds: 600},
		Stage: d9live.StageConfig{Python: py.Path, Tools: tools, GateATool: gtool, D8LV3Tool: d8,
			RuntimeContainers: []string{"arena-node", "arena-traffic", "arena-trace-sink"}, MinRunningContainers: 20,
			HeartbeatStaleSeconds: 45, GuardStartGraceSeconds: 300, GuardVerdictMaxAgeSeconds: 900,
			Floors:      map[string]float64{"disk_floor_gib": 12, "mem_available_floor_gib": 4},
			Operational: map[string]float64{"startup_timeout_s": 900, "abort_wait_s": 600, "cleanup_wait_s": 600, "teardown_timeout_s": 600},
			GateA:       d9live.GateADriver{PhaseSec: 30, DeployTimeoutS: 1500, DestroyTimeoutS: 900, ReadyPolls: 120, ReadyPollS: 5, ChildUnwindS: 420},
			Families:    families},
		Custody: d9live.CustodyConfig{UploadPrefix: "train-d9-synthetic", EvaluatorPrivatePrefix: "evaluator-private-d9-synthetic",
			Uploader:       d9live.CommandSpec{Principal: Writer, Binary: wbin, Args: []string{"storage", "cp", "--no-clobber", "{local}", "gs://d9-synthetic/{key}"}},
			Reader:         d9live.CommandSpec{Principal: Reader, Binary: rbin, Args: []string{"storage", "cat", "gs://d9-synthetic/{key}"}},
			TimeoutSeconds: 300},
		GateAPolicy: d9live.GateAPolicyConfig{MaxAgeSeconds: 7200, MaxFutureSkewSeconds: 60},
	}
	f.Store.WriterBin, f.Store.ReaderBin = wbin.Path, rbin.Path
	f.Builds[self.Path] = qualification.BuildIdentity{ExecutableSHA256: self.SHA256, GoVersion: "go1.22.12", VCSRevision: Revision}
	f.Save()

	return f
}

// SelfPath is the placeholder for this executable.
func (f *Fixture) SelfPath() string { return filepath.Join(f.Dir, "bin", "arena-factory-production") }

func (f *Fixture) write(rel string, raw []byte) string {
	f.T.Helper()
	p := filepath.Join(f.Dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.T.Fatal(err)
	}
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		f.T.Fatal(err)
	}

	return p
}

// WriteAdoption writes a SYNTHETIC dq_v4 adoption (mutate edits it).
func (f *Fixture) WriteAdoption(mutate func(*d9live.Adoption)) d9live.FileRef {
	f.T.Helper()
	v4 := externaldq.AuthorityV4Proposed()
	a := d9live.Adoption{Schema: d9live.AdoptionSchema, Decision: "ADOPT", Adopts: v4.Name, Tools: v4.Tools, FileNames: v4.FileNames,
		DQSchema: v4.DQSchema, EligibilitySchema: v4.EligibilitySchema,
		ResidualsAccepted:            []string{"SYNTHETIC: R1-F12 first-stage validation", "SYNTHETIC: unsigned records", "SYNTHETIC: R10 incomplete-log acceptance"},
		FirstStageValidationRequired: true, AdoptedBy: "SYNTHETIC test human", AdoptedAt: time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC), ApproverIsHuman: true}
	if mutate != nil {
		mutate(&a)
	}
	raw, _ := json.MarshalIndent(a, "", "  ")
	p := f.write(fmt.Sprintf("dq/ADOPTION-%s.json", hx(raw)[:12]), raw)

	return d9live.FileRef{Path: p, SHA256: hx(raw)}
}

// Save writes the configuration and updates its pin.
func (f *Fixture) Save() {
	f.T.Helper()
	raw, err := json.MarshalIndent(f.Cfg, "", "  ")
	if err != nil {
		f.T.Fatal(err)
	}
	f.CfgPath = f.write(fmt.Sprintf("config/D9-RUN-CONFIG-%s.json", hx(raw)[:12]), raw)
	f.CfgSHA = hx(raw)
}

// Measure is the injected build-identity reader.
func (f *Fixture) Measure(path string) (qualification.BuildIdentity, error) {
	b, ok := f.Builds[path]
	if !ok {
		return b, fmt.Errorf("SYNTHETIC: no build identity for %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return b, err
	}
	b.ExecutableSHA256 = hx(raw)

	return b, nil
}

// Invocation is a d9live invocation over the fixture's seams.
func (f *Fixture) Invocation(scope d9live.Scope) d9live.Invocation {
	return d9live.Invocation{ConfigPath: f.CfgPath, ConfigSHA256: f.CfgSHA, Scope: scope, AuthorizationSHA256: hx([]byte("SYNTHETIC authorization")),
		Operator: "SYNTHETIC operator", SelfPath: f.SelfPath(), Measure: f.Measure, Process: f.Store.Run, Procs: func() ([]productionrun.Proc, error) { return nil, nil },
		ObserveClusterUID: func(context.Context, string, string) (string, error) { return f.ObservedUID, nil }}
}

// Store is a SYNTHETIC write-once object store behind the custody
// commands' argv (writer: storage cp --no-clobber LOCAL gs://b/KEY; reader:
// storage cat gs://b/KEY).
type Store struct {
	mu                   sync.Mutex
	WriterBin, ReaderBin string
	Objects              map[string][]byte
	// Corrupt, when set, makes the reader return other bytes for keys
	// containing it (C02).
	Corrupt string
	Calls   [][]string
}

type exitErr int

func (e exitErr) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitErr) ExitCode() int { return int(e) }

// Run is the externaldq.ProcessRunner of the custody commands.
func (s *Store) Run(_ context.Context, argv []string) ([]byte, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls = append(s.Calls, append([]string(nil), argv...))
	switch {
	case len(argv) == 6 && argv[0] == s.WriterBin && argv[1] == "storage" && argv[2] == "cp" && argv[3] == "--no-clobber":
		key := strings.TrimPrefix(argv[5], "gs://d9-synthetic/")
		if _, ok := s.Objects[key]; ok {
			return nil, []byte("exists"), exitErr(1)
		}
		raw, err := os.ReadFile(argv[4])
		if err != nil {
			return nil, []byte(err.Error()), exitErr(1)
		}
		s.Objects[key] = raw

		return nil, nil, nil
	case len(argv) == 4 && argv[0] == s.ReaderBin && argv[1] == "storage" && argv[2] == "cat":
		key := strings.TrimPrefix(argv[3], "gs://d9-synthetic/")
		raw, ok := s.Objects[key]
		if !ok {
			return nil, []byte("not found"), exitErr(1)
		}
		if s.Corrupt != "" && strings.Contains(key, s.Corrupt) {
			raw = append(bytes.Clone(raw), 'X')
		}

		return bytes.Clone(raw), nil, nil
	}

	return nil, []byte("SYNTHETIC store: unexpected argv"), exitErr(2)
}

// Judge is a deterministic SYNTHETIC production.Judge (the productionrun
// test judge): the world bundle depends on regime, seed and profile only,
// never on the episode ID, as the real generator's bundle does.
type Judge struct{}

func h64(parts ...string) uint64 {
	s := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	var v uint64
	for _, b := range s[:8] {
		v = v<<8 | uint64(b)
	}

	return v
}

func hs(parts ...string) string { return hx([]byte(strings.Join(parts, "\x00"))) }

func (Judge) Judge(regime string, seed int64, profile, _ string) (production.Judgment, error) {
	s := fmt.Sprint(seed)
	n := func(k string, m uint64) int { return int(h64(k, regime, s) % m) }
	fp := factory.TopologyFingerprint{Version: factory.TopologyFingerprintVersion, ExactTopologyFingerprint: hs("exact", regime, s),
		NormalizedTopologyFingerprint: hs("norm", regime, s), Features: factory.TopologyFeatures{ServiceCount: 10 + n("sc", 40), EdgeCount: 10 + n("ec", 80),
			SyncEdgeCount: 5 + n("se", 60), GraphDepth: 3 + n("gd", 20), MaxFanIn: 1 + n("fi", 8), MaxFanOut: 1 + n("fo", 8), QueueCount: n("q", 6),
			FanInHistogram: map[string]int{"1": n("h1", 20)}, FanOutHistogram: map[string]int{"1": n("h2", 20)}, WeisfeilerLehmanSHA: hs("wl", regime, s)}}
	j := production.Judgment{Verdict: production.VerdictEligible, TargetMilliRPS: 4000, TargetPeakMilliRPS: 4000, SafePeakMilliRPS: 9000,
		WorldBundleSHA256: hs("b", regime, s, profile), MaterializedBundleSHA256: hs("m", regime, s, profile), Fingerprint: &fp}
	for i := 0; i < 3; i++ {
		svc := fmt.Sprintf("svc-%03d", 1+int(h64("svc", s, fmt.Sprint(i))%20))
		j.Targets = append(j.Targets,
			production.TargetFact{Family: "LATENCY_DEGRADATION", Service: svc, ExpectedRPS: 3, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50},
			production.TargetFact{Family: "SERVICE_ERROR", Service: svc, ExpectedRPS: 3},
			production.TargetFact{Family: "DB_LOCK_CONTENTION", Service: svc, Slot: "d0", ExpectedRPS: 3},
			production.TargetFact{Family: "REDIS_SLOW", Service: svc, Slot: "d1", ExpectedRPS: 3, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50})
	}

	return j, nil
}

// WriteFirstStageValidation writes a SYNTHETIC runbook step 8 report (the
// shape the pinned dq_v4 validator writes for a QUALIFIED Gate-A stage)
// bound to the fixture's arena-gate, and returns its pin.
func (f *Fixture) WriteFirstStageValidation() d9live.FileRef {
	f.T.Helper()
	v4 := externaldq.AuthorityV4Proposed()
	reqs := map[string]any{}
	for _, id := range []string{"SEAL", "SEAL_PIN", "ID_CLUSTER", "ID_GATE_SHA", "ID_IMAGE", "ID_SOURCE", "ID_ACTUATOR", "GATE_QUAL_STEPS"} {
		reqs[id] = map[string]any{"status": "PASS"}
	}
	raw, _ := json.MarshalIndent(map[string]any{"schema": v4.DQSchema, "kind": "gate", "tool_sha256": v4.Tools[externaldq.ToolDQ], "exit_code": 0,
		"classification": "SYNTHETIC", "technical_outcome": "QUALIFIED", "seal_ok": true, "identities": map[string]any{"gate_sha256": f.Cfg.Binaries.ArenaGate.SHA256, "actuator": "F-SERVICE-LATENCY",
			"cluster_uid": f.Cfg.Environment.ClusterUID, "image_digest": f.Cfg.Runtime.ArenaImageDigest, "source_revision": f.Cfg.Runtime.GeneratorSHA},
		"requirements": reqs}, "", "  ")
	p := f.write("validation/P000002-gate-a-dq-v4.SYNTHETIC.json", raw)

	return d9live.FileRef{Path: p, SHA256: hx(raw)}
}

// CompoundPilotRaw turns a pilot authority into a SYNTHETIC revision-4
// C14-COMPOUND one (S-DEPENDENT-COMPOUND/DC-1): the revision-3 case
// partition, exactly F-SERVICE-LATENCY and F-POD-CRASH admitted, the
// [HEALTHY, compound] epoch and the pinned compound block naming q01cSHA.
func CompoundPilotRaw(t testing.TB, raw []byte, q01cSHA string) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(CasePilotRaw(t, raw, "c14-dc1", 3, 64), &m); err != nil {
		t.Fatal(err)
	}
	m["authority_revision"] = production.PilotAuthorityRevisionCompound
	pod := map[string]any{"actuator_id": "F-POD-CRASH", "effect_receipt": map[string]any{"affected_signal": "crashed_path_ops", "min_affected_fraction": 0.01, "min_affected_ops": 2},
		"expected_experimental_condition": "POD_CRASH_RESTART", "family": "POD_CRASH_RESTART", "ladder": []any{map[string]any{"pod_count": 1}},
		"operation": "kubernetes.pod_crash", "provider_kind": "kubernetes", "target_rule": "SERVICE_WITH_SYNC_CALLERS_SINGLE_REPLICA", "wave": 1}
	for _, x := range m["actuator_families"].([]any) {
		af := x.(map[string]any)
		switch af["actuator_id"] {
		case production.CompoundActuatorA:
		case production.CompoundActuatorB:
			af["pilot_admitted"], af["schedule_binding"] = true, pod
			delete(af, "not_admitted_reason")
		default:
			if af["pilot_admitted"] == true {
				af["pilot_admitted"] = false
				delete(af, "schedule_binding")
				af["not_admitted_reason"] = "not a DC-1 member"
			}
		}
	}
	ep := m["epoch"].(map[string]any)
	ep["size"], ep["healthy_slots"], ep["controlled_fault_slots"] = 2, 1, 1
	ep["slots"] = []any{
		map[string]any{"slot_index": 0, "episode_mode": "HEALTHY", "regime": "small_sparse", "load_profile": "HEALTHY_LOW"},
		map[string]any{"slot_index": 1, "episode_mode": "CONTROLLED_FAULT", "regime": "small_sparse", "load_profile": "HEALTHY_LOW",
			"fault_family": production.CompoundFamilyA, "compound_family": production.CompoundFamilyB},
	}
	m["compound"] = production.CompoundContract{Schema: production.CompoundContractSchema, Release: production.CompoundRelease, ScenarioID: production.CompoundScenarioID,
		HarnessScenario: production.CompoundHarnessScenario, ScenarioVersion: dc1.ScenarioVersion, Relationship: production.CompoundRelationship,
		Members: production.DC1Members(), TopologyRule: dc1.TopologyRule, MinTargetRPS: production.CompoundMinTargetRPS, Schedule: production.DC1Schedule(),
		DrainRule: dc1.DrainRule, F01MemberRule: dc1.MemberRule, QuiescenceContract: production.CompoundQuiescenceSchema, QuiescenceRecordSHA256: q01cSHA}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// Q01CRecordRaw is a SYNTHETIC q01c record header (what the controller
// reads before q01c runs; q01c itself validates the rest).
func Q01CRecordRaw(campaign, cluster string) []byte {
	raw, _ := json.MarshalIndent(map[string]any{"schema": "arena.d9.q01c-tolerances.v1", "contract": "arena.d9.q01c.v1", "status": "PREREGISTERED",
		"preregistered_by": "SYNTHETIC", "preregistered_at": "2026-10-25T00:00:00Z", "campaign_id": campaign, "cluster_uid": cluster,
		"scenario": production.CompoundScenarioID, "timing": map[string]any{"min_gate_a_gap_seconds": 60}}, "", "  ")

	return raw
}

// WriteFile writes raw under the fixture directory and returns its pin.
func (f *Fixture) WriteFile(rel string, raw []byte) d9live.FileRef {
	f.T.Helper()

	return d9live.FileRef{Path: f.write(rel, raw), SHA256: hx(raw)}
}
