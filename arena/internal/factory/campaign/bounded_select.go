package campaign

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sort"
	"strconv"
	"sync"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Novelty verdicts of an ELIGIBLE candidate. Only NOVEL candidates enter
// the draw; every other verdict is recorded with its detail.
const (
	NoveltyNovel               = "NOVEL"
	NoveltySeedAlreadySelected = "NOVELTY_SEED_ALREADY_SELECTED"
	NoveltyExactDuplicate      = "NOVELTY_EXACT_DUPLICATE"
	NoveltyNormalizedDuplicate = "NOVELTY_NORMALIZED_DUPLICATE"
	NoveltyNearDuplicate       = "NOVELTY_NEAR_DUPLICATE"

	NoveltySourceReference  = "PRE_V4_REFERENCE_SET"
	NoveltySourceHistorical = "FACTORY_V4_HISTORICAL"
	NoveltySourceCampaign   = "THIS_CAMPAIGN"

	seedCounterMultiplierV2 = 8
)

// EligibilityDerivationV2 is the v2 rule, recorded verbatim in each freeze.
var EligibilityDerivationV2 = []string{
	"cell(g) = the sealed schedule entry of generation g: exactly one regime and one load profile; no other cell is ever drawn for g",
	"seed(g, k) = seed_domain.start + uint64(sha256(\"" + SelectorVersionV2 + "|seed|<campaign_id>|<generator_sha>|g<g>|<regime>|k<k>\")[0:8]) mod seed_domain.size, for k = 0, 1, ... until seeds_per_cell distinct non-excluded seeds",
	"factory.QualifyWorld (the unchanged five-regime rule) and liveworld.EpisodeSpec.StaticAdmission at the cohort's declared capacity, exactly as selector v1",
	"novelty (ELIGIBLE only): the deployed world's topology fingerprint (world bundle cross-checked against StaticAdmission) against the sealed pre-v4 reference set, the sealed Factory-v4 historical worlds and every earlier generation's selection; verdicts SEED_ALREADY_SELECTED, EXACT_DUPLICATE, NORMALIZED_DUPLICATE, NEAR_DUPLICATE (score >= factory.NearDuplicateThreshold), else NOVEL",
	"draw_key = sha256(\"" + SelectorVersionV2 + "|draw|<campaign_id>|<generator_sha>|g<g>|<regime>|<seed>|<load_profile>\"); the ELIGIBLE and NOVEL candidate with the smallest draw_key is selected; higher-ranked rejected candidates are recorded",
	"episode_id = \"ep-\" + sha256(\"" + SelectorVersionV2 + "|episode|<campaign_id>|<generator_sha>|g<g>|<regime>|<seed>|<load_profile>\")[0:20 hex]",
	"earlier selections are re-derived from the same sealed inputs; no live outcome, telemetry, scientific verdict, DQ result, ledger state or authorization is read",
}

// NoveltyRecord is one ELIGIBLE candidate's novelty assessment.
type NoveltyRecord struct {
	ExactTopologyFingerprint      string  `json:"exact_topology_fingerprint"`
	NormalizedTopologyFingerprint string  `json:"normalized_topology_fingerprint"`
	NearestWorld                  string  `json:"nearest_world"`
	NearestWorldSource            string  `json:"nearest_world_source"`
	NearestDuplicateScore         float64 `json:"nearest_duplicate_score"`
	NoveltyScore                  float64 `json:"novelty_score"`
	Verdict                       string  `json:"verdict"`
	Detail                        string  `json:"detail,omitempty"`
}

// CandidateRecordV2 is one evaluated v2 candidate.
type CandidateRecordV2 struct {
	CandidateRecord
	// DrawRank is the 1-based rank of an ELIGIBLE candidate's draw_key.
	DrawRank int            `json:"draw_rank,omitempty"`
	Novelty  *NoveltyRecord `json:"novelty,omitempty"`
}

