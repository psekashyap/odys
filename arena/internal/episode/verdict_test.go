package episode

import (
	"fmt"
	"reflect"
	"testing"
)

const (
	xR = ExpectedRequired
	xP = ExpectedPermitted

	aA = ActuationApplied
	aN = ActuationNotApplied
	aU = ActuationUnverifiable

	eO = EffectObserved
	eN = EffectNotObserved
	eU = EffectUnverifiable

	rR = RecoveryRecovered
	rN = RecoveryNotObserved
	rU = RecoveryUnverifiable

	vV = Valid
	vI = Invalid
)

type verdictRow struct {
	exp      ExpectedEffect
	act      ActuationStatus
	eff      EffectStatus
	rec      RecoveryOutcome
	want     Validity
	reasons  []ReasonCode
	findings []FindingKind
}

var (
	cNA  = ReasonActuationNotApplied
	cAU  = ReasonActuationUnverifiable
	cCO  = ReasonContradictoryOutcome
	cREQ = ReasonRequiredEffectNotObserved
	cEU  = ReasonEffectUnverifiable
	cRU  = ReasonRecoveryUnverifiable

	fIso = FindingIsolatedFault
	fRNO = FindingRecoveryNotObserved
)

func rs(codes ...ReasonCode) []ReasonCode { return codes }

func fs(kinds ...FindingKind) []FindingKind { return kinds }

// verdictTable enumerates every combination of recorded outcome values
// (2 expected x 3 actuation x 3 effect x 3 recovery = 54) with its literal
// expected verdict. It is written out by hand, not generated from the rules.
var verdictTable = []verdictRow{
	// APPLIED + REQUIRED
	{xR, aA, eO, rR, vV, nil, nil},
	{xR, aA, eO, rN, vV, nil, fs(fRNO)},
	{xR, aA, eO, rU, vI, rs(cRU), nil},
	{xR, aA, eN, rR, vI, rs(cREQ), nil},
	{xR, aA, eN, rN, vI, rs(cREQ), fs(fRNO)},
	{xR, aA, eN, rU, vI, rs(cREQ, cRU), nil},
	{xR, aA, eU, rR, vI, rs(cEU), nil},
	{xR, aA, eU, rN, vI, rs(cEU), fs(fRNO)},
	{xR, aA, eU, rU, vI, rs(cEU, cRU), nil},

	// APPLIED + PERMITTED
	{xP, aA, eO, rR, vV, nil, nil},
	{xP, aA, eO, rN, vV, nil, fs(fRNO)},
	{xP, aA, eO, rU, vI, rs(cRU), nil},
	{xP, aA, eN, rR, vV, nil, fs(fIso)},
	{xP, aA, eN, rN, vV, nil, fs(fIso, fRNO)},
	{xP, aA, eN, rU, vI, rs(cRU), fs(fIso)},
	{xP, aA, eU, rR, vI, rs(cEU), nil},
	{xP, aA, eU, rN, vI, rs(cEU), fs(fRNO)},
	{xP, aA, eU, rU, vI, rs(cEU, cRU), nil},

	// NOT_APPLIED + REQUIRED (effect OBSERVED is impossible: contradictory)
	{xR, aN, eO, rR, vI, rs(cNA, cCO), nil},
	{xR, aN, eO, rN, vI, rs(cNA, cCO), nil},
	{xR, aN, eO, rU, vI, rs(cNA, cCO), nil},
	{xR, aN, eN, rR, vI, rs(cNA), nil},
	{xR, aN, eN, rN, vI, rs(cNA), nil},
	{xR, aN, eN, rU, vI, rs(cNA), nil},
	{xR, aN, eU, rR, vI, rs(cNA), nil},
	{xR, aN, eU, rN, vI, rs(cNA), nil},
	{xR, aN, eU, rU, vI, rs(cNA), nil},

	// NOT_APPLIED + PERMITTED
	{xP, aN, eO, rR, vI, rs(cNA, cCO), nil},
	{xP, aN, eO, rN, vI, rs(cNA, cCO), nil},
	{xP, aN, eO, rU, vI, rs(cNA, cCO), nil},
	{xP, aN, eN, rR, vI, rs(cNA), nil},
	{xP, aN, eN, rN, vI, rs(cNA), nil},
	{xP, aN, eN, rU, vI, rs(cNA), nil},
	{xP, aN, eU, rR, vI, rs(cNA), nil},
	{xP, aN, eU, rN, vI, rs(cNA), nil},
	{xP, aN, eU, rU, vI, rs(cNA), nil},

	// UNVERIFIABLE actuation + REQUIRED
	{xR, aU, eO, rR, vI, rs(cAU), nil},
	{xR, aU, eO, rN, vI, rs(cAU), nil},
	{xR, aU, eO, rU, vI, rs(cAU), nil},
	{xR, aU, eN, rR, vI, rs(cAU), nil},
	{xR, aU, eN, rN, vI, rs(cAU), nil},
	{xR, aU, eN, rU, vI, rs(cAU), nil},
	{xR, aU, eU, rR, vI, rs(cAU), nil},
	{xR, aU, eU, rN, vI, rs(cAU), nil},
	{xR, aU, eU, rU, vI, rs(cAU), nil},

	// UNVERIFIABLE actuation + PERMITTED
	{xP, aU, eO, rR, vI, rs(cAU), nil},
	{xP, aU, eO, rN, vI, rs(cAU), nil},
	{xP, aU, eO, rU, vI, rs(cAU), nil},
	{xP, aU, eN, rR, vI, rs(cAU), nil},
	{xP, aU, eN, rN, vI, rs(cAU), nil},
	{xP, aU, eN, rU, vI, rs(cAU), nil},
	{xP, aU, eU, rR, vI, rs(cAU), nil},
	{xP, aU, eU, rN, vI, rs(cAU), nil},
	{xP, aU, eU, rU, vI, rs(cAU), nil},
}

