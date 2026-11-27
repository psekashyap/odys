package production

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/factory"
)

// ScheduleSchema identifies a sealed production epoch schedule.
const ScheduleSchema = "arena.factory.production-epoch-schedule.v1"

// Schedule statuses. Only a SEALED schedule (sealed Gate-A parameters) is
// runnable; a PREVIEW schedule documents the template before Gate A.
const (
	StatusSealed  = "SEALED"
	StatusPreview = "PREVIEW_PARAMETERS_UNSEALED"
)

// Candidate verdicts.
const (
	VerdictEligible              = "ELIGIBLE"
	VerdictNoEligibleFaultTarget = "NO_ELIGIBLE_FAULT_TARGET"
	NoveltyNovel                 = "NOVEL"
	NoveltySeedAlreadySelected   = "NOVELTY_SEED_ALREADY_SELECTED"
	NoveltyExactDuplicate        = "NOVELTY_EXACT_DUPLICATE"
	NoveltyNormalizedDuplicate   = "NOVELTY_NORMALIZED_DUPLICATE"
	NoveltyNearDuplicate         = "NOVELTY_NEAR_DUPLICATE"
	SkipExcludedSeed             = "EXCLUDED_SEED"
	SkipDuplicateSeed            = "DUPLICATE_SEED"
	SkipForbiddenSeed            = "FORBIDDEN_SEED_RANGE"
	NoveltyWorldBundleDuplicate  = "NOVELTY_WORLD_BUNDLE_DUPLICATE"
	NoveltyWLDuplicate           = "NOVELTY_WL_DUPLICATE"
	seedCounterMultiplier        = 8
)

// ErrInvalidSelection reports a selection input the selector refuses.
var ErrInvalidSelection = errors.New("production: invalid selection input")

// Judgment is the static, cluster-free assessment of one candidate world:
// the unchanged Factory-v4 eligibility rule, its deployed-world
// fingerprint and its static fault-target facts. It never contains an
// outcome of any episode.
type Judgment struct {
	Verdict                  string                       `json:"verdict"`
	Detail                   string                       `json:"detail,omitempty"`
	SafePeakMilliRPS         int64                        `json:"safe_peak_milli_rps,omitempty"`
	TargetMilliRPS           int64                        `json:"target_milli_rps,omitempty"`
	TargetPeakMilliRPS       int64                        `json:"target_peak_milli_rps,omitempty"`
	ServiceCount             int                          `json:"service_count,omitempty"`
	AsyncProvider            string                       `json:"async_provider,omitempty"`
	WorldBundleSHA256        string                       `json:"world_bundle_sha256,omitempty"`
	MaterializedBundleSHA256 string                       `json:"materialized_bundle_sha256,omitempty"`
	Fingerprint              *factory.TopologyFingerprint `json:"fingerprint,omitempty"`
	// Targets are every static fault-target fact of the world (all
	// families); the selector filters them by family and sealed parameter.
	Targets []TargetFact `json:"targets,omitempty"`
	// Slots and EntryServices are the world's private slot ground truth and
	// entry services (C14-COMPOUND pair rule only). Never encoded.
	Slots         map[string]config.SlotGroundTruth `json:"-"`
	EntryServices []string                          `json:"-"`
	// RequiredCalls is service -> call slot -> required synchronous call
	// (dc1.RequiredCallSlots over the world's configs). Never encoded.
	RequiredCalls map[string]map[string]bool `json:"-"`
}

// TargetFact is one static fault-target fact of a world.
type TargetFact struct {
	Family  string `json:"fault_family"`
	Service string `json:"service"`
	Slot    string `json:"slot,omitempty"`
	// ExpectedRPS is the target's expected HTTP request rate at the world's
	// requested load (ingress target rate x HTTP multiplicity).
	ExpectedRPS float64 `json:"expected_rps"`
	// MinCallerTimeoutMs / WorstCallLatencyMs bound added latency: every
	// in-world sync caller's call timeout and the worst healthy duration of
	// such a call (0 when the target has no in-world sync caller).
	MinCallerTimeoutMs int     `json:"min_caller_timeout_ms"`
	WorstCallLatencyMs float64 `json:"worst_call_latency_ms"`
}

// Judge assesses candidates. The production implementation is WorldJudge;
// tests substitute deterministic fakes.
type Judge interface {
	Judge(regime string, seed int64, profile, episodeID string) (Judgment, error)
}

