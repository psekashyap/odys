package dataset

import (
	"fmt"
	"time"
)

// DC-1 compound (scenario_version 6, S-DEPENDENT-COMPOUND/DC-1) manifest
// fields. They mirror the harness's records (episodeharness
// compound_runtime.go / compound_dc1.go) and exist only in a version-6
// manifest: every one is omitempty, and validateCompound refuses any of
// them in a manifest of another version, so an earlier-version manifest decodes,
// validates and re-encodes exactly as before.

// CompoundScenarioVersion is the harness's FactoryCompoundVersion.
const CompoundScenarioVersion = 6

// DrainCheck mirrors episodeharness.DrainCheckRecord.
type DrainCheck struct {
	At         time.Time `json:"at"`
	Deferred   bool      `json:"deferred"`
	OtherFault string    `json:"other_fault,omitempty"`
	Drained    bool      `json:"drained"`
	Error      bool      `json:"error,omitempty"`
}

// CompoundRead mirrors episodeharness.CompoundRead (the q01c read format,
// compound-lane-contract INTERFACE.md 3.1).
type CompoundRead struct {
	Window          string           `json:"window"`
	Start           time.Time        `json:"start"`
	End             time.Time        `json:"end"`
	EffectOutcome   string           `json:"effect_outcome,omitempty"`
	RecoveryOutcome string           `json:"recovery_outcome,omitempty"`
	NaturalEvidence bool             `json:"natural_evidence"`
	TargetReplaced  bool             `json:"target_replaced"`
	Observations    map[string]int64 `json:"observations,omitempty"`
	Reason          string           `json:"reason,omitempty"`
}

// CallerSlot mirrors episodeharness.CallerSlot.
type CallerSlot struct {
	Service string `json:"service"`
	Slot    string `json:"slot"`
}

// CompoundProof mirrors episodeharness.DependentProof.
type CompoundProof struct {
	Rule          string       `json:"rule"`
	CallerX       string       `json:"caller_x"`
	CalleeY       string       `json:"callee_y"`
	EdgeSlots     []string     `json:"edge_slots"`
	XCallers      []CallerSlot `json:"x_callers"`
	YCallers      []CallerSlot `json:"y_callers"`
	EntryServices []string     `json:"entry_services"`
	EntryBasis    string       `json:"entry_basis"`
}

// CompoundWindow mirrors episodeharness.CompoundWindow.
type CompoundWindow struct {
	Name   string    `json:"name"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Active []string  `json:"active"`
	Reason string    `json:"reason,omitempty"`
}

// CallSlotCount mirrors provider.CallSlotCount.
type CallSlotCount struct {
	Service   string `json:"service"`
	Slot      string `json:"slot"`
	Exercised int64  `json:"exercised"`
	Failed    int64  `json:"failed"`
}

// EdgeRead mirrors episodeharness.EdgeRead (phases.compound_edges).
type EdgeRead struct {
	Window string          `json:"window"`
	Start  time.Time       `json:"start"`
	End    time.Time       `json:"end"`
	Counts []CallSlotCount `json:"counts,omitempty"`
	Reason string          `json:"reason,omitempty"`
}

// CompoundRecord mirrors episodeharness.CompoundRecord.
type CompoundRecord struct {
	ScenarioID   string           `json:"scenario_id"`
	Proof        CompoundProof    `json:"proof"`
	OnsetShiftNS int64            `json:"onset_shift_ns"`
	DrainRule    string           `json:"drain_rule"`
	MemberRule   string           `json:"member_rule"`
	Windows      []CompoundWindow `json:"windows"`
}

// validateCompound binds the compound fields to a version-6 manifest and
// checks their internal consistency: every read is of a recorded window,
// over exactly its instants; a read of an invalid window carries a reason.
func (m Manifest) validateCompound() error {
	p := m.Phases
	has := p != nil && (p.Compound != nil || p.CompoundEdges != nil)
	if p != nil {
		for _, f := range p.Faults {
			has = has || f.DrainChecks != nil || f.CompoundReads != nil
		}
	}
	if !has {
		return nil
	}
	if m.ScenarioVersion != CompoundScenarioVersion {
		return fmt.Errorf("compound fields in a scenario_version %d manifest", m.ScenarioVersion)
	}
	c := p.Compound
	if c == nil {
		return fmt.Errorf("compound fault fields without the compound record")
	}
	if c.ScenarioID == "" || c.Proof.CallerX == "" || c.Proof.CalleeY == "" || c.Proof.CallerX == c.Proof.CalleeY || len(c.Proof.EdgeSlots) == 0 {
		return fmt.Errorf("compound record without its pair proof")
	}
	windows := map[string]CompoundWindow{}
	for _, w := range c.Windows {
		if _, dup := windows[w.Name]; dup || w.Name == "" {
			return fmt.Errorf("compound window %q repeated or unnamed", w.Name)
		}
		if w.Reason == "" && !w.End.After(w.Start) {
			return fmt.Errorf("compound window %s is empty without a reason", w.Name)
		}
		windows[w.Name] = w
	}
	bound := func(name string, start, end time.Time, reason string) error {
		w, ok := windows[name]
		if !ok || !w.Start.Equal(start) || !w.End.Equal(end) {
			return fmt.Errorf("compound read of window %s [%s, %s) is not a recorded window", name, start, end)
		}
		if w.Reason != "" && reason == "" {
			return fmt.Errorf("compound read of invalid window %s without a reason", name)
		}

		return nil
	}
	for _, e := range p.CompoundEdges {
		if err := bound(e.Window, e.Start, e.End, e.Reason); err != nil {
			return err
		}
		if e.Reason == "" && e.Counts == nil {
			return fmt.Errorf("edge read of %s has neither counts nor a reason", e.Window)
		}
	}
	for _, f := range p.Faults {
		seen := map[string]bool{}
		for _, r := range f.CompoundReads {
			if seen[r.Window] {
				return fmt.Errorf("%s has two %s reads", f.FaultID, r.Window)
			}
			seen[r.Window] = true
			if err := bound(r.Window, r.Start, r.End, r.Reason); err != nil {
				return fmt.Errorf("%s: %w", f.FaultID, err)
			}
			if r.Reason == "" && (r.EffectOutcome == "" || r.RecoveryOutcome == "" || r.Observations == nil) {
				return fmt.Errorf("%s compound read of %s has neither its outcomes nor a reason", f.FaultID, r.Window)
			}
		}
		for _, d := range f.DrainChecks {
			if d.At.IsZero() || (d.Deferred && (d.OtherFault == "" || d.Drained)) {
				return fmt.Errorf("%s drain check %+v", f.FaultID, d)
			}
		}
	}

	return nil
}
