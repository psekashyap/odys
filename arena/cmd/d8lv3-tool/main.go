// d8lv3-tool: DAY8-LIVE-02 campaign (CP-PREP) OFFLINE helper. No Kubernetes call, no network. Every verdict
// comes from the unchanged candidate packages at aeb3767a; this file holds no contract logic of its own beyond
// reading and printing what those packages answer. DIAGNOSTIC/UNQUALIFIED.
//
//	d8lv3-tool matrix WORLD_TARGETS.json                -> real registrations, real catalogue, world topology
//	d8lv3-tool admit SPEC.json                          -> real receipt admission + scenario build + AdmitPlan
//	d8lv3-tool pg-dsn HOST PORT                         -> worldgen.PostgresDSN(HOST) with the forwarded port
//
// admit mirrors cmd/arena-gate exactly: `run <E1..E5> ... <fault ids>` builds through buildScenario's
// episodeharness.NewE1/NewE2/NewE3/NewE4/NewE5 from live.Config.EpisodeBinding; `scenario <S-ID>[/<VARIANT>]`
// builds through episodeharness.LookupCatalogue + BuildVariant (family) or Build (entry), exactly as
// runScenario does, so catalogue Params override the binding's params.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func die(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "d8lv3-tool: "+format+"\n", a...)
	os.Exit(1)
}

func out(v any) {
	raw, _ := json.MarshalIndent(v, "", " ")
	fmt.Println(string(raw))
}

func loadConfig(path string) live.Config {
	f, err := os.Open(path)
	if err != nil {
		die("%v", err)
	}
	defer f.Close()
	cfg, err := live.LoadConfig(f)
	if err != nil {
		die("live.LoadConfig %s: %v", path, err)
	}
	return cfg
}

func topology(w worldgen.WorldSpec) map[string]any {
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

// satisfied answers a catalogue Requirement against the generated world. arena-gate itself does not check
// Requires; this is the campaign's static topology check, reported as such.
func satisfied(r episodeharness.Requirement, w worldgen.WorldSpec) (bool, string) {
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
	case episodeharness.RequireKafka:
		return at == "kafka", "async transport " + at
	case episodeharness.RequireRabbitMQ:
		return at == "rabbitmq", "async transport " + at
	case episodeharness.RequireMinIO:
		return has("minio"), "minio datastore present"
	case episodeharness.RequireRealizedLoad:
		return false, "load tier needs the world to realize the load arrival rate; the candidate world serves 1 rps (traffic_throttled, queue-004)"
	}
	return false, "unknown requirement"
}

func matrix(path string) {
	cfg := loadConfig(path)
	b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		die("generate: %v", err)
	}
	acts := []map[string]any{}
	for _, r := range append(actuator.Registrations(), actuator.UnverifiedRegistrations()...) {
		d := r.Definition
		params := map[string][2]int64{}
		for k, v := range d.Requirements.Params {
			params[k] = [2]int64{v.Min, v.Max}
		}
		acts = append(acts, map[string]any{"id": d.ID, "provider": d.Requirements.Provider, "operation": d.Requirements.Operation,
			"recovery_mode": d.RecoveryMode, "params": params, "registry_state": r.Descriptor().Qualification,
			"provider_actuator": actuator.IsProviderActuator(d.ID), "affected_signal": d.AffectedSignal})
	}
	cat := []map[string]any{}
	for _, e := range episodeharness.Catalogue() {
		row := map[string]any{"id": e.ID, "shape": e.Shape, "actuator": e.Actuator, "traffic": e.Traffic, "params": e.Params, "healthy": e.Healthy(),
			"family": e.Family(), "required_signals": e.RequiredSignals, "required_load_rps": e.RequiredLoadRPS()}
		vs := []map[string]any{}
		for _, v := range e.Variants {
			req := []map[string]any{}
			allOK := true
			for _, r := range v.Requires {
				ok, why := satisfied(r, b.World)
				allOK = allOK && ok
				req = append(req, map[string]any{"requirement": r, "satisfied_on_world": ok, "why": why})
			}
			vs = append(vs, map[string]any{"id": v.ID, "status": v.Status, "status_reason": v.StatusReason, "shape": v.Shape, "actuators": v.Actuators,
				"relation": v.Relation, "equal_params": v.EqualParams, "requires": req, "requirements_satisfied_on_world": allOK,
				"required_signals": v.RequiredSignals, "traffic": v.Traffic})
		}
		row["variants"] = vs
		cat = append(cat, row)
	}
	out(map[string]any{"world": map[string]any{"bundle": b.WorldBundleSHA256, "topology": topology(b.World)}, "actuators": acts, "catalogue": cat})
}

