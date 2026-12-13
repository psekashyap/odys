// Package campaign is the Factory-v4 campaign candidate-selection authority.
//
// A CAMPAIGN_SAMPLING episode is never an operator-typed claim. The
// selector draws it deterministically from sealed inputs only:
//
//   - a selector configuration embedded in this package (so it is part of
//     the sealed source and build, and an operator cannot substitute one);
//   - the campaign generation;
//   - the build's own generator SHA and runtime image.
//
// It writes the whole derivation into a selection freeze: every candidate
// with its eligibility verdict, the eligible set, and the one selected
// episode. arena-gate admits a CAMPAIGN_SAMPLING episode only if two things
// hold. First, the freeze the context pins re-derives byte for byte from
// the same sealed inputs. Second, the episode it is asked to run is exactly
// the freeze's selected candidate.
//
// Eligibility is the unchanged Factory-v4 rule (factory.QualifyWorld) plus
// the deploy path's cluster-free admission (liveworld StaticAdmission)
// against the cohort's declared cluster capacity. No live outcome is ever
// read.
package campaign

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Selector identity. A freeze names the selector version that produced it;
// a verifier refuses any other (a stale selector authority).
const (
	SelectorVersion      = "arena.factory.campaign-selector.v1"
	SelectorConfigSchema = "arena.factory.campaign-selector-config.v1"
	FreezeSchema         = "arena.factory.campaign-selection-freeze.v1"
	// QualificationTranche is the only distribution claim a tranche may
	// make today: it is a bounded qualification tranche, never presented as
	// the production campaign distribution.
	QualificationTranche = "QUALIFICATION_TRANCHE_NOT_PRODUCTION_DISTRIBUTION"
)

// ErrInvalidSelectorConfig reports an unusable selector configuration.
var ErrInvalidSelectorConfig = errors.New("campaign: invalid selector config")

//go:embed configs/*.json
var sealedConfigs embed.FS

// campaignConfigFiles names the embedded configuration of each sealed
// campaign. The campaign ID is the identifier freezes, seed domains and
// evidence record, so it keeps its recorded spelling; the file has a plain
// name.
var campaignConfigFiles = map[string]string{
	"D7F4_QUALIFICATION_CAMPAIGN_V1": "qualification-campaign.json",
}

// Deployment is the cohort's declared deployment profile and cluster
// capacity: exactly the episode world's deploy inputs.
type Deployment struct {
	ProfileName      string `json:"profile_name"`
	ClusterCPUMilli  int    `json:"cluster_cpu_milli"`
	ClusterMemoryMiB int    `json:"cluster_memory_mib"`
	ClusterPods      int    `json:"cluster_pods"`
}

// SeedDomain is the campaign's sealed seed range [Start, Start+Size).
type SeedDomain struct {
	Start int64  `json:"start"`
	Size  int64  `json:"size"`
	Basis string `json:"basis"`
}

// Contains reports whether seed is in the domain.
func (d SeedDomain) Contains(seed int64) bool { return seed >= d.Start && seed-d.Start < d.Size }

// Tranche is the eligible population of a generation range.
type Tranche struct {
	Name              string   `json:"name"`
	GenerationFirst   int64    `json:"generation_first"`
	GenerationLast    int64    `json:"generation_last"`
	DistributionClaim string   `json:"distribution_claim"`
	Regimes           []string `json:"regimes"`
	LoadProfiles      []string `json:"load_profiles"`
	SeedsPerRegime    int      `json:"seeds_per_regime"`
	Rationale         string   `json:"rationale"`
}