// PriorSelection is one earlier generation's selection, re-derived from
// the sealed inputs. NoSelection marks a generation whose cell had no
// ELIGIBLE and NOVEL candidate (it contributes nothing to the corpus).
type PriorSelection struct {
	Generation  int64                        `json:"generation"`
	NoSelection bool                         `json:"no_selection"`
	CandidateID string                       `json:"candidate_id,omitempty"`
	EpisodeID   string                       `json:"episode_id,omitempty"`
	Seed        int64                        `json:"seed,omitempty"`
	Regime      string                       `json:"regime"`
	LoadProfile string                       `json:"load_profile"`
	Fingerprint *factory.TopologyFingerprint `json:"fingerprint,omitempty"`
}

// NoveltyCorpusRecord is what a freeze records about its novelty corpus.
type NoveltyCorpusRecord struct {
	NearDuplicateThreshold float64 `json:"near_duplicate_threshold"`
	ReferenceSetSHA256     string  `json:"reference_set_sha256"`
	ReferenceSetSize       int     `json:"reference_set_size"`
	HistoricalWorldsSHA256 string  `json:"historical_worlds_sha256"`
	HistoricalWorldsCount  int     `json:"historical_worlds_count"`
	PriorSelectionCount    int     `json:"prior_selection_count"`
	PriorSelectionsSHA256  string  `json:"prior_selections_sha256"`
}

// RejectedCandidate is an ELIGIBLE candidate ranked above the selected one
// that the novelty gate rejected.
type RejectedCandidate struct {
	CandidateID string `json:"candidate_id"`
	DrawRank    int    `json:"draw_rank"`
	Reason      string `json:"reason"`
	Detail      string `json:"detail,omitempty"`
}

// SelectedV2 is the freeze's one selected candidate.
type SelectedV2 struct {
	Selected
	DrawRank              int                         `json:"draw_rank"`
	Fingerprint           factory.TopologyFingerprint `json:"fingerprint"`
	NearestWorld          string                      `json:"nearest_world"`
	NearestWorldSource    string                      `json:"nearest_world_source"`
	NearestDuplicateScore float64                     `json:"nearest_duplicate_score"`
	NoveltyScore          float64                     `json:"novelty_score"`
}

// FreezeV2 is one generation's sealed v2 selection: a pure function of the
// sealed authority, the generation and the build runtime. It carries no
// timestamp and re-derives byte for byte.
type FreezeV2 struct {
	Schema                      string              `json:"schema"`
	SelectorVersion             string              `json:"selector_version"`
	SelectorConfigSHA256        string              `json:"selector_config_sha256"`
	Program                     string              `json:"program"`
	CampaignID                  string              `json:"campaign_id"`
	CampaignGeneration          int64               `json:"campaign_generation"`
	Block                       string              `json:"block"`
	BlockKind                   string              `json:"block_kind"`
	Cell                        CellV2              `json:"cell"`
	SelectionMode               string              `json:"selection_mode"`
	QualificationMode           string              `json:"qualification_mode"`
	RuntimeCohortID             string              `json:"runtime_cohort_id"`
	DatasetQualityContract      string              `json:"dataset_quality_contract"`
	TelemetryCompletenessSchema string              `json:"telemetry_completeness_schema"`
	ProvenanceSchema            string              `json:"provenance_schema"`
	GenerationConfigVersion     string              `json:"generation_config_version"`
	WorldSchemaVersion          string              `json:"world_schema_version"`
	LoadTargetDerivation        string              `json:"load_target_derivation"`
	LoadEvidenceRule            string              `json:"load_evidence_rule"`
	RegimeQualification         string              `json:"regime_qualification_schema"`
	Runtime                     Runtime             `json:"runtime"`
	Deployment                  Deployment          `json:"deployment"`
	SeedDomain                  SeedDomain          `json:"seed_domain"`
	ExcludedSeeds               []int64             `json:"excluded_seeds"`
	SeedsPerCell                int                 `json:"seeds_per_cell"`
	EligibilityDerivation       []string            `json:"eligibility_derivation"`
	NoveltyCorpus               NoveltyCorpusRecord `json:"novelty_corpus"`
	PriorSelections             []PriorSelection    `json:"prior_selections"`
	Candidates                  []CandidateRecordV2 `json:"candidates"`
	SkippedSeeds                []SkippedSeed       `json:"skipped_seeds"`
	CandidateCount              int                 `json:"candidate_count"`
	EligibleCount               int                 `json:"eligible_count"`
	NovelEligibleCount          int                 `json:"novel_eligible_count"`
	RejectedBeforeSelected      []RejectedCandidate `json:"rejected_before_selected"`
	Selected                    SelectedV2          `json:"selected"`
}

