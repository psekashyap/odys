package production

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/compound"
)

// V2 D2: IsCompound recognises a revision-5 independent compound (and
// CompoundSpec gives its generic form); the DC-1-specific callers ask
// IsDependentCompound.

func TestV2D2CompoundRecognition(t *testing.T) {
	r4, err := DecodePilot(rev4Raw(t, nil), EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	r5, err := DecodePilot(rev5Raw(t, "POD_CRASH_RESTART", podCrashMap(t), nil), EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	a4, a5 := r4.Authority, r5.Authority
	if !a4.IsCompound() || !a4.IsDependentCompound() || !a4.IsAnyCompound() {
		t.Errorf("revision 4: IsCompound %t dependent %t any %t", a4.IsCompound(), a4.IsDependentCompound(), a4.IsAnyCompound())
	}
	if !a5.IsCompound() || a5.IsDependentCompound() || !a5.IsAnyCompound() || !a5.IsIndependentCompound() {
		t.Errorf("revision 5: IsCompound %t dependent %t any %t", a5.IsCompound(), a5.IsDependentCompound(), a5.IsAnyCompound())
	}
	s4, ok := a4.CompoundSpec()
	if !ok || s4.Code != CompoundCode || s4.Relationship != CompoundRelationship || len(s4.Members) != 2 ||
		s4.Members[0].ActuatorID != CompoundActuatorA || s4.Members[1].ActuatorID != CompoundActuatorB {
		t.Fatalf("revision-4 spec %+v", s4)
	}
	sch, ok := s4.Q01CSchedule()
	if !ok || sch != compound.DC1Schedule {
		t.Errorf("DC-1 spec schedule %+v, q01c pins %+v", sch, compound.DC1Schedule)
	}
	if err := sch.ValidateSpec(compound.SignedV3.Timing); err != nil {
		t.Error(err)
	}
	s5, ok := a5.CompoundSpec()
	if !ok || s5.Code != ICCode || s5.Relationship != ICRelationship || s5.OnsetShiftMaxS != ICOnsetShiftMaxS || len(s5.Members) != 2 ||
		s5.Members[0].ApplyS != ICSchedule().AApplyS || s5.Members[1].ApplyS != ICSchedule().BApplyS || s5.Members[1].FaultFamily != "POD_CRASH_RESTART" {
		t.Fatalf("revision-5 spec %+v", s5)
	}
	if _, ok := s5.Q01CSchedule(); ok {
		t.Error("an independent compound has no q01c (causal_chain) schedule")
	}
	r3, err := DecodePilot(rev3Raw(t, "c13-r3", 3, 64, nil), EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r3.Authority.CompoundSpec(); ok || r3.Authority.IsAnyCompound() || r3.Authority.IsCompound() || r3.Authority.IsDependentCompound() {
		t.Error("a revision-3 authority is not a compound")
	}
}