// SelectorConfig is one campaign's sealed selection policy.
type SelectorConfig struct {
	Schema                  string     `json:"schema"`
	SelectorVersion         string     `json:"selector_version"`
	Program                 string     `json:"program"`
	CampaignID              string     `json:"campaign_id"`
	Classification          string     `json:"classification"`
	RuntimeCohortID         string     `json:"runtime_cohort_id"`
	DatasetQualityContract  string     `json:"dataset_quality_contract"`
	GenerationConfigVersion string     `json:"generation_config_version"`
	WorldSchemaVersion      string     `json:"world_schema_version"`
	Deployment              Deployment `json:"deployment"`
	SeedDomain              SeedDomain `json:"seed_domain"`
	ExcludedSeeds           []int64    `json:"excluded_seeds"`
	Tranches                []Tranche  `json:"tranches"`
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// steadyProfiles are the profiles a tranche may draw: a burst-shaped
// profile is never forced through the steady episode path.
var steadyProfiles = map[string]bool{
	string(worldgen.LoadProfileHealthyLow):           true,
	string(worldgen.LoadProfileHealthyNormal):        true,
	string(worldgen.LoadProfileHealthyHigh):          true,
	string(worldgen.LoadProfileHealthyQueuePressure): true,
	string(worldgen.LoadProfileHealthyDBPressure):    true,
}

// knownRegimes are the five Factory-v4 regimes.
var knownRegimes = map[string]bool{
	"small_sparse": true, "small_dense": true, "medium_mixed": true, "large_sparse": true, "large_dense": true,
}

// Validate checks the configuration against the running build's contracts.
func (c SelectorConfig) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidSelectorConfig, fmt.Sprintf(format, args...))
	}
	if c.Schema != SelectorConfigSchema || c.SelectorVersion != SelectorVersion {
		return bad("schema %q / selector_version %q, this selector is %s", c.Schema, c.SelectorVersion, SelectorVersion)
	}
	for _, f := range []struct{ name, v string }{
		{"program", c.Program}, {"campaign_id", c.CampaignID}, {"runtime_cohort_id", c.RuntimeCohortID},
		{"classification", c.Classification}, {"world_schema_version", c.WorldSchemaVersion},
		{"deployment.profile_name", c.Deployment.ProfileName},
	} {
		if !identifierPattern.MatchString(f.v) {
			return bad("%s %q is missing or not an identifier", f.name, f.v)
		}
	}
	if c.DatasetQualityContract != factory.DatasetQualityContract {
		return bad("dataset_quality_contract %q, this build's DQ cohort is %s", c.DatasetQualityContract, factory.DatasetQualityContract)
	}
	if c.GenerationConfigVersion != factory.GenerationConfigVersion {
		return bad("generation_config_version %q, this build generates %s", c.GenerationConfigVersion, factory.GenerationConfigVersion)
	}
	if c.Deployment.ClusterCPUMilli <= 0 || c.Deployment.ClusterMemoryMiB <= 0 || c.Deployment.ClusterPods <= 0 {
		return bad("deployment cluster capacity must be positive")
	}
	if c.SeedDomain.Start < 1 || c.SeedDomain.Size < 1 || c.SeedDomain.Start > (1<<62)-c.SeedDomain.Size || c.SeedDomain.Basis == "" {
		return bad("seed_domain must be a positive range with its recorded basis")
	}
	if c.ExcludedSeeds == nil || !sort.SliceIsSorted(c.ExcludedSeeds, func(i, j int) bool { return c.ExcludedSeeds[i] < c.ExcludedSeeds[j] }) {
		return bad("excluded_seeds must be an explicit sorted list")
	}
	if len(c.Tranches) == 0 {
		return bad("no tranche")
	}
	for i, t := range c.Tranches {
		if !identifierPattern.MatchString(t.Name) || t.GenerationFirst < 0 || t.GenerationLast < t.GenerationFirst || t.Rationale == "" {
			return bad("tranche %d: name, generation range and rationale", i)
		}
		if t.DistributionClaim != QualificationTranche {
			return bad("tranche %s: distribution_claim %q", t.Name, t.DistributionClaim)
		}
		if t.SeedsPerRegime < 1 || t.SeedsPerRegime > 64 || len(t.Regimes) == 0 || len(t.LoadProfiles) == 0 {
			return bad("tranche %s: regimes, load profiles and 1..64 seeds per regime", t.Name)
		}
		if err := distinct(t.Regimes, knownRegimes); err != nil {
			return bad("tranche %s regimes: %v", t.Name, err)
		}
		if err := distinct(t.LoadProfiles, steadyProfiles); err != nil {
			return bad("tranche %s load profiles (steady profiles only): %v", t.Name, err)
		}
		for _, o := range c.Tranches[:i] {
			if t.GenerationFirst <= o.GenerationLast && o.GenerationFirst <= t.GenerationLast {
				return bad("tranches %s and %s overlap", o.Name, t.Name)
			}
		}
	}

	return nil
}

func distinct(values []string, allowed map[string]bool) error {
	seen := map[string]bool{}
	for _, v := range values {
		if !allowed[v] || seen[v] {
			return fmt.Errorf("%q is unknown, not allowed or repeated", v)
		}
		seen[v] = true
	}

	return nil
}

// TrancheFor is the tranche covering generation; a generation no tranche
// covers has no eligible population and is refused.
func (c SelectorConfig) TrancheFor(generation int64) (Tranche, error) {
	for _, t := range c.Tranches {
		if generation >= t.GenerationFirst && generation <= t.GenerationLast {
			return t, nil
		}
	}

	return Tranche{}, fmt.Errorf("%w: campaign %s has no tranche for generation %d", ErrInvalidSelectorConfig, c.CampaignID, generation)
}

// SealedConfig is a campaign's embedded selector configuration, its exact
// bytes and their SHA-256 (the campaign's selector authority).
type SealedConfig struct {
	Config SelectorConfig
	Raw    []byte
	SHA256 string
}

// LoadSealedConfig returns the embedded configuration of campaignID. Only
// embedded configurations exist: there is no path to an operator file.
func LoadSealedConfig(campaignID string) (SealedConfig, error) {
	if !identifierPattern.MatchString(campaignID) {
		return SealedConfig{}, fmt.Errorf("%w: campaign id %q", ErrInvalidSelectorConfig, campaignID)
	}
	file, ok := campaignConfigFiles[campaignID]
	if !ok {
		return SealedConfig{}, fmt.Errorf("%w: no sealed selector config for campaign %q", ErrInvalidSelectorConfig, campaignID)
	}
	raw, err := sealedConfigs.ReadFile("configs/" + file)
	if err != nil {
		return SealedConfig{}, fmt.Errorf("%w: no sealed selector config for campaign %q", ErrInvalidSelectorConfig, campaignID)
	}

	return decodeConfig(raw, campaignID)
}

// SealedCampaigns lists the embedded campaign IDs.
func SealedCampaigns() []string { return sortedKeys(campaignConfigFiles) }

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

func decodeConfig(raw []byte, campaignID string) (SealedConfig, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c SelectorConfig
	if err := dec.Decode(&c); err != nil {
		return SealedConfig{}, fmt.Errorf("%w: %v", ErrInvalidSelectorConfig, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return SealedConfig{}, fmt.Errorf("%w: trailing data", ErrInvalidSelectorConfig)
	}
	if c.CampaignID != campaignID {
		return SealedConfig{}, fmt.Errorf("%w: config names campaign %q, not %q", ErrInvalidSelectorConfig, c.CampaignID, campaignID)
	}
	if err := c.Validate(); err != nil {
		return SealedConfig{}, err
	}
	sum := sha256.Sum256(raw)

	return SealedConfig{Config: c, Raw: append([]byte(nil), raw...), SHA256: hex.EncodeToString(sum[:])}, nil
}