// NoveltyRecord is one eligible candidate's novelty assessment.
type NoveltyRecord struct {
	NearestWorld          string  `json:"nearest_world"`
	NearestWorldSource    string  `json:"nearest_world_source"`
	NearestDuplicateScore float64 `json:"nearest_duplicate_score"`
	NoveltyScore          float64 `json:"novelty_score"`
	Verdict               string  `json:"verdict"`
	Detail                string  `json:"detail,omitempty"`
}

// RejectedCandidate is a candidate ranked before the selected one.
type RejectedCandidate struct {
	CandidateID string `json:"candidate_id"`
	Seed        int64  `json:"seed"`
	DrawRank    int    `json:"draw_rank"`
	Verdict     string `json:"verdict"`
	Detail      string `json:"detail,omitempty"`
}

// SkippedSeed is a derived seed the selector did not evaluate.
type SkippedSeed struct {
	Counter int    `json:"counter"`
	Seed    int64  `json:"seed"`
	Reason  string `json:"reason"`
}

// SlotFault is a CONTROLLED_FAULT slot's evaluator-private fault plan.
type SlotFault struct {
	Family            string           `json:"fault_family"`
	ActuatorID        string           `json:"actuator_id"`
	ProviderKind      string           `json:"provider_kind"`
	ProviderRef       string           `json:"provider_ref"`
	TargetService     string           `json:"target_service"`
	TargetSlot        string           `json:"target_slot,omitempty"`
	TargetExpectedRPS float64          `json:"target_expected_rps"`
	EligibleTargets   int              `json:"eligible_targets"`
	ExpectedCondition string           `json:"expected_experimental_condition"`
	Params            map[string]int64 `json:"params"`
	// ParametersSealed is false in a PREVIEW schedule or for a family Gate
	// A sealed no parameter for: such a slot is never runnable.
	ParametersSealed bool `json:"parameters_sealed"`
	LadderIndex      int  `json:"ladder_index"`
}

// Slot is one sealed production slot.
type Slot struct {
	TemplateSlot
	ProductionID             string                       `json:"production_id"`
	Empty                    bool                         `json:"empty"`
	EmptyReason              string                       `json:"empty_reason,omitempty"`
	CandidateID              string                       `json:"candidate_id,omitempty"`
	EpisodeID                string                       `json:"episode_id,omitempty"`
	Seed                     int64                        `json:"seed,omitempty"`
	DrawKey                  string                       `json:"draw_key,omitempty"`
	DrawRank                 int                          `json:"draw_rank,omitempty"`
	SafePeakMilliRPS         int64                        `json:"safe_peak_milli_rps,omitempty"`
	TargetMilliRPS           int64                        `json:"target_milli_rps,omitempty"`
	TargetPeakMilliRPS       int64                        `json:"target_peak_milli_rps,omitempty"`
	AsyncProvider            string                       `json:"async_provider,omitempty"`
	WorldBundleSHA256        string                       `json:"world_bundle_sha256,omitempty"`
	MaterializedBundleSHA256 string                       `json:"materialized_bundle_sha256,omitempty"`
	Fingerprint              *factory.TopologyFingerprint `json:"fingerprint,omitempty"`
	Novelty                  *NoveltyRecord               `json:"novelty,omitempty"`
	Fault                    *SlotFault                   `json:"controlled_fault,omitempty"`
	// FaultB and CompoundProof (C14-COMPOUND, revision 4 only): member B's
	// sealed target and the DC-1 pair proof. Absent everywhere else.
	FaultB                 *SlotFault          `json:"controlled_fault_b,omitempty"`
	CompoundProof          *CompoundProof      `json:"compound_proof,omitempty"`
	CandidateCount         int                 `json:"candidate_count"`
	EvaluatedCount         int                 `json:"evaluated_count"`
	RejectedBeforeSelected []RejectedCandidate `json:"rejected_before_selected"`
	SkippedSeeds           []SkippedSeed       `json:"skipped_seeds"`
}

// Runnable reports whether the slot can run: not empty, and a fault slot
// carries sealed parameters.
func (s Slot) Runnable() bool {
	return !s.Empty && (s.EpisodeMode == factory.EpisodeModeHealthy || (s.Fault != nil && s.Fault.ParametersSealed && s.FaultB == nil))
}

// IsCompound reports whether the slot is a C14-COMPOUND compound slot.
func (s Slot) IsCompound() bool { return s.CompoundFamily != "" }

// CorpusEntry is one production selection carried forward for novelty.
type CorpusEntry struct {
	WorldID     string                      `json:"world_id"`
	Sequence    int64                       `json:"sequence"`
	Seed        int64                       `json:"seed"`
	Fingerprint factory.TopologyFingerprint `json:"fingerprint"`
}

