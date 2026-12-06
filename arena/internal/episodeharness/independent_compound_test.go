package episodeharness

// DEF-027 (Day 8, DIAGNOSTIC/UNQUALIFIED, offline only): genuinely independent
// compound roots on small_dense/482302501, decided by the REAL harness
// independence contract (proveIndependent in this package, unchanged), never by
// a re-implementation of it.
//
// This file is test-only: it changes no production code path and no binary the
// campaign has pinned. It provides
//
//   - the negative controls: the sealed E6 (IC-1) and E7 (IC-4) refusals on
//     small_sparse/91000001 are reproduced byte-for-byte from their own sealed
//     TARGETS and receipts;
//   - the small_dense/482302501 root-pair enumeration for IC-1/IC-4 (and the
//     IC-3/IC-5/IC-6 feasibility report), every verdict from proveIndependent;
//   - "admit v2": the CP-PREP admit-tool admit stages (ported unchanged from
//     tools/src/admit-tool/main.go) plus the one stage the campaign was
//     missing, the harness's own pre-injection independence proof. Built with
//     `go test -c`, the test binary is a drop-in admission tool:
//     `<bin> admit SPEC.json` (same spec, same JSON verdict shape, exit 1 on
//     refusal) and `<bin> independence TARGETS.json S-ID/VARIANT` (the
//     receipt-free independence pre-check).
//
// The private slot ground truth is derived exactly as the materialized world
// derives it (liveworld.worldSlotGroundTruth); slot_ground_truth_digest_test.go
// in package liveworld pins the digest of that unexported derivation and this
// file pins the same digest of its own, so the two cannot drift.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const (
	def027AdmitSchema = "day8-eng.def027.admit-v2"
	// Bundles of the two worlds (sealed facts provenance + Phase B prep).
	def027SparseBundle = "2006c08bc9f1207e2f2f8a2eb970ebc0b5805c0fa30762bbc530612f49f3df1c"
	def027DenseBundle  = "a4936f930baff719a5f5349b37347f7a58e73eb42eedb5ed3f9f1b41d5a3fec1"
	// SHA-256 of json.Marshal(slot ground truth) of each world; the liveworld
	// test pins the same values for worldSlotGroundTruth.
	def027SparseSlotsDigest = "3530f77dca13da5b22710ecd507fb98ce71114ac6ed50e58d673335058f87ca7"
	def027DenseSlotsDigest  = "bb4923450fdc832b5aeb158987ed491a1f97096c18a0c929be16b5709b25f9a5"
	// Gate-A SL/REDIS target rule (phaseb_make.py): worst_call_latency_ms +
	// injected latency < min_caller_timeout_ms, min_caller_timeout_ms > 0.
	def027InjectedLatencyMS = 300
	// RABBIT root of the campaign (G4/E4/E7): delay_ms 3000, TTL 4m in E3.
	def027RabbitDelayMS = 3000
	// Safety ceiling (project invariant 6) the RABBIT consumer choice must
	// respect even with zero consumption during the 4m E3 fault TTL.
	def027QueueDepthMax = 500
	def027FaultTTLSec   = 240
)

// def027Out, when set (go test ... -args -def027.out=PATH), receives the
// small_dense enumeration evidence as JSON.
var def027Out = flag.String("def027.out", "", "write the DEF-027 small_dense enumeration JSON here")

// def027DensePrepared are the Phase B prepared Gate-A roots of
// small_dense/482302501 (PHASEB-PREP.json, STAGES.json c0cde406...). They
// exist on that world only.
var def027DensePrepared = map[string]string{"SL-svc018-300": "BSD-G1", "REDIS-svc007-d0-300": "BSD-G2"}

func def027Testdata(parts ...string) string {
	return filepath.Join(append([]string{"testdata", "independent-compound"}, parts...)...)
}