func hashOfV2(parts ...string) [32]byte {
	var b bytes.Buffer
	b.WriteString(SelectorVersionV2)
	for _, p := range parts {
		b.WriteByte('|')
		b.WriteString(p)
	}

	return sha256.Sum256(b.Bytes())
}

// SeedAtV2 is the k-th derived seed of generation g's cell.
func SeedAtV2(c SelectorConfigV2, r Runtime, g int64, regime string, k int) int64 {
	h := hashOfV2("seed", c.CampaignID, r.GeneratorSHA, gen(g), regime, "k"+strconv.Itoa(k))

	return c.SeedDomain.Start + int64(binary.BigEndian.Uint64(h[:8])%uint64(c.SeedDomain.Size))
}

func candidateKeysV2(c SelectorConfigV2, r Runtime, g int64, regime string, seed int64, profile string) (candidateID, episodeID, drawKey string) {
	s := strconv.FormatInt(seed, 10)
	e := hashOfV2("episode", c.CampaignID, r.GeneratorSHA, gen(g), regime, s, profile)
	d := hashOfV2("draw", c.CampaignID, r.GeneratorSHA, gen(g), regime, s, profile)

	return fmt.Sprintf("%s-G%06d-%s-%d-%s", c.CampaignID, g, regime, seed, profile), "ep-" + hex.EncodeToString(e[:])[:20], hex.EncodeToString(d[:])
}

func v1Shape(c SelectorConfigV2) SelectorConfig {
	return SelectorConfig{
		CampaignID: c.CampaignID, WorldSchemaVersion: c.WorldSchemaVersion,
		GenerationConfigVersion: c.GenerationConfigVersion, Deployment: c.Deployment,
	}
}

// EpisodeWorldV2 is the targets-file episode world of a v2 candidate:
// exactly what arena-gate will generate and deploy.
func EpisodeWorldV2(c SelectorConfigV2, r Runtime, regime string, seed int64, profile string) liveworld.EpisodeSpec {
	return EpisodeWorld(v1Shape(c), r, regime, seed, profile)
}

// generationInputV2 is exactly the generation input arena-gate deploys
// (fault/live EpisodeWorld.GenerationInput); the selector cross-checks the
// resulting world bundle SHA against StaticAdmission's.
func generationInputV2(c SelectorConfigV2, r Runtime, regime string, seed int64, profile string) worldgen.GenerationInput {
	return worldgen.GenerationInput{
		Seed: seed, Regime: regime, GeneratorSHA: r.GeneratorSHA,
		WorldSchemaVersion: c.WorldSchemaVersion, GenerationConfigVersion: c.GenerationConfigVersion,
		LoadProfile: worldgen.HealthyLoadProfile(profile), TraceSink: true,
	}
}

