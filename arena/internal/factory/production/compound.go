package production

import (
	"fmt"
	"sort"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/compound"
)

// Compound slots: pilot authority revision 4.
//
// Revision 4 is revision 3 plus one pinned compound block for the one
// pre-registered dependent compound S-DEPENDENT-COMPOUND/DC-1: member A
// F-SERVICE-LATENCY on a caller X, member B F-POD-CRASH on X's direct
// synchronous callee Y. Every field added for it is omitempty and absent
// below revision 4, so every revision-2/3 authority, schedule and plan
// decodes, validates, derives and encodes exactly as before. There is no
// general N-fault model: each rule below names DC-1.

// PilotAuthorityRevisionCompound is the compound revision.
const PilotAuthorityRevisionCompound = 4

// The pinned DC-1 compound contract.
const (
	CompoundContractSchema   = "arena.d9.compound-contract.v1"
	CompoundRelease          = "C14-COMPOUND"
	CompoundScenarioID       = "S-DEPENDENT-COMPOUND/DC-1"
	CompoundHarnessScenario  = "E4"
	CompoundRelationship     = "causal_chain"
	CompoundQuiescenceSchema = "arena.d9.q01c.v1"
	CompoundFamilyA          = "LATENCY_DEGRADATION"
	CompoundFamilyB          = "POD_CRASH_RESTART"
	CompoundActuatorA        = "F-SERVICE-LATENCY"
	CompoundActuatorB        = "F-POD-CRASH"
	CompoundTargetRoleA      = "CALLER_X"
	CompoundTargetRoleB      = "DIRECT_CALLEE_Y"
	// CompoundMinTargetRPS is the planned target-rate floor of both members
	// (lr_traffic_budget.py MIN_TARGET_RPS_PLANNED), on top of the frozen
	// 1.0 rps eligibility rule.
	CompoundMinTargetRPS = 1.15
	// CompoundRegime is the DC-1 regime (decision brief option A, feas V3).
	CompoundRegime = "small_sparse"
	// CompoundCode is the variant code DQ v4c takes (--expect-compound).
	CompoundCode = "DC-1"
	// CompoundPair is the authorization's compound_pairs entry.
	CompoundPair = CompoundFamilyA + "+" + CompoundFamilyB
	// VerdictNoDependentFaultPair rejects a candidate world with no DC-1 pair.
	VerdictNoDependentFaultPair = "NO_DEPENDENT_FAULT_PAIR"
)

// CompoundMember is one member of the compound block, in schedule order.
type CompoundMember struct {
	Role        string `json:"role"`
	FaultFamily string `json:"fault_family"`
	ActuatorID  string `json:"actuator_id"`
	TargetRole  string `json:"target_role"`
}

// CompoundSchedule is DC-1's schedule in seconds of the observation window.
type CompoundSchedule struct {
	ObservationWindowS   int `json:"observation_window_s"`
	AOffsetS             int `json:"a_offset_s"`
	BOffsetS             int `json:"b_offset_s"`
	TTLS                 int `json:"ttl_s"`
	OnsetShiftS          int `json:"onset_shift_s"`
	AApplyS              int `json:"a_apply_s"`
	BApplyS              int `json:"b_apply_s"`
	RecoveryObservationS int `json:"recovery_observation_s"`
	RecoveryGraceS       int `json:"recovery_grace_s"`
	// BEffectReadS / PostReadOffsetS pin the q01c read windows the harness
	// seals (B_EFFECT [a_B, a_B + b), POST from the last removal + offset).
	BEffectReadS    int `json:"b_effect_read_s"`
	PostReadOffsetS int `json:"post_read_offset_s"`
}