// def027WorldSlots is liveworld.worldSlotGroundTruth, line for line: every
// configs/*.yaml of the generated bundle, sorted, loaded and slot-assigned
// with the runtime's own deterministic assignment.
func def027WorldSlots(files map[string][]byte) (map[string]config.SlotGroundTruth, error) {
	paths := make([]string, 0, len(files))
	for path := range files {
		if strings.HasPrefix(path, "configs/") && strings.HasSuffix(path, ".yaml") {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, fmt.Errorf("world bundle carries no service configs")
	}
	out := make(map[string]config.SlotGroundTruth, len(paths))
	for _, path := range paths {
		cfg, err := config.Load(bytes.NewReader(files[path]))
		if err != nil {
			return nil, fmt.Errorf("load generated config %s for slot ground truth: %w", path, err)
		}
		if cfg.Service.Name == "" {
			return nil, fmt.Errorf("generated config %s has no service name", path)
		}
		if _, exists := out[cfg.Service.Name]; exists {
			return nil, fmt.Errorf("duplicate generated service %q", cfg.Service.Name)
		}
		out[cfg.Service.Name] = config.AssignSlots(cfg).GroundTruth()
	}

	return out, nil
}

func def027SlotsDigest(slots map[string]config.SlotGroundTruth) string {
	raw, err := json.Marshal(slots)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

func def027LoadConfigFile(path string) (live.Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return live.Config{}, err
	}
	defer f.Close()

	return live.LoadConfig(f)
}

// ---------------------------------------------------------------------------
// Ported unchanged from CP-PREP tools/src/admit-tool/main.go (topology,
// satisfied, build, admitSpec): the campaign admission stages. Only the
// package qualifier is dropped (this file is package episodeharness).
// ---------------------------------------------------------------------------

func def027Topology(w worldgen.WorldSpec) map[string]any {
	kinds := map[string][]string{}
	for _, d := range w.Datastores {
		kinds[d.Kind] = append(kinds[d.Kind], d.Name)
	}
	at := ""
	if w.AsyncTransport != nil {
		at = w.AsyncTransport.Provider
	}
	queues := []map[string]string{}
	for _, q := range w.Queues {
		queues = append(queues, map[string]string{"name": q.Name, "producer": q.Producer, "consumer": q.Consumer})
	}
	return map[string]any{"async_provider": at, "datastores": kinds, "queues": queues, "services": len(w.Services)}
}

func def027Satisfied(r Requirement, w worldgen.WorldSpec) (bool, string) {
	has := func(kind string) bool {
		for _, d := range w.Datastores {
			if d.Kind == kind {
				return true
			}
		}
		return false
	}
	at := ""
	if w.AsyncTransport != nil {
		at = w.AsyncTransport.Provider
	}
	switch r {
	case RequireKafka:
		return at == "kafka", "async transport " + at
	case RequireRabbitMQ:
		return at == "rabbitmq", "async transport " + at
	case RequireMinIO:
		return has("minio"), "minio datastore present"
	case RequireRealizedLoad:
		return false, "load tier needs the world to realize the load arrival rate; the candidate world serves 1 rps (traffic_throttled, queue-004)"
	}
	return false, "unknown requirement"
}

type def027AdmitSpec struct {
	ReceiptDir string   `json:"receipt_dir"`
	Targets    string   `json:"targets"`
	Command    []string `json:"command"`
	Binding    struct {
		ExecutableSHA256 string `json:"executable_sha256"`
		GoVersion        string `json:"go_version"`
		VCSRevision      string `json:"vcs_revision"`
		KubeContext      string `json:"kube_context"`
		ClusterUID       string `json:"cluster_uid"`
	} `json:"binding"`
}

func def027Build(cmd []string, cfg live.Config) (Scenario, map[string]any, error) {
	info := map[string]any{}
	switch {
	case len(cmd) >= 2 && cmd[0] == "run":
		id := ID(cmd[1])
		choices := []FaultChoice{}
		for _, fid := range cmd[2:] {
			t, p, err := cfg.EpisodeBinding(fid)
			if err != nil {
				return Scenario{}, info, err
			}
			choices = append(choices, FaultChoice{FaultID: fid, Target: t, Params: p})
		}
		arity := map[ID]int{E1: 0, E2: 1, E3: 2, E4: 2, E5: 1}
		if n, ok := arity[id]; !ok || n != len(choices) {
			return Scenario{}, info, fmt.Errorf("%s takes %d fault id(s)", id, n)
		}
		info["label"] = string(id)
		switch id {
		case E1:
			s, err := NewE1()
			return s, info, err
		case E2:
			s, err := NewE2(choices[0])
			return s, info, err
		case E3:
			s, err := NewE3(choices[0], choices[1])
			return s, info, err
		case E4:
			s, err := NewE4(choices[0], choices[1])
			return s, info, err
		default:
			s, err := NewE5(choices[0])
			return s, info, err
		}
	case len(cmd) == 2 && cmd[0] == "scenario":
		family, variantID, _ := strings.Cut(cmd[1], "/")
		entry, ok := LookupCatalogue(CatalogueID(family))
		if !ok {
			return Scenario{}, info, fmt.Errorf("unknown catalogue scenario %q", cmd[1])
		}
		info["catalogue_entry"] = entry.ID
		if entry.Family() {
			v, ok := entry.Variant(variantID)
			if !ok {
				return Scenario{}, info, fmt.Errorf("scenario %s needs a variant", entry.ID)
			}
			bindings := []FaultChoice{}
			for _, id := range v.Actuators {
				t, p, err := cfg.EpisodeBinding(id)
				if err != nil {
					return Scenario{}, info, err
				}
				bindings = append(bindings, FaultChoice{FaultID: id, Target: t, Params: p})
			}
			s, v2, err := entry.BuildVariant(v.ID, bindings)
			info["variant"] = map[string]any{"id": v2.ID, "status": v2.Status, "relation": v2.Relation, "requires": v2.Requires, "equal_params": v2.EqualParams}
			return s, info, err
		}
		var choice FaultChoice
		if !entry.Healthy() {
			t, p, err := cfg.EpisodeBinding(entry.Actuator)
			if err != nil {
				return Scenario{}, info, err
			}
			choice = FaultChoice{FaultID: entry.Actuator, Target: t, Params: p}
			info["binding_params_before_catalogue_override"] = p
		}
		s, err := entry.Build(choice)
		return s, info, err
	}
	return Scenario{}, info, fmt.Errorf("command must be run <E..> <fault ids> or scenario <S-ID>[/<VARIANT>]")
}

// ---------------------------------------------------------------------------
// The independence stage (new in v2): exactly the runner's pre-injection gate
// (runner.go execute: Relationship INDEPENDENT with more than one fault ->
// proveIndependent over the materialized world's slot ground truth).
// ---------------------------------------------------------------------------

type def027IndependenceVerdict struct {
	Applies     bool   `json:"applies"`
	Proven      bool   `json:"proven"`
	Error       string `json:"error,omitempty"`
	SlotsDigest string `json:"slots_sha256"`
}

func def027Independence(sc Scenario, b worldgen.Bundle) (def027IndependenceVerdict, error) {
	slots, err := def027WorldSlots(b.Files)
	if err != nil {
		return def027IndependenceVerdict{}, err
	}
	v := def027IndependenceVerdict{SlotsDigest: def027SlotsDigest(slots)}
	if sc.Plan.Relationship != episode.RelationshipIndependent || len(sc.Faults) <= 1 {
		return v, nil
	}
	v.Applies = true
	if err := proveIndependent(slots, sc.Faults); err != nil {
		v.Error = err.Error()

		return v, err
	}
	v.Proven = true

	return v, nil
}

// def027Admit is admit-tool admit with the independence stage appended after
// admit_plan (the harness order: arena-gate admits, then the runner
// materializes and proves independence before anything is injected). It
// returns the JSON verdict and the process exit code.
func def027Admit(path string) (map[string]any, int) {
	res := map[string]any{"schema": def027AdmitSchema}
	fail := func(stage string, err error) (map[string]any, int) {
		res["result"], res["refused_at"], res["error"] = "REFUSED", stage, err.Error()
		return res, 1
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fail("spec", err)
	}
	var sp def027AdmitSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sp); err != nil {
		return fail("spec", err)
	}
	res["command"] = sp.Command
	expect := qualification.Binding{
		Build:       qualification.BuildIdentity{ExecutableSHA256: sp.Binding.ExecutableSHA256, GoVersion: sp.Binding.GoVersion, VCSRevision: sp.Binding.VCSRevision},
		Environment: qualification.EnvironmentIdentity{KubeContext: sp.Binding.KubeContext, ClusterUID: sp.Binding.ClusterUID},
	}
	store, err := qualification.OpenStore(sp.ReceiptDir, nil)
	if err != nil {
		return fail("open_store", err)
	}
	loaded, err := store.Load(expect)
	if err != nil {
		return fail("load", err)
	}
	q := loaded.QualifiedIDs()
	rej := []string{}
	for _, r := range loaded.Rejected {
		rej = append(rej, r.File+": "+r.Reason.Error())
	}
	res["receipts_qualified"], res["receipts_rejected"] = q, rej
	cfg, err := def027LoadConfigFile(sp.Targets)
	if err != nil {
		return fail("targets", err)
	}
	sc, info, err := def027Build(sp.Command, cfg)
	res["build"] = info
	if err != nil {
		return fail("scenario", err)
	}
	reg, _, err := qualification.NewEpisodeRegistry(store, expect, actuator.Env{})
	if err != nil {
		return fail("registry", err)
	}
	res["registry_qualified_ids"] = reg.QualifiedIDs()
	res["scenario"] = def027ScenarioJSON(sc)
	b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		return fail("world", err)
	}
	capy, err := worldgen.CheckLoadProfileCapacity(b.World)
	if err != nil {
		return fail("capacity", err)
	}
	tc, err := worldgen.TraceSinkContractForWorld(b.World)
	if err != nil {
		return fail("trace_contract", err)
	}
	res["world"] = map[string]any{"bundle": b.WorldBundleSHA256, "safe_peak_milli_rps": capy.SafePeakMilliRPS, "trace_max_spans": tc.Retention.MaxSpans,
		"trace_required_spans": tc.Retention.RequiredSpans, "topology": def027Topology(b.World)}
	if v, ok := info["variant"].(map[string]any); ok {
		for _, r := range v["requires"].([]Requirement) {
			if ok, why := def027Satisfied(r, b.World); !ok {
				return fail("topology_requirement", fmt.Errorf("%s not satisfied: %s", r, why))
			}
		}
	}
	if _, err := reg.AdmitPlan(sc.Plan); err != nil {
		return fail("admit_plan", err)
	}
	iv, err := def027Independence(sc, b)
	res["independence"] = iv
	if err != nil {
		return fail("independence", err)
	}
	res["result"] = "ADMITTED"

	return res, 0
}