// judgeV2 applies the unchanged v1 eligibility rule to one candidate under
// v2 identities. The v1 judge is not modified; a test proves both give the
// same verdict for the same world.
func judgeV2(c SelectorConfigV2, r Runtime, g int64, regime string, k int, seed int64, profile string, q factory.WorldQualification) CandidateRecordV2 {
	candidateID, episodeID, drawKey := candidateKeysV2(c, r, g, regime, seed, profile)
	rec := CandidateRecord{
		CandidateID: candidateID, EpisodeID: episodeID, Regime: regime, Counter: k, Seed: seed, LoadProfile: profile,
		WorldOutcome: q.Outcome, CapacitySafe: q.CapacitySafe, SafePeakMilliRPS: q.SafePeakMilliRPS,
		ServiceCount: q.ServiceCount, AsyncProvider: q.AsyncTopo,
	}
	done := func() CandidateRecordV2 { return CandidateRecordV2{CandidateRecord: rec} }
	if q.Outcome != factory.WorldEmitted {
		rec.Verdict, rec.Detail = VerdictWorldFailClosed, q.FailClosedClass

		return done()
	}
	var v *factory.ProfileVerdict
	for i := range q.Profiles {
		if q.Profiles[i].Profile == profile {
			v = &q.Profiles[i]
		}
	}
	if v == nil {
		rec.Verdict, rec.Detail = VerdictProfileIneligible, "profile not qualified"

		return done()
	}
	rec.ProfileStatus, rec.CapacityAdmitted = v.Status, v.CapacityAdmitted
	rec.TargetMilliRPS, rec.TargetPeakMilliRPS = v.TargetMilliRPS, v.TargetPeakMilliRPS
	switch {
	case !q.CapacitySafe:
		rec.Verdict, rec.Detail = VerdictWorldNotCapacitySafe, trimDetail(fmt.Sprint(q.CapacityViolations))

		return done()
	case v.Status == factory.ProfileStatusNotApplicable:
		rec.Verdict, rec.Detail = VerdictProfileNotApplicable, v.Reason

		return done()
	case v.Status != factory.ProfileStatusEligible:
		rec.Verdict, rec.Detail = VerdictProfileIneligible, v.Reason

		return done()
	case !v.CapacityAdmitted:
		rec.Verdict = VerdictProfileCapacityRefused

		return done()
	}
	spec := EpisodeWorld(v1Shape(c), r, regime, seed, profile)
	spec.EpisodeID = episodeID
	adm, err := spec.StaticAdmission()
	if err != nil {
		rec.Verdict, rec.Detail = VerdictDeployAdmissionRefused, trimDetail(err.Error())

		return done()
	}
	rec.DeployAdmission = &adm
	rec.Verdict, rec.DrawKey = VerdictEligible, drawKey

	return done()
}

type corpusMember struct {
	world  factory.CorpusWorld
	source string
	seed   int64 // 0 for the pre-v4 reference set (its seeds are not part of the record)
}

func baseCorpus(s SealedConfigV2) []corpusMember {
	out := make([]corpusMember, 0, len(s.Reference)+len(s.Historical.Worlds))
	for _, w := range s.Reference {
		out = append(out, corpusMember{world: w, source: NoveltySourceReference})
	}
	for _, h := range s.Historical.Worlds {
		out = append(out, corpusMember{world: factory.CorpusWorld{WorldID: h.WorldID, Fingerprint: h.Fingerprint}, source: NoveltySourceHistorical, seed: h.Seed})
	}

	return out
}

func campaignCorpus(s SealedConfigV2, prior []PriorSelection) []corpusMember {
	corpus := baseCorpus(s)
	for _, p := range prior {
		if p.NoSelection || p.Fingerprint == nil {
			continue
		}
		corpus = append(corpus, corpusMember{
			world:  factory.CorpusWorld{WorldID: p.EpisodeID, Fingerprint: *p.Fingerprint},
			source: NoveltySourceCampaign, seed: p.Seed,
		})
	}

	return corpus
}