type admitSpec struct {
	ReceiptDir string   `json:"receipt_dir"`
	Targets    string   `json:"targets"`
	Command    []string `json:"command"` // ["run","E2","F-..."] or ["scenario","S-..."]
	Binding    struct {
		ExecutableSHA256 string `json:"executable_sha256"`
		GoVersion        string `json:"go_version"`
		VCSRevision      string `json:"vcs_revision"`
		KubeContext      string `json:"kube_context"`
		ClusterUID       string `json:"cluster_uid"`
	} `json:"binding"`
}

func build(cmd []string, cfg live.Config) (episodeharness.Scenario, map[string]any, error) {
	info := map[string]any{}
	switch {
	case len(cmd) >= 2 && cmd[0] == "run":
		id := episodeharness.ID(cmd[1])
		choices := []episodeharness.FaultChoice{}
		for _, fid := range cmd[2:] {
			t, p, err := cfg.EpisodeBinding(fid)
			if err != nil {
				return episodeharness.Scenario{}, info, err
			}
			choices = append(choices, episodeharness.FaultChoice{FaultID: fid, Target: t, Params: p})
		}
		arity := map[episodeharness.ID]int{episodeharness.E1: 0, episodeharness.E2: 1, episodeharness.E3: 2, episodeharness.E4: 2, episodeharness.E5: 1}
		if n, ok := arity[id]; !ok || n != len(choices) {
			return episodeharness.Scenario{}, info, fmt.Errorf("%s takes %d fault id(s)", id, n)
		}
		info["label"] = string(id)
		switch id {
		case episodeharness.E1:
			s, err := episodeharness.NewE1()
			return s, info, err
		case episodeharness.E2:
			s, err := episodeharness.NewE2(choices[0])
			return s, info, err
		case episodeharness.E3:
			s, err := episodeharness.NewE3(choices[0], choices[1])
			return s, info, err
		case episodeharness.E4:
			s, err := episodeharness.NewE4(choices[0], choices[1])
			return s, info, err
		default:
			s, err := episodeharness.NewE5(choices[0])
			return s, info, err
		}
	case len(cmd) == 2 && cmd[0] == "scenario":
		family, variantID, _ := strings.Cut(cmd[1], "/")
		entry, ok := episodeharness.LookupCatalogue(episodeharness.CatalogueID(family))
		if !ok {
			return episodeharness.Scenario{}, info, fmt.Errorf("unknown catalogue scenario %q", cmd[1])
		}
		info["catalogue_entry"] = entry.ID
		if entry.Family() {
			v, ok := entry.Variant(variantID)
			if !ok {
				return episodeharness.Scenario{}, info, fmt.Errorf("scenario %s needs a variant", entry.ID)
			}
			bindings := []episodeharness.FaultChoice{}
			for _, id := range v.Actuators {
				t, p, err := cfg.EpisodeBinding(id)
				if err != nil {
					return episodeharness.Scenario{}, info, err
				}
				bindings = append(bindings, episodeharness.FaultChoice{FaultID: id, Target: t, Params: p})
			}
			s, v2, err := entry.BuildVariant(v.ID, bindings)
			info["variant"] = map[string]any{"id": v2.ID, "status": v2.Status, "relation": v2.Relation, "requires": v2.Requires, "equal_params": v2.EqualParams}
			return s, info, err
		}
		var choice episodeharness.FaultChoice
		if !entry.Healthy() {
			t, p, err := cfg.EpisodeBinding(entry.Actuator)
			if err != nil {
				return episodeharness.Scenario{}, info, err
			}
			choice = episodeharness.FaultChoice{FaultID: entry.Actuator, Target: t, Params: p}
			info["binding_params_before_catalogue_override"] = p
		}
		s, err := entry.Build(choice)
		return s, info, err
	}
	return episodeharness.Scenario{}, info, fmt.Errorf("command must be run <E..> <fault ids> or scenario <S-ID>[/<VARIANT>]")
}

