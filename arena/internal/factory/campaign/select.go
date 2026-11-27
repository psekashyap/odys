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
	"regexp"
	"sort"
	"strconv"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ErrInvalidSelectionInput reports a selection request the selector refuses.
var ErrInvalidSelectionInput = errors.New("campaign: invalid selection input")

// ErrNoEligibleCandidate reports a generation whose tranche admitted no
// candidate: it yields no episode, and never a fallback.
var ErrNoEligibleCandidate = errors.New("campaign: no eligible candidate")

// Candidate verdicts. Only ELIGIBLE candidates enter the draw.
const (
	VerdictEligible                 = "ELIGIBLE"
	VerdictWorldFailClosed          = "WORLD_FAIL_CLOSED"
	VerdictWorldNotCapacitySafe     = "WORLD_NOT_CAPACITY_SAFE"
	VerdictProfileIneligible        = "PROFILE_INELIGIBLE"
	VerdictProfileNotApplicable     = "PROFILE_NOT_APPLICABLE"
	VerdictProfileCapacityRefused   = "PROFILE_CAPACITY_NOT_ADMITTED"
	VerdictDeployAdmissionRefused   = "DEPLOY_STATIC_ADMISSION_REFUSED"
	SkipExcludedSeed                = "EXCLUDED_SEED"
	SkipDuplicateSeed               = "DUPLICATE_SEED"
	maxCountersPerRegimeMultiplier  = 8
	eligibilityDetailLimit          = 240
	selectorHashDomain              = SelectorVersion
	deployAdmissionEvidenceStepName = "liveworld.EpisodeSpec.StaticAdmission"
)

// EligibilityDerivation is the rule every candidate is judged by, recorded
// verbatim in each freeze.
var EligibilityDerivation = []string{
	"seed(g, regime, k) = seed_domain.start + uint64(sha256(\"" + selectorHashDomain + "|seed|<campaign_id>|<generator_sha>|g<g>|<regime>|k<k>\")[0:8]) mod seed_domain.size, for k = 0, 1, ... until seeds_per_regime distinct non-excluded seeds",
	"factory.QualifyWorld (the five-regime qualification rule, unchanged): the world is EMITTED and capacity-safe, and the profile is ELIGIBLE and capacity-admitted",
	deployAdmissionEvidenceStepName + ": the deploy path's cluster-free admission of the exact episode spec (generation, deployment profile, materialization within the declared cluster's safe limit, load-profile deploy plan)",
	"draw_key = sha256(\"" + selectorHashDomain + "|draw|<campaign_id>|<generator_sha>|g<g>|<regime>|<seed>|<load_profile>\"); the ELIGIBLE candidate with the smallest draw_key is selected",
	"episode_id = \"ep-\" + sha256(\"" + selectorHashDomain + "|episode|<campaign_id>|<generator_sha>|g<g>|<regime>|<seed>|<load_profile>\")[0:20 hex]",
	"no live outcome, telemetry or scientific verdict is read",
}

// Runtime is the build-bound part of the selection inputs: the generator
// SHA of the build (its vcs.revision) and the runtime image it deploys.
type Runtime struct {
	GeneratorSHA         string `json:"generator_sha"`
	ArenaImageRepository string `json:"arena_image_repository"`
	ArenaImageDigest     string `json:"arena_image_digest"`
}

