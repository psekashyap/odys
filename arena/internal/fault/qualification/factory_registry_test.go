package qualification

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// TestFactoryEpisodeRegistryNeedsNoReceiptAndPromotesNothing: every F1-F6
// actuator is FACTORY-selectable at CONTRACT_VERIFIED with no receipt store;
// every provider actuator is selectable at IMPLEMENTED_UNVERIFIED; nothing is
// reported QUALIFIED.
func TestFactoryEpisodeRegistryNeedsNoReceiptAndPromotesNothing(t *testing.T) {
	reg, err := NewFactoryEpisodeRegistry(actuator.Env{})
	if err != nil {
		t.Fatal(err)
	}
	if ids := reg.QualifiedIDs(); len(ids) != 0 {
		t.Fatalf("QualifiedIDs %v: FACTORY must not claim qualification", ids)
	}
	for _, r := range actuator.Registrations() {
		id := r.Descriptor().ID
		res, err := reg.SelectForEpisode(id)
		if err != nil || res.Gate() != fault.GateFactoryEpisode || res.Descriptor().Qualification != fault.ContractVerified {
			t.Fatalf("%s: %v gate %s state %s", id, err, res.Gate(), res.Descriptor().Qualification)
		}
	}
	for _, r := range actuator.UnverifiedRegistrations() {
		res, err := reg.SelectForEpisode(r.Descriptor().ID)
		if err != nil || res.Gate() != fault.GateFactoryEpisode || res.Descriptor().Qualification != fault.ImplementedUnverified {
			t.Fatalf("%s: %v gate %s state %s", r.Descriptor().ID, err, res.Gate(), res.Descriptor().Qualification)
		}
	}
}

// TestEpisodeRegistryStillNeedsReceipts: the QUALIFY / Gate-B registry built
// from an empty receipt store admits nothing (unchanged).
func TestEpisodeRegistryStillNeedsReceipts(t *testing.T) {
	reg, err := episodeRegistry(Loaded{Qualified: map[string]Receipt{}}, actuator.Env{})
	if err != nil {
		t.Fatal(err)
	}
	if reg.EpisodeGate() != fault.GateEpisodePlan {
		t.Fatalf("gate %s", reg.EpisodeGate())
	}
	for _, r := range actuator.Registrations() {
		if _, err := reg.SelectForEpisode(r.Descriptor().ID); err == nil {
			t.Fatalf("%s selected without a receipt", r.Descriptor().ID)
		}
	}
}