// Schedule is one sealed epoch: a pure function of its recorded inputs. It
// carries no timestamp and re-derives byte for byte.
type Schedule struct {
	Schema                 string        `json:"schema"`
	Status                 string        `json:"status"`
	SelectorVersion        string        `json:"selector_version"`
	Program                string        `json:"program"`
	CampaignID             string        `json:"campaign_id"`
	AuthoritySHA256        string        `json:"production_authority_sha256"`
	Runtime                Runtime       `json:"runtime"`
	SealedParametersSHA256 string        `json:"sealed_parameters_sha256,omitempty"`
	Epoch                  int64         `json:"epoch"`
	EpochID                string        `json:"epoch_id"`
	FirstSequence          int64         `json:"first_sequence"`
	LastSequence           int64         `json:"last_sequence"`
	PriorScheduleSHA256    string        `json:"prior_schedule_sha256"`
	PriorCorpusSHA256      string        `json:"prior_corpus_sha256"`
	EligibilityDerivation  []string      `json:"eligibility_derivation"`
	Slots                  []Slot        `json:"slots"`
	CorpusAdded            []CorpusEntry `json:"corpus_added"`
	ProductionCorpus       []CorpusEntry `json:"production_corpus"`
	ProductionCorpusSHA256 string        `json:"production_corpus_sha256"`
}

// Genesis is the prior-schedule digest of epoch 1.
var Genesis = strings.Repeat("0", 64)

// EligibilityDerivation is the rule, recorded verbatim in every schedule.
var EligibilityDerivation = []string{
	"template(e): the sealed 24-slot template of epoch e (IsFaultSlot interleave; 14 healthy cells rotated by (e-1) mod 14; fault family/regime by the global fault index) -- a function of the authority and e only",
	"seed(e, slot, c) = seed_domain.start + uint64(sha256(\"" + SelectorVersion + "|seed|<campaign>|<generator_sha>|e<e>|s<slot>|c<c>\")[0:8]) mod seed_domain.size, until seeds_per_slot distinct non-excluded seeds",
	"draw_key = sha256(\"" + SelectorVersion + "|draw|<campaign>|<generator_sha>|p<P>|<regime>|<seed>|<profile>\"); candidates are judged lazily in draw-key order",
	"judge: factory.QualifyWorld (unchanged five-regime rule) + the profile ELIGIBLE and capacity-admitted + liveworld.EpisodeSpec.StaticAdmission at the cohort's declared capacity + the deployed world's topology fingerprint",
	"novelty against the sealed base corpus (pre-v4 reference set, Factory-v4 historical worlds, the immutable G1-G36 corpus) and every earlier production selection: SEED_ALREADY_SELECTED, EXACT_DUPLICATE, NORMALIZED_DUPLICATE, NEAR_DUPLICATE (>= factory.NearDuplicateThreshold), else NOVEL",
	"CONTROLLED_FAULT: the family's static target rule at the sealed Gate-A parameter (expected target rate >= 1 req/s; latency below every in-world caller timeout); target = smallest sha256(\"" + SelectorVersion + "|target|<campaign>|<generator_sha>|p<P>|<family>|<service>|<slot>\")",
	"the first candidate in draw order that is ELIGIBLE, NOVEL and (fault slots) has an eligible target is selected; none: the slot is EMPTY",
	"episode_id = \"ep-\" + sha256(\"" + SelectorVersion + "|episode|<campaign>|<generator_sha>|p<P>|<regime>|<seed>|<profile>\")[0:20 hex]; no identity carries episode mode or fault family",
	"inputs: sealed authority, runtime, sealed Gate-A parameters, epoch index, prior epoch schedule; no ledger, outcome, TRAINABLE/NOT_TRAINABLE, DQ, model, anomaly, detection or fault-effect result is read",
}

// Encode is the schedule's canonical bytes and their SHA-256.
func (s Schedule) Encode() ([]byte, string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return nil, "", err
	}

	return buf.Bytes(), sha256Hex(buf.Bytes()), nil
}