// def027IndependenceOnly is the receipt-free pre-check: targets + scenario +
// world + the independence stage, for compounds whose Gate-A receipts do not
// exist yet. It never says ADMITTED: its result is INDEPENDENCE_PROVEN or
// REFUSED.
func def027IndependenceOnly(targets, scenario string) (map[string]any, int) {
	res := map[string]any{"schema": def027AdmitSchema + ".independence-only", "command": []string{"scenario", scenario}}
	fail := func(stage string, err error) (map[string]any, int) {
		res["result"], res["refused_at"], res["error"] = "REFUSED", stage, err.Error()
		return res, 1
	}
	cfg, err := def027LoadConfigFile(targets)
	if err != nil {
		return fail("targets", err)
	}
	sc, info, err := def027Build([]string{"scenario", scenario}, cfg)
	res["build"] = info
	if err != nil {
		return fail("scenario", err)
	}
	res["scenario"] = def027ScenarioJSON(sc)
	b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		return fail("world", err)
	}
	res["world"] = map[string]any{"bundle": b.WorldBundleSHA256, "topology": def027Topology(b.World)}
	if v, ok := info["variant"].(map[string]any); ok {
		for _, r := range v["requires"].([]Requirement) {
			if ok, why := def027Satisfied(r, b.World); !ok {
				return fail("topology_requirement", fmt.Errorf("%s not satisfied: %s", r, why))
			}
		}
	}
	iv, err := def027Independence(sc, b)
	res["independence"] = iv
	if err != nil {
		return fail("independence", err)
	}
	if !iv.Applies {
		return fail("independence", fmt.Errorf("scenario %s is not an INDEPENDENT compound", scenario))
	}
	res["result"] = "INDEPENDENCE_PROVEN"

	return res, 0
}

func def027ScenarioJSON(sc Scenario) map[string]any {
	faults := []map[string]any{}
	for i, f := range sc.Plan.Faults {
		c := sc.Faults[i]
		faults = append(faults, map[string]any{"fault_id": f.FaultID, "offset": f.Offset.String(), "ttl": f.TTL.String(), "expected": f.Expected,
			"service": c.Target.Service, "slot": c.Target.Slot, "provider_kind": c.Target.ProviderKind, "provider_ref": c.Target.ProviderRef, "params": c.Params})
	}

	return map[string]any{"id": sc.ID, "version": sc.Version, "plan_id": sc.Plan.ID, "arm": sc.Plan.Arm, "traffic": sc.Plan.Traffic,
		"observation_window": sc.Plan.ObservationWindow.String(), "relationship": sc.Plan.Relationship, "faults": faults,
		"recovery_observation": sc.Timing.RecoveryObservation.String()}
}