// noveltyOf assesses one ELIGIBLE candidate's deployed world against the
// corpus and returns its record and fingerprint.
func noveltyOf(c SelectorConfigV2, r Runtime, rec CandidateRecord, corpus []corpusMember) (NoveltyRecord, factory.TopologyFingerprint, error) {
	bundle, err := worldgen.Generate(generationInputV2(c, r, rec.Regime, rec.Seed, rec.LoadProfile))
	if err != nil {
		return NoveltyRecord{}, factory.TopologyFingerprint{}, fmt.Errorf("campaign: generate %s seed %d for novelty: %w", rec.Regime, rec.Seed, err)
	}
	if rec.DeployAdmission == nil || bundle.WorldBundleSHA256 != rec.DeployAdmission.WorldBundleSHA256 {
		return NoveltyRecord{}, factory.TopologyFingerprint{}, fmt.Errorf("campaign: novelty world of %s is not the deployed world (bundle %s)", rec.CandidateID, bundle.WorldBundleSHA256)
	}
	worlds := make([]factory.CorpusWorld, len(corpus))
	sourceOf := map[string]string{}
	for i, m := range corpus {
		worlds[i] = m.world
		sourceOf[m.world.WorldID] = m.source
	}
	div, err := factory.AssessTopologyDiversity(bundle.World, rec.EpisodeID, worlds)
	if err != nil {
		return NoveltyRecord{}, factory.TopologyFingerprint{}, err
	}
	n := NoveltyRecord{
		ExactTopologyFingerprint: div.ExactTopologyFingerprint, NormalizedTopologyFingerprint: div.NormalizedTopologyFingerprint,
		NearestDuplicateScore: div.NearDuplicateScore, NoveltyScore: div.NoveltyScore, Verdict: NoveltyNovel,
	}
	if div.NearestExistingWorld != nil {
		n.NearestWorld, n.NearestWorldSource = *div.NearestExistingWorld, sourceOf[*div.NearestExistingWorld]
	}
	// The first matching rule names the verdict; the order is fixed.
	switch {
	case firstMatch(corpus, func(m corpusMember) bool { return m.seed != 0 && m.seed == rec.Seed }, &n, NoveltySeedAlreadySelected, "seed already selected"):
	case firstMatch(corpus, func(m corpusMember) bool {
		return m.world.Fingerprint.ExactTopologyFingerprint == div.ExactTopologyFingerprint
	}, &n, NoveltyExactDuplicate, "exact topology"):
	case firstMatch(corpus, func(m corpusMember) bool {
		return m.world.Fingerprint.NormalizedTopologyFingerprint == div.NormalizedTopologyFingerprint
	}, &n, NoveltyNormalizedDuplicate, "normalized topology"):
	case n.NearestWorld != "" && n.NearestDuplicateScore >= c.Novelty.NearDuplicateThreshold:
		n.Verdict = NoveltyNearDuplicate
		n.Detail = fmt.Sprintf("similarity %.6f to %s (%s) >= %v", n.NearestDuplicateScore, n.NearestWorld, n.NearestWorldSource, c.Novelty.NearDuplicateThreshold)
	}

	return n, div.TopologyFingerprint, nil
}

func firstMatch(corpus []corpusMember, match func(corpusMember) bool, n *NoveltyRecord, verdict, what string) bool {
	for _, m := range corpus {
		if match(m) {
			n.Verdict, n.Detail = verdict, fmt.Sprintf("%s of %s (%s)", what, m.world.WorldID, m.source)

			return true
		}
	}

	return false
}

type seedSlot struct {
	k    int
	seed int64
}

// cellSeeds derives generation g's distinct non-excluded seeds.
func cellSeeds(c SelectorConfigV2, r Runtime, g int64, regime string) ([]seedSlot, []SkippedSeed, error) {
	excluded := map[int64]bool{}
	for _, s := range c.ExcludedSeeds {
		excluded[s] = true
	}
	seen := map[int64]bool{}
	var slots []seedSlot
	skipped := []SkippedSeed{}
	for k := 0; len(slots) < c.SeedsPerCell; k++ {
		if k >= c.SeedsPerCell*seedCounterMultiplierV2 {
			return nil, nil, fmt.Errorf("%w: G%d %s: no %d distinct seeds within %d counters", ErrInvalidSelectionInput, g, regime, c.SeedsPerCell, k)
		}
		seed := SeedAtV2(c, r, g, regime, k)
		switch {
		case excluded[seed]:
			skipped = append(skipped, SkippedSeed{regime, k, seed, SkipExcludedSeed})

			continue
		case seen[seed]:
			skipped = append(skipped, SkippedSeed{regime, k, seed, SkipDuplicateSeed})

			continue
		}
		seen[seed] = true
		slots = append(slots, seedSlot{k, seed})
	}

	return slots, skipped, nil
}

func (s SealedConfigV2) check(r Runtime) error {
	if err := s.Config.Validate(); err != nil {
		return err
	}
	if sum := sha256.Sum256(s.Raw); hex.EncodeToString(sum[:]) != s.SHA256 {
		return fmt.Errorf("%w: sealed v2 config bytes do not match their SHA-256", ErrInvalidSelectionInput)
	}

	return r.validate()
}

func judgeSlot(c SelectorConfigV2, r Runtime, g int64, cell CellV2, slot seedSlot) (CandidateRecordV2, error) {
	q, err := factory.QualifyWorld(factory.RegimeQualificationConfig{GeneratorSHA: r.GeneratorSHA, WorldSchemaVersion: c.WorldSchemaVersion}, cell.Regime, slot.seed)
	if err != nil {
		return CandidateRecordV2{}, fmt.Errorf("campaign: qualify %s seed %d: %w", cell.Regime, slot.seed, err)
	}

	return judgeV2(c, r, g, cell.Regime, slot.k, slot.seed, cell.LoadProfile, q), nil
}