// DecodeSchedule strictly decodes a schedule and checks it against its
// pinned SHA-256 and its own invariants. It does not re-derive it.
func DecodeSchedule(raw []byte, wantSHA256 string) (Schedule, error) {
	if got := sha256Hex(raw); got != wantSHA256 {
		return Schedule{}, fmt.Errorf("%w: schedule sha256 %s, pinned %s", ErrInvalidSelection, got, wantSHA256)
	}
	var s Schedule
	if err := strictDecode(raw, &s); err != nil {
		return Schedule{}, fmt.Errorf("%w: schedule: %v", ErrInvalidSelection, err)
	}
	if again, _, err := s.Encode(); err != nil || !bytes.Equal(again, raw) {
		return Schedule{}, fmt.Errorf("%w: schedule bytes are not canonical", ErrInvalidSelection)
	}
	if s.Schema != ScheduleSchema || s.SelectorVersion != SelectorVersion || s.CampaignID != CampaignID || len(s.Slots) != EpochSize ||
		s.FirstSequence != SequenceOf(s.Epoch, 0) || s.LastSequence != SequenceOf(s.Epoch, EpochSize-1) || s.EpochID != EpochID(s.Epoch) {
		return Schedule{}, fmt.Errorf("%w: schedule identity", ErrInvalidSelection)
	}
	if corpusDigest(s.ProductionCorpus) != s.ProductionCorpusSHA256 {
		return Schedule{}, fmt.Errorf("%w: production corpus digest", ErrInvalidSelection)
	}

	return s, nil
}

// SlotFor returns the slot of a production sequence.
func (s Schedule) SlotFor(sequence int64) (Slot, bool) {
	e, i := EpochOf(sequence)
	if e != s.Epoch || i < 0 || i >= len(s.Slots) {
		return Slot{}, false
	}

	return s.Slots[i], true
}

func corpusDigest(c []CorpusEntry) string {
	raw, _ := json.Marshal(c)

	return sha256Hex(raw)
}

// DeriveInput is everything an epoch schedule is a function of.
type DeriveInput struct {
	Sealed  Sealed
	Runtime Runtime
	// Params is the Gate-A sealed parameter file (nil: PREVIEW).
	Params *SealedParametersFile
	Epoch  int64
	// Prior is the verified prior epoch schedule (nil for epoch 1) and
	// PriorSHA256 its pinned digest.
	Prior       *Schedule
	PriorSHA256 string
	Judge       Judge
}

// Derive derives one epoch schedule. It reads nothing but its input.
func Derive(in DeriveInput) (Schedule, error) {
	bad := func(format string, args ...any) (Schedule, error) {
		return Schedule{}, fmt.Errorf("%w: %s", ErrInvalidSelection, fmt.Sprintf(format, args...))
	}
	a := in.Sealed.Authority
	if err := a.Validate(); err != nil {
		return Schedule{}, err
	}
	if sha256Hex(in.Sealed.Raw) != in.Sealed.SHA256 {
		return bad("sealed authority bytes do not match their SHA-256")
	}
	if err := in.Runtime.Validate(); err != nil {
		return Schedule{}, err
	}
	if in.Judge == nil {
		return bad("no judge")
	}
	status, paramsSHA := StatusPreview, ""
	if in.Params != nil {
		if err := in.Params.Params.Validate(in.Sealed); err != nil {
			return Schedule{}, err
		}
		if in.Params.Params.GeneratorSHA != in.Runtime.GeneratorSHA {
			return bad("sealed parameters were calibrated with build %s, the runtime is %s", in.Params.Params.GeneratorSHA, in.Runtime.GeneratorSHA)
		}
		status, paramsSHA = StatusSealed, in.Params.SHA256
	}
	priorSHA, priorCorpus := Genesis, []CorpusEntry{}
	switch {
	case in.Epoch < 1:
		return bad("epoch %d", in.Epoch)
	case in.Epoch == 1 && in.Prior != nil:
		return bad("epoch 1 has no prior schedule")
	case in.Epoch > 1 && in.Prior == nil:
		return bad("epoch %d needs epoch %d's sealed schedule", in.Epoch, in.Epoch-1)
	case in.Prior != nil:
		p := in.Prior
		raw, sha, err := p.Encode()
		if err != nil || sha != in.PriorSHA256 {
			return bad("prior schedule is not the pinned one (%s vs %s)", sha, in.PriorSHA256)
		}
		if _, err := DecodeSchedule(raw, sha); err != nil {
			return Schedule{}, err
		}
		if p.Epoch != in.Epoch-1 || p.AuthoritySHA256 != in.Sealed.SHA256 || p.Runtime != in.Runtime || p.SealedParametersSHA256 != paramsSHA || p.Status != status {
			return bad("prior schedule E%d (authority %s, params %q, %s) does not chain to E%d", p.Epoch, p.AuthoritySHA256, p.SealedParametersSHA256, p.Status, in.Epoch)
		}
		priorSHA, priorCorpus = sha, p.ProductionCorpus
	}
	template, err := a.Template(in.Epoch)
	if err != nil {
		return Schedule{}, err
	}

	s := Schedule{
		Schema: ScheduleSchema, Status: status, SelectorVersion: SelectorVersion, Program: a.Program, CampaignID: a.CampaignID,
		AuthoritySHA256: in.Sealed.SHA256, Runtime: in.Runtime, SealedParametersSHA256: paramsSHA,
		Epoch: in.Epoch, EpochID: EpochID(in.Epoch), FirstSequence: SequenceOf(in.Epoch, 0), LastSequence: SequenceOf(in.Epoch, EpochSize-1),
		PriorScheduleSHA256: priorSHA, PriorCorpusSHA256: corpusDigest(priorCorpus),
		EligibilityDerivation: append([]string(nil), EligibilityDerivation...),
		CorpusAdded:           []CorpusEntry{},
	}
	corpus := corpusFrom(in.Sealed.Base, priorCorpus)
	for _, t := range template {
		slot, err := deriveSlot(in, t, corpus)
		if err != nil {
			return Schedule{}, err
		}
		s.Slots = append(s.Slots, slot)
		if !slot.Empty {
			e := CorpusEntry{WorldID: slot.EpisodeID, Sequence: slot.Sequence, Seed: slot.Seed, Fingerprint: *slot.Fingerprint}
			s.CorpusAdded = append(s.CorpusAdded, e)
			corpus = append(corpus, CorpusMember{WorldID: e.WorldID, Source: SourceProduction, Seed: e.Seed, Fingerprint: e.Fingerprint})
		}
	}
	s.ProductionCorpus = append(append([]CorpusEntry{}, priorCorpus...), s.CorpusAdded...)
	s.ProductionCorpusSHA256 = corpusDigest(s.ProductionCorpus)

	return s, nil
}