// CompoundContract is a revision-4 authority's compound block.
type CompoundContract struct {
	Schema                 string           `json:"schema"`
	Release                string           `json:"release"`
	ScenarioID             string           `json:"scenario_id"`
	HarnessScenario        string           `json:"harness_scenario"`
	ScenarioVersion        int              `json:"scenario_version"`
	Relationship           string           `json:"relationship"`
	Members                []CompoundMember `json:"members"`
	TopologyRule           string           `json:"topology_rule"`
	MinTargetRPS           float64          `json:"min_target_rps"`
	Schedule               CompoundSchedule `json:"schedule"`
	DrainRule              string           `json:"drain_rule"`
	F01MemberRule          string           `json:"f01_member_rule"`
	QuiescenceContract     string           `json:"quiescence_contract"`
	QuiescenceRecordSHA256 string           `json:"quiescence_record_sha256"`
}

// DC1Schedule is the one admissible compound schedule: the harness's own
// DC-1 constants (episodeharness.NewDC1Factory, internal/dc1) in seconds.
func DC1Schedule() CompoundSchedule {
	s := func(d interface{ Seconds() float64 }) int { return int(d.Seconds()) }
	shift := s(dc1.OnsetShift)

	return CompoundSchedule{
		ObservationWindowS: s(dc1.ObservationWindow),
		AOffsetS:           s(dc1.AOffset), BOffsetS: s(dc1.BOffset), TTLS: s(dc1.TTL),
		OnsetShiftS: shift, AApplyS: s(dc1.AOffset) + shift, BApplyS: s(dc1.BOffset) + shift,
		RecoveryObservationS: s(dc1.RecoveryObservation), RecoveryGraceS: s(dc1.RecoveryGrace),
		BEffectReadS: s(dc1.BEffectRead), PostReadOffsetS: s(dc1.PostReadOffset),
	}
}

// DC1Members are the pinned members.
func DC1Members() []CompoundMember {
	return []CompoundMember{
		{Role: "A", FaultFamily: CompoundFamilyA, ActuatorID: CompoundActuatorA, TargetRole: CompoundTargetRoleA},
		{Role: "B", FaultFamily: CompoundFamilyB, ActuatorID: CompoundActuatorB, TargetRole: CompoundTargetRoleB},
	}
}

// IsCompound reports a compound authority of any supported revision:
// revision 4 (DC-1, causal_chain) or revision 5 (IC-1, independent). V2 D2:
// every DC-1-specific caller (q01c, the member-B F01 qualifier, the DC-1
// derivation lines, the revision-4 Gate-A / plan / select rules) asks
// IsDependentCompound instead, so its bytes and behaviour are unchanged.
func (a PilotAuthority) IsCompound() bool { return a.compoundAuthority() }

// IsDependentCompound reports a revision-4 (DC-1, causal_chain) compound
// authority: IsCompound's meaning before V2 D2.
func (a PilotAuthority) IsDependentCompound() bool {
	return a.AuthorityRevision == PilotAuthorityRevisionCompound && a.Compound != nil
}

// IsAnyCompound is IsCompound (kept as an explicit name).
func (a PilotAuthority) IsAnyCompound() bool { return a.compoundAuthority() }

// CompoundSpecMember is one member of a compound authority in the generic
// (compound-spec.v1) form, in schedule order.
type CompoundSpecMember struct {
	Role        string `json:"role"`
	FaultFamily string `json:"fault_family"`
	ActuatorID  string `json:"actuator_id"`
	TargetRole  string `json:"target_role"`
	// ApplyS is the earliest apply instant (s after the window start,
	// before any drawn onset shift); TTLS the active window.
	ApplyS int `json:"apply_s"`
	TTLS   int `json:"ttl_s"`
}

// CompoundSpec is a compound authority's block as a generic N-member spec
// (factory/compound_spec.py compound-spec.v1): the relationship, the
// members in schedule order with their schedule, and the observation window.
type CompoundSpec struct {
	Code               string               `json:"code"`
	ScenarioID         string               `json:"scenario_id"`
	Relationship       string               `json:"relationship"`
	ObservationWindowS int                  `json:"observation_window_s"`
	OnsetShiftMaxS     int                  `json:"onset_shift_max_s"`
	Members            []CompoundSpecMember `json:"members"`
}