// winnerV2 is generation g's selection given the earlier selections, found
// lazily in draw-key order. It equals the full evaluation's selection by
// construction (the ELIGIBLE and NOVEL candidate with the smallest draw
// key); TestLazyWinnerEqualsFullSelection proves it on the sealed config.
func winnerV2(s SealedConfigV2, r Runtime, g int64, prior []PriorSelection) (PriorSelection, error) {
	c := s.Config
	cell, err := c.CellFor(g)
	if err != nil {
		return PriorSelection{}, err
	}
	slots, _, err := cellSeeds(c, r, g, cell.Regime)
	if err != nil {
		return PriorSelection{}, err
	}
	type keyed struct {
		slot seedSlot
		key  string
	}
	order := make([]keyed, len(slots))
	for i, sl := range slots {
		_, _, key := candidateKeysV2(c, r, g, cell.Regime, sl.seed, cell.LoadProfile)
		order[i] = keyed{sl, key}
	}
	sort.Slice(order, func(i, j int) bool { return order[i].key < order[j].key })
	corpus := campaignCorpus(s, prior)
	for _, o := range order {
		rec, err := judgeSlot(c, r, g, cell, o.slot)
		if err != nil {
			return PriorSelection{}, err
		}
		if rec.Verdict != VerdictEligible {
			continue
		}
		n, fp, err := noveltyOf(c, r, rec.CandidateRecord, corpus)
		if err != nil {
			return PriorSelection{}, err
		}
		if n.Verdict == NoveltyNovel {
			f := fp

			return PriorSelection{Generation: g, CandidateID: rec.CandidateID, EpisodeID: rec.EpisodeID, Seed: rec.Seed,
				Regime: cell.Regime, LoadProfile: cell.LoadProfile, Fingerprint: &f}, nil
		}
	}

	return PriorSelection{Generation: g, NoSelection: true, Regime: cell.Regime, LoadProfile: cell.LoadProfile}, nil
}

// PriorSelectionsV2 re-derives the selections of generations 1..g-1. It
// reads only the sealed authority and the runtime: never a live outcome.
func PriorSelectionsV2(s SealedConfigV2, g int64, r Runtime) ([]PriorSelection, error) {
	if err := s.check(r); err != nil {
		return nil, err
	}
	prior := []PriorSelection{}
	for h := int64(1); h < g; h++ {
		p, err := winnerV2(s, r, h, prior)
		if err != nil {
			return nil, err
		}
		prior = append(prior, p)
	}

	return prior, nil
}

// ErrSelectionEmpty reports a generation whose cell had no ELIGIBLE and
// NOVEL candidate. It is never answered with a fallback.
var ErrSelectionEmpty = fmt.Errorf("%w: no eligible and novel candidate in the sealed cell", ErrNoEligibleCandidate)

// SelectV2 draws generation g of a sealed v2 campaign. It re-derives the
// earlier selections, evaluates every candidate of g's cell, and writes
// nothing.
func SelectV2(s SealedConfigV2, g int64, r Runtime) (FreezeV2, error) {
	prior, err := PriorSelectionsV2(s, g, r)
	if err != nil {
		return FreezeV2{}, err
	}

	return selectWithPrior(s, g, r, prior)
}