func admit(path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		die("%v", err)
	}
	var sp admitSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sp); err != nil {
		die("spec: %v", err)
	}
	res := map[string]any{"command": sp.Command}
	fail := func(stage string, err error) {
		res["result"], res["refused_at"], res["error"] = "REFUSED", stage, err.Error()
		out(res)
		os.Exit(1)
	}
	expect := qualification.Binding{
		Build:       qualification.BuildIdentity{ExecutableSHA256: sp.Binding.ExecutableSHA256, GoVersion: sp.Binding.GoVersion, VCSRevision: sp.Binding.VCSRevision},
		Environment: qualification.EnvironmentIdentity{KubeContext: sp.Binding.KubeContext, ClusterUID: sp.Binding.ClusterUID},
	}
	store, err := qualification.OpenStore(sp.ReceiptDir, nil)
	if err != nil {
		fail("open_store", err)
	}
	loaded, err := store.Load(expect)
	if err != nil {
		fail("load", err)
	}
	q := loaded.QualifiedIDs()
	rej := []string{}
	for _, r := range loaded.Rejected {
		rej = append(rej, r.File+": "+r.Reason.Error())
	}
	res["receipts_qualified"], res["receipts_rejected"] = q, rej
	cfg := loadConfig(sp.Targets)
	sc, info, err := build(sp.Command, cfg)
	res["build"] = info
	if err != nil {
		fail("scenario", err)
	}
	reg, _, err := qualification.NewEpisodeRegistry(store, expect, actuator.Env{})
	if err != nil {
		fail("registry", err)
	}
	res["registry_qualified_ids"] = reg.QualifiedIDs()
	faults := []map[string]any{}
	for i, f := range sc.Plan.Faults {
		c := sc.Faults[i]
		keys := make([]string, 0, len(c.Params))
		for k := range c.Params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		faults = append(faults, map[string]any{"fault_id": f.FaultID, "offset": f.Offset.String(), "ttl": f.TTL.String(), "expected": f.Expected,
			"service": c.Target.Service, "slot": c.Target.Slot, "provider_kind": c.Target.ProviderKind, "provider_ref": c.Target.ProviderRef, "params": c.Params})
	}
	res["scenario"] = map[string]any{"id": sc.ID, "version": sc.Version, "plan_id": sc.Plan.ID, "arm": sc.Plan.Arm, "traffic": sc.Plan.Traffic,
		"observation_window": sc.Plan.ObservationWindow.String(), "relationship": sc.Plan.Relationship, "faults": faults,
		"recovery_observation": sc.Timing.RecoveryObservation.String()}
	b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		fail("world", err)
	}
	capy, err := worldgen.CheckLoadProfileCapacity(b.World)
	if err != nil {
		fail("capacity", err)
	}
	tc, err := worldgen.TraceSinkContractForWorld(b.World)
	if err != nil {
		fail("trace_contract", err)
	}
	res["world"] = map[string]any{"bundle": b.WorldBundleSHA256, "safe_peak_milli_rps": capy.SafePeakMilliRPS, "trace_max_spans": tc.Retention.MaxSpans,
		"trace_required_spans": tc.Retention.RequiredSpans, "topology": topology(b.World)}
	if v, ok := info["variant"].(map[string]any); ok {
		for _, r := range v["requires"].([]episodeharness.Requirement) {
			if ok, why := satisfied(r, b.World); !ok {
				fail("topology_requirement", fmt.Errorf("%s not satisfied: %s", r, why))
			}
		}
	}
	if _, err := reg.AdmitPlan(sc.Plan); err != nil {
		fail("admit_plan", err)
	}
	res["result"] = "ADMITTED"
	out(res)
}

func main() {
	if len(os.Args) < 3 {
		die("usage: matrix TARGETS | admit SPEC | pg-dsn HOST PORT")
	}
	switch os.Args[1] {
	case "matrix":
		matrix(os.Args[2])
	case "admit":
		admit(os.Args[2])
	case "pg-dsn":
		if len(os.Args) != 4 || net.ParseIP(os.Args[2]) == nil {
			die("pg-dsn HOST_IP PORT")
		}
		u, err := url.Parse(worldgen.PostgresDSN(os.Args[2]))
		if err != nil {
			die("%v", err)
		}
		// D7A-GATEA-PG-001: PostgresDSN appends :5432 to its host; the forwarded port replaces it here.
		u.Host = net.JoinHostPort(u.Hostname(), os.Args[3])
		fmt.Println(u.String())
	default:
		die("unknown subcommand %q", os.Args[1])
	}
}