// CompoundSpec returns the authority's compound in the generic form, for a
// valid revision-4 or revision-5 authority; ok is false otherwise. Members
// follow the block (A then B); their schedule is the block's.
func (a PilotAuthority) CompoundSpec() (CompoundSpec, bool) {
	if !a.IsAnyCompound() {
		return CompoundSpec{}, false
	}
	c := a.Compound
	s := c.Schedule
	out := CompoundSpec{ScenarioID: c.ScenarioID, Relationship: c.Relationship, ObservationWindowS: s.ObservationWindowS}
	if a.IsDependentCompound() {
		out.Code = CompoundCode
	} else {
		out.Code, out.OnsetShiftMaxS = ICCode, ICOnsetShiftMaxS
	}
	if len(c.Members) != 2 {
		return CompoundSpec{}, false
	}
	apply := []int{s.AApplyS, s.BApplyS}
	for i, m := range c.Members {
		out.Members = append(out.Members, CompoundSpecMember{Role: m.Role, FaultFamily: m.FaultFamily, ActuatorID: m.ActuatorID,
			TargetRole: m.TargetRole, ApplyS: apply[i], TTLS: s.TTLS})
	}

	return out, true
}

// Q01CSchedule is a two-member causal_chain spec's q01c schedule (the
// compound spec schedule q01c judges, compound.Inputs.Schedule); ok is false
// for any other spec. For DC-1 it equals compound.DC1Schedule.
func (s CompoundSpec) Q01CSchedule() (compound.Schedule, bool) {
	if s.Relationship != CompoundRelationship || len(s.Members) != 2 {
		return compound.Schedule{}, false
	}

	return compound.Schedule{AApplySeconds: float64(s.Members[0].ApplyS), BApplySeconds: float64(s.Members[1].ApplyS),
		TTLSeconds: float64(s.Members[0].TTLS)}, true
}