func (r verdictRow) outcome(id string) FaultOutcome {
	return FaultOutcome{
		FaultID:   id,
		Expected:  r.exp,
		Actuation: r.act,
		Effect:    r.eff,
		Recovery:  r.rec,
	}
}

func (r verdictRow) name() string {
	return fmt.Sprintf("%s/%s/%s/%s", r.exp, r.act, r.eff, r.rec)
}

func reasonCodes(v Verdict) []ReasonCode {
	var out []ReasonCode

	for _, r := range v.Reasons {
		out = append(out, r.Code)
	}

	return out
}

func findingKinds(v Verdict) []FindingKind {
	var out []FindingKind

	for _, f := range v.Findings {
		out = append(out, f.Kind)
	}

	return out
}

func TestVerdictTableCoversEveryRecordedCombinationExactlyOnce(
	t *testing.T,
) {
	seen := map[string]int{}

	for _, row := range verdictTable {
		seen[row.name()]++
	}

	count := 0

	for _, x := range []ExpectedEffect{xR, xP} {
		for _, a := range []ActuationStatus{aA, aN, aU} {
			for _, e := range []EffectStatus{eO, eN, eU} {
				for _, r := range []RecoveryOutcome{rR, rN, rU} {
					count++

					name := verdictRow{exp: x, act: a, eff: e, rec: r}.name()

					if seen[name] != 1 {
						t.Errorf("combination %s appears %d times want 1", name, seen[name])
					}
				}
			}
		}
	}

	if count != 54 || len(verdictTable) != 54 {
		t.Fatalf("combinations=%d rows=%d want 54", count, len(verdictTable))
	}
}

func TestDeriveVerdictExhaustiveRecordedCombinations(
	t *testing.T,
) {
	for _, row := range verdictTable {
		row := row

		t.Run(row.name(), func(t *testing.T) {
			got := DeriveVerdict([]FaultOutcome{row.outcome("f1")})

			if got.Validity != row.want {
				t.Fatalf("validity=%s want %s (reasons=%v)", got.Validity, row.want, got.Reasons)
			}

			if !reflect.DeepEqual(reasonCodes(got), row.reasons) {
				t.Fatalf("reasons=%v want %v", reasonCodes(got), row.reasons)
			}

			if !reflect.DeepEqual(findingKinds(got), row.findings) {
				t.Fatalf("findings=%v want %v", findingKinds(got), row.findings)
			}

			for _, r := range got.Reasons {
				if r.FaultID != "f1" {
					t.Fatalf("reason %v not attributed to f1", r)
				}
			}

			for _, f := range got.Findings {
				if f.FaultID != "f1" {
					t.Fatalf("finding %v not attributed to f1", f)
				}
			}
		})
	}
}

// The named semantic rules from the frozen contract, asserted directly.
func TestDeriveVerdictFrozenSemantics(
	t *testing.T,
) {
	cases := []struct {
		name    string
		outcome FaultOutcome
		want    Validity
		finding FindingKind
		reason  ReasonCode
	}{
		{
			name:    "applied not observed required is invalid",
			outcome: FaultOutcome{"f", xR, aA, eN, rR},
			want:    vI,
			reason:  cREQ,
		},
		{
			name:    "applied not observed permitted is valid isolated fault",
			outcome: FaultOutcome{"f", xP, aA, eN, rR},
			want:    vV,
			finding: fIso,
		},
		{
			name:    "recovery not observed is a valid finding",
			outcome: FaultOutcome{"f", xR, aA, eO, rN},
			want:    vV,
			finding: fRNO,
		},
		{
			name:    "recovery unverifiable is invalid",
			outcome: FaultOutcome{"f", xR, aA, eO, rU},
			want:    vI,
			reason:  cRU,
		},
	}

	for _, tc := range cases {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			got := DeriveVerdict([]FaultOutcome{tc.outcome})

			if got.Validity != tc.want {
				t.Fatalf("validity=%s want %s", got.Validity, tc.want)
			}

			if tc.finding != "" && !reflect.DeepEqual(findingKinds(got), []FindingKind{tc.finding}) {
				t.Fatalf("findings=%v want [%s]", findingKinds(got), tc.finding)
			}

			if tc.reason != "" && !reflect.DeepEqual(reasonCodes(got), []ReasonCode{tc.reason}) {
				t.Fatalf("reasons=%v want [%s]", reasonCodes(got), tc.reason)
			}
		})
	}
}

