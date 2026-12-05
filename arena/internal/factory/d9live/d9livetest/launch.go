package d9livetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// launchV2 is a SYNTHETIC port of the pinned Day 8 launcher
// (day8eng/regress/cp-prep/tools/launch_v2.py) up to its execv: every
// refusal the launcher makes before the admission (identities, roots vs
// targets, world, receipt bundle, receipt binding), the receipt bundle, the
// admission spec, and the two evidence lines. The admission itself is
// SYNTHETIC (the real one is admit-tool admit over real worldgen, which the
// offline judge's worlds are not; the VM-only dq4 launcher test runs the
// real launcher and the real admission tool). It returns what the launcher
// prints (the experiment log).
func (r *Runner) launchV2(path string) (string, error) {
	var log strings.Builder
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var L struct {
		Stage            string          `json:"stage"`
		EpisodeID        string          `json:"episode_id"`
		EpisodeSeed      int64           `json:"episode_seed"`
		Command          []string        `json:"command"`
		ArenaGate        string          `json:"arena_gate"`
		ArenaGateSHA     string          `json:"arena_gate_sha256"`
		AdmitTool        string          `json:"admit_tool"`
		AdmitToolSHA     string          `json:"admit_tool_sha256"`
		Targets          string          `json:"targets"`
		TargetsSHA       string          `json:"targets_sha256"`
		ExpectedBinding  map[string]any  `json:"expected_binding"`
		ExpectedWorldSHA string          `json:"expected_world_bundle_sha256"`
		ExpectedWorld    json.RawMessage `json:"expected_world"`
		EvidenceRoot     string          `json:"evidence_root"`
		BundleDir        string          `json:"receipt_bundle_dir"`
		Roots            []struct {
			Actuator, Kind, Service, Slot string
			Params                        map[string]any
		} `json:"roots"`
		Receipts []struct {
			Actuator    string         `json:"actuator"`
			SourcePath  string         `json:"source_path"`
			SHA256      string         `json:"sha256"`
			Params      map[string]any `json:"params"`
			AttemptID   string         `json:"attempt_id"`
			TargetRef   string         `json:"target_ref"`
			GateService string         `json:"gate_service"`
			GateSlot    string         `json:"gate_slot"`
		} `json:"receipts"`
		Refused []string `json:"refused_receipt_dirs"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&L); err != nil {
		return "", err
	}
	fileSHA := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			return ""
		}
		return hx(b)
	}
	for _, x := range [][2]string{{L.ArenaGate, L.ArenaGateSHA}, {L.AdmitTool, L.AdmitToolSHA}, {L.Targets, L.TargetsSHA}} {
		if fileSHA(x[0]) != x[1] {
			return log.String(), fmt.Errorf("%s identity mismatch", x[0])
		}
	}
	traw, _ := os.ReadFile(L.Targets)
	var T struct {
		Episode struct {
			Faults map[string]struct {
				Service string         `json:"service"`
				Slot    string         `json:"slot"`
				Params  map[string]any `json:"params"`
			} `json:"faults"`
			World json.RawMessage `json:"world"`
		} `json:"episode"`
	}
	tdec := json.NewDecoder(bytes.NewReader(traw))
	tdec.UseNumber()
	if err := tdec.Decode(&T); err != nil {
		return log.String(), err
	}
	var faults, roots []string
	for id := range T.Episode.Faults {
		faults = append(faults, id)
	}
	byActuator := map[string]int{}
	for i, rt := range L.Roots {
		roots = append(roots, rt.Actuator)
		byActuator[rt.Actuator] = i
		f := T.Episode.Faults[rt.Actuator]
		if f.Service != rt.Service || f.Slot != rt.Slot || !reflect.DeepEqual(f.Params, rt.Params) {
			return log.String(), fmt.Errorf("targets binding for %s is not the launch root", rt.Actuator)
		}
	}
	sort.Strings(faults)
	sort.Strings(roots)
	if !reflect.DeepEqual(faults, roots) {
		return log.String(), fmt.Errorf("targets name %v, launch roots %v", faults, roots)
	}
	var w1, w2 any
	if json.Unmarshal(T.Episode.World, &w1) != nil || json.Unmarshal(L.ExpectedWorld, &w2) != nil || !reflect.DeepEqual(w1, w2) {
		return log.String(), fmt.Errorf("targets world block is not the planned candidate world")
	}
	bd := L.BundleDir
	if !filepath.IsAbs(bd) || filepath.Clean(bd) != bd || !strings.HasPrefix(bd, L.EvidenceRoot+string(filepath.Separator)) {
		return log.String(), fmt.Errorf("receipt bundle %q is not inside this attempt's evidence root", bd)
	}
	if _, err := os.Lstat(bd); err == nil {
		return log.String(), fmt.Errorf("receipt bundle %q already exists (an attempt is never reused)", bd)
	}
	if len(L.Receipts) != len(L.Roots) {
		return log.String(), fmt.Errorf("pinned receipts do not cover exactly the launch roots")
	}
	for _, x := range L.Receipts {
		i, ok := byActuator[x.Actuator]
		if !ok {
			return log.String(), fmt.Errorf("receipt %s is not a launch root", x.Actuator)
		}
		rt := L.Roots[i]
		if real, err := filepath.EvalSymlinks(x.SourcePath); err != nil || real != x.SourcePath || filepath.Base(x.SourcePath) != x.Actuator+".json" {
			return log.String(), fmt.Errorf("receipt source %q is not a canonical <actuator>.json path", x.SourcePath)
		}
		for _, bad := range L.Refused {
			if filepath.Dir(x.SourcePath) == bad {
				return log.String(), fmt.Errorf("receipt source %q is in a refused receipt directory", x.SourcePath)
			}
		}
		if fileSHA(x.SourcePath) != x.SHA256 {
			return log.String(), fmt.Errorf("receipt SHA-256 mismatch for %s", x.Actuator)
		}
		rraw, _ := os.ReadFile(x.SourcePath)
		var rc struct {
			Result    string `json:"result"`
			Actuator  string `json:"actuator_id"`
			EpisodeID string `json:"qualification_episode_id"`
			TargetRef string `json:"target_ref"`
			Kind      string `json:"provider_kind"`
			Params    []struct {
				Name  string      `json:"name"`
				Value json.Number `json:"value"`
			} `json:"params"`
			Binding struct {
				Build struct {
					SHA      string `json:"executable_sha256"`
					Revision string `json:"vcs_revision"`
					Modified bool   `json:"vcs_modified"`
				} `json:"build"`
				Environment struct {
					KubeContext string `json:"kube_context"`
					ClusterUID  string `json:"cluster_uid"`
				} `json:"environment"`
			} `json:"binding"`
		}
		rdec := json.NewDecoder(bytes.NewReader(rraw))
		rdec.UseNumber()
		if err := rdec.Decode(&rc); err != nil || rc.Result != "QUALIFIED" || rc.Actuator != x.Actuator {
			return log.String(), fmt.Errorf("%s receipt is not a QUALIFIED receipt of this actuator", x.Actuator)
		}
		params := map[string]any{}
		for _, p := range rc.Params {
			params[p.Name] = p.Value
		}
		if !reflect.DeepEqual(params, rt.Params) || !reflect.DeepEqual(x.Params, rt.Params) {
			return log.String(), fmt.Errorf("%s receipt qualifies parameters %v, the episode root needs %v", x.Actuator, params, rt.Params)
		}
		if rc.EpisodeID != x.AttemptID || rc.TargetRef != x.TargetRef || rc.Kind != rt.Kind {
			return log.String(), fmt.Errorf("%s receipt attempt/target/kind is not the pinned Gate-A attempt", x.Actuator)
		}
		if x.GateService != rt.Service || x.GateSlot != rt.Slot {
			return log.String(), fmt.Errorf("%s was qualified on %s/%s, the episode root is %s/%s", x.Actuator, x.GateService, x.GateSlot, rt.Service, rt.Slot)
		}
		e := L.ExpectedBinding
		b := rc.Binding
		if b.Build.SHA != e["executable_sha256"] || b.Build.Revision != e["vcs_revision"] || b.Build.Modified || b.Environment.KubeContext != e["kube_context"] ||
			b.Environment.ClusterUID != e["cluster_uid"] {
			return log.String(), fmt.Errorf("%s receipt does not bind the candidate build and environment", x.Actuator)
		}
	}
	if err := os.Mkdir(bd, 0o700); err != nil {
		return log.String(), err
	}
	ready := map[string]string{}
	for _, x := range L.Receipts {
		b, _ := os.ReadFile(x.SourcePath)
		if err := os.WriteFile(filepath.Join(bd, x.Actuator+".json"), b, 0o400); err != nil {
			return log.String(), err
		}
		ready[x.Actuator] = x.SHA256
	}
	fmt.Fprintf(&log, "RECEIPT_BUNDLE_READY %s\n", bytes.TrimSpace(jsonLine(map[string]any{"dir": bd, "receipts": ready})))
	spec := map[string]any{"receipt_dir": bd, "targets": L.Targets, "command": L.Command, "binding": L.ExpectedBinding}
	sp := filepath.Join(L.EvidenceRoot, "ADMISSION-SPEC.json")
	if _, err := os.Lstat(sp); err == nil {
		return log.String(), fmt.Errorf("admission spec already exists (an attempt is never reused)")
	}
	if err := writeJSON(sp, spec); err != nil {
		return log.String(), err
	}
	adm, _ := json.MarshalIndent(map[string]any{"result": "ADMITTED", "SYNTHETIC": "stand-in admission (the real one is admit-tool admit)",
		"command": L.Command, "receipts_qualified": roots, "world": map[string]any{"bundle": L.ExpectedWorldSHA}}, "", "  ")
	fmt.Fprintf(&log, "%s\n", adm)
	planned := []any{}
	for _, rt := range L.Roots {
		planned = append(planned, []any{rt.Actuator, rt.Service, rt.Slot, rt.Params})
	}
	argv := append([]string{L.Command[0], L.Command[1], bd, L.EpisodeID, fmt.Sprint(L.EpisodeSeed)}, L.Command[2:]...)
	line := jsonLine(map[string]any{"stage": L.Stage, "scenario": L.Command[1], "faults": planned, "world": L.ExpectedWorldSHA, "argv": argv})
	fmt.Fprintf(&log, "LAUNCH_V2_ADMITTED %s\n", bytes.TrimSpace(line))

	return log.String(), nil
}
