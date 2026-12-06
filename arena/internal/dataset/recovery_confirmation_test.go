package dataset

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// C13: the harness's recorded anchored confirmation (Q01 v3
// anchored_recovery C11-C14) is bound to its fault's phases at manifest
// write; every inconsistent record is refused.

func confirmed(m Manifest) Manifest {
	p := *m.Phases
	f := p.Faults[0]
	verdict := f.Recovery.End.Add(2 * time.Second)
	f.RecoveryConfirmation = &RecoveryConfirmation{
		ConfirmationRead: ConfirmationRead{WindowStart: f.Recovery.Start, WindowEnd: verdict.Add(500 * time.Millisecond), Outcome: "RECOVERED",
			NaturalEvidence: true, Observations: map[string]int64{"mutation_present": 0, "exercised_ops": 80, "crashed_path_ops": 0}},
		AfterVerdictAt: verdict, TargetClearedAt: f.ClearedAt, Confirmed: true,
		Attribution: &ConfirmationRead{WindowStart: f.ClearedAt, WindowEnd: f.Recovery.Start, Outcome: "RECOVERY_NOT_OBSERVED", NaturalEvidence: true,
			Observations: map[string]int64{"mutation_present": 0, "exercised_ops": 140, "crashed_path_ops": 16}},
	}
	p.Faults = []FaultPhases{f}
	m.Phases = &p

	return m
}

func TestC13ConfirmationRecordWritesAndReadsBack(t *testing.T) {
	m := confirmed(fixed(e3Manifest(t, e2Sealed(t))))
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	path, err := Write(t.TempDir(), m)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Phases, m.Phases) {
		t.Fatalf("round trip\n got %+v\nwant %+v", back.Phases.Faults[0].RecoveryConfirmation, m.Phases.Faults[0].RecoveryConfirmation)
	}
	raw, _ := os.ReadFile(path)
	var doc struct {
		Phases struct {
			Faults []struct {
				C map[string]json.RawMessage `json:"recovery_confirmation"`
			} `json:"faults"`
		} `json:"phases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	c := doc.Phases.Faults[0].C
	for _, k := range []string{"window_start", "window_end", "after_verdict_at", "outcome", "natural_evidence", "target_replaced", "observations",
		"target_cleared_at", "confirmed", "attribution"} {
		if _, ok := c[k]; !ok {
			t.Errorf("recovery_confirmation lacks %q (flattened read fields)", k)
		}
	}
	// A record without the confirmation (every C12 manifest) is unchanged.
	if !bytes.Contains(raw, []byte(`"recovery_confirmation"`)) {
		t.Fatal("no recovery_confirmation in the written manifest")
	}
}

func TestC13ConfirmationRecordRefusals(t *testing.T) {
	good := confirmed(fixed(e3Manifest(t, e2Sealed(t))))
	mutate := func(fn func(f *FaultPhases, c *RecoveryConfirmation)) Manifest {
		m := good
		p := *m.Phases
		f := p.Faults[0]
		r := *f.Recovery
		f.Recovery = &r
		c := *f.RecoveryConfirmation
		a := *c.Attribution
		c.Attribution = &a
		f.RecoveryConfirmation = &c
		fn(&f, &c)
		p.Faults = []FaultPhases{f}
		m.Phases = &p
		return m
	}
	for name, tc := range map[string]struct {
		m    Manifest
		want string
	}{
		"without the EFFECT_END anchor": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) {
			f.RecoveryAnchor, f.RecoveryMode = "", ""
			f.Recovery.Start = f.ClearedAt
			f.Recovery.DurationNS = int64(f.Recovery.End.Sub(f.Recovery.Start))
		}), "without an established EFFECT_END-anchored recovery"},
		"recovery not established": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) {
			f.Recovery.StopReason, f.Recovery.Criterion = "PHASE_TIMEOUT", "RECOVERY_NOT_OBSERVED"
		}), "without an established EFFECT_END-anchored recovery"},
		"window not at the recovery start": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.WindowStart = f.ClearedAt }), "not bound to its recovery phase"},
		"read before the verdict": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.WindowEnd = c.AfterVerdictAt.Add(-time.Second) }),
			"not bound to its recovery phase"},
		"no verdict instant":          {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.AfterVerdictAt = time.Time{} }), "not bound to its recovery phase"},
		"confirmed but not RECOVERED": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.Outcome = "RECOVERY_NOT_OBSERVED" }), "inconsistent"},
		"confirmed but replaced":      {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.TargetReplaced = true }), "inconsistent"},
		"confirmed with a read error": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.Reason = "VERIFY_ERROR" }), "inconsistent"},
		"scientific RECOVERED, not confirmed": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.Confirmed = false }),
			"disagrees with its confirmation"},
		"confirmed without its attribution read": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.Attribution = nil }),
			"without its attribution read"},
		"attribution not from the clearance": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.Attribution.WindowStart = f.AppliedAt }),
			"recovery attribution window"},
		"attribution not to the recovery start": {mutate(func(f *FaultPhases, c *RecoveryConfirmation) { c.Attribution.WindowEnd = f.Recovery.End }),
			"recovery attribution window"},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.m.Validate()
			if !errors.Is(err, ErrInvalidManifest) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v, want %q", err, tc.want)
			}
		})
	}
}