// Impossible and malformed combinations: not-recorded and out-of-domain
// values in every position. Every one must fail closed.
func TestDeriveVerdictImpossibleAndMalformedCombinationsFailClosed(
	t *testing.T,
) {
	cases := []struct {
		name    string
		outcome FaultOutcome
		reasons []ReasonCode
	}{
		{"not applied yet effect observed", FaultOutcome{"f", xR, aN, eO, rR}, rs(cNA, cCO)},
		{"applied effect not recorded", FaultOutcome{"f", xR, aA, "", rR}, rs(ReasonEffectNotRecorded)},
		{"applied recovery not recorded", FaultOutcome{"f", xR, aA, eO, ""}, rs(ReasonRecoveryNotRecorded)},
		{"applied nothing recorded", FaultOutcome{"f", xR, aA, "", ""}, rs(ReasonEffectNotRecorded, ReasonRecoveryNotRecorded)},
		{"actuation not recorded", FaultOutcome{"f", xR, "", eO, rR}, rs(ReasonUnknownActuationStatus)},
		{"expected not recorded", FaultOutcome{"f", "", aA, eO, rR}, rs(ReasonUnknownExpectedEffect)},
		{"expected not recorded effect not observed", FaultOutcome{"f", "", aA, eN, rR}, rs(ReasonUnknownExpectedEffect)},
		{"unknown actuation", FaultOutcome{"f", xR, "PARTIAL", eO, rR}, rs(ReasonUnknownActuationStatus)},
		{"unknown effect", FaultOutcome{"f", xR, aA, "MAYBE", rR}, rs(ReasonUnknownEffectStatus)},
		{"unknown recovery", FaultOutcome{"f", xR, aA, eO, "SORT_OF"}, rs(ReasonUnknownRecoveryOutcome)},
		{"unknown expected", FaultOutcome{"f", "OPTIONAL", aA, eO, rR}, rs(ReasonUnknownExpectedEffect)},
		{"not applied with unknown effect", FaultOutcome{"f", xR, aN, "MAYBE", ""}, rs(ReasonUnknownEffectStatus, cNA)},
		{"actuation failed before active", FaultOutcome{"f", xR, aN, "", ""}, rs(cNA)},
		{"recovery failed after applied", FaultOutcome{"f", xP, aA, eO, rU}, rs(cRU)},
		{"missing fault id", FaultOutcome{"", xR, aA, eO, rR}, rs(ReasonMissingFaultID)},
	}

	for _, tc := range cases {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			got := DeriveVerdict([]FaultOutcome{tc.outcome})

			if got.Validity != vI {
				t.Fatalf("validity=%s want INVALID", got.Validity)
			}

			if !reflect.DeepEqual(reasonCodes(got), tc.reasons) {
				t.Fatalf("reasons=%v want %v", reasonCodes(got), tc.reasons)
			}
		})
	}
}

// Sweeps the extended domain (not-recorded and out-of-domain values in every
// position): only combinations present in verdictTable with VALID may ever
// be VALID.
func TestDeriveVerdictExtendedDomainOnlyTableRowsCanBeValid(
	t *testing.T,
) {
	valid := map[string]bool{}

	for _, row := range verdictTable {
		if row.want == vV {
			valid[row.name()] = true
		}
	}

	checked := 0

	for _, x := range []ExpectedEffect{"", xR, xP, "BOGUS"} {
		for _, a := range []ActuationStatus{"", aA, aN, aU, "BOGUS"} {
			for _, e := range []EffectStatus{"", eO, eN, eU, "BOGUS"} {
				for _, r := range []RecoveryOutcome{"", rR, rN, rU, "BOGUS"} {
					checked++

					row := verdictRow{exp: x, act: a, eff: e, rec: r}
					got := DeriveVerdict([]FaultOutcome{row.outcome("f")})

					if (got.Validity == vV) != valid[row.name()] {
						t.Errorf("%s validity=%s tableValid=%v", row.name(), got.Validity, valid[row.name()])
					}

					if got.Validity == vI && len(got.Reasons) == 0 {
						t.Errorf("%s INVALID without reason", row.name())
					}

					if got.Validity != vV && got.Validity != vI {
						t.Errorf("%s unknown validity %q", row.name(), got.Validity)
					}
				}
			}
		}
	}

	if checked != 4*5*5*5 {
		t.Fatalf("checked=%d", checked)
	}
}