var (
	gitSHAPattern   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	repoPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,254}[a-z0-9]$`)
	sha256HexRegexp = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (r Runtime) validate() error {
	if !gitSHAPattern.MatchString(r.GeneratorSHA) || !repoPattern.MatchString(r.ArenaImageRepository) || !digestPattern.MatchString(r.ArenaImageDigest) {
		return fmt.Errorf("%w: runtime generator_sha %q / image %q@%q", ErrInvalidSelectionInput, r.GeneratorSHA, r.ArenaImageRepository, r.ArenaImageDigest)
	}

	return nil
}

// CandidateRecord is one evaluated candidate.
type CandidateRecord struct {
	CandidateID string `json:"candidate_id"`
	EpisodeID   string `json:"episode_id"`
	Regime      string `json:"regime"`
	Counter     int    `json:"counter"`
	Seed        int64  `json:"seed"`
	LoadProfile string `json:"load_profile"`
	Verdict     string `json:"verdict"`
	Detail      string `json:"detail,omitempty"`

	WorldOutcome       string `json:"world_outcome"`
	CapacitySafe       bool   `json:"capacity_safe"`
	ProfileStatus      string `json:"profile_status,omitempty"`
	CapacityAdmitted   bool   `json:"capacity_admitted"`
	SafePeakMilliRPS   int64  `json:"safe_peak_milli_rps,omitempty"`
	TargetMilliRPS     int64  `json:"target_milli_rps,omitempty"`
	TargetPeakMilliRPS int64  `json:"target_peak_milli_rps,omitempty"`
	ServiceCount       int    `json:"service_count,omitempty"`
	AsyncProvider      string `json:"async_provider,omitempty"`

	DeployAdmission *liveworld.StaticAdmission `json:"deploy_admission,omitempty"`
	DrawKey         string                     `json:"draw_key,omitempty"`
}

// SkippedSeed is a derived seed the selector did not evaluate.
type SkippedSeed struct {
	Regime  string `json:"regime"`
	Counter int    `json:"counter"`
	Seed    int64  `json:"seed"`
	Reason  string `json:"reason"`
}

// Selected is the freeze's one selected candidate: the episode a
// CAMPAIGN_SAMPLING run must be exactly.
type Selected struct {
	CandidateID              string `json:"candidate_id"`
	EpisodeID                string `json:"episode_id"`
	Seed                     int64  `json:"seed"`
	Regime                   string `json:"regime"`
	LoadProfile              string `json:"load_profile"`
	TargetMilliRPS           int64  `json:"target_milli_rps"`
	TargetPeakMilliRPS       int64  `json:"target_peak_milli_rps"`
	SafePeakMilliRPS         int64  `json:"safe_peak_milli_rps"`
	WorldBundleSHA256        string `json:"world_bundle_sha256"`
	MaterializedBundleSHA256 string `json:"materialized_bundle_sha256"`
	DrawKey                  string `json:"draw_key"`
}

// Freeze is one generation's sealed selection. It is a pure function of its
// sealed inputs and carries no timestamp, so it re-derives byte for byte.
type Freeze struct {
	Schema                  string     `json:"schema"`
	SelectorVersion         string     `json:"selector_version"`
	SelectorConfigSHA256    string     `json:"selector_config_sha256"`
	Program                 string     `json:"program"`
	CampaignID              string     `json:"campaign_id"`
	CampaignGeneration      int64      `json:"campaign_generation"`
	SelectionMode           string     `json:"selection_mode"`
	QualificationMode       string     `json:"qualification_mode"`
	RuntimeCohortID         string     `json:"runtime_cohort_id"`
	DatasetQualityContract  string     `json:"dataset_quality_contract"`
	GenerationConfigVersion string     `json:"generation_config_version"`
	WorldSchemaVersion      string     `json:"world_schema_version"`
	LoadTargetDerivation    string     `json:"load_target_derivation"`
	LoadEvidenceRule        string     `json:"load_evidence_rule"`
	RegimeQualification     string     `json:"regime_qualification_schema"`
	Runtime                 Runtime    `json:"runtime"`
	Deployment              Deployment `json:"deployment"`
	SeedDomain              SeedDomain `json:"seed_domain"`
	Tranche                 Tranche    `json:"tranche"`
	EligibilityDerivation   []string   `json:"eligibility_derivation"`

	Candidates     []CandidateRecord `json:"candidates"`
	SkippedSeeds   []SkippedSeed     `json:"skipped_seeds"`
	CandidateCount int               `json:"candidate_count"`
	EligibleCount  int               `json:"eligible_count"`
	Selected       Selected          `json:"selected"`
}

func hashOf(parts ...string) [32]byte {
	var b bytes.Buffer
	b.WriteString(selectorHashDomain)
	for _, p := range parts {
		b.WriteByte('|')
		b.WriteString(p)
	}

	return sha256.Sum256(b.Bytes())
}

func gen(g int64) string { return "g" + strconv.FormatInt(g, 10) }

// SeedAt is the k-th derived seed of regime in generation g.
func SeedAt(c SelectorConfig, r Runtime, g int64, regime string, k int) int64 {
	h := hashOf("seed", c.CampaignID, r.GeneratorSHA, gen(g), regime, "k"+strconv.Itoa(k))

	return c.SeedDomain.Start + int64(binary.BigEndian.Uint64(h[:8])%uint64(c.SeedDomain.Size))
}

func candidateKeys(c SelectorConfig, r Runtime, g int64, regime string, seed int64, profile string) (episodeID, drawKey string) {
	s := strconv.FormatInt(seed, 10)
	e := hashOf("episode", c.CampaignID, r.GeneratorSHA, gen(g), regime, s, profile)
	d := hashOf("draw", c.CampaignID, r.GeneratorSHA, gen(g), regime, s, profile)

	return "ep-" + hex.EncodeToString(e[:])[:20], hex.EncodeToString(d[:])
}

func trimDetail(s string) string {
	if len(s) > eligibilityDetailLimit {
		return s[:eligibilityDetailLimit]
	}

	return s
}

// EpisodeWorld is the targets-file episode world of a candidate: exactly
// what arena-gate will generate and deploy.
func EpisodeWorld(c SelectorConfig, r Runtime, regime string, seed int64, profile string) liveworld.EpisodeSpec {
	return liveworld.EpisodeSpec{
		Seed: seed, Regime: regime, GeneratorSHA: r.GeneratorSHA,
		WorldSchemaVersion: c.WorldSchemaVersion, GenerationConfigVersion: c.GenerationConfigVersion,
		LoadProfile: profile, ProfileName: c.Deployment.ProfileName,
		ArenaImageRepository: r.ArenaImageRepository, ArenaImageDigest: r.ArenaImageDigest,
		ClusterCPUMilli: c.Deployment.ClusterCPUMilli, ClusterMemoryMiB: c.Deployment.ClusterMemoryMiB,
		ClusterPods: c.Deployment.ClusterPods, TraceSink: true, LoadProfileTraffic: true,
	}
}

// Select draws generation g of the sealed campaign. It reads nothing but
// its arguments and the generator, and writes nothing.
func Select(sealed SealedConfig, generation int64, r Runtime) (Freeze, error) {
	c := sealed.Config
	if err := c.Validate(); err != nil {
		return Freeze{}, err
	}
	if sum := sha256.Sum256(sealed.Raw); hex.EncodeToString(sum[:]) != sealed.SHA256 {
		return Freeze{}, fmt.Errorf("%w: sealed config bytes do not match their SHA-256", ErrInvalidSelectionInput)
	}
	if err := r.validate(); err != nil {
		return Freeze{}, err
	}
	tranche, err := c.TrancheFor(generation)
	if err != nil {
		return Freeze{}, err
	}

	f := Freeze{
		Schema: FreezeSchema, SelectorVersion: SelectorVersion, SelectorConfigSHA256: sealed.SHA256,
		Program: c.Program, CampaignID: c.CampaignID, CampaignGeneration: generation,
		SelectionMode: string(factory.SelectionCampaignSampling), QualificationMode: string(factory.QualificationNone),
		RuntimeCohortID: c.RuntimeCohortID, DatasetQualityContract: c.DatasetQualityContract,
		GenerationConfigVersion: c.GenerationConfigVersion, WorldSchemaVersion: c.WorldSchemaVersion,
		LoadTargetDerivation: worldgen.LoadTargetDerivation, LoadEvidenceRule: worldgen.LoadEvidenceRule,
		RegimeQualification: factory.RegimeQualificationSchema,
		Runtime:             r, Deployment: c.Deployment, SeedDomain: c.SeedDomain, Tranche: tranche,
		EligibilityDerivation: EligibilityDerivation, Candidates: []CandidateRecord{}, SkippedSeeds: []SkippedSeed{},
	}
	excluded := map[int64]bool{}
	for _, s := range c.ExcludedSeeds {
		excluded[s] = true
	}
	seen := map[int64]bool{}
	qcfg := factory.RegimeQualificationConfig{GeneratorSHA: r.GeneratorSHA, WorldSchemaVersion: c.WorldSchemaVersion}

	var best *CandidateRecord
	for _, regime := range tranche.Regimes {
		taken := 0
		for k := 0; taken < tranche.SeedsPerRegime; k++ {
			if k >= tranche.SeedsPerRegime*maxCountersPerRegimeMultiplier {
				return Freeze{}, fmt.Errorf("%w: regime %s: no %d distinct seeds within %d counters", ErrInvalidSelectionInput, regime, tranche.SeedsPerRegime, k)
			}
			seed := SeedAt(c, r, generation, regime, k)
			switch {
			case excluded[seed]:
				f.SkippedSeeds = append(f.SkippedSeeds, SkippedSeed{regime, k, seed, SkipExcludedSeed})

				continue
			case seen[seed]:
				f.SkippedSeeds = append(f.SkippedSeeds, SkippedSeed{regime, k, seed, SkipDuplicateSeed})

				continue
			}
			seen[seed] = true
			taken++
			q, err := factory.QualifyWorld(qcfg, regime, seed)
			if err != nil {
				return Freeze{}, fmt.Errorf("campaign: qualify %s seed %d: %w", regime, seed, err)
			}
			for _, profile := range tranche.LoadProfiles {
				rec := judge(c, r, generation, regime, k, seed, profile, q)
				f.Candidates = append(f.Candidates, rec)
				if rec.Verdict == VerdictEligible {
					f.EligibleCount++
					if best == nil || rec.DrawKey < best.DrawKey {
						cp := rec
						best = &cp
					}
				}
			}
		}
	}
	f.CandidateCount = len(f.Candidates)
	if best == nil {
		return Freeze{}, fmt.Errorf("%w: campaign %s generation %d: 0 of %d candidates eligible", ErrNoEligibleCandidate, c.CampaignID, generation, f.CandidateCount)
	}
	f.Selected = Selected{
		CandidateID: best.CandidateID, EpisodeID: best.EpisodeID, Seed: best.Seed, Regime: best.Regime,
		LoadProfile: best.LoadProfile, TargetMilliRPS: best.TargetMilliRPS, TargetPeakMilliRPS: best.TargetPeakMilliRPS,
		SafePeakMilliRPS: best.SafePeakMilliRPS, WorldBundleSHA256: best.DeployAdmission.WorldBundleSHA256,
		MaterializedBundleSHA256: best.DeployAdmission.MaterializedBundleSHA256, DrawKey: best.DrawKey,
	}

	return f, nil
}

// judge applies the eligibility derivation to one (regime, seed, profile).
func judge(c SelectorConfig, r Runtime, g int64, regime string, k int, seed int64, profile string, q factory.WorldQualification) CandidateRecord {
	episodeID, drawKey := candidateKeys(c, r, g, regime, seed, profile)
	rec := CandidateRecord{
		CandidateID: fmt.Sprintf("%s-G%06d-%s-%d-%s", c.CampaignID, g, regime, seed, profile),
		EpisodeID:   episodeID, Regime: regime, Counter: k, Seed: seed, LoadProfile: profile,
		WorldOutcome: q.Outcome, CapacitySafe: q.CapacitySafe, SafePeakMilliRPS: q.SafePeakMilliRPS,
		ServiceCount: q.ServiceCount, AsyncProvider: q.AsyncTopo,
	}
	if q.Outcome != factory.WorldEmitted {
		rec.Verdict, rec.Detail = VerdictWorldFailClosed, q.FailClosedClass

		return rec
	}
	var v *factory.ProfileVerdict
	for i := range q.Profiles {
		if q.Profiles[i].Profile == profile {
			v = &q.Profiles[i]
		}
	}
	if v == nil {
		rec.Verdict, rec.Detail = VerdictProfileIneligible, "profile not qualified"

		return rec
	}
	rec.ProfileStatus, rec.CapacityAdmitted = v.Status, v.CapacityAdmitted
	rec.TargetMilliRPS, rec.TargetPeakMilliRPS = v.TargetMilliRPS, v.TargetPeakMilliRPS
	switch {
	case !q.CapacitySafe:
		rec.Verdict, rec.Detail = VerdictWorldNotCapacitySafe, trimDetail(fmt.Sprint(q.CapacityViolations))

		return rec
	case v.Status == factory.ProfileStatusNotApplicable:
		rec.Verdict, rec.Detail = VerdictProfileNotApplicable, v.Reason

		return rec
	case v.Status != factory.ProfileStatusEligible:
		rec.Verdict, rec.Detail = VerdictProfileIneligible, v.Reason

		return rec
	case !v.CapacityAdmitted:
		rec.Verdict = VerdictProfileCapacityRefused

		return rec
	}
	spec := EpisodeWorld(c, r, regime, seed, profile)
	spec.EpisodeID = episodeID
	adm, err := spec.StaticAdmission()
	if err != nil {
		rec.Verdict, rec.Detail = VerdictDeployAdmissionRefused, trimDetail(err.Error())

		return rec
	}
	rec.DeployAdmission = &adm
	rec.Verdict, rec.DrawKey = VerdictEligible, drawKey

	return rec
}

// Encode is the freeze's canonical bytes; its SHA-256 is the freeze SHA.
func (f Freeze) Encode() ([]byte, string, error) {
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

// DecodeFreeze strictly decodes a freeze.
func DecodeFreeze(raw []byte) (Freeze, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f Freeze
	if err := dec.Decode(&f); err != nil {
		return Freeze{}, fmt.Errorf("%w: %v", ErrInvalidFreeze, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Freeze{}, fmt.Errorf("%w: trailing data", ErrInvalidFreeze)
	}
	if f.Schema != FreezeSchema {
		return Freeze{}, fmt.Errorf("%w: schema %q is not a campaign selection freeze (%s)", ErrInvalidFreeze, f.Schema, FreezeSchema)
	}

	return f, nil
}

// EligibleCandidates are the freeze's eligible set, in draw order.
func (f Freeze) EligibleCandidates() []CandidateRecord {
	out := []CandidateRecord{}
	for _, c := range f.Candidates {
		if c.Verdict == VerdictEligible {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DrawKey < out[j].DrawKey })

	return out
}