// TestMain turns the compiled test binary into the admission tool when its
// first argument is a subcommand; otherwise it is the ordinary test binary.
func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && (os.Args[1] == "admit" || os.Args[1] == "independence") {
		var (
			res  map[string]any
			code int
		)
		switch {
		case os.Args[1] == "admit" && len(os.Args) == 3:
			res, code = def027Admit(os.Args[2])
		case os.Args[1] == "independence" && len(os.Args) == 4:
			res, code = def027IndependenceOnly(os.Args[2], os.Args[3])
		default:
			fmt.Fprintln(os.Stderr, "usage: admit SPEC.json | independence TARGETS.json S-ID/VARIANT")
			os.Exit(2)
		}
		raw, _ := json.MarshalIndent(res, "", " ")
		fmt.Println(string(raw))
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// ---------------------------------------------------------------------------
// Negative controls: E6 and E7 on small_sparse/91000001.
// ---------------------------------------------------------------------------

func def027WriteSpec(t *testing.T, stage string) string {
	t.Helper()
	abs, err := filepath.Abs(def027Testdata(stage))
	if err != nil {
		t.Fatal(err)
	}
	sp := map[string]any{
		"receipt_dir": filepath.Join(abs, "receipts"),
		"targets":     filepath.Join(abs, "TARGETS.json"),
		"command":     []string{"scenario", map[string]string{"E6": "S-INDEPENDENT-COMPOUND/IC-1", "E7": "S-INDEPENDENT-COMPOUND/IC-4"}[stage]},
		"binding": map[string]string{
			"executable_sha256": "7fa79e2b9df5e00f6cd64adeb6ce0aa98c83982d9938f5ea839f649dba1ef5cf", "go_version": "go1.22.12",
			"vcs_revision": "aeb3767a36688a79bb954c846569feca94719fe9", "kube_context": "kind-arena-day6",
			"cluster_uid": "5e5e0006-0000-4000-8000-5e5e00000006",
		},
	}
	raw, _ := json.Marshal(sp)
	p := filepath.Join(t.TempDir(), "ADMISSION-SPEC.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	return p
}

func TestDEF027NegativeControlsReproduceE6E7(t *testing.T) {
	for _, stage := range []string{"E6", "E7"} {
		t.Run(stage, func(t *testing.T) {
			logged, err := os.ReadFile(def027Testdata(stage, "REFUSAL.txt"))
			if err != nil {
				t.Fatal(err)
			}
			line := strings.TrimSpace(string(logged))
			res, code := def027Admit(def027WriteSpec(t, stage))
			if code != 1 || res["result"] != "REFUSED" || res["refused_at"] != "independence" {
				t.Fatalf("admit v2 on sealed %s: code %d result %v at %v: %v", stage, code, res["result"], res["refused_at"], res["error"])
			}
			msg, _ := res["error"].(string)
			if !errors.Is(fmt.Errorf("%w", ErrIndependenceUnproven), ErrIndependenceUnproven) || !strings.HasPrefix(msg, ErrIndependenceUnproven.Error()+":") {
				t.Fatalf("%s: refusal %q is not ErrIndependenceUnproven", stage, msg)
			}
			// The live arena-gate line ends with exactly the harness error.
			if !strings.HasSuffix(line, msg) {
				t.Fatalf("%s: offline refusal\n  %s\nis not the sealed live refusal\n  %s", stage, msg, line)
			}
			w := res["world"].(map[string]any)
			if w["bundle"] != def027SparseBundle {
				t.Fatalf("%s: world %v, want %s", stage, w["bundle"], def027SparseBundle)
			}
			if d := res["independence"].(def027IndependenceVerdict).SlotsDigest; d != def027SparseSlotsDigest {
				t.Fatalf("%s: slot ground truth digest %s, want %s", stage, d, def027SparseSlotsDigest)
			}
			// Every stage before independence admitted it: the v1 tool's
			// verdict was ADMITTED, the gap DEF-027 closes.
			if q := res["receipts_qualified"].([]string); len(q) != 2 {
				t.Fatalf("%s: receipts qualified %v", stage, q)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// small_dense/482302501: candidates, pairs, and the plan evidence.
// ---------------------------------------------------------------------------

type def027Fact struct {
	FaultFamily        string  `json:"fault_family"`
	Service            string  `json:"service"`
	Slot               string  `json:"slot,omitempty"`
	ExpectedRPS        float64 `json:"expected_rps"`
	MinCallerTimeoutMS float64 `json:"min_caller_timeout_ms"`
	WorstCallLatencyMS float64 `json:"worst_call_latency_ms"`
}

type def027Root struct {
	ID       string           `json:"id"`
	Actuator string           `json:"actuator"`
	Family   string           `json:"family"`
	Kind     string           `json:"kind"`
	Service  string           `json:"service"`
	Slot     string           `json:"slot"`
	Params   map[string]int64 `json:"params"`
	// Resource is the effective resource the slot names in this world.
	Resource string `json:"resource,omitempty"`
	// GateA is the per-actuator Gate-A eligibility of this root on this
	// world, and why.
	GateAEligible bool           `json:"gate_a_eligible"`
	GateAWhy      string         `json:"gate_a_why"`
	Fact          *def027Fact    `json:"fact,omitempty"`
	Extra         map[string]any `json:"extra,omitempty"`
	Prepared      string         `json:"prepared_gate,omitempty"`
}

type def027Pair struct {
	Variant           string   `json:"variant"`
	A                 string   `json:"a"`
	B                 string   `json:"b"`
	Proven            bool     `json:"proven"`
	Error             string   `json:"error,omitempty"`
	ClosureA          []string `json:"closure_a"`
	ClosureB          []string `json:"closure_b"`
	Shared            []string `json:"shared,omitempty"`
	BothGateAEligible bool     `json:"both_gate_a_eligible"`
	// SharedUpstream is informational only (NOT part of the harness
	// contract, which is downstream-closure disjointness): nodes that reach
	// both targets, i.e. common callers whose workload both faults see.
	SharedUpstream []string `json:"shared_upstream,omitempty"`
	// ClosureSize is |closure_a| + |closure_b| (smaller = smaller blast radius).
	ClosureSize int `json:"closure_size"`
}

func def027DenseWorld(t *testing.T) (live.Config, worldgen.Bundle, map[string]config.SlotGroundTruth) {
	t.Helper()
	cfg, err := def027LoadConfigFile(def027Testdata("BSD-H0", "TARGETS.json"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		t.Fatal(err)
	}
	if b.WorldBundleSHA256 != def027DenseBundle {
		t.Fatalf("small_dense/482302501 bundle %s, want %s", b.WorldBundleSHA256, def027DenseBundle)
	}
	slots, err := def027WorldSlots(b.Files)
	if err != nil {
		t.Fatal(err)
	}

	return cfg, b, slots
}

func def027Facts(t *testing.T) []def027Fact {
	t.Helper()
	raw, err := os.ReadFile(def027Testdata("TARGET-FACTS-small_dense-482302501.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Bundle string       `json:"bundle"`
		Err    string       `json:"err"`
		Facts  []def027Fact `json:"facts"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Bundle != def027DenseBundle || doc.Err != "" {
		t.Fatalf("facts are for %s (err %q)", doc.Bundle, doc.Err)
	}

	return doc.Facts
}

// def027Candidates lists every root of the five actuators the IC variants
// use, with the campaign's per-actuator Gate-A eligibility on this world.
func def027Candidates(t *testing.T, b worldgen.Bundle, slots map[string]config.SlotGroundTruth, facts []def027Fact, prepared map[string]string) map[string][]def027Root {
	t.Helper()
	byKey := map[string]def027Fact{}
	for _, f := range facts {
		byKey[f.FaultFamily+"/"+f.Service+"/"+f.Slot] = f
	}
	dsKind := map[string]string{}
	for _, d := range b.World.Datastores {
		dsKind[d.Name] = d.Kind
	}
	asyncProvider := ""
	if b.World.AsyncTransport != nil {
		asyncProvider = b.World.AsyncTransport.Provider
	}
	services := make([]string, 0, len(slots))
	for s := range slots {
		services = append(services, s)
	}
	sort.Strings(services)
	out := map[string][]def027Root{}
	gateRule := func(f def027Fact) (bool, string) {
		switch {
		case f.MinCallerTimeoutMS <= 0:
			return false, "no caller timeout (no caller): Gate-A target rule needs min_caller_timeout_ms > 0"
		case f.WorstCallLatencyMS+def027InjectedLatencyMS >= f.MinCallerTimeoutMS:
			return false, fmt.Sprintf("worst %g + %d ms >= caller timeout %g ms", f.WorstCallLatencyMS, def027InjectedLatencyMS, f.MinCallerTimeoutMS)
		case f.ExpectedRPS <= 0:
			return false, "expected_rps 0: no traffic reaches the target"
		}
		return true, fmt.Sprintf("worst %g + %d ms < caller timeout %g ms; expected %.4g rps", f.WorstCallLatencyMS, def027InjectedLatencyMS, f.MinCallerTimeoutMS, f.ExpectedRPS)
	}
	for _, f := range facts {
		switch f.FaultFamily {
		case "LATENCY_DEGRADATION":
			ok, why := gateRule(f)
			f := f
			out["SL"] = append(out["SL"], def027Root{ID: "SL-" + strings.ReplaceAll(f.Service, "-", "") + "-300", Actuator: actuator.ActuatorServiceLatency,
				Family: f.FaultFamily, Kind: "workload_control", Service: f.Service, Params: map[string]int64{"latency_ms": def027InjectedLatencyMS},
				GateAEligible: ok, GateAWhy: why, Fact: &f})
		case "REDIS_SLOW":
			ok, why := gateRule(f)
			f := f
			out["REDIS"] = append(out["REDIS"], def027Root{ID: "REDIS-" + strings.ReplaceAll(f.Service, "-", "") + "-" + f.Slot + "-300", Actuator: actuator.ActuatorRedisLatency,
				Family: f.FaultFamily, Kind: "redis", Service: f.Service, Slot: f.Slot, Params: map[string]int64{"latency_ms": def027InjectedLatencyMS},
				Resource: "datastore:" + slots[f.Service].Datastores[f.Slot], GateAEligible: ok, GateAWhy: why, Fact: &f})
		}
	}
	// RABBIT consumer slowdown: a queue slot the service consumes (the
	// actuator delays deliveries in the consumer's handler path). Gate-A
	// eligibility on this world: rabbitmq is the world's async provider, the
	// service has a real SERVICE_ERROR facts row (make_stages relabels it as
	// the target fact), the queue has a producer with traffic, and even with
	// zero consumption the producer's expected rate over the 4m fault TTL
	// stays under the 500-message queue ceiling.
	producerOf := map[string]string{}
	for _, q := range b.World.Queues {
		producerOf[q.Name] = q.Producer
	}
	for _, svc := range services {
		s := slots[svc]
		published := map[string]bool{}
		for _, target := range s.Calls {
			if q, ok := strings.CutPrefix(target, "queue:"); ok {
				published[q] = true
			}
		}
		qslots := make([]string, 0, len(s.Queues))
		for slot := range s.Queues {
			qslots = append(qslots, slot)
		}
		sort.Strings(qslots)
		for _, slot := range qslots {
			q := s.Queues[slot]
			if published[q] {
				continue
			}
			r := def027Root{ID: "RABBIT-" + strings.ReplaceAll(svc, "-", "") + "-" + slot + "-3000", Actuator: actuator.ActuatorRabbitConsumerSlowdown,
				Family: "RABBIT_CONSUMER_SLOWDOWN", Kind: "rabbitmq", Service: svc, Slot: slot, Params: map[string]int64{"delay_ms": def027RabbitDelayMS},
				Resource: "queue:" + q}
			prod := producerOf[q]
			pf, hasP := byKey["SERVICE_ERROR/"+prod+"/"]
			cf, hasC := byKey["SERVICE_ERROR/"+svc+"/"]
			worst := pf.ExpectedRPS * def027FaultTTLSec
			r.Extra = map[string]any{"queue": q, "producer": prod, "producer_expected_rps": pf.ExpectedRPS, "worst_case_backlog_msgs": worst}
			switch {
			case asyncProvider != "rabbitmq":
				r.GateAWhy = "world async provider is " + asyncProvider + ", not rabbitmq"
			case !hasC:
				r.GateAWhy = "no SERVICE_ERROR facts row for the consumer (make_stages has no target fact)"
			case !hasP || pf.ExpectedRPS <= 0:
				r.GateAWhy = "producer " + prod + " carries no expected traffic: no backlog can form"
			case worst >= def027QueueDepthMax:
				r.GateAWhy = fmt.Sprintf("producer %.4g rps x %ds = %.0f msgs >= queue ceiling %d", pf.ExpectedRPS, def027FaultTTLSec, worst, def027QueueDepthMax)
			default:
				r.GateAEligible = true
				r.GateAWhy = fmt.Sprintf("rabbitmq world; consumer fact present; producer %s %.4g rps x %ds = %.0f msgs < %d", prod, pf.ExpectedRPS, def027FaultTTLSec, worst, def027QueueDepthMax)
			}
			if hasC {
				cf := cf
				r.Fact = &cf
			}
			out["RABBIT"] = append(out["RABBIT"], r)
		}
		// MinIO datastore slots (IC-3 feasibility only).
		dslots := make([]string, 0, len(s.Datastores))
		for slot := range s.Datastores {
			dslots = append(dslots, slot)
		}
		sort.Strings(dslots)
		for _, slot := range dslots {
			if dsKind[s.Datastores[slot]] != "minio" {
				continue
			}
			out["MINIO"] = append(out["MINIO"], def027Root{ID: "MINIO-" + strings.ReplaceAll(svc, "-", "") + "-" + slot + "-200", Actuator: actuator.ActuatorMinIOLatency,
				Family: "MINIO_LATENCY", Kind: "minio", Service: svc, Slot: slot, Params: map[string]int64{"latency_ms": 200},
				Resource: "datastore:" + s.Datastores[slot], GateAWhy: "not assessed (IC-3 feasibility only; F-POD-CRASH Gate-A blocked by DEF-026)"})
		}
		// Pod crash (IC-3/IC-6 feasibility only): every service but the
		// front door.
		if svc != "svc-000" {
			out["POD"] = append(out["POD"], def027Root{ID: "POD-" + strings.ReplaceAll(svc, "-", ""), Actuator: actuator.ActuatorPodCrash,
				Family: "POD_CRASH_RESTART", Kind: "kubernetes", Service: svc, Params: map[string]int64{"pod_count": 1},
				GateAWhy: "not assessed (F-POD-CRASH Gate-A blocked by DEF-026: qual_driver_v4 omits the pod)"})
		}
	}
	for k := range out {
		for i := range out[k] {
			out[k][i].Prepared = prepared[out[k][i].ID]
		}
	}

	return out
}

// def027TargetsFor renders a live TARGETS.json for one compound on the
// small_dense world (the make_stages episode_targets shape), so the pair is
// bound and built exactly as arena-gate would bind and build it.
func def027TargetsFor(t *testing.T, stage string, world json.RawMessage, roots ...def027Root) []byte {
	t.Helper()
	faults, targets := map[string]any{}, map[string]any{}
	for _, r := range roots {
		ref := "target/" + strings.ToLower(stage) + "-" + strings.ToLower(r.ID)
		faults[r.Actuator] = map[string]any{"params": r.Params, "ref": ref, "service": r.Service, "slot": r.Slot}
		tg := map[string]any{"container": "arena-node", "deployment": r.Service, "kind": r.Kind, "scope": "episode"}
		if r.Slot != "" {
			tg["slot"] = r.Slot
		}
		targets[ref] = tg
	}
	raw, err := json.MarshalIndent(map[string]any{"episode": map[string]any{"faults": faults, "world": world}, "qualify": map[string]any{}, "targets": targets}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func def027WorldBlock(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(def027Testdata("BSD-H0", "TARGETS.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Episode struct {
			World json.RawMessage `json:"world"`
		} `json:"episode"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}

	return doc.Episode.World
}

func def027EvalPair(t *testing.T, g dependencyGraph, slots map[string]config.SlotGroundTruth, world json.RawMessage, variant string, a, b def027Root) def027Pair {
	t.Helper()
	raw := def027TargetsFor(t, "pair", world, a, b)
	cfg, err := live.LoadConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("%s %s+%s: targets: %v", variant, a.ID, b.ID, err)
	}
	sc, _, err := def027Build([]string{"scenario", "S-INDEPENDENT-COMPOUND/" + variant}, cfg)
	if err != nil {
		t.Fatalf("%s %s+%s: build: %v", variant, a.ID, b.ID, err)
	}
	p := def027Pair{Variant: variant, A: a.ID, B: b.ID, BothGateAEligible: a.GateAEligible && b.GateAEligible}
	if sc.Plan.Relationship != episode.RelationshipIndependent || len(sc.Faults) != 2 {
		t.Fatalf("%s did not build an INDEPENDENT pair", variant)
	}
	if err := proveIndependent(slots, sc.Faults); err != nil {
		if !errors.Is(err, ErrIndependenceUnproven) {
			t.Fatalf("%s %s+%s: %v", variant, a.ID, b.ID, err)
		}
		p.Error = err.Error()
	} else {
		p.Proven = true
	}
	ra, _ := faultRoots(slots, sc.Faults[0])
	rb, _ := faultRoots(slots, sc.Faults[1])
	ca, cb := g.reach(ra...), g.reach(rb...)
	for n := range ca {
		p.ClosureA = append(p.ClosureA, n)
		if cb[n] {
			p.Shared = append(p.Shared, n)
		}
	}
	for n := range cb {
		p.ClosureB = append(p.ClosureB, n)
	}
	sort.Strings(p.ClosureA)
	sort.Strings(p.ClosureB)
	sort.Strings(p.Shared)
	reverse := dependencyGraph{}
	for from, tos := range g {
		for _, to := range tos {
			reverse[to] = append(reverse[to], from)
		}
	}
	ua, ub := reverse.reach(ra...), reverse.reach(rb...)
	for n := range ua {
		if ub[n] {
			p.SharedUpstream = append(p.SharedUpstream, n)
		}
	}
	sort.Strings(p.SharedUpstream)
	p.ClosureSize = len(p.ClosureA) + len(p.ClosureB)
	if p.Proven != (len(p.Shared) == 0) {
		t.Fatalf("%s %s+%s: proof %v but shared %v", variant, a.ID, b.ID, p.Proven, p.Shared)
	}

	return p
}

// def027Variants are the S-INDEPENDENT-COMPOUND variants and their root kinds
// (IC-2 is outside DEF-027).
var def027Variants = []struct {
	id   string
	a, b string
}{{"IC-1", "SL", "REDIS"}, {"IC-4", "SL", "RABBIT"}, {"IC-5", "SL", "REDIS"}, {"IC-3", "POD", "MINIO"}, {"IC-6", "POD", "SL"}}

type def027WorldEnum struct {
	Cands map[string][]def027Root
	Pairs map[string][]def027Pair
	Reqs  map[string][]map[string]any
	Graph dependencyGraph
}

func def027EnumerateWorld(t *testing.T, b worldgen.Bundle, slots map[string]config.SlotGroundTruth, facts []def027Fact, world json.RawMessage, prepared map[string]string) def027WorldEnum {
	t.Helper()
	e := def027WorldEnum{Pairs: map[string][]def027Pair{}, Reqs: map[string][]map[string]any{}, Graph: newDependencyGraph(slots)}
	e.Cands = def027Candidates(t, b, slots, facts, prepared)
	entry, _ := LookupCatalogue(SIndependentCompound)
	for _, v := range def027Variants {
		for _, ra := range e.Cands[v.a] {
			for _, rb := range e.Cands[v.b] {
				if ra.Service == rb.Service {
					continue // BuildVariant refuses one service twice
				}
				e.Pairs[v.id] = append(e.Pairs[v.id], def027EvalPair(t, e.Graph, slots, world, v.id, ra, rb))
			}
		}
		cv, _ := entry.Variant(v.id)
		rs := []map[string]any{}
		for _, r := range cv.Requires {
			ok, why := def027Satisfied(r, b.World)
			rs = append(rs, map[string]any{"requirement": r, "satisfied": ok, "why": why})
		}
		e.Reqs[v.id] = rs
	}

	return e
}

// def027Usable: the pair is proven independent, both roots pass their
// Gate-A eligibility, and the variant's catalogue topology requirement holds
// on the world.
func (e def027WorldEnum) usable(variant string) []def027Pair {
	for _, r := range e.Reqs[variant] {
		if ok, _ := r["satisfied"].(bool); !ok {
			return nil
		}
	}
	var out []def027Pair
	for _, p := range e.Pairs[variant] {
		if p.Proven && p.BothGateAEligible {
			out = append(out, p)
		}
	}

	return out
}

// def027Rank orders usable pairs: (1) fewer roots needing a NEW Gate-A
// (prepared BSD-G1/BSD-G2 roots are reused), (2) for RABBIT, a producer rate
// at or above the qualified G4 precedent (0.2685 rps, so a backlog can form)
// before one below it, (3) a new SL root closest to the Phase B lower-median
// target rule, (4) for RABBIT, the smaller worst-case backlog, (5) fewer
// shared upstream callers, (6) smaller joint closure, (7) ids.
func def027Rank(e def027WorldEnum, pairs []def027Pair) []def027Pair {
	root := map[string]def027Root{}
	for _, rs := range e.Cands {
		for _, r := range rs {
			root[r.ID] = r
		}
	}
	newGates := func(p def027Pair) int {
		n := 0
		for _, id := range []string{p.A, p.B} {
			if root[id].Prepared == "" {
				n++
			}
		}
		return n
	}
	weakBacklog := func(p def027Pair) int {
		r := root[p.B]
		if r.Kind != "rabbitmq" {
			return 0
		}
		if rps, _ := r.Extra["producer_expected_rps"].(float64); rps >= 0.2685 {
			return 0
		}
		return 1
	}
	// The Phase B SL target rule (phaseb_make.py): among Gate-A-eligible SL
	// rows sorted by (expected_rps, service), the lower median.
	var sl []def027Root
	for _, r := range e.Cands["SL"] {
		if r.GateAEligible {
			sl = append(sl, r)
		}
	}
	sort.SliceStable(sl, func(i, j int) bool {
		if sl[i].Fact.ExpectedRPS != sl[j].Fact.ExpectedRPS {
			return sl[i].Fact.ExpectedRPS < sl[j].Fact.ExpectedRPS
		}
		return sl[i].Service < sl[j].Service
	})
	slDist := map[string]int{}
	for i, r := range sl {
		d := i - (len(sl)-1)/2
		if d < 0 {
			d = -d
		}
		slDist[r.ID] = d
	}
	slKey := func(p def027Pair) int {
		for _, id := range []string{p.A, p.B} {
			if r := root[id]; r.Kind == "workload_control" && r.Prepared == "" {
				return slDist[id]
			}
		}
		return 0
	}
	backlog := func(p def027Pair) int {
		if r := root[p.B]; r.Kind == "rabbitmq" {
			w, _ := r.Extra["worst_case_backlog_msgs"].(float64)
			return int(w)
		}
		return 0
	}
	out := append([]def027Pair(nil), pairs...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ka := []int{newGates(a), weakBacklog(a), slKey(a), backlog(a), len(a.SharedUpstream), a.ClosureSize}
		kb := []int{newGates(b), weakBacklog(b), slKey(b), backlog(b), len(b.SharedUpstream), b.ClosureSize}
		for k := range ka {
			if ka[k] != kb[k] {
				return ka[k] < kb[k]
			}
		}
		if a.A != b.A {
			return a.A < b.A
		}
		return a.B < b.B
	})

	return out
}

func def027ProductionFacts(t *testing.T, b worldgen.Bundle) []def027Fact {
	t.Helper()
	f, err := production.TargetFacts(b)
	if err != nil {
		t.Fatalf("production.TargetFacts: %v", err)
	}
	raw, _ := json.Marshal(f)
	var out []def027Fact
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}

	return out
}

// The sealed Phase B facts file is exactly production.TargetFacts of the
// regenerated world, so the eligibility below is the real one.
func TestDEF027SealedFactsAreProductionTargetFacts(t *testing.T) {
	_, b, _ := def027DenseWorld(t)
	got, _ := json.Marshal(def027ProductionFacts(t, b))
	want, _ := json.Marshal(def027Facts(t))
	if !bytes.Equal(got, want) {
		t.Fatal("production.TargetFacts(small_dense/482302501) differs from the sealed Phase B facts")
	}
}

func def027WriteOut(t *testing.T, name string, doc any) {
	t.Helper()
	if *def027Out == "" {
		return
	}
	raw, _ := json.MarshalIndent(doc, "", " ")
	if err := os.WriteFile(filepath.Join(*def027Out, name), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDEF027SmallDenseEnumeration(t *testing.T) {
	_, b, slots := def027DenseWorld(t)
	if d := def027SlotsDigest(slots); d != def027DenseSlotsDigest {
		t.Fatalf("small_dense slot ground truth digest %s, want %s", d, def027DenseSlotsDigest)
	}
	e := def027EnumerateWorld(t, b, slots, def027Facts(t), def027WorldBlock(t), def027DensePrepared)
	ranked := map[string][]def027Pair{}
	summary := map[string]any{}
	for _, v := range def027Variants {
		ranked[v.id] = def027Rank(e, e.usable(v.id))
		proven := 0
		for _, p := range e.Pairs[v.id] {
			if p.Proven {
				proven++
			}
		}
		summary[v.id] = map[string]any{"enumerated": len(e.Pairs[v.id]), "proven_independent": proven, "usable": len(ranked[v.id]), "requirements": e.Reqs[v.id]}
	}
	def027WriteOut(t, "ENUMERATION-small_dense-482302501.json", map[string]any{
		"schema": "day8-eng.def027.enumeration.v1", "classification": "DIAGNOSTIC/UNQUALIFIED",
		"world": map[string]any{"regime": "small_dense", "seed": 482302501, "bundle": b.WorldBundleSHA256, "slots_sha256": def027SlotsDigest(slots),
			"topology": def027Topology(b.World)},
		"graph": e.Graph, "candidates": e.Cands, "summary": summary, "ranked_usable": ranked, "pairs": e.Pairs,
	})

	// Pinned decisions (DEF027-COMPOUND-PLAN.json relies on them).
	// IC-1: the prepared BSD-G1 + BSD-G2 roots are proven independent and
	// rank first: no new Gate-A is needed.
	ic1 := ranked["IC-1"]
	if len(ic1) == 0 || ic1[0].A != "SL-svc018-300" || ic1[0].B != "REDIS-svc007-d0-300" || !ic1[0].Proven {
		t.Fatalf("IC-1 top pair is not the prepared SL-svc018-300 + REDIS-svc007-d0-300: %+v", ic1[:min(1, len(ic1))])
	}
	// IC-5 binds the same two roots at equal latency_ms.
	if ic5 := ranked["IC-5"]; len(ic5) == 0 || ic5[0].A != "SL-svc018-300" || ic5[0].B != "REDIS-svc007-d0-300" {
		t.Fatal("IC-5 top pair is not the prepared pair")
	}
	// IC-4 is infeasible on this world: the candidate generator draws kafka,
	// not rabbitmq, so RABBITMQ_TOPOLOGY fails and no RABBIT root is usable.
	if b.World.AsyncTransport == nil || b.World.AsyncTransport.Provider != "kafka" || len(ranked["IC-4"]) != 0 {
		t.Fatalf("IC-4 on small_dense/482302501: provider %+v, usable %d", b.World.AsyncTransport, len(ranked["IC-4"]))
	}
	// Each refusal really is the harness's: a look-alike that shares a
	// downstream datastore with the prepared SL root is refused.
	for _, p := range e.Pairs["IC-1"] {
		if p.A == "SL-svc018-300" && p.B == "REDIS-svc025-d0-300" && (p.Proven || strings.Join(p.Shared, ",") != "datastore:ds-001") {
			t.Fatalf("SL-svc018-300 + REDIS-svc025-d0-300: proven %v shared %v", p.Proven, p.Shared)
		}
	}
}

// def027E0001SmallDense lists the small_dense seeds of the frozen R4 schedule
// preview E0001 (SCHEDULE.json sha256 51dc6374..., generator 046c0d82), in
// slot order. HEALTHY_NORMAL slots: 482302501 (slot 12), 670547661 (slot 16).
var def027E0001SmallDense = []struct {
	slot    int
	seed    int64
	profile string
}{{7, 1026416981, "HEALTHY_LOW"}, {8, 672623363, "HEALTHY_LOW"}, {9, 205235264, "HEALTHY_HIGH"}, {10, 1065063536, "HEALTHY_LOW"},
	{12, 482302501, "HEALTHY_NORMAL"}, {13, 437868886, "HEALTHY_HIGH"}, {15, 811419968, "HEALTHY_HIGH"}, {16, 670547661, "HEALTHY_NORMAL"},
	{23, 685384303, "HEALTHY_LOW"}}

// IC-4 needs a rabbitmq world. Under the candidate generator the provider
// draw differs from the schedule's own generator, so each E0001 small_dense
// seed is regenerated exactly as the campaign generates worlds (candidate
// generator, HEALTHY_NORMAL) and searched with the same proof and rules.
func TestDEF027RabbitWorldSearch(t *testing.T) {
	var base map[string]any
	if err := json.Unmarshal(def027WorldBlock(t), &base); err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, s := range def027E0001SmallDense {
		w := map[string]any{}
		for k, v := range base {
			w[k] = v
		}
		w["seed"] = s.seed
		block, _ := json.Marshal(w)
		cfg, err := live.LoadConfig(bytes.NewReader(def027TargetsFor(t, "probe", block)))
		if err != nil {
			t.Fatal(err)
		}
		b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
		if err != nil {
			rows = append(rows, map[string]any{"slot": s.slot, "seed": s.seed, "error": err.Error()})
			continue
		}
		row := map[string]any{"slot": s.slot, "seed": s.seed, "schedule_profile": s.profile, "bundle": b.WorldBundleSHA256, "topology": def027Topology(b.World)}
		if _, err := worldgen.CheckLoadProfileCapacity(b.World); err != nil {
			row["capacity_error"] = err.Error()
		}
		if _, err := worldgen.TraceSinkContractForWorld(b.World); err != nil {
			row["trace_contract_error"] = err.Error()
		}
		slots, err := def027WorldSlots(b.Files)
		if err != nil {
			t.Fatal(err)
		}
		row["slots_sha256"] = def027SlotsDigest(slots)
		facts := def027ProductionFacts(t, b)
		prepared := map[string]string(nil)
		if b.WorldBundleSHA256 == def027DenseBundle {
			prepared = def027DensePrepared
		}
		e := def027EnumerateWorld(t, b, slots, facts, block, prepared)
		for _, v := range []string{"IC-1", "IC-4"} {
			r := def027Rank(e, e.usable(v))
			row[v+"_usable"] = len(r)
			if len(r) > 0 {
				row[v+"_top"] = r[:min(3, len(r))]
			}
		}
		if len(e.usable("IC-4")) > 0 {
			rabbit := map[string]def027Root{}
			for _, r := range e.Cands["RABBIT"] {
				rabbit[r.ID] = r
			}
			top := def027Rank(e, e.usable("IC-4"))[0]
			row["IC-4_top_rabbit_root"] = rabbit[top.B]
			for _, r := range e.Cands["SL"] {
				if r.ID == top.A {
					row["IC-4_top_sl_root"] = r
				}
			}
		}
		rows = append(rows, row)
	}
	def027WriteOut(t, "RABBIT-WORLD-SEARCH.json", map[string]any{"schema": "day8-eng.def027.rabbit-world-search.v1", "classification": "DIAGNOSTIC/UNQUALIFIED", "worlds": rows})
	def027AssertRabbitSearch(t, rows)
}

func def027AssertRabbitSearch(t *testing.T, rows []map[string]any) {
	t.Helper()
	usable := map[int64]int{}
	for _, r := range rows {
		n, _ := r["IC-4_usable"].(int)
		usable[r["seed"].(int64)] = n
	}
	for seed, n := range usable {
		if (seed == 670547661) != (n > 0) {
			t.Fatalf("IC-4 usable pairs on small_dense/%d: %d (only 670547661 is expected to admit IC-4)", seed, n)
		}
	}
	for _, r := range rows {
		if r["seed"].(int64) != 670547661 {
			continue
		}
		top := r["IC-4_top"].([]def027Pair)[0]
		if top.A != "SL-svc034-300" || top.B != "RABBIT-svc014-q1-3000" || !top.Proven || !top.BothGateAEligible {
			t.Fatalf("IC-4 top pair on small_dense/670547661 is %+v", top)
		}
		if r["bundle"] != "edba04f36d65ebabae1a6d47ae538127cacdafd642ead62f8caa1341085552e5" {
			t.Fatalf("small_dense/670547661 bundle %v", r["bundle"])
		}
	}
}

// The package TARGETS that def027_make_ic_pkg_v1.py generates for the two
// compound episodes (copied to testdata/independent-compound/proposed) pass the
// receipt-free independence stage, and the look-alikes are refused at the
// same stage the harness would refuse them.
func TestDEF027ProposedCompoundTargets(t *testing.T) {
	for _, c := range []struct {
		stage, scenario, bundle string
	}{
		{"BSD-E6", "S-INDEPENDENT-COMPOUND/IC-1", def027DenseBundle},
		{"BSDR-E7", "S-INDEPENDENT-COMPOUND/IC-4", "edba04f36d65ebabae1a6d47ae538127cacdafd642ead62f8caa1341085552e5"},
	} {
		res, code := def027IndependenceOnly(def027Testdata("proposed", c.stage, "TARGETS.json"), c.scenario)
		if code != 0 || res["result"] != "INDEPENDENCE_PROVEN" {
			t.Fatalf("%s: %v at %v: %v", c.stage, res["result"], res["refused_at"], res["error"])
		}
		if w := res["world"].(map[string]any); w["bundle"] != c.bundle {
			t.Fatalf("%s: world %v", c.stage, w["bundle"])
		}
	}
	// IC-4 bound to the BSD-E6 world's targets cannot even bind (no RABBIT
	// binding); IC-1 with the E6 small_sparse targets is the harness refusal.
	if res, code := def027IndependenceOnly(def027Testdata("E6", "TARGETS.json"), "S-INDEPENDENT-COMPOUND/IC-1"); code != 1 || res["refused_at"] != "independence" {
		t.Fatalf("E6 targets: %v at %v", res["result"], res["refused_at"])
	}
	// IC-4 on small_dense/482302501 (kafka) is refused at the catalogue
	// topology requirement before any proof.
	raw, err := os.ReadFile(def027Testdata("proposed", "BSDR-E7", "TARGETS.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["episode"].(map[string]any)["world"].(map[string]any)["seed"] = 482302501
	moved, _ := json.Marshal(doc)
	p := filepath.Join(t.TempDir(), "TARGETS.json")
	if err := os.WriteFile(p, moved, 0o600); err != nil {
		t.Fatal(err)
	}
	if res, code := def027IndependenceOnly(p, "S-INDEPENDENT-COMPOUND/IC-4"); code != 1 || res["refused_at"] != "topology_requirement" {
		t.Fatalf("IC-4 on small_dense/482302501: %v at %v: %v", res["result"], res["refused_at"], res["error"])
	}
}

// def027FactsToolBytes renders production.TargetFacts exactly as the sealed
// d8lv2-target-facts tool prints it (json.Encoder of {bundle, facts, err}).
func def027FactsToolBytes(t *testing.T, regime string, seed int64) ([]byte, worldgen.Bundle) {
	t.Helper()
	b, err := worldgen.Generate(worldgen.GenerationInput{Seed: seed, Regime: regime, GeneratorSHA: "aeb3767a36688a79bb954c846569feca94719fe9", WorldSchemaVersion: "v1",
		GenerationConfigVersion: "v4", LoadProfile: worldgen.HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true})
	if err != nil {
		t.Fatal(err)
	}
	f, ferr := production.TargetFacts(b)
	es := ""
	if ferr != nil {
		es = ferr.Error()
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(map[string]any{"bundle": b.WorldBundleSHA256, "facts": f, "err": es}); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes(), b
}

// The facts the IC-4 world's Gate-A stages need are produced by the same
// function, byte-for-byte as the sealed tool: proven on the two sealed
// worlds, then emitted for small_dense/670547661.
func TestDEF027FactsToolBytes(t *testing.T) {
	for _, c := range []struct {
		regime, file string
		seed         int64
	}{{"small_dense", "TARGET-FACTS-small_dense-482302501.json", 482302501}, {"small_sparse", "TARGET-FACTS-small_sparse-91000001.json", 91000001}} {
		got, _ := def027FactsToolBytes(t, c.regime, c.seed)
		want, err := os.ReadFile(def027Testdata(c.file))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s/%d: facts bytes differ from the sealed facts tool output", c.regime, c.seed)
		}
	}
	got, b := def027FactsToolBytes(t, "small_dense", 670547661)
	if b.WorldBundleSHA256 != "edba04f36d65ebabae1a6d47ae538127cacdafd642ead62f8caa1341085552e5" {
		t.Fatalf("small_dense/670547661 bundle %s", b.WorldBundleSHA256)
	}
	if *def027Out != "" {
		if err := os.WriteFile(filepath.Join(*def027Out, "TARGET-FACTS-small_dense-670547661.json"), got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
