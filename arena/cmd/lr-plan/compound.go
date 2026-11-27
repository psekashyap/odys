package main

// C14-COMPOUND (revision-4 compound slot only; the tools-lane CLI contract
// G1, docs/day9/compound/tools/REPORT.md): the compound slot's two roots
// carry the frozen eligibility facts the C14 gate and budget read, and the
// slot lists its two Gate-A worlds. Every other slot's output is unchanged.

import (
	"encoding/json"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

type gateAWorld struct {
	Stage        string `json:"stage"`
	ActuatorID   string `json:"actuator_id"`
	EpisodeID    string `json:"episode_id"`
	RuntimeCount int    `json:"runtime_containers_planned"`
}

// rootFields is one root's sealed SlotFault plus, from the slot world's own
// re-judgment (the authority's WorldJudge, as the selector judged it), the
// frozen eligibility verdict at its sealed eligibility rung
// (production.EligibleTargets) and the target fact's
// worst_call_latency_ms / min_caller_timeout_ms.
func rootFields(a production.PilotAuthority, f *production.SlotFault, family string, j production.Judgment) (json.RawMessage, error) {
	raw, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	fam, ok := a.Family(family)
	if !ok {
		return nil, fmt.Errorf("family %s is not admitted", family)
	}
	eligible := false
	for _, t := range production.EligibleTargets(fam, f.Params, j.Targets) {
		eligible = eligible || (t.Service == f.TargetService && t.Slot == f.TargetSlot)
	}
	found := false
	for _, t := range j.Targets {
		if t.Family == family && t.Service == f.TargetService && t.Slot == f.TargetSlot {
			m["worst_call_latency_ms"], m["min_caller_timeout_ms"], m["judged_expected_rps"] = t.WorstCallLatencyMs, t.MinCallerTimeoutMs, t.ExpectedRPS
			found = true
		}
	}
	m["eligible"] = eligible && found

	return json.Marshal(m)
}

func compoundFields(a production.PilotAuthority, r production.Runtime, s production.Slot, runtimeCount int) (json.RawMessage, json.RawMessage, []gateAWorld, error) {
	j, err := a.WorldJudge(r).Judge(s.Regime, s.Seed, s.LoadProfile, s.EpisodeID)
	if err != nil {
		return nil, nil, nil, err
	}
	if j.WorldBundleSHA256 != s.WorldBundleSHA256 {
		return nil, nil, nil, fmt.Errorf("the re-judged world %s is not the scheduled %s", j.WorldBundleSHA256, s.WorldBundleSHA256)
	}
	ca, err := rootFields(a, s.Fault, s.FaultFamily, j)
	if err != nil {
		return nil, nil, nil, err
	}
	cb, err := rootFields(a, s.FaultB, s.CompoundFamily, j)
	if err != nil {
		return nil, nil, nil, err
	}
	ga := []gateAWorld{
		{Stage: "GATE_A", ActuatorID: s.Fault.ActuatorID, EpisodeID: d9live.GateAWorldEpisodeID(s.EpisodeID), RuntimeCount: runtimeCount},
		{Stage: "GATE_A_B", ActuatorID: s.FaultB.ActuatorID, EpisodeID: d9live.GateABWorldEpisodeID(s.EpisodeID), RuntimeCount: runtimeCount},
	}

	return ca, cb, ga, nil
}