func corpusFrom(base []CorpusMember, prior []CorpusEntry) []CorpusMember {
	out := append([]CorpusMember(nil), base...)
	for _, e := range prior {
		out = append(out, CorpusMember{WorldID: e.WorldID, Source: SourceProduction, Seed: e.Seed, Fingerprint: e.Fingerprint})
	}

	return out
}

type keyedSeed struct {
	counter int
	seed    int64
	key     string
	cid     string
	eid     string
}

// slotSelector is the selector-generic part of one slot's derivation: the
// hash domain, the seed budget, the exclusions, the novelty threshold, the
// family table and the judge. D7 and D9 differ only in these inputs.
type slotSelector struct {
	keys         selectorKeys
	runtime      Runtime
	epoch        int64
	seedsPerSlot int
	excluded     map[int64]bool
	// forbidden ranges are skipped defensively (a valid authority's seed
	// domain is disjoint from all of them, so this never fires). D7 passes nil.
	forbidden []SeedRange
	threshold float64
	family    func(string) (FaultFamily, bool)
	params    *SealedParametersFile
	judge     Judge
	// checkBundle adds the WORLD_BUNDLE_DUPLICATE and WL_DUPLICATE novelty
	// rules (D9 only).
	checkBundle bool
	// independent selects the revision-5 IC-1 pair rule for a compound
	// slot (selectIndependentPair) instead of DC-1's.
	independent bool
}

func deriveSlot(in DeriveInput, t TemplateSlot, corpus []CorpusMember) (Slot, error) {
	a := in.Sealed.Authority
	excluded := map[int64]bool{}
	for _, s := range a.ExcludedSeeds {
		excluded[s] = true
	}
	sel := slotSelector{keys: d7Keys(a), runtime: in.Runtime, epoch: in.Epoch, seedsPerSlot: a.Epoch.SeedsPerSlot, excluded: excluded,
		threshold: a.Novelty.NearDuplicateThreshold, family: a.Family, params: in.Params, judge: in.Judge}

	return sel.selectSlot(t, corpus)
}

func (p slotSelector) inForbidden(seed int64) bool {
	for _, r := range p.forbidden {
		if seed >= r.Start && seed < r.End {
			return true
		}
	}

	return false
}

