package production

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strconv"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// TrainingStratification is evaluator-side dataset policy. Static eligibility
// and the historical all-healthy corpus can still skew realized counts.
const TrainingStratification = "Stratify and reweight training/evaluation by regime and load_profile within each episode_mode and fault_family; report scheduled, empty and eligible cells separately; use only common-support cells for mode comparisons; split by world/topology and epoch; never expose these labels to Brain inputs."

// Runtime is the build-bound part of the selection inputs.
type Runtime struct {
	GeneratorSHA         string `json:"generator_sha"`
	ArenaImageRepository string `json:"arena_image_repository"`
	ArenaImageDigest     string `json:"arena_image_digest"`
}

// Validate checks the runtime identity.
func (r Runtime) Validate() error {
	if !gitSHAPattern.MatchString(r.GeneratorSHA) || !repoPattern.MatchString(r.ArenaImageRepository) || !digestPattern.MatchString(r.ArenaImageDigest) {
		return fmt.Errorf("%w: runtime generator_sha %q / image %q@%q", ErrInvalidSelection, r.GeneratorSHA, r.ArenaImageRepository, r.ArenaImageDigest)
	}

	return nil
}

// TemplateSlot is one slot of an epoch's sealed template: its mode, regime,
// load profile and (CONTROLLED_FAULT) family. It is a function of the
// authority and the epoch index alone.
type TemplateSlot struct {
	SlotIndex   int                 `json:"slot_index"`
	Sequence    int64               `json:"sequence"`
	EpisodeMode factory.EpisodeMode `json:"episode_mode"`
	Regime      string              `json:"regime"`
	LoadProfile string              `json:"load_profile"`
	FaultFamily string              `json:"fault_family,omitempty"`
	// CompoundFamily (C14-COMPOUND, pilot revision 4 only): member B's
	// family on the compound slot. Absent everywhere else.
	CompoundFamily string `json:"compound_family,omitempty"`
}

// IsFaultSlot is the sealed interleave: slot i of 24 is CONTROLLED_FAULT iff
// floor((i+1)*10/24) > floor(i*10/24), which places exactly 10 fault slots,
// evenly spread.
func IsFaultSlot(i int) bool {
	return (i+1)*FaultSlots/EpochSize > i*FaultSlots/EpochSize
}

// SequenceOf is the production sequence (P number) of an epoch slot.
func SequenceOf(epoch int64, slot int) int64 { return (epoch-1)*EpochSize + int64(slot) + 1 }

// EpochOf is the epoch and slot of a production sequence.
func EpochOf(sequence int64) (int64, int) {
	return (sequence-1)/EpochSize + 1, int((sequence - 1) % EpochSize)
}

// ProductionID is the P-sequence identity, P000001, P000002, ...
func ProductionID(sequence int64) string { return fmt.Sprintf("P%06d", sequence) }

// EpochID is E0001, E0002, ...
func EpochID(epoch int64) string { return fmt.Sprintf("E%04d", epoch) }

// Template returns epoch's 24 sealed slots.
func (a Authority) Template(epoch int64) ([]TemplateSlot, error) {
	if epoch < 1 {
		return nil, fmt.Errorf("%w: epoch %d", ErrInvalidSelection, epoch)
	}
	var healthy []HealthyCell
	for _, c := range a.Epoch.HealthyCells {
		for k := 0; k < c.Count; k++ {
			healthy = append(healthy, HealthyCell{Regime: c.Regime, LoadProfile: c.LoadProfile, Count: 1})
		}
	}
	var faultCells []HealthyCell
	for _, c := range a.Epoch.ControlledFaultCells {
		for k := 0; k < c.Count; k++ {
			faultCells = append(faultCells, c)
		}
	}
	if len(faultCells) != HealthySlots {
		return nil, fmt.Errorf("%w: fault strata must hold 14 weighted cells", ErrInvalidAuthority)
	}
	rot := int((epoch - 1) % int64(len(healthy)))
	out := make([]TemplateSlot, 0, EpochSize)
	h, f := 0, 0
	for i := 0; i < EpochSize; i++ {
		s := TemplateSlot{SlotIndex: i, Sequence: SequenceOf(epoch, i)}
		if IsFaultSlot(i) {
			n := (epoch-1)*int64(FaultSlots) + int64(f)
			fam := a.FaultFamilies[n%int64(len(a.FaultFamilies))]
			s.EpisodeMode, s.FaultFamily = factory.EpisodeModeControlledFault, fam.Family
			// Every family traverses all 14 weighted healthy cells once in
			// each 56-fault-slot cycle. Family offsets spread strata without
			// consulting outcomes, eligibility losses or prior receipts.
			fi := n % int64(len(a.FaultFamilies))
			cell := faultCells[(n/int64(len(a.FaultFamilies))+3*fi)%int64(len(faultCells))]
			s.Regime, s.LoadProfile = cell.Regime, cell.LoadProfile
			f++
		} else {
			c := healthy[(h+rot)%len(healthy)]
			s.EpisodeMode, s.Regime, s.LoadProfile = factory.EpisodeModeHealthy, c.Regime, c.LoadProfile
			h++
		}
		out = append(out, s)
	}
	if h != HealthySlots || f != FaultSlots {
		return nil, fmt.Errorf("%w: template %d healthy / %d fault", ErrInvalidAuthority, h, f)
	}

	return out, nil
}