// SelectCampaignV2 derives generations 1..through in one pass. Entry g-1
// is G(g)'s freeze, or nil when its cell was empty (empties[g] is set).
// It is the offline preview: complete before any live outcome exists.
func SelectCampaignV2(s SealedConfigV2, r Runtime, through int64) ([]*FreezeV2, map[int64]bool, error) {
	if err := s.check(r); err != nil {
		return nil, nil, err
	}
	if through < 1 || through > int64(len(s.Config.Schedule)) {
		return nil, nil, fmt.Errorf("%w: through G%d outside 1..%d", ErrInvalidSelectionInput, through, len(s.Config.Schedule))
	}
	out := make([]*FreezeV2, 0, through)
	empties := map[int64]bool{}
	prior := []PriorSelection{}
	for g := int64(1); g <= through; g++ {
		f, err := selectWithPrior(s, g, r, prior)
		switch {
		case errors.Is(err, ErrSelectionEmpty):
			cell, _ := s.Config.CellFor(g)
			empties[g] = true
			out = append(out, nil)
			prior = append(prior, PriorSelection{Generation: g, NoSelection: true, Regime: cell.Regime, LoadProfile: cell.LoadProfile})

			continue
		case err != nil:
			return nil, nil, err
		}
		fp := f.Selected.Fingerprint
		prior = append(prior, PriorSelection{Generation: g, CandidateID: f.Selected.CandidateID, EpisodeID: f.Selected.EpisodeID,
			Seed: f.Selected.Seed, Regime: f.Selected.Regime, LoadProfile: f.Selected.LoadProfile, Fingerprint: &fp})
		ff := f
		out = append(out, &ff)
	}

	return out, empties, nil
}

