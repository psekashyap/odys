package production

import "sort"

// PilotTargetOrder returns targets (a copy) in exactly the order DerivePilot
// selects a CONTROLLED_FAULT slot's target from (selectSlot: ascending
// selector target key of the authority's keys at sequence; the slot's
// target is element 0). It is read-only and adds no rule (FACTORY-V2 smoke
// planning: cmd/factory-target).
func (a PilotAuthority) PilotTargetOrder(r Runtime, sequence int64, family string, targets []TargetFact) []TargetFact {
	k := a.keys()
	out := append([]TargetFact(nil), targets...)
	sort.Slice(out, func(x, y int) bool {
		return k.targetKey(r.GeneratorSHA, sequence, family, out[x].Service, out[x].Slot) <
			k.targetKey(r.GeneratorSHA, sequence, family, out[y].Service, out[y].Slot)
	})

	return out
}

// PilotCandidateKeys are the pilot selector's candidate identities (the
// candidate ID, episode ID and draw key DerivePilot records) for one
// candidate at sequence. Read-only (cmd/factory-target).
func (a PilotAuthority) PilotCandidateKeys(r Runtime, sequence int64, regime string, seed int64, profile string) (candidateID, episodeID, drawKey string) {
	return a.keys().candidateKeys(r.GeneratorSHA, sequence, regime, seed, profile)
}