// validateCompound checks a revision-4 authority's compound block and the
// rules it adds to the epoch and actuators: every value pinned, the
// contracts the existing ones (validated by the caller, unchanged), the timing
// inside them.
func (a PilotAuthority) validateCompound() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: d9 pilot revision 4: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	c := a.Compound
	if c == nil {
		return bad("a revision-4 authority carries its compound block")
	}
	switch {
	case c.Schema != CompoundContractSchema || c.Release != CompoundRelease || c.ScenarioID != CompoundScenarioID:
		return bad("compound %s / %s / %s; this build runs %s %s %s", c.Schema, c.Release, c.ScenarioID, CompoundContractSchema, CompoundRelease, CompoundScenarioID)
	case c.HarnessScenario != CompoundHarnessScenario || c.ScenarioVersion != dc1.ScenarioVersion || c.Relationship != CompoundRelationship:
		return bad("compound harness %s v%d %s; DC-1 is %s v%d %s", c.HarnessScenario, c.ScenarioVersion, c.Relationship,
			CompoundHarnessScenario, dc1.ScenarioVersion, CompoundRelationship)
	case c.TopologyRule != dc1.TopologyRule || c.MinTargetRPS != CompoundMinTargetRPS:
		return bad("topology rule %q / min target rps %v", c.TopologyRule, c.MinTargetRPS)
	case c.Schedule != DC1Schedule():
		return bad("schedule %+v is not DC-1's %+v", c.Schedule, DC1Schedule())
	case c.DrainRule != dc1.DrainRule || c.F01MemberRule != dc1.MemberRule:
		return bad("drain rule %q / F01 member rule %q", c.DrainRule, c.F01MemberRule)
	case c.QuiescenceContract != CompoundQuiescenceSchema || !sha256Pattern.MatchString(c.QuiescenceRecordSHA256):
		return bad("quiescence contract %q / record %q", c.QuiescenceContract, c.QuiescenceRecordSHA256)
	}
	want := DC1Members()
	if len(c.Members) != len(want) {
		return bad("compound members %+v", c.Members)
	}
	for i := range want {
		if c.Members[i] != want[i] {
			return bad("compound member %d %+v is not %+v", i, c.Members[i], want[i])
		}
	}
	// The DC-1 timing inside the authority's contracts: >= the pre-injection
	// segment before A, each member active exactly DC-1's own window (the
	// single-fault backstop, the contract's fault-active window, is not a
	// compound member's), the last recovery observation inside the
	// observation window minus the baseline.
	k := a.Contracts
	s := c.Schedule
	if s.AApplyS < k.PreInjectionSegmentSeconds || s.TTLS != int(dc1.TTL.Seconds()) || s.ObservationWindowS != k.ObservationWindowSeconds ||
		s.BApplyS+s.TTLS+s.RecoveryObservationS > k.ObservationWindowSeconds-k.HarnessBaselineSeconds {
		return bad("schedule %+v does not fit the contracts (pre-injection %d, active %d, window %d, baseline %d)", s,
			k.PreInjectionSegmentSeconds, k.FaultActiveSeconds, k.ObservationWindowSeconds, k.HarnessBaselineSeconds)
	}
	// Epoch: exactly [HEALTHY, compound CONTROLLED_FAULT], small_sparse,
	// one load profile.
	p := a.Epoch
	if p.Size != 2 || len(p.Slots) != 2 || p.HealthySlots != 1 || p.ControlledFaultSlots != 1 {
		return bad("the epoch is exactly one HEALTHY slot then the compound slot")
	}
	h, f := p.Slots[0], p.Slots[1]
	if h.EpisodeMode != factory.EpisodeModeHealthy || h.CompoundFamily != "" || f.EpisodeMode != factory.EpisodeModeControlledFault ||
		f.FaultFamily != CompoundFamilyA || f.CompoundFamily != CompoundFamilyB {
		return bad("slots %+v / %+v: slot 0 HEALTHY, slot 1 CONTROLLED_FAULT %s with compound_family %s", h, f, CompoundFamilyA, CompoundFamilyB)
	}
	if h.Regime != CompoundRegime || f.Regime != CompoundRegime || h.LoadProfile != f.LoadProfile {
		return bad("both slots are %s at one load profile (%s/%s, %s/%s)", CompoundRegime, h.Regime, h.LoadProfile, f.Regime, f.LoadProfile)
	}
	// Actuators: exactly A's and B's admitted.
	for _, x := range a.Actuators {
		member := x.ActuatorID == CompoundActuatorA || x.ActuatorID == CompoundActuatorB
		if x.PilotAdmitted != member {
			return bad("actuator %s admitted=%t; revision 4 admits exactly %s and %s", x.ActuatorID, x.PilotAdmitted, CompoundActuatorA, CompoundActuatorB)
		}
	}
	for _, m := range want {
		if fam, ok := a.Family(m.FaultFamily); !ok || fam.ActuatorID != m.ActuatorID {
			return bad("member %s family %s is not admitted with %s", m.Role, m.FaultFamily, m.ActuatorID)
		}
	}

	return nil
}

// CompoundProof is the sealed DC-1 pair proof of a compound slot.
type CompoundProof struct {
	dc1.DependentProof
	// PairsEvaluated counts the (X, Y) pairs tried for the selected
	// candidate, the selected one included.
	PairsEvaluated int `json:"pairs_evaluated"`
	// Independent is a revision-5 (E3 IC-1) slot's proof; absent from every
	// DC-1 proof, so DC-1 schedule bytes are unchanged.
	Independent *IndependentProof `json:"independent,omitempty"`
}

