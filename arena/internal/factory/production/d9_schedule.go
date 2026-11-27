package production

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
)

// Pilot schedule identity and status. A pilot schedule seals worlds, seeds
// and fault targets; fault parameters are bound per slot by a fresh,
// world-bound Gate-A (E2) and are therefore never sealed in the schedule.
const (
	PilotScheduleSchema = "arena.factory.production-epoch-schedule.d9.v1"
	StatusPilotSealed   = "SEALED_WORLDS_TARGETS_PARAMS_BY_PER_SLOT_GATE_A"
)

// PilotEligibilityDerivation is the pilot selection rule, recorded verbatim
// in every pilot schedule (and pre-registered before any candidate exists).
var PilotEligibilityDerivation = []string{
	"template(e): the fixed slot list of the sealed pilot authority (epoch.slots); only epoch 1 exists (max_epochs 1); sequence = (e-1)*size + slot + 1",
	"seed(e, slot, c) = seed_domain.start + uint64(sha256(\"" + PilotSelectorVersion + "|seed|<campaign>|<generator_sha>|e<e>|s<slot>|c<c>\")[0:8]) mod seed_domain.size, for c = 0,1,2,... skipping excluded seeds, seeds in any forbidden range and repeats, until seeds_per_slot distinct seeds (at most 8*seeds_per_slot counters)",
	"draw_key = sha256(\"" + PilotSelectorVersion + "|draw|<campaign>|<generator_sha>|p<P>|<regime>|<seed>|<profile>\"); candidates are judged lazily in ascending draw-key order",
	"judge: factory.QualifyWorld (unchanged five-regime rule) + the profile ELIGIBLE and capacity-admitted + liveworld.EpisodeSpec.StaticAdmission at the cohort's declared capacity + the deployed world's topology fingerprint (production.WorldJudge, unchanged)",
	"novelty against the sealed extended base corpus (pre-v4 reference set = Day 6, Factory-v4 historical, G1-G36, D7 E0001 24 scheduled worlds, Day 8 4 package worlds) and every earlier pilot selection: SEED_ALREADY_SELECTED, WORLD_BUNDLE_DUPLICATE, EXACT_DUPLICATE, NORMALIZED_DUPLICATE, WL_DUPLICATE (same Weisfeiler-Lehman hash), NEAR_DUPLICATE (factory.TopologySimilarity >= 0.98), else NOVEL; first matching rule in that order names the verdict",
	"CONTROLLED_FAULT: the family's static target rule evaluated at its most severe predeclared ladder rung (expected target rate >= 1 req/s; latency + worst healthy call latency below every in-world caller timeout); target = smallest sha256(\"" + PilotSelectorVersion + "|target|<campaign>|<generator_sha>|p<P>|<family>|<service>|<slot>\")",
	"the first candidate in draw order that is ELIGIBLE, NOVEL and (fault slots) has an eligible target is selected; none: the slot is EMPTY and stays EMPTY (no re-draw, no substitute world)",
	"episode_id = \"ep-\" + sha256(\"" + PilotSelectorVersion + "|episode|<campaign>|<generator_sha>|p<P>|<regime>|<seed>|<profile>\")[0:20 hex]; no identity carries episode mode or fault family",
	"inputs: sealed pilot authority, runtime (generator_sha), epoch index; no ledger, outcome, TRAINABLE/NOT_TRAINABLE, DQ, model, anomaly, detection, Gate-A or fault-effect result is read",
	"fault parameters: none sealed here; each fault slot's parameter is bound by its own fresh world-bound Gate-A receipt before EPISODE_START (A2 slotgatea); a NOT_QUALIFIED Gate-A closes the slot GATE_A_NOT_QUALIFIED, consumed, no retry, no substitute world",
}

// PilotCaseEligibilityDerivation is the revision-3 (case-partitioned)
// selection rule: the revision-2 rule under PilotCaseSelectorVersion, with
// the seed rule carrying the case and drawing from the case's sub-domain.
var PilotCaseEligibilityDerivation = pilotCaseDerivation()