// selectorKeys is one selector's hash domain: its version string (the
// domain separator), its campaign and its seed domain. Every derived seed,
// candidate identity, draw key and target key of a selector is a function
// of these and of sealed slot inputs only. D7F4_CONTINUOUS_PRODUCTION_V1
// uses SelectorVersion; D9_MULTISEED_PILOT_V1 uses PilotSelectorVersion
// (authority revision 2) or PilotCaseSelectorVersion with a case partition
// (authority revision 3, B-AUTH-1).
type selectorKeys struct {
	version  string
	campaign string
	domain   SeedDomain
	// part, when set, is the case partition of a revision-3 pilot
	// authority: the seed hash input also carries the case, and every seed
	// falls in the case's own disjoint sub-domain. Nil keeps the D7 and
	// revision-2 rule unchanged, bit for bit.
	part *CasePartition
}

func d7Keys(a Authority) selectorKeys {
	return selectorKeys{version: SelectorVersion, campaign: a.CampaignID, domain: a.SeedDomain}
}

func (k selectorKeys) hash(parts ...string) [32]byte {
	var b bytes.Buffer
	b.WriteString(k.version)
	for _, p := range parts {
		b.WriteByte('|')
		b.WriteString(p)
	}

	return sha256.Sum256(b.Bytes())
}

// seedAt = domain.start + uint64(sha256("<version>|seed|<campaign>|<generator_sha>|e<e>|s<slot>|c<c>")[0:8]) mod domain.size.
//
// With a case partition (pilot authority revision 3):
// seedAt = sub.start + uint64(sha256("<version>|seed|<campaign>|<generator_sha>|e<e>|s<slot>|c<c>|k<case_index>/<case_count>|<case_id>")[0:8]) mod sub.size,
// where sub = part.SubDomain(domain) is the case's disjoint sub-domain.
func (k selectorKeys) seedAt(generatorSHA string, epoch int64, slot, c int) int64 {
	if k.part == nil {
		h := k.hash("seed", k.campaign, generatorSHA, "e"+strconv.FormatInt(epoch, 10), "s"+strconv.Itoa(slot), "c"+strconv.Itoa(c))

		return k.domain.Start + int64(binary.BigEndian.Uint64(h[:8])%uint64(k.domain.Size))
	}
	p := *k.part
	h := k.hash("seed", k.campaign, generatorSHA, "e"+strconv.FormatInt(epoch, 10), "s"+strconv.Itoa(slot), "c"+strconv.Itoa(c),
		"k"+strconv.Itoa(p.CaseIndex)+"/"+strconv.Itoa(p.CaseCount), p.CaseID)
	sub := p.SubDomain(k.domain)
	if sub.Size < 1 {
		return -1 // an invalid partition (refused by Validate) derives no seed in any domain
	}

	return sub.Start + int64(binary.BigEndian.Uint64(h[:8])%uint64(sub.Size))
}

func (k selectorKeys) candidateKeys(generatorSHA string, sequence int64, regime string, seed int64, profile string) (candidateID, episodeID, drawKey string) {
	s := strconv.FormatInt(seed, 10)
	p := "p" + strconv.FormatInt(sequence, 10)
	e := k.hash("episode", k.campaign, generatorSHA, p, regime, s, profile)
	d := k.hash("draw", k.campaign, generatorSHA, p, regime, s, profile)

	return fmt.Sprintf("%s-%s-%s-%d-%s", k.campaign, ProductionID(sequence), regime, seed, profile),
		"ep-" + hex.EncodeToString(e[:])[:20], hex.EncodeToString(d[:])
}

func (k selectorKeys) targetKey(generatorSHA string, sequence int64, family, service, slot string) string {
	h := k.hash("target", k.campaign, generatorSHA, "p"+strconv.FormatInt(sequence, 10), family, service, slot)

	return hex.EncodeToString(h[:])
}

// SeedAt is the c-th derived seed of an epoch slot.
func SeedAt(a Authority, r Runtime, epoch int64, slot, c int) int64 {
	return d7Keys(a).seedAt(r.GeneratorSHA, epoch, slot, c)
}

// CandidateKeys are a candidate's identities. None carries episode mode or
// fault family: candidate identity is independent of evaluator truth.
func CandidateKeys(a Authority, r Runtime, sequence int64, regime string, seed int64, profile string) (candidateID, episodeID, drawKey string) {
	return d7Keys(a).candidateKeys(r.GeneratorSHA, sequence, regime, seed, profile)
}

// targetKey orders a slot's eligible fault targets.
func targetKey(a Authority, r Runtime, sequence int64, family, service, slot string) string {
	return d7Keys(a).targetKey(r.GeneratorSHA, sequence, family, service, slot)
}

// ProviderRefFor is the opaque provider locator of a slot's fault target.
func ProviderRefFor(sequence int64) string { return "target/" + lowerProductionID(sequence) }

func lowerProductionID(sequence int64) string { return fmt.Sprintf("p%06d", sequence) }