func (p slotSelector) selectSlot(t TemplateSlot, corpus []CorpusMember) (Slot, error) {
	slot := Slot{TemplateSlot: t, ProductionID: ProductionID(t.Sequence), RejectedBeforeSelected: []RejectedCandidate{}, SkippedSeeds: []SkippedSeed{}}
	seen := map[int64]bool{}
	var cands []keyedSeed
	for c := 0; len(cands) < p.seedsPerSlot; c++ {
		if c >= p.seedsPerSlot*seedCounterMultiplier {
			return Slot{}, fmt.Errorf("%w: %s: no %d distinct seeds", ErrInvalidSelection, slot.ProductionID, p.seedsPerSlot)
		}
		seed := p.keys.seedAt(p.runtime.GeneratorSHA, p.epoch, t.SlotIndex, c)
		switch {
		case p.excluded[seed]:
			slot.SkippedSeeds = append(slot.SkippedSeeds, SkippedSeed{c, seed, SkipExcludedSeed})

			continue
		case p.inForbidden(seed):
			slot.SkippedSeeds = append(slot.SkippedSeeds, SkippedSeed{c, seed, SkipForbiddenSeed})

			continue
		case seen[seed]:
			slot.SkippedSeeds = append(slot.SkippedSeeds, SkippedSeed{c, seed, SkipDuplicateSeed})

			continue
		}
		seen[seed] = true
		cid, eid, key := p.keys.candidateKeys(p.runtime.GeneratorSHA, t.Sequence, t.Regime, seed, t.LoadProfile)
		cands = append(cands, keyedSeed{c, seed, key, cid, eid})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].key < cands[j].key })
	slot.CandidateCount = len(cands)

	var fam, famB FaultFamily
	var sealed SealedFamily
	var paramsSealed bool
	var params, paramsB map[string]int64
	if t.CompoundFamily != "" {
		// C14-COMPOUND (revision 4): member B's family, at its most severe
		// predeclared rung; a pilot schedule never seals parameters.
		var ok bool
		if famB, ok = p.family(t.CompoundFamily); !ok || t.EpisodeMode != factory.EpisodeModeControlledFault || p.params != nil {
			return Slot{}, fmt.Errorf("%w: template compound family %q", ErrInvalidAuthority, t.CompoundFamily)
		}
		paramsB = cloneParams(famB.Ladder[len(famB.Ladder)-1])
	}
	if t.EpisodeMode == factory.EpisodeModeControlledFault {
		var ok bool
		if fam, ok = p.family(t.FaultFamily); !ok {
			return Slot{}, fmt.Errorf("%w: template family %q", ErrInvalidAuthority, t.FaultFamily)
		}
		if sealed, paramsSealed = p.params.For(fam.Family); paramsSealed {
			params = cloneParams(sealed.Params)
		} else {
			// PREVIEW (or a family Gate A sealed nothing for): the target
			// rule is evaluated at the most severe predeclared rung.
			params = cloneParams(fam.Ladder[len(fam.Ladder)-1])
			sealed.LadderIndex = len(fam.Ladder) - 1
		}
	}

	for rank, c := range cands {
		slot.EvaluatedCount++
		reject := func(verdict, detail string) {
			slot.RejectedBeforeSelected = append(slot.RejectedBeforeSelected, RejectedCandidate{CandidateID: c.cid, Seed: c.seed, DrawRank: rank + 1, Verdict: verdict, Detail: trim(detail)})
		}
		j, err := p.judge.Judge(t.Regime, c.seed, t.LoadProfile, c.eid)
		if err != nil {
			return Slot{}, fmt.Errorf("production: judge %s seed %d: %w", t.Regime, c.seed, err)
		}
		if j.Verdict != VerdictEligible {
			reject(j.Verdict, j.Detail)

			continue
		}
		if j.Fingerprint == nil || j.WorldBundleSHA256 == "" {
			return Slot{}, fmt.Errorf("%w: eligible judgment of %s carries no fingerprint/bundle", ErrInvalidSelection, c.cid)
		}
		bundle := ""
		if p.checkBundle {
			bundle = j.WorldBundleSHA256
		}
		n := noveltyOf(p.threshold, *j.Fingerprint, bundle, p.checkBundle, c.seed, c.eid, corpus)
		if n.Verdict != NoveltyNovel {
			reject(n.Verdict, n.Detail)

			continue
		}
		var fault, faultB *SlotFault
		var proof *CompoundProof
		if t.CompoundFamily != "" {
			pairRule, noPair := selectCompoundPair, VerdictNoDependentFaultPair
			if p.independent {
				pairRule, noPair = selectIndependentPair, VerdictNoIndependentFaultPair
			}
			x, y, pr, ok, detail := pairRule(p, t, j, fam, famB, params, paramsB)
			if !ok {
				reject(noPair, detail)

				continue
			}
			nA, nB := len(eligibleTargets(fam, params, j.Targets)), len(eligibleTargets(famB, paramsB, j.Targets))
			fault = &SlotFault{
				Family: fam.Family, ActuatorID: fam.ActuatorID, ProviderKind: fam.ProviderKind, ProviderRef: ProviderRefFor(t.Sequence),
				TargetService: x.Service, TargetSlot: x.Slot, TargetExpectedRPS: round6(x.ExpectedRPS), EligibleTargets: nA,
				ExpectedCondition: fam.ExpectedCondition, Params: params, ParametersSealed: false, LadderIndex: len(fam.Ladder) - 1,
			}
			faultB = &SlotFault{
				Family: famB.Family, ActuatorID: famB.ActuatorID, ProviderKind: famB.ProviderKind, ProviderRef: CompoundProviderRefFor(t.Sequence),
				TargetService: y.Service, TargetSlot: y.Slot, TargetExpectedRPS: round6(y.ExpectedRPS), EligibleTargets: nB,
				ExpectedCondition: famB.ExpectedCondition, Params: paramsB, ParametersSealed: false, LadderIndex: len(famB.Ladder) - 1,
			}
			proof = &pr
		} else if t.EpisodeMode == factory.EpisodeModeControlledFault {
			eligible := eligibleTargets(fam, params, j.Targets)
			if len(eligible) == 0 {
				reject(VerdictNoEligibleFaultTarget, fmt.Sprintf("no %s target meets %s at %v", fam.Family, fam.TargetRule, params))

				continue
			}
			sort.Slice(eligible, func(x, y int) bool {
				return p.keys.targetKey(p.runtime.GeneratorSHA, t.Sequence, fam.Family, eligible[x].Service, eligible[x].Slot) <
					p.keys.targetKey(p.runtime.GeneratorSHA, t.Sequence, fam.Family, eligible[y].Service, eligible[y].Slot)
			})
			tg := eligible[0]
			fault = &SlotFault{
				Family: fam.Family, ActuatorID: fam.ActuatorID, ProviderKind: fam.ProviderKind, ProviderRef: ProviderRefFor(t.Sequence),
				TargetService: tg.Service, TargetSlot: tg.Slot, TargetExpectedRPS: round6(tg.ExpectedRPS), EligibleTargets: len(eligible),
				ExpectedCondition: fam.ExpectedCondition, Params: params, ParametersSealed: paramsSealed, LadderIndex: sealed.LadderIndex,
			}
		}
		fp := *j.Fingerprint
		slot.CandidateID, slot.EpisodeID, slot.Seed, slot.DrawKey, slot.DrawRank = c.cid, c.eid, c.seed, c.key, rank+1
		slot.SafePeakMilliRPS, slot.TargetMilliRPS, slot.TargetPeakMilliRPS = j.SafePeakMilliRPS, j.TargetMilliRPS, j.TargetPeakMilliRPS
		slot.AsyncProvider, slot.WorldBundleSHA256, slot.MaterializedBundleSHA256 = j.AsyncProvider, j.WorldBundleSHA256, j.MaterializedBundleSHA256
		slot.Fingerprint, slot.Novelty, slot.Fault = &fp, &n, fault
		slot.FaultB, slot.CompoundProof = faultB, proof

		return slot, nil
	}
	slot.Empty, slot.EmptyReason = true, "no candidate of the slot is ELIGIBLE, NOVEL and (fault slots) target-eligible"

	return slot, nil
}

