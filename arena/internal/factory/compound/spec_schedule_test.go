package compound

import (
	"encoding/json"
	"testing"
)

// V2 D2: the compound schedule comes from the compound spec (Inputs.Schedule);
// nil is the DC-1 spec, so every DC-1 record and verdict is unchanged.

func recordWithSchedule(t *testing.T, s Schedule) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(testRecord(t), &m); err != nil {
		t.Fatal(err)
	}
	m["compound"].(map[string]any)["schedule"] = map[string]any{"a_apply_seconds": s.AApplySeconds, "b_apply_seconds": s.BApplySeconds,
		"ttl_seconds": s.TTLSeconds}
	out, _ := json.Marshal(m)

	return out
}

var specB240 = Schedule{AApplySeconds: 180, BApplySeconds: 240, TTLSeconds: 240}

func TestQ01CSpecScheduleDefaultIsDC1(t *testing.T) {
	rec := testRecord(t)
	if _, err := ParseTolerances(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTolerancesFor(rec, DC1Schedule); err != nil {
		t.Fatal(err)
	}
	if err := DC1Schedule.ValidateSpec(SignedV3.Timing); err != nil {
		t.Errorf("the DC-1 schedule is not a valid spec schedule: %v", err)
	}
	// non-retroactivity: without a spec, a record carrying another schedule is refused
	if _, err := ParseTolerances(recordWithSchedule(t, specB240)); err == nil {
		t.Error("a non-DC-1 schedule was accepted against the DC-1 spec")
	}
}

func TestQ01CSpecScheduleFromSpec(t *testing.T) {
	if _, err := ParseTolerancesFor(recordWithSchedule(t, specB240), specB240); err != nil {
		t.Fatalf("record carrying the spec schedule refused: %v", err)
	}
	if _, err := ParseTolerancesFor(testRecord(t), specB240); err == nil {
		t.Error("the DC-1 record was accepted for another spec schedule")
	}
	for name, s := range map[string]Schedule{
		"B not after A":               {AApplySeconds: 180, BApplySeconds: 180, TTLSeconds: 240},
		"B after A ended":             {AApplySeconds: 180, BApplySeconds: 420, TTLSeconds: 240},
		"no baseline + pre-injection": {AApplySeconds: 100, BApplySeconds: 200, TTLSeconds: 240},
		"A-only below minimum effect": {AApplySeconds: 180, BApplySeconds: 190, TTLSeconds: 240},
		"zero TTL":                    {AApplySeconds: 180, BApplySeconds: 200, TTLSeconds: 0},
	} {
		if err := s.ValidateSpec(SignedV3.Timing); err == nil {
			t.Errorf("%s: %+v accepted", name, s)
		}
		if _, err := ParseTolerancesFor(recordWithSchedule(t, s), s); err == nil {
			t.Errorf("%s: record accepted", name)
		}
	}
}

func TestQ01CEvaluateJudgesTheSpecSchedule(t *testing.T) {
	f := newFixture(t)
	dir := f.build()
	in := f.inputs(dir)
	rec := recordWithSchedule(t, specB240)
	in.TolerancesRecord, in.TolerancesSHA256 = rec, shaHex(rec)
	// without the spec the record is refused as DC-1's
	want(t, Evaluate(in), OutcomeInconclusive, "Q01C-TOL", StatusMissing)
	s := specB240
	in.Schedule = &s
	v := Evaluate(in)
	want(t, v, OutcomePass, "Q01C-TOL", StatusPass)
	want(t, v, OutcomePass, "Q01C-APPLY-B", StatusPass)
	// the spec's instants are lower bounds: a spec B at 360 s rejects the fixture's B applied at 300 s
	late := Schedule{AApplySeconds: 180, BApplySeconds: 360, TTLSeconds: 240}
	rec = recordWithSchedule(t, late)
	in.TolerancesRecord, in.TolerancesSHA256, in.Schedule = rec, shaHex(rec), &late
	want(t, Evaluate(in), OutcomeReject, "Q01C-APPLY-B", StatusFail)
}