func pilotCaseDerivation() []string {
	out := make([]string, len(PilotEligibilityDerivation))
	for i, l := range PilotEligibilityDerivation {
		out[i] = strings.ReplaceAll(l, PilotSelectorVersion, PilotCaseSelectorVersion)
	}
	out[1] = "seed(e, slot, c) = sub.start + uint64(sha256(\"" + PilotCaseSelectorVersion + "|seed|<campaign>|<generator_sha>|e<e>|s<slot>|c<c>|k<case_index>/<case_count>|<case_id>\")[0:8]) mod sub.size, " +
		"where q = seed_domain.size / case_count and sub = [seed_domain.start + case_index*q, seed_domain.start + (case_index+1)*q) is the case's disjoint sub-domain (case_partition of the sealed authority); " +
		"for c = 0,1,2,... skipping excluded seeds, seeds in any forbidden range and repeats, until seeds_per_slot distinct seeds (at most 8*seeds_per_slot counters)"

	return out
}

// EligibilityDerivation is the selection rule a schedule derived under this
// authority records (PilotEligibilityDerivation for revision 2).
func (a PilotAuthority) EligibilityDerivation() []string {
	if a.IsDependentCompound() {
		return append(append([]string(nil), PilotCaseEligibilityDerivation...), CompoundEligibilityDerivation...)
	}
	if a.IsIndependentCompound() {
		return append(append([]string(nil), PilotCaseEligibilityDerivation...), ICEligibilityDerivation...)
	}
	if a.Selector() == PilotCaseSelectorVersion {
		return append([]string(nil), PilotCaseEligibilityDerivation...)
	}

	return append([]string(nil), PilotEligibilityDerivation...)
}

// PilotSequenceOf is the pilot production sequence of an epoch slot.
func (a PilotAuthority) PilotSequenceOf(epoch int64, slot int) int64 {
	return (epoch-1)*int64(a.Epoch.Size) + int64(slot) + 1
}

// Template returns the pilot epoch's fixed slots.
func (a PilotAuthority) Template(epoch int64) ([]TemplateSlot, error) {
	if epoch < 1 || epoch > int64(a.Epoch.MaxEpochs) {
		return nil, fmt.Errorf("%w: pilot epoch %d (max %d)", ErrInvalidSelection, epoch, a.Epoch.MaxEpochs)
	}
	out := make([]TemplateSlot, 0, len(a.Epoch.Slots))
	for _, s := range a.Epoch.Slots {
		out = append(out, TemplateSlot{SlotIndex: s.SlotIndex, Sequence: a.PilotSequenceOf(epoch, s.SlotIndex), EpisodeMode: s.EpisodeMode,
			Regime: s.Regime, LoadProfile: s.LoadProfile, FaultFamily: s.FaultFamily, CompoundFamily: s.CompoundFamily})
	}

	return out, nil
}

// PilotSeedAt is the c-th derived seed of a pilot epoch slot.
func PilotSeedAt(a PilotAuthority, r Runtime, epoch int64, slot, c int) int64 {
	return a.keys().seedAt(r.GeneratorSHA, epoch, slot, c)
}

// PilotCandidateKeys are a pilot candidate's identities.
func PilotCandidateKeys(a PilotAuthority, r Runtime, sequence int64, regime string, seed int64, profile string) (candidateID, episodeID, drawKey string) {
	return a.keys().candidateKeys(r.GeneratorSHA, sequence, regime, seed, profile)
}

// PilotDeriveInput is everything a pilot schedule is a function of.
type PilotDeriveInput struct {
	Sealed  PilotSealed
	Runtime Runtime
	Epoch   int64
	Judge   Judge
}

