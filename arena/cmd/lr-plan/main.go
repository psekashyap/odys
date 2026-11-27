// Command lr-plan is an offline, read-only ops tool (LOCAL-RESEARCH-V1, not
// part of the C11 release). For a sealed Day 9 run configuration it builds
// the d9 command path in check scope (d9live.Build, ScopeCheck: no cluster,
// no root), derives epoch 1's pilot schedule exactly as the controller seals
// it (production.DerivePilot with the authority's WorldJudge), regenerates
// every non-empty slot's world (worldgen.Generate with
// production.GenerationInput, the judge's own call) and reports the
// regenerated bundle digest against the schedule's, the world's datastore
// kinds and every logical dependency image the bundle references, with the
// MinIO image the configuration's contract selects. It also counts, per
// world, the runtime containers guard v4 counts before it enters RUNNING
// (guard_v4_def010.py:285-297: main containers named in the config's
// stage.runtime_containers, times the Deployment's replicas) and whether
// the world deploys the trace sink. It writes nothing.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/worldgen"
	"gopkg.in/yaml.v3"
)

// deployment is the part of a generated Deployment manifest the guard's
// running-container count depends on.
type deployment struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		Replicas *int `yaml:"replicas"`
		Template struct {
			Spec struct {
				Containers []struct {
					Name string `yaml:"name"`
				} `yaml:"containers"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

// runtimeContainers counts the world's runtime containers (replicas x main
// containers named in runtime) and reports whether a Deployment runs the
// trace sink container; a manifest that does not parse is an error.
func runtimeContainers(files map[string][]byte, runtime []string) (int, bool, []string, error) {
	want := map[string]bool{}
	for _, n := range runtime {
		want[n] = true
	}
	count, sink, per := 0, false, []string{}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue
		}
		dec := yaml.NewDecoder(strings.NewReader(string(files[name])))
		for {
			var d deployment
			if err := dec.Decode(&d); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return 0, false, nil, fmt.Errorf("%s: %v", name, err)
			}
			if d.Kind != "Deployment" {
				continue
			}
			replicas := 1
			if d.Spec.Replicas != nil {
				replicas = *d.Spec.Replicas
			}
			n := 0
			for _, c := range d.Spec.Template.Spec.Containers {
				if want[c.Name] {
					n++
				}
				if c.Name == "arena-trace-sink" {
					sink = true
				}
			}
			if n > 0 {
				count += replicas * n
				per = append(per, fmt.Sprintf("%s=%dx%d", d.Metadata.Name, replicas, n))
			}
		}
	}

	return count, sink, per, nil
}

var placeholder = regexp.MustCompile(`__ARENA_[A-Z_]+_IMAGE__`)

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "lr-plan: "+format+"\n", a...)
	os.Exit(1)
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: lr-plan <run-config.json> <arena-factory-production binary>")
		os.Exit(2)
	}
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail("%v", err)
	}
	sum := sha256.Sum256(raw)
	cfgSHA := hex.EncodeToString(sum[:])
	b, err := d9live.Build(context.Background(), d9live.Invocation{ConfigPath: os.Args[1], ConfigSHA256: cfgSHA, Scope: d9live.ScopeCheck, SelfPath: os.Args[2]})
	if err != nil {
		fail("d9-check refused: %v", err)
	}
	cfg := b.Controller.Cfg
	p := cfg.D9.Pilot
	sched, err := production.DerivePilot(production.PilotDeriveInput{Sealed: p, Runtime: cfg.Runtime, Epoch: 1, Judge: p.Authority.WorldJudge(cfg.Runtime)})
	if err != nil {
		fail("derive: %v", err)
	}
	enc, schedSHA, err := sched.Encode()
	if err != nil {
		fail("encode: %v", err)
	}
	minio, err := liveworld.MinIOImageForContract(b.Config.MinIOImageContract)
	if err != nil {
		fail("%v", err)
	}
	type slotOut struct {
		ProductionID    string         `json:"production_id"`
		Mode            string         `json:"episode_mode"`
		Family          string         `json:"fault_family,omitempty"`
		Seed            int64          `json:"seed"`
		Regime          string         `json:"regime"`
		LoadProfile     string         `json:"load_profile"`
		ScheduledBundle string         `json:"scheduled_world_bundle_sha256"`
		RegenBundle     string         `json:"regenerated_world_bundle_sha256"`
		BundleMatches   bool           `json:"bundle_matches"`
		DatastoreKinds  []string       `json:"datastore_kinds"`
		LogicalImages   map[string]int `json:"logical_images"`
		ServiceCount    int            `json:"service_count"`
		RuntimeCount    int            `json:"runtime_containers_planned"`
		RuntimeBy       []string       `json:"runtime_containers_by_deployment"`
		TraceSink       bool           `json:"trace_sink_deployed"`
		// Traffic plan (M-1): the sealed slot's load target and the
		// world's call graph, for the offline traffic-budget model.
		TargetMilliRPS     int64                     `json:"target_milli_rps"`
		TargetPeakMilliRPS int64                     `json:"target_peak_milli_rps"`
		SafePeakMilliRPS   int64                     `json:"safe_peak_milli_rps"`
		AsyncProvider      string                    `json:"async_provider,omitempty"`
		EntryServices      []string                  `json:"entry_services"`
		ServiceConfigs     map[string]map[string]any `json:"service_configs"`
		Queues             []worldgen.QueueSpec      `json:"queues"`
		// Amplification is the generator's own request-amplification model
		// (worldgen.EvaluateWorldRequestAmplification: the runtime's routing,
		// cache-aside, sync call, publish and consumer-continuation rules),
		// per entry request.
		Amplification   *worldgen.AmplificationReport `json:"amplification"`
		ControlledFault json.RawMessage               `json:"controlled_fault,omitempty"`
		// C14-COMPOUND (revision-4 compound slot only): member B's family,
		// sealed target and the DC-1 pair proof, for the tools lane's
		// compound budget, planner rule and pre-seed gate.
		CompoundFamily string          `json:"compound_family,omitempty"`
		CompoundFault  json.RawMessage `json:"compound_fault,omitempty"`
		CompoundProof  json.RawMessage `json:"compound_proof,omitempty"`
		// GateAWorlds (compound slot only, contract G1) are the slot's two
		// Gate-A worlds: the slot's bundle deployed under member A's and
		// member B's Gate-A world episode IDs.
		GateAWorlds []gateAWorld `json:"gate_a_worlds,omitempty"`
	}
	var slots []slotOut
	for _, s := range sched.Slots {
		if s.Empty {
			continue
		}
		bundle, err := worldgen.Generate(production.GenerationInput(p.Authority.JudgeAuthority(), cfg.Runtime, s.Regime, s.Seed, s.LoadProfile))
		if err != nil {
			fail("generate %s: %v", s.ProductionID, err)
		}
		o := slotOut{ProductionID: s.ProductionID, Mode: string(s.EpisodeMode), Family: s.FaultFamily, Seed: s.Seed, Regime: s.Regime, LoadProfile: s.LoadProfile,
			ScheduledBundle: s.WorldBundleSHA256, RegenBundle: bundle.WorldBundleSHA256, BundleMatches: s.WorldBundleSHA256 == bundle.WorldBundleSHA256,
			LogicalImages: map[string]int{}}
		kinds := map[string]bool{}
		for _, d := range bundle.World.Datastores {
			kinds[d.Kind] = true
		}
		for k := range kinds {
			o.DatastoreKinds = append(o.DatastoreKinds, k)
		}
		sort.Strings(o.DatastoreKinds)
		for _, f := range bundle.Files {
			for _, m := range placeholder.FindAllString(string(f), -1) {
				o.LogicalImages[m]++
			}
		}
		if s.Fault != nil {
			o.ControlledFault, _ = json.Marshal(s.Fault)
		}
		if s.FaultB != nil {
			o.CompoundFamily = s.CompoundFamily
			o.CompoundFault, _ = json.Marshal(s.FaultB)
			o.CompoundProof, _ = json.Marshal(s.CompoundProof)
		}
		o.ServiceCount = bundle.World.ServiceCount
		o.TargetMilliRPS, o.TargetPeakMilliRPS, o.SafePeakMilliRPS, o.AsyncProvider = s.TargetMilliRPS, s.TargetPeakMilliRPS, s.SafePeakMilliRPS, s.AsyncProvider
		o.EntryServices, o.Queues, o.ServiceConfigs = bundle.World.EntryServices, bundle.World.Queues, map[string]map[string]any{}
		amp, err := worldgen.EvaluateWorldRequestAmplification(bundle.World)
		if err != nil {
			fail("%s amplification: %v", s.ProductionID, err)
		}
		o.Amplification = &amp
		for name, raw := range bundle.Files {
			if !strings.HasPrefix(name, "configs/") || !strings.HasSuffix(name, ".yaml") {
				continue
			}
			var c map[string]any
			if err := yaml.Unmarshal(raw, &c); err != nil {
				fail("%s %s: %v", s.ProductionID, name, err)
			}
			o.ServiceConfigs[strings.TrimSuffix(strings.TrimPrefix(name, "configs/"), ".yaml")] = c
		}
		if o.RuntimeCount, o.TraceSink, o.RuntimeBy, err = runtimeContainers(bundle.Files, b.Config.Stage.RuntimeContainers); err != nil {
			fail("%s manifests: %v", s.ProductionID, err)
		}
		if s.FaultB != nil {
			if o.ControlledFault, o.CompoundFault, o.GateAWorlds, err = compoundFields(p.Authority, cfg.Runtime, s, o.RuntimeCount); err != nil {
				fail("%s compound: %v", s.ProductionID, err)
			}
		}
		slots = append(slots, o)
	}
	out := map[string]any{"schema": "lr-plan.v1", "config_sha256": cfgSHA, "d9_check_verdict": b.Report.Verdict, "pilot_authority_sha256": p.SHA256,
		"schedule_sha256": schedSHA, "schedule_bytes": len(enc), "minio_image_contract": b.Config.MinIOImageContract, "minio_image": minio,
		"runtime": cfg.Runtime, "runtime_container_names": b.Config.Stage.RuntimeContainers,
		"min_running_containers_config": b.Config.Stage.MinRunningContainers, "slots": slots}
	e := json.NewEncoder(os.Stdout)
	e.SetIndent("", "  ")
	if err := e.Encode(out); err != nil {
		os.Exit(1)
	}
}