// CompoundEligibilityDerivation are the lines a revision-4 schedule appends
// to the revision-3 derivation.
var CompoundEligibilityDerivation = []string{
	"COMPOUND (revision 4, " + CompoundScenarioID + "): the compound slot's targets are a pair: A_targets = the LATENCY_DEGRADATION static target rule at its most severe predeclared rung with expected_rps >= 1.15, in target-key order of family LATENCY_DEGRADATION; B_targets likewise for POD_CRASH_RESTART; " +
		"the pair is the first (X in A_targets, then Y in B_targets) for which dc1.ProveDependent (" + dc1.TopologyRule + ") holds on the candidate world's private slot ground truth (production.ServiceSlots): X != Y, neither an entry service, X has a synchronous call slot cN to Y that some endpoint of X makes as a required synchronous call (the world's configs), X has an in-world synchronous caller, Y consumes no queue, Y's downstream closure does not contain X",
	"COMPOUND: no pair: the candidate is rejected " + VerdictNoDependentFaultPair + " and the next candidate in draw order is tried; member A is sealed as controlled_fault (provider_ref target/p<P>), member B as controlled_fault_b (target/p<P>-b), the proof as compound_proof; both parameters are bound by the slot's two fresh Gate-A stages, never here",
}

// selectCompoundPair is the revision-4 pair rule over one eligible, novel
// candidate world.
func selectCompoundPair(p slotSelector, t TemplateSlot, j Judgment, famA, famB FaultFamily, paramsA, paramsB map[string]int64) (x, y TargetFact, proof CompoundProof, ok bool, detail string) {
	order := func(fam FaultFamily, params map[string]int64) []TargetFact {
		var out []TargetFact
		for _, tf := range eligibleTargets(fam, params, j.Targets) {
			if tf.ExpectedRPS >= CompoundMinTargetRPS {
				out = append(out, tf)
			}
		}
		sort.Slice(out, func(i, k int) bool {
			return p.keys.targetKey(p.runtime.GeneratorSHA, t.Sequence, fam.Family, out[i].Service, out[i].Slot) <
				p.keys.targetKey(p.runtime.GeneratorSHA, t.Sequence, fam.Family, out[k].Service, out[k].Slot)
		})

		return out
	}
	as, bs := order(famA, paramsA), order(famB, paramsB)
	if len(as) == 0 || len(bs) == 0 || len(j.Slots) == 0 || len(j.EntryServices) == 0 {
		return x, y, proof, false, fmt.Sprintf("%d %s / %d %s targets at >= %v rps; slot truth %t; declared entry services %d", len(as), famA.Family, len(bs), famB.Family,
			CompoundMinTargetRPS, len(j.Slots) > 0, len(j.EntryServices))
	}
	entry := map[string]bool{}
	for _, e := range j.EntryServices {
		entry[e] = true
	}
	n := 0
	for _, a := range as {
		for _, b := range bs {
			n++
			if a.Service == b.Service || entry[a.Service] || entry[b.Service] {
				continue
			}
			pr, err := dc1.ProveDependent(j.Slots, a.Service, b.Service, j.EntryServices, requiredOrEmpty(j))
			if err != nil {
				continue
			}

			return a, b, CompoundProof{DependentProof: pr, PairsEvaluated: n}, true, ""
		}
	}

	return x, y, proof, false, fmt.Sprintf("none of %d %s x %s pairs proves %s", n, famA.Family, famB.Family, dc1.TopologyRule)
}

// judgeSlots fills a judgment's private slot truth and entry services (the
// pair rule's inputs); they are never encoded (json:"-").
func judgeSlots(j *Judgment, slots map[string]config.SlotGroundTruth, entry []string) {
	j.Slots = slots
	j.EntryServices = append([]string(nil), entry...)
	sort.Strings(j.EntryServices)
}

// requiredOrEmpty is the judgment's required-call map; a judgment without
// one (it never read the world's configs) yields an empty, non-nil map, so
// the required clause fails closed instead of being skipped.
func requiredOrEmpty(j Judgment) map[string]map[string]bool {
	if j.RequiredCalls == nil {
		return map[string]map[string]bool{}
	}

	return j.RequiredCalls
}

// CompoundProviderRefFor is member B's opaque provider locator.
func CompoundProviderRefFor(sequence int64) string { return ProviderRefFor(sequence) + "-b" }
