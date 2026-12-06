package dataset

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// E4 v11 (scenario_version 11, release candidate v10): the effect member's
// RECOVERY starts 20 s after the cause member's clearance
// (AFTER_CAUSE_REMOVAL), or its read was deferred and never taken
// (recovery_deferral DEFERRED_CAUSE_NOT_REMOVED). Both are bound to the
// version, the shape, the effect member and the cause's clearance; the
// retired v9 is refused.
var rc10T0 = time.Unix(1_800_000_000, 0).UTC()

func e4v11Faults() []FaultPhases {
	causeCleared := rc10T0.Add(8 * time.Minute)
	start := causeCleared.Add(20 * time.Second)
	cause := FaultPhases{FaultID: "F-ERROR-RATE", AppliedAt: rc10T0.Add(2 * time.Minute), ClearedAt: causeCleared,
		Effect:   &PhaseRecord{Phase: "EFFECT", Start: rc10T0.Add(2 * time.Minute), End: causeCleared},
		Recovery: &PhaseRecord{Phase: "RECOVERY", Start: causeCleared, End: causeCleared.Add(time.Minute)}}
	effect := FaultPhases{FaultID: "F-POD-CRASH", AppliedAt: rc10T0.Add(4 * time.Minute), ClearedAt: rc10T0.Add(4*time.Minute + 5*time.Second),
		Effect:         &PhaseRecord{Phase: "EFFECT", Start: rc10T0.Add(4 * time.Minute), End: rc10T0.Add(5 * time.Minute), StopReason: "EFFECT_ESTABLISHED"},
		Recovery:       &PhaseRecord{Phase: "RECOVERY", Start: start, End: start.Add(time.Minute), StopReason: "RECOVERY_ESTABLISHED", Criterion: "RECOVERED"},
		RecoveryAnchor: RecoveryAnchorAfterCauseRemoval, RecoveryMode: RecoveryModeControllerReconcile,
		RecoveryConfirmation: &RecoveryConfirmation{
			ConfirmationRead: ConfirmationRead{WindowStart: start, WindowEnd: start.Add(2 * time.Minute), Outcome: "RECOVERED", NaturalEvidence: true},
			AfterVerdictAt:   start.Add(time.Minute), Confirmed: true,
			Attribution: &ConfirmationRead{WindowStart: rc10T0.Add(4*time.Minute + 5*time.Second), WindowEnd: start, Outcome: "RECOVERY_NOT_OBSERVED", NaturalEvidence: true}}}

	return []FaultPhases{cause, effect}
}

// e4v11Deferred: the cause was not removed by the bound; the effect's
// recovery read was never taken (its phase starts at its own EFFECT_END
// and closes PHASE_TIMEOUT unestablished).
func e4v11Deferred() []FaultPhases {
	fs := e4v11Faults()
	fs[0].ClearedAt, fs[0].Recovery = time.Time{}, nil
	e := &fs[1]
	e.RecoveryAnchor, e.RecoveryConfirmation, e.RecoveryDeferral = RecoveryAnchorEffectEnd, nil, RecoveryDeferralCauseNotRemoved
	e.Recovery = &PhaseRecord{Phase: "RECOVERY", Start: e.Effect.End, End: rc10T0.Add(9 * time.Minute), StopReason: "PHASE_TIMEOUT", Criterion: "RECOVERY_NOT_OBSERVED"}

	return fs
}

func v11(fs []FaultPhases) Manifest {
	return Manifest{ScenarioShape: "E4", ScenarioVersion: CausalChainScenarioVersion, Phases: &Phases{Faults: fs}}
}

func TestCausalChainManifestVersionsAreTheHarnesss(t *testing.T) {
	if CausalChainScenarioVersion != 11 || RetiredCausalChainScenarioVersion != 9 || PostCauseOffsetNS != int64(20*time.Second) ||
		RecoveryDeferralCauseNotRemoved != "DEFERRED_CAUSE_NOT_REMOVED" {
		t.Fatalf("versions %d / %d offset %d deferral %q", CausalChainScenarioVersion, RetiredCausalChainScenarioVersion, PostCauseOffsetNS, RecoveryDeferralCauseNotRemoved)
	}
}