// DerivePilot derives the sealed pilot epoch schedule. It reads nothing but
// its input.
func DerivePilot(in PilotDeriveInput) (Schedule, error) {
	bad := func(format string, args ...any) (Schedule, error) {
		return Schedule{}, fmt.Errorf("%w: %s", ErrInvalidSelection, fmt.Sprintf(format, args...))
	}
	a := in.Sealed.Authority
	if err := a.Validate(); err != nil {
		return Schedule{}, err
	}
	if sha256Hex(in.Sealed.Raw) != in.Sealed.SHA256 {
		return bad("sealed pilot authority bytes do not match their SHA-256")
	}
	if err := in.Runtime.Validate(); err != nil {
		return Schedule{}, err
	}
	if in.Judge == nil {
		return bad("no judge")
	}
	template, err := a.Template(in.Epoch)
	if err != nil {
		return Schedule{}, err
	}
	excluded := map[int64]bool{}
	for _, s := range a.ExcludedSeeds {
		excluded[s] = true
	}
	sel := slotSelector{keys: a.keys(), runtime: in.Runtime, epoch: in.Epoch, seedsPerSlot: a.Epoch.SeedsPerSlot, excluded: excluded,
		forbidden: a.ForbiddenSeedRanges, threshold: a.Novelty.NearDuplicateThreshold, family: a.Family, params: nil, judge: in.Judge, checkBundle: true,
		independent: a.IsIndependentCompound()}
	s := Schedule{
		Schema: PilotScheduleSchema, Status: StatusPilotSealed, SelectorVersion: a.Selector(), Program: a.Program, CampaignID: a.CampaignID,
		AuthoritySHA256: in.Sealed.SHA256, Runtime: in.Runtime, Epoch: in.Epoch, EpochID: EpochID(in.Epoch),
		FirstSequence: a.PilotSequenceOf(in.Epoch, 0), LastSequence: a.PilotSequenceOf(in.Epoch, a.Epoch.Size-1),
		PriorScheduleSHA256: Genesis, PriorCorpusSHA256: corpusDigest([]CorpusEntry{}),
		EligibilityDerivation: a.EligibilityDerivation(), CorpusAdded: []CorpusEntry{},
	}
	corpus := append([]CorpusMember(nil), in.Sealed.Base...)
	for _, t := range template {
		slot, err := sel.selectSlot(t, corpus)
		if err != nil {
			return Schedule{}, err
		}
		s.Slots = append(s.Slots, slot)
		if !slot.Empty {
			e := CorpusEntry{WorldID: slot.EpisodeID, Sequence: slot.Sequence, Seed: slot.Seed, Fingerprint: *slot.Fingerprint}
			s.CorpusAdded = append(s.CorpusAdded, e)
			corpus = append(corpus, CorpusMember{WorldID: e.WorldID, Source: SourceProduction, Seed: e.Seed, Fingerprint: e.Fingerprint, WorldBundleSHA256: slot.WorldBundleSHA256})
		}
	}
	s.ProductionCorpus = append([]CorpusEntry{}, s.CorpusAdded...)
	s.ProductionCorpusSHA256 = corpusDigest(s.ProductionCorpus)

	return s, nil
}

