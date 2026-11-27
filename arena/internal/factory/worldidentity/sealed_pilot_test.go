package worldidentity

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// The proposed sealed pilot schedule (derived after pre-registration
// 2510e650, authority 6407685c, generator f4e189d8) and its identities.
const (
	sealedPilotSchedule   = "testdata/pilot/PILOT-SCHEDULE-850a7926.json"
	sealedPilotScheduleSH = "72eaa9afb5ace385de6f71c6e947e142caf44a2a837e42cbde1499246ae4dde6"
	sealedPilotIdentities = "testdata/pilot/PILOT-IDENTITIES-50194f64.json"
)

// TestSealedPilotScheduleReproduces checks the Phase-1 sealed pilot schedule
// (authority 6407685c) against authority revision 2 (which only moved the
// numeric time budget into an unset slot_budget): the old seal is refused
// as bound to a superseded authority, and re-deriving under revision 2 for
// the same generator selects exactly the same seeds, worlds, fingerprints
// and targets. This is a selection-invariance proof, not a new seal.
func TestSealedPilotScheduleReproduces(t *testing.T) {
	s := mustPilot(t)
	raw, err := os.ReadFile(sealedPilotSchedule)
	if err != nil {
		t.Fatal(err)
	}
	old, err := production.DecodePilotSchedule(raw, sealedPilotScheduleSH, s.Authority)
	if err != nil {
		t.Fatal(err)
	}
	if old.AuthoritySHA256 == s.SHA256 || len(s.Authority.Supersedes) == 0 || s.Authority.Supersedes[0] != old.AuthoritySHA256 {
		t.Fatalf("sealed schedule authority %s; revision 2 must supersede it (supersedes %v)", old.AuthoritySHA256, s.Authority.Supersedes)
	}
	rt := old.Runtime
	again, err := production.DerivePilot(production.PilotDeriveInput{Sealed: s, Runtime: rt, Epoch: 1,
		Judge: production.WorldJudge{Authority: s.Authority.JudgeAuthority(), Runtime: rt}})
	if err != nil {
		t.Fatal(err)
	}
	idRaw, err := os.ReadFile(sealedPilotIdentities)
	if err != nil {
		t.Fatal(err)
	}
	var ids []Identity
	if err := json.Unmarshal(idRaw, &ids); err != nil || len(ids) != 6 {
		t.Fatalf("identities: %v (%d)", err, len(ids))
	}
	for i, sl := range old.Slots {
		n := again.Slots[i]
		if n.Seed != sl.Seed || n.WorldBundleSHA256 != sl.WorldBundleSHA256 || n.EpisodeID != sl.EpisodeID || n.DrawKey != sl.DrawKey ||
			n.Fingerprint.ExactTopologyFingerprint != sl.Fingerprint.ExactTopologyFingerprint || (sl.Fault == nil) != (n.Fault == nil) ||
			(sl.Fault != nil && (n.Fault.TargetService != sl.Fault.TargetService || n.Fault.TargetSlot != sl.Fault.TargetSlot)) {
			t.Fatalf("%s: revision 2 selects differently", sl.ProductionID)
		}
		if ids[i].Seed != sl.Seed || ids[i].WorldBundleSHA256 != sl.WorldBundleSHA256 || ids[i].GroupKey != production.PilotGroupKey(n) {
			t.Fatalf("%s identity does not match the sealed slot", sl.ProductionID)
		}
		id, err := Compute(s, Input{AuthoritySHA256: s.SHA256, GeneratorSHA: rt.GeneratorSHA, Epoch: 1, Slot: sl.SlotIndex, Seed: sl.Seed})
		if err != nil || id.WorldBundleSHA256 != ids[i].WorldBundleSHA256 || id.ExactTopologyFingerprint != ids[i].ExactTopologyFingerprint ||
			id.WeisfeilerLehmanSHA256 != ids[i].WeisfeilerLehmanSHA256 || id.EpisodeID != ids[i].EpisodeID {
			t.Fatalf("%s identity under revision 2: %v", sl.ProductionID, err)
		}
	}
}