// The valid v11 shapes: anchored and recovered, deferred, the fallback
// (the effect's own clearance already after the post-cause instant) and a
// member that never reached recovery.
func TestAfterCauseRemovalValidShapes(t *testing.T) {
	fallback := e4v11Faults()
	f := &fallback[1]
	f.RecoveryAnchor, f.RecoveryMode, f.RecoveryConfirmation = "", "", nil
	f.ClearedAt = fallback[0].ClearedAt.Add(30 * time.Second)
	f.Effect.End = f.ClearedAt
	f.Recovery.Start = f.ClearedAt
	noRecovery := e4v11Faults()
	noRecovery[1].Recovery, noRecovery[1].RecoveryAnchor, noRecovery[1].RecoveryMode, noRecovery[1].RecoveryConfirmation = nil, "", "", nil
	for name, fs := range map[string][]FaultPhases{"anchored": e4v11Faults(), "deferred": e4v11Deferred(), "fallback": fallback, "no recovery": noRecovery} {
		m := v11(fs)
		if err := m.validateCausalChain(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for _, fp := range fs {
			if err := fp.validateRecoveryStart(PhasePolicy{}); err != nil {
				t.Errorf("%s %s: %v", name, fp.FaultID, err)
			}
		}
	}
}

// review E4V9 MINOR-4: the validator binds the version AND the anchor.
func TestAfterCauseRemovalAnchorIsBoundToTheCauseAndVersion11(t *testing.T) {
	for name, mut := range map[string]func(*Manifest){
		"retired version 9":     func(m *Manifest) { m.ScenarioVersion = RetiredCausalChainScenarioVersion },
		"version 9, no phases":  func(m *Manifest) { m.ScenarioVersion, m.Phases = RetiredCausalChainScenarioVersion, nil },
		"version 4":             func(m *Manifest) { m.ScenarioVersion = 4 },
		"version 6":             func(m *Manifest) { m.ScenarioVersion = CompoundScenarioVersion },
		"version 10 (E3)":       func(m *Manifest) { m.ScenarioVersion, m.ScenarioShape = 10, "E3" },
		"shape E3":              func(m *Manifest) { m.ScenarioShape = "E3" },
		"start inside cause":    func(m *Manifest) { m.Phases.Faults[1].Recovery.Start = m.Phases.Faults[0].ClearedAt.Add(-time.Minute) },
		"start at cause clear":  func(m *Manifest) { m.Phases.Faults[1].Recovery.Start = m.Phases.Faults[0].ClearedAt },
		"start 1 ns early":      func(m *Manifest) { m.Phases.Faults[1].Recovery.Start = m.Phases.Faults[1].Recovery.Start.Add(-1) },
		"cause undated":         func(m *Manifest) { m.Phases.Faults[0].ClearedAt = time.Time{} },
		"nil recovery + anchor": func(m *Manifest) { m.Phases.Faults[1].Recovery = nil },
		"anchor on the cause": func(m *Manifest) {
			m.Phases.Faults[0].RecoveryAnchor, m.Phases.Faults[1].RecoveryAnchor = RecoveryAnchorAfterCauseRemoval, ""
		},
		"EFFECT_END anchor on the cause": func(m *Manifest) { m.Phases.Faults[0].RecoveryAnchor = RecoveryAnchorEffectEnd },
		"single fault":                   func(m *Manifest) { m.Phases.Faults = m.Phases.Faults[1:] },
		"three faults":                   func(m *Manifest) { m.Phases.Faults = append(m.Phases.Faults, m.Phases.Faults[0]) },
		// The effect member lacks the anchor and its RECOVERED recovery
		// starts before the cause clearance + 20 s.
		"no anchor, recovered inside the cause": func(m *Manifest) {
			f := &m.Phases.Faults[1]
			f.RecoveryAnchor, f.RecoveryMode, f.RecoveryConfirmation = "", "", nil
			f.Recovery.Start = f.ClearedAt
		},
		"EFFECT_END, recovered inside the cause": func(m *Manifest) {
			f := &m.Phases.Faults[1]
			f.RecoveryAnchor = RecoveryAnchorEffectEnd
			f.Recovery.Start = f.Effect.End
		},
		"AFTER_RESTORE_TAIL on the effect": func(m *Manifest) {
			f := &m.Phases.Faults[1]
			f.RecoveryAnchor, f.RecoveryTailNS = "AFTER_RESTORE_TAIL", int64(time.Second)
		},
	} {
		m := v11(e4v11Faults())
		mut(&m)
		if err := m.validateCausalChain(); err == nil {
			t.Errorf("%s admitted", name)
		}
	}
	// A v4 / v6 / v10 manifest without the v11 fields is untouched.
	for _, v := range []int{4, 5, 6, 7, 8, 10} {
		m := Manifest{ScenarioShape: "E4", ScenarioVersion: v, Phases: &Phases{Faults: e4v11Faults()}}
		m.Phases.Faults[1].RecoveryAnchor, m.Phases.Faults[1].RecoveryConfirmation = "", nil
		m.Phases.Faults[1].Recovery.Start = m.Phases.Faults[1].ClearedAt
		if err := m.validateCausalChain(); err != nil {
			t.Errorf("version %d: %v", v, err)
		}
	}
	for name, mut := range map[string]func(*FaultPhases){
		"TTL mode":                  func(f *FaultPhases) { f.RecoveryMode = "TTL" },
		"no mode":                   func(f *FaultPhases) { f.RecoveryMode = "" },
		"no recovery phase":         func(f *FaultPhases) { f.Recovery = nil; f.RecoveryConfirmation = nil },
		"recovery before clearance": func(f *FaultPhases) { f.Recovery.Start = f.ClearedAt },
		"effect overlaps recovery":  func(f *FaultPhases) { f.Effect.End = f.Recovery.Start.Add(time.Second) },
		"unconfirmed but RECOVERED": func(f *FaultPhases) { f.RecoveryConfirmation.Confirmed = false },
		"attribution not [clear, start)": func(f *FaultPhases) {
			f.RecoveryConfirmation.Attribution.WindowStart = f.ClearedAt.Add(time.Second)
		},
		"tail recorded": func(f *FaultPhases) { f.RecoveryTailNS = int64(time.Second) },
	} {
		f := e4v11Faults()[1]
		mut(&f)
		if err := f.validateRecoveryStart(PhasePolicy{}); err == nil {
			t.Errorf("%s admitted", name)
		} else if !strings.Contains(err.Error(), "F-POD-CRASH") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// review E4V9 MINOR-2: the deferral reason is a record of its own, bound to
// a version-11 effect member whose recovery was not credited.
func TestRecoveryDeferralIsBoundAndFailClosed(t *testing.T) {
	for name, mut := range map[string]func(*Manifest){
		"deferral in a v4 manifest":        func(m *Manifest) { m.ScenarioVersion = 4 },
		"deferral in a v6 manifest":        func(m *Manifest) { m.ScenarioVersion = CompoundScenarioVersion },
		"deferral on the cause":            func(m *Manifest) { m.Phases.Faults[0].RecoveryDeferral = RecoveryDeferralCauseNotRemoved },
		"unknown deferral":                 func(m *Manifest) { m.Phases.Faults[1].RecoveryDeferral = "LATER" },
		"deferred but RECOVERED":           func(m *Manifest) { m.Phases.Faults[1].Recovery.Criterion = "RECOVERED" },
		"deferred but established":         func(m *Manifest) { m.Phases.Faults[1].Recovery.StopReason = "RECOVERY_ESTABLISHED" },
		"deferred but anchored post-cause": func(m *Manifest) { m.Phases.Faults[1].RecoveryAnchor = RecoveryAnchorAfterCauseRemoval },
		"deferred with a confirmation": func(m *Manifest) {
			m.Phases.Faults[1].RecoveryConfirmation = e4v11Faults()[1].RecoveryConfirmation
		},
		"deferral without a recovery phase": func(m *Manifest) { m.Phases.Faults[1].Recovery = nil },
	} {
		m := v11(e4v11Deferred())
		mut(&m)
		if err := m.validateCausalChain(); err == nil {
			t.Errorf("%s admitted", name)
		}
	}
	// recovery_deferral is omitted when empty: no other record changes.
	raw, err := json.Marshal(e4v11Faults()[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "recovery_deferral") {
		t.Fatalf("an empty deferral is encoded: %s", raw)
	}
	raw, _ = json.Marshal(e4v11Deferred()[1])
	if !strings.Contains(string(raw), `"recovery_deferral":"DEFERRED_CAUSE_NOT_REMOVED"`) {
		t.Fatalf("the deferral is not encoded: %s", raw)
	}
}