// DecodePilotSchedule strictly decodes a pilot schedule and checks it
// against its pinned SHA-256, its canonical bytes and its own invariants.
func DecodePilotSchedule(raw []byte, wantSHA256 string, a PilotAuthority) (Schedule, error) {
	if got := sha256Hex(raw); got != wantSHA256 {
		return Schedule{}, fmt.Errorf("%w: pilot schedule sha256 %s, pinned %s", ErrInvalidSelection, got, wantSHA256)
	}
	var s Schedule
	if err := strictDecode(raw, &s); err != nil {
		return Schedule{}, fmt.Errorf("%w: pilot schedule: %v", ErrInvalidSelection, err)
	}
	if again, _, err := s.Encode(); err != nil || !bytes.Equal(again, raw) {
		return Schedule{}, fmt.Errorf("%w: pilot schedule bytes are not canonical", ErrInvalidSelection)
	}
	if s.Schema != PilotScheduleSchema || s.Status != StatusPilotSealed || s.SelectorVersion != a.Selector() || s.CampaignID != PilotCampaignID ||
		len(s.Slots) != a.Epoch.Size || s.FirstSequence != a.PilotSequenceOf(s.Epoch, 0) || s.LastSequence != a.PilotSequenceOf(s.Epoch, a.Epoch.Size-1) ||
		s.EpochID != EpochID(s.Epoch) || s.Epoch < 1 || s.Epoch > int64(a.Epoch.MaxEpochs) {
		return Schedule{}, fmt.Errorf("%w: pilot schedule identity", ErrInvalidSelection)
	}
	if corpusDigest(s.ProductionCorpus) != s.ProductionCorpusSHA256 {
		return Schedule{}, fmt.Errorf("%w: pilot production corpus digest", ErrInvalidSelection)
	}
	for _, sl := range s.Slots {
		if (sl.Fault != nil && sl.Fault.ParametersSealed) || (sl.FaultB != nil && sl.FaultB.ParametersSealed) {
			return Schedule{}, fmt.Errorf("%w: %s: a pilot schedule never seals fault parameters", ErrInvalidSelection, sl.ProductionID)
		}
		// C14-COMPOUND: member B, its proof and the compound family exist
		// together, only on a revision-4 authority's compound slot.
		compound := sl.CompoundFamily != ""
		if (sl.FaultB != nil || sl.CompoundProof != nil || compound) && !a.compoundAuthority() {
			return Schedule{}, fmt.Errorf("%w: %s: compound fields in a revision-%d schedule", ErrInvalidSelection, sl.ProductionID, a.AuthorityRevision)
		}
		if compound && !sl.Empty && (sl.FaultB == nil || sl.CompoundProof == nil || sl.Fault == nil) {
			return Schedule{}, fmt.Errorf("%w: %s: a compound slot seals both members and its proof", ErrInvalidSelection, sl.ProductionID)
		}
		// V2 WP1: the proof is the authority's kind -- DC-1's dependent proof
		// under revision 4, the IC-1 independent proof under revision 5.
		if sl.CompoundProof != nil && (sl.CompoundProof.Independent != nil) != a.IsIndependentCompound() {
			return Schedule{}, fmt.Errorf("%w: %s: compound proof kind is not the revision-%d authority's", ErrInvalidSelection, sl.ProductionID, a.AuthorityRevision)
		}
		if !compound && (sl.FaultB != nil || sl.CompoundProof != nil) {
			return Schedule{}, fmt.Errorf("%w: %s: member B outside the compound slot", ErrInvalidSelection, sl.ProductionID)
		}
	}

	return s, nil
}

// PilotGroupKey is the world-group split key of a pilot slot (E7): its
// world bundle SHA-256. Empty slots have no group.
func PilotGroupKey(s Slot) string {
	if s.Empty {
		return ""
	}

	return s.WorldBundleSHA256
}

// PilotDistinct reports, for a derived pilot schedule, whether every non-empty
// slot's seed, world bundle, exact, normalized and WL fingerprint is distinct
// (within the schedule) and returns the counts.
func PilotDistinct(s Schedule) (map[string]int, bool) {
	sets := map[string]map[string]bool{"seed": {}, "world_bundle_sha256": {}, "exact": {}, "normalized": {}, "wl": {}}
	n := 0
	for _, sl := range s.Slots {
		if sl.Empty {
			continue
		}
		n++
		sets["seed"][fmt.Sprint(sl.Seed)] = true
		sets["world_bundle_sha256"][sl.WorldBundleSHA256] = true
		sets["exact"][sl.Fingerprint.ExactTopologyFingerprint] = true
		sets["normalized"][sl.Fingerprint.NormalizedTopologyFingerprint] = true
		sets["wl"][sl.Fingerprint.Features.WeisfeilerLehmanSHA] = true
	}
	out := map[string]int{"non_empty": n}
	ok := true
	keys := make([]string, 0, len(sets))
	for k := range sets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out[k] = len(sets[k])
		ok = ok && len(sets[k]) == n
	}

	return out, ok
}