// eligibleTargets filters a world's static target facts by the family's
// rule at params. Request-rate semantics: expected target rate >= 1 req/s.
func eligibleTargets(f FaultFamily, params map[string]int64, facts []TargetFact) []TargetFact {
	return EligibleTargets(f, params, facts)
}

// EligibleTargets is shared by production and Gate A. Qualification never
// substitutes an operator's claimed rate or a global timeout for these facts.
func EligibleTargets(f FaultFamily, params map[string]int64, facts []TargetFact) []TargetFact {
	var out []TargetFact
	for _, t := range facts {
		if t.Family != f.Family || t.ExpectedRPS < factory.ControlledFaultMinTargetRPS {
			continue
		}
		switch f.TargetRule {
		case TargetRuleSyncCallersBelowTimeout, TargetRuleRedisSlotExercised, TargetRuleMinIOSlotExercised:
			// Added latency stays below every in-world caller's timeout.
			if t.MinCallerTimeoutMs <= 0 || float64(params["latency_ms"])+t.WorstCallLatencyMs >= float64(t.MinCallerTimeoutMs) {
				continue
			}
		}
		out = append(out, t)
	}

	return out
}

// noveltyOf assesses one candidate against the corpus, exactly as the v2
// campaign selector: nearest by factory.TopologySimilarity over the corpus
// in world-ID order; the first matching rule names the verdict.
//
// bundle, when non-empty (D9), adds WORLD_BUNDLE_DUPLICATE after the seed
// rule against every corpus member that records a world bundle SHA-256;
// checkWL (D9) adds WL_DUPLICATE after the normalized rule.
func noveltyOf(threshold float64, fp factory.TopologyFingerprint, bundle string, checkWL bool, seed int64, episodeID string, corpus []CorpusMember) NoveltyRecord {
	sorted := append([]CorpusMember(nil), corpus...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].WorldID < sorted[j].WorldID })
	n := NoveltyRecord{Verdict: NoveltyNovel, NoveltyScore: 1}
	found := false
	for _, m := range sorted {
		if m.WorldID == episodeID {
			continue
		}
		score := factory.TopologySimilarity(fp, m.Fingerprint)
		if !found || score > n.NearestDuplicateScore {
			found = true
			n.NearestWorld, n.NearestWorldSource, n.NearestDuplicateScore = m.WorldID, m.Source, score
		}
	}
	n.NoveltyScore = round6(1 - n.NearestDuplicateScore)
	first := func(match func(CorpusMember) bool, verdict, what string) bool {
		for _, m := range sorted {
			if match(m) {
				n.Verdict, n.Detail = verdict, fmt.Sprintf("%s of %s (%s)", what, m.WorldID, m.Source)

				return true
			}
		}

		return false
	}
	switch {
	case first(func(m CorpusMember) bool { return m.Seed != 0 && m.Seed == seed }, NoveltySeedAlreadySelected, "seed already selected"):
	case bundle != "" && first(func(m CorpusMember) bool {
		return m.WorldBundleSHA256 != "" && m.WorldBundleSHA256 == bundle
	}, NoveltyWorldBundleDuplicate, "world bundle"):
	case first(func(m CorpusMember) bool {
		return m.Fingerprint.ExactTopologyFingerprint == fp.ExactTopologyFingerprint
	}, NoveltyExactDuplicate, "exact topology"):
	case first(func(m CorpusMember) bool {
		return m.Fingerprint.NormalizedTopologyFingerprint == fp.NormalizedTopologyFingerprint
	}, NoveltyNormalizedDuplicate, "normalized topology"):
	case checkWL && first(func(m CorpusMember) bool {
		return m.Fingerprint.Features.WeisfeilerLehmanSHA == fp.Features.WeisfeilerLehmanSHA
	}, NoveltyWLDuplicate, "weisfeiler-lehman hash"):
	case found && n.NearestDuplicateScore >= threshold:
		n.Verdict = NoveltyNearDuplicate
		n.Detail = fmt.Sprintf("similarity %.6f to %s (%s) >= %v", n.NearestDuplicateScore, n.NearestWorld, n.NearestWorldSource, threshold)
	}

	return n
}