func TestDeriveVerdictAggregation(
	t *testing.T,
) {
	t.Run("healthy empty set is valid", func(t *testing.T) {
		got := DeriveVerdict(nil)

		if got.Validity != vV || len(got.Findings) != 0 || len(got.Reasons) != 0 {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("one invalid fault invalidates compound episode", func(t *testing.T) {
		got := DeriveVerdict([]FaultOutcome{
			{"a", xR, aA, eO, rR},
			{"b", xP, aA, eN, rN},
			{"c", xR, aA, eO, rU},
		})

		if got.Validity != vI {
			t.Fatalf("validity=%s", got.Validity)
		}

		wantFindings := []Finding{{"b", fIso}, {"b", fRNO}}
		if !reflect.DeepEqual(got.Findings, wantFindings) {
			t.Fatalf("findings=%v want %v", got.Findings, wantFindings)
		}

		wantReasons := []InvalidReason{{"c", cRU}}
		if !reflect.DeepEqual(got.Reasons, wantReasons) {
			t.Fatalf("reasons=%v want %v", got.Reasons, wantReasons)
		}
	})

	t.Run("findings alone keep compound episode valid", func(t *testing.T) {
		got := DeriveVerdict([]FaultOutcome{
			{"a", xP, aA, eN, rR},
			{"b", xR, aA, eO, rN},
		})

		if got.Validity != vV || len(got.Findings) != 2 {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("duplicate fault id is invalid", func(t *testing.T) {
		got := DeriveVerdict([]FaultOutcome{
			{"a", xR, aA, eO, rR},
			{"a", xR, aA, eO, rR},
		})

		if got.Validity != vI || !reflect.DeepEqual(reasonCodes(got), rs(ReasonDuplicateFaultID)) {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestDeriveVerdictIsPure(
	t *testing.T,
) {
	input := []FaultOutcome{
		{"a", xP, aA, eN, rN},
		{"b", xR, aN, eO, rR},
	}

	snapshot := append([]FaultOutcome(nil), input...)

	first := DeriveVerdict(input)

	for i := 0; i < 100; i++ {
		if got := DeriveVerdict(input); !reflect.DeepEqual(got, first) {
			t.Fatalf("call %d diverged: %+v vs %+v", i, got, first)
		}
	}

	if !reflect.DeepEqual(input, snapshot) {
		t.Fatalf("input mutated: %+v", input)
	}
}

func TestOutcomeEnumerations(
	t *testing.T,
) {
	cases := []struct {
		name  string
		valid []bool
	}{
		{"actuation", []bool{aA.Valid(), aN.Valid(), aU.Valid(), !ActuationStatus("").Valid(), !ActuationStatus("x").Valid()}},
		{"effect", []bool{eO.Valid(), eN.Valid(), eU.Valid(), !EffectStatus("").Valid(), !EffectStatus("x").Valid()}},
		{"expected", []bool{xR.Valid(), xP.Valid(), !ExpectedEffect("").Valid(), !ExpectedEffect("x").Valid()}},
		{"recovery", []bool{rR.Valid(), rN.Valid(), rU.Valid(), !RecoveryOutcome("").Valid(), !RecoveryOutcome("x").Valid()}},
		{"cleanup", []bool{CleanupClean.Valid(), CleanupFailed.Valid(), !CleanupOutcome("").Valid(), !CleanupOutcome("x").Valid()}},
	}

	for _, tc := range cases {
		for i, ok := range tc.valid {
			if !ok {
				t.Errorf("%s check %d failed", tc.name, i)
			}
		}
	}

	wire := [][2]string{
		{string(aA), "APPLIED"},
		{string(aN), "NOT_APPLIED"},
		{string(aU), "UNVERIFIABLE"},
		{string(eO), "OBSERVED"},
		{string(eN), "NOT_OBSERVED"},
		{string(eU), "UNVERIFIABLE"},
		{string(xR), "REQUIRED"},
		{string(xP), "PERMITTED"},
		{string(rR), "RECOVERED"},
		{string(rN), "RECOVERY_NOT_OBSERVED"},
		{string(rU), "RECOVERY_UNVERIFIABLE"},
		{string(CleanupClean), "CLEAN"},
		{string(CleanupFailed), "FAILED_CLEANUP"},
	}

	for _, pair := range wire {
		if pair[0] != pair[1] {
			t.Errorf("wire value %q want %q", pair[0], pair[1])
		}
	}
}