func selectWithPrior(s SealedConfigV2, g int64, r Runtime, prior []PriorSelection) (FreezeV2, error) {
	if err := s.check(r); err != nil {
		return FreezeV2{}, err
	}
	c := s.Config
	cell, err := c.CellFor(g)
	if err != nil {
		return FreezeV2{}, err
	}
	blk, err := c.BlockFor(g)
	if err != nil {
		return FreezeV2{}, err
	}
	if int64(len(prior)) != g-1 {
		return FreezeV2{}, fmt.Errorf("%w: G%d needs %d prior selections, got %d", ErrInvalidSelectionInput, g, g-1, len(prior))
	}
	for i, p := range prior {
		if p.Generation != int64(i+1) {
			return FreezeV2{}, fmt.Errorf("%w: prior selection %d is G%d", ErrInvalidSelectionInput, i, p.Generation)
		}
	}
	slots, skipped, err := cellSeeds(c, r, g, cell.Regime)
	if err != nil {
		return FreezeV2{}, err
	}

	// Judge every candidate (in parallel; results land by index, so the
	// freeze is independent of scheduling).
	cands := make([]CandidateRecordV2, len(slots))
	errs := make([]error, len(slots))
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.NumCPU())
	for i, sl := range slots {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, sl seedSlot) {
			defer wg.Done()
			defer func() { <-sem }()
			cands[i], errs[i] = judgeSlot(c, r, g, cell, sl)
		}(i, sl)
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return FreezeV2{}, e
		}
	}

	corpus := campaignCorpus(s, prior)
	var eligible []int
	for i := range cands {
		if cands[i].Verdict == VerdictEligible {
			eligible = append(eligible, i)
		}
	}
	sort.Slice(eligible, func(a, b int) bool { return cands[eligible[a]].DrawKey < cands[eligible[b]].DrawKey })
	fps := map[int]factory.TopologyFingerprint{}
	novel := 0
	for rank, i := range eligible {
		n, fp, err := noveltyOf(c, r, cands[i].CandidateRecord, corpus)
		if err != nil {
			return FreezeV2{}, err
		}
		nn := n
		cands[i].DrawRank, cands[i].Novelty, fps[i] = rank+1, &nn, fp
		if n.Verdict == NoveltyNovel {
			novel++
		}
	}

	f := FreezeV2{
		Schema: FreezeSchemaV2, SelectorVersion: SelectorVersionV2, SelectorConfigSHA256: s.SHA256,
		Program: c.Program, CampaignID: c.CampaignID, CampaignGeneration: g, Block: blk.Name, BlockKind: blk.Kind, Cell: cell,
		SelectionMode: string(factory.SelectionCampaignSampling), QualificationMode: string(factory.QualificationNone),
		RuntimeCohortID: c.Cohort.ID, DatasetQualityContract: c.DatasetQualityContract,
		TelemetryCompletenessSchema: c.TelemetryCompletenessSchema, ProvenanceSchema: c.ProvenanceSchema,
		GenerationConfigVersion: c.GenerationConfigVersion, WorldSchemaVersion: c.WorldSchemaVersion,
		LoadTargetDerivation: worldgen.LoadTargetDerivation, LoadEvidenceRule: worldgen.LoadEvidenceRule,
		RegimeQualification: factory.RegimeQualificationSchema, Runtime: r, Deployment: c.Deployment,
		SeedDomain: c.SeedDomain, ExcludedSeeds: append([]int64{}, c.ExcludedSeeds...), SeedsPerCell: c.SeedsPerCell,
		EligibilityDerivation: EligibilityDerivationV2,
		NoveltyCorpus: NoveltyCorpusRecord{
			NearDuplicateThreshold: c.Novelty.NearDuplicateThreshold,
			ReferenceSetSHA256:     c.Novelty.ReferenceSetSHA256, ReferenceSetSize: len(s.Reference),
			HistoricalWorldsSHA256: c.Novelty.HistoricalWorldsSHA256, HistoricalWorldsCount: len(s.Historical.Worlds),
			PriorSelectionCount: len(prior), PriorSelectionsSHA256: PriorSelectionsDigest(prior),
		},
		PriorSelections: append([]PriorSelection{}, prior...), Candidates: cands, SkippedSeeds: skipped,
		CandidateCount: len(cands), EligibleCount: len(eligible), NovelEligibleCount: novel,
		RejectedBeforeSelected: []RejectedCandidate{},
	}
	for _, i := range eligible {
		cand := cands[i]
		if cand.Novelty.Verdict != NoveltyNovel {
			f.RejectedBeforeSelected = append(f.RejectedBeforeSelected, RejectedCandidate{
				CandidateID: cand.CandidateID, DrawRank: cand.DrawRank, Reason: cand.Novelty.Verdict, Detail: cand.Novelty.Detail,
			})

			continue
		}
		f.Selected = SelectedV2{
			Selected: Selected{
				CandidateID: cand.CandidateID, EpisodeID: cand.EpisodeID, Seed: cand.Seed, Regime: cand.Regime,
				LoadProfile: cand.LoadProfile, TargetMilliRPS: cand.TargetMilliRPS, TargetPeakMilliRPS: cand.TargetPeakMilliRPS,
				SafePeakMilliRPS: cand.SafePeakMilliRPS, WorldBundleSHA256: cand.DeployAdmission.WorldBundleSHA256,
				MaterializedBundleSHA256: cand.DeployAdmission.MaterializedBundleSHA256, DrawKey: cand.DrawKey,
			},
			DrawRank: cand.DrawRank, Fingerprint: fps[i], NearestWorld: cand.Novelty.NearestWorld,
			NearestWorldSource: cand.Novelty.NearestWorldSource, NearestDuplicateScore: cand.Novelty.NearestDuplicateScore,
			NoveltyScore: cand.Novelty.NoveltyScore,
		}

		return f, nil
	}

	return FreezeV2{}, fmt.Errorf("%w: campaign %s G%d (%s/%s): %d eligible, %d novel of %d candidates",
		ErrSelectionEmpty, c.CampaignID, g, cell.Regime, cell.LoadProfile, len(eligible), novel, len(cands))
}

// PriorSelectionsDigest is the SHA-256 of a prior-selection list's
// canonical JSON.
func PriorSelectionsDigest(p []PriorSelection) string {
	if p == nil {
		p = []PriorSelection{}
	}
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

// Encode is the v2 freeze's canonical bytes; its SHA-256 is the freeze SHA.
func (f FreezeV2) Encode() ([]byte, string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(f); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buf.Bytes())

	return buf.Bytes(), hex.EncodeToString(sum[:]), nil
}

// DecodeFreezeV2 strictly decodes a v2 freeze.
func DecodeFreezeV2(raw []byte) (FreezeV2, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f FreezeV2
	if err := dec.Decode(&f); err != nil {
		return FreezeV2{}, fmt.Errorf("%w: %v", ErrInvalidFreeze, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return FreezeV2{}, fmt.Errorf("%w: trailing data", ErrInvalidFreeze)
	}
	if f.Schema != FreezeSchemaV2 {
		return FreezeV2{}, fmt.Errorf("%w: schema %q is not a v2 campaign selection freeze (%s)", ErrInvalidFreeze, f.Schema, FreezeSchemaV2)
	}

	return f, nil
}