func round6(v float64) float64 {
	return float64(int64(v*1e6+0.5)) / 1e6
}

func trim(s string) string {
	if len(s) > 240 {
		return s[:240]
	}

	return s
}

// Target rules (static, pre-launch world properties only).
const (
	TargetRuleSyncCallersBelowTimeout = "SERVICE_WITH_SYNC_CALLERS_BELOW_TIMEOUT"
	TargetRuleServiceExercised        = "SERVICE_EXERCISED"
	TargetRulePostgresContention      = "POSTGRES_CONTENTION_REACHABLE"
	TargetRuleRedisSlotExercised      = "REDIS_DATASTORE_SLOT_EXERCISED"
	// NF-TARGET (Day 9 nine-family branch): static rules for the five
	// families that had none. A rule makes a family targetable; it admits
	// nothing (admission is the human authority's).
	TargetRuleSyncCalledSingleReplica = "SERVICE_WITH_SYNC_CALLERS_SINGLE_REPLICA"
	TargetRuleKafkaConsumer           = "KAFKA_QUEUE_CONSUMER"
	TargetRuleRabbitConsumer          = "RABBITMQ_QUEUE_CONSUMER_SLOT"
	TargetRuleMinIOSlotExercised      = "MINIO_DATASTORE_SLOT_EXERCISED"
)
